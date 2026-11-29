package daemon

// This file follows Claude Code's own background sessions (v0.9, plan
// Task 3): `claude agents --json` (read-only, about 130 MB of transient
// RSS per call) runs through claude.BGCache every bgPoll and on demand
// (bg.list with Refresh, at most once per 2 s), and bg.attach opens one
// in the slot as an adhoc session of kind "bg" running `claude attach
// <id>`. adhoc never stops, removes, respawns or starts background
// sessions; killing a bg session only ends its attach client.
//
// Concurrency: the agents call runs in bgLoop (or the bg.list handler)
// outside d.mu; bgState.mu guards the last result, a leaf lock taken
// after d.mu by buildSnapshot.

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/store"
)

// bgPoll is how often the background sessions are listed (Global
// Constraints: at most every 30 s).
const bgPoll = claude.BGMinInterval

// bgState is the last background-session listing.
type bgState struct {
	cache *claude.BGCache

	mu     sync.Mutex
	views  []rpc.BGView // without Attached (buildSnapshot fills it)
	reason string
	at     time.Time
}

func newBGState(bin string) *bgState {
	return &bgState{cache: &claude.BGCache{Lister: claude.BGLister{Bin: bin}}}
}

// set installs a listing and reports whether the views changed.
func (b *bgState) set(r claude.BGResult) bool {
	views := make([]rpc.BGView, 0, len(r.Sessions))
	for _, s := range r.Sessions {
		views = append(views, rpc.BGView{
			ID: s.ID, SessionID: s.SessionID, Name: s.Name, State: s.State, Status: s.Status,
			WaitingFor: s.WaitingFor, Cwd: s.Cwd, StartedAt: s.StartedAt, Attachable: claude.ValidBGID(s.ID),
		})
	}
	if len(views) == 0 {
		views = nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	changed := !reflect.DeepEqual(views, b.views) || r.Reason != b.reason
	b.views, b.reason, b.at = views, r.Reason, r.At
	return changed
}

// get returns the last listing.
func (b *bgState) get() ([]rpc.BGView, string, time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.views, b.reason, b.at
}

// find returns the background session with id from the last listing.
func (b *bgState) find(id string) (rpc.BGView, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, v := range b.views {
		if v.ID == id {
			return v, true
		}
	}
	return rpc.BGView{}, false
}

// bgLoop lists the background sessions every bgPoll. A failing claude
// (missing, too old for --json, a hung gateway) only hides the section;
// the reason is logged once per change.
func (d *Daemon) bgLoop(ctx context.Context) {
	b := d.bg
	lastReason := ""
	t := time.NewTimer(bgPoll)
	defer t.Stop()
	for {
		if last, have := b.cache.Last(); have && bgBackoff(last, time.Now()) {
			// claude cannot list background sessions: do not start it
			// again yet (a refresh from the UI still asks at once).
			t.Reset(bgPoll)
		} else {
			r := b.cache.Get(ctx)
			if ctx.Err() != nil {
				return
			}
			if r.Reason != lastReason {
				if r.Reason != "" {
					d.log.Printf("claude background sessions hidden: %s", r.Reason)
				}
				lastReason = r.Reason
			}
			if b.set(r) {
				d.kickTick()
			}
			t.Reset(bgNextPoll(r, time.Now()))
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// bgUnsupportedBackoff is how long bgLoop leaves claude alone after it
// turned out to be missing or too old for `agents --json`: every call
// costs a node process start, so it is not repeated every bgPoll (r in
// the sidebar, or `adhoc bg list --refresh`, asks again at once).
const bgUnsupportedBackoff = 10 * time.Minute

// bgPollSlack puts the next poll just past the cache's MinInterval.
const bgPollSlack = 50 * time.Millisecond

// bgBackoff reports whether the last listing r says claude cannot list
// background sessions and is younger than bgUnsupportedBackoff.
func bgBackoff(r claude.BGResult, now time.Time) bool {
	return (r.Reason == claude.BGReasonNotFound || r.Reason == claude.BGReasonUnsupported) &&
		now.Sub(r.At) < bgUnsupportedBackoff
}

// bgNextPoll is how long to wait after listing r before listing again:
// until bgPoll after r was taken, plus bgPollSlack. The cache stamps a
// result when its run ends, so a fixed bgPoll ticker would find it a
// little younger than its MinInterval and skip every other tick.
func bgNextPoll(r claude.BGResult, now time.Time) time.Duration {
	if r.At.IsZero() {
		return bgPoll
	}
	return max(r.At.Add(bgPoll).Sub(now), 0) + bgPollSlack
}

// bgList is bg.list.
func (d *Daemon) bgList(ctx context.Context, p rpc.BGListParams) rpc.BGListResult {
	b := d.bg
	if p.Refresh {
		if b.set(b.cache.Refresh(ctx)) {
			d.kickTick()
		}
	} else if _, have := b.cache.Last(); !have {
		if b.set(b.cache.Get(ctx)) {
			d.kickTick()
		}
	}
	views, reason, at := b.get()
	d.mu.Lock()
	views = d.markAttached(views)
	d.mu.Unlock()
	if views == nil {
		views = []rpc.BGView{}
	}
	return rpc.BGListResult{Sessions: views, Reason: reason, At: at}
}

// markAttached returns views with Attached set to the adhoc session
// attached to each (a copy when any is). Callers hold d.mu.
func (d *Daemon) markAttached(views []rpc.BGView) []rpc.BGView {
	var out []rpc.BGView
	for i, v := range views {
		if s := d.bgSession(v.ID); s != nil {
			if out == nil {
				out = append([]rpc.BGView(nil), views...)
			}
			out[i].Attached = s.rec.ID
		}
	}
	if out == nil {
		return views
	}
	return out
}

// bgSession is the adhoc session attached to background session id.
// Callers hold d.mu.
func (d *Daemon) bgSession(id string) *session {
	for _, s := range d.sessions {
		if s.rec.Kind == store.KindBG && s.rec.AttachID == id {
			return s
		}
	}
	return nil
}

// bgAttach is bg.attach: show the session already attached to id
// (restarting its attach client when it exited), or create one. Callers
// hold d.mu (locked).
func (d *Daemon) bgAttach(ctx context.Context, id string) (rpc.NewResult, error) {
	id = strings.TrimSpace(id)
	if !claude.ValidBGID(id) {
		return rpc.NewResult{}, fmt.Errorf("invalid background session id %q", id)
	}
	if s := d.bgSession(id); s != nil {
		if s.missing || s.dead {
			if _, err := d.ensureRunning(ctx, s, ""); err != nil {
				return rpc.NewResult{}, err
			}
		}
		return rpc.NewResult{ID: s.rec.ID}, d.show(ctx, s)
	}
	bg, ok := d.bg.find(id)
	if !ok {
		return rpc.NewResult{}, fmt.Errorf("no Claude background session %q (adhoc bg list shows them)", id)
	}
	return d.newBGSession(ctx, bg)
}

// newBGSession creates the adhoc session of kind bg for background
// session bg and shows it. It runs in bg's directory when that still
// exists (else the home directory) and records bg's claude session id
// when no other session holds it, so the background claude's hooks map
// to it. Callers hold d.mu.
func (d *Daemon) newBGSession(ctx context.Context, bg rpc.BGView) (rpc.NewResult, error) {
	if err := d.checkClaude(); err != nil {
		return rpc.NewResult{}, err
	}
	cwd := d.p.Home
	if c := filepath.Clean(bg.Cwd); filepath.IsAbs(bg.Cwd) && statDir(c) == dirOK {
		cwd = c
	}
	name := strings.TrimSpace(bg.Name)
	if name == "" || validName(name) != nil {
		name = "bg " + short(bg.ID)
	}
	name = d.uniqueSessionName(name)
	order, err := d.st.NextSortOrder(ctx)
	if err != nil {
		return rpc.NewResult{}, err
	}
	id := uuid.NewString()
	claudeID := id
	if u, err := uuid.Parse(bg.SessionID); err == nil && u.String() == bg.SessionID {
		taken := false
		for _, s := range d.sessions {
			taken = taken || s.rec.ClaudeSessionID == bg.SessionID
		}
		if !taken {
			claudeID = bg.SessionID
		}
	}
	now := time.Now()
	rec := &store.Session{
		ID: id, ClaudeSessionID: claudeID, Name: name, Cwd: cwd, Profile: d.profileName(""),
		DesiredState: store.DesiredRunning, Status: string(status.Starting), SortOrder: order,
		LaunchCount: 1, CreatedAt: now, LastActiveAt: now, Kind: store.KindBG, AttachID: bg.ID,
	}
	argv, err := claude.AttachCommand(d.claudeBin, bg.ID)
	if err != nil {
		return rpc.NewResult{}, err
	}
	if err := d.st.CreateSession(ctx, rec); err != nil {
		return rpc.NewResult{}, err
	}
	s := &session{rec: rec, info: status.Info{State: status.Starting, Since: now}}
	if err := d.launchWindow(ctx, s, argv); err != nil {
		if derr := d.st.DeleteSession(ctx, id); derr != nil {
			d.log.Printf("drop failed session %s: %v", short(id), derr)
		}
		return rpc.NewResult{}, err
	}
	d.sessions = append(d.sessions, s)
	d.sortSessions()
	d.save(ctx, s)
	d.log.Printf("session %s %q attached to claude background session %s (pane %s)", short(id), name, bg.ID, rec.PaneID)
	if err := d.show(ctx, s); err != nil && !errors.Is(err, context.Canceled) {
		d.log.Printf("show bg session %s: %v", short(id), err)
	}
	return rpc.NewResult{ID: id}, nil
}
