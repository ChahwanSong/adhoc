package daemon

// This file holds the screen fallback (spec §6.4 source 3) and the trust
// auto-answer (spec §6.3): every screenInterval the visible screen of each
// session pane that has no usable sessions json is captured and matched
// with screen.Detect; matches go through status.Merge. A trust dialog in a
// session created with trust=true is answered once per launch with Down,
// then Enter, after checking that Down moved the selection to "Yes".

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ChahwanSong/adhoc/internal/screen"
	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/store"
)

const (
	// screenInterval is the screen poll period.
	screenInterval = 2 * time.Second
	// procStale: a sessions json not rewritten for this long no longer
	// counts as fresh for a session in Starting/NeedsInput, whose screen is
	// then polled too (claude does not rewrite the file while it waits).
	procStale = 10 * time.Second
	// trustKeyGap separates Down and Enter: Ink parses one key per read, and
	// both in one write could be taken as a single unknown sequence.
	trustKeyGap = 400 * time.Millisecond
	// trustYes is the dialog line that must carry the cursor before Enter.
	trustYes = "Yes, I trust this folder"
	// kvTrustPrefix + session id = the launch count whose trust dialog was
	// answered ("0" = armed, never answered). Absent = trust not granted.
	kvTrustPrefix = "trust/"
)

// screenTarget is one pane to capture.
type screenTarget struct {
	sid, pane string
	launch    int
}

// screenLoop polls session screens every screenInterval until ctx is done.
func (d *Daemon) screenLoop(ctx context.Context) {
	t := time.NewTicker(screenInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		d.pollScreens(ctx)
	}
}

// pollScreens captures the targets outside d.mu (capture-pane is a tmux
// round trip per pane) and folds the matches in under it.
func (d *Daemon) pollScreens(ctx context.Context) {
	d.mu.Lock()
	if !d.ready {
		d.mu.Unlock()
		return
	}
	targets := d.screenTargets(time.Now())
	d.mu.Unlock()

	for _, tg := range targets {
		if ctx.Err() != nil {
			return
		}
		text, err := d.tm.CapturePane(ctx, tg.pane, false)
		if err != nil {
			continue // the pane went away; the status loop notices
		}
		m, ok := screen.Detect(text)
		if !ok {
			continue
		}
		if m.Kind == screen.KindTrust && d.claimTrust(ctx, tg) {
			d.answerTrust(ctx, tg)
			continue
		}
		d.mu.Lock()
		if s := d.liveSession(tg); s != nil && ctx.Err() == nil {
			before := snapshotOf(s)
			s.info = status.Merge(s.info, s.info.HookAt, nil, &m, time.Now())
			d.commit(ctx, s, before, sourceScreen)
			d.publishLocked(ctx)
		}
		d.mu.Unlock()
	}
}

// screenTargets lists the live session panes whose screen is consulted:
// those without a live sessions json (before the trust dialog is answered,
// or a claude that never writes one) and those whose file went stale while
// Starting or NeedsInput. Callers hold d.mu.
func (d *Daemon) screenTargets(now time.Time) []screenTarget {
	var out []screenTarget
	for _, s := range d.sessions {
		if s.dead || s.missing || s.suspending || s.rec.PaneID == "" || s.info.State == status.Exited {
			continue
		}
		need := s.proc == nil
		if !need && now.Sub(s.proc.UpdatedAt) > procStale {
			switch s.info.State {
			case status.Starting, status.NeedsInput, status.Restoring:
				need = true
			}
		}
		if need {
			out = append(out, screenTarget{sid: s.rec.ID, pane: s.rec.PaneID, launch: s.rec.LaunchCount})
		}
	}
	return out
}

// liveSession returns the session of tg if it still runs in the same pane
// and launch. Callers hold d.mu.
func (d *Daemon) liveSession(tg screenTarget) *session {
	for _, s := range d.sessions {
		if s.rec.ID == tg.sid {
			if s.dead || s.missing || s.suspending || s.rec.PaneID != tg.pane || s.rec.LaunchCount != tg.launch {
				return nil
			}
			return s
		}
	}
	return nil
}

// claimTrust reports whether adhoc may answer the trust dialog of tg: the
// session was created with trust=true, this launch has not been answered
// yet, and claude has not got past the dialog: no hook has been heard and
// no sessions json written this launch (claude does neither before the
// folder is trusted) and the session is still Starting or Restoring. Any
// later "trust" match is another dialog quoting the phrase, and keys sent
// to it could approve a permission prompt. A successful claim records the
// launch (in memory and in the store) first, so the dialog is answered at
// most once per launch even across daemon restarts.
func (d *Daemon) claimTrust(ctx context.Context, tg screenTarget) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := d.liveSession(tg)
	if s == nil || !s.trust || s.trustLaunch >= tg.launch || !beforeClaude(s) {
		return false
	}
	s.trustLaunch = tg.launch
	if err := d.st.SetKV(ctx, kvTrustPrefix+s.rec.ID, strconv.Itoa(tg.launch)); err != nil {
		d.log.Printf("record trust answer for %s: %v", short(s.rec.ID), err)
	}
	return true
}

// beforeClaude reports whether s's claude has given no sign of life past
// the trust dialog in this launch. Callers hold d.mu.
func beforeClaude(s *session) bool {
	switch s.info.State {
	case status.Starting, status.Restoring:
	default:
		return false
	}
	return s.proc == nil && s.info.HookAt.IsZero() && s.rec.ClaudePID == 0
}

// answerTrust moves the trust dialog's selection from its default "No,
// exit" to "Yes, I trust this folder" and confirms. Enter is only sent once
// the screen shows the cursor on "Yes": a lost Down must never turn into
// Enter on "No, exit", which would end the session.
func (d *Daemon) answerTrust(ctx context.Context, tg screenTarget) {
	result := "accepted (Down, Enter)"
	if _, err := d.tm.Run(ctx, "send-keys", "-t", tg.pane, "Down"); err != nil {
		result = "not answered: " + err.Error()
	} else {
		select {
		case <-ctx.Done():
			return
		case <-time.After(trustKeyGap):
		}
		text, err := d.tm.CapturePane(ctx, tg.pane, false)
		switch {
		case err != nil:
			result = "not answered: " + err.Error()
		case !yesSelected(text):
			result = "not answered: the selection did not move to Yes; answer the dialog in the session"
		default:
			if _, err := d.tm.Run(ctx, "send-keys", "-t", tg.pane, "Enter"); err != nil {
				result = "not answered: " + err.Error()
			}
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if s := d.liveSession(tg); s != nil {
		d.log.Printf("session %s trust dialog: %s", short(s.rec.ID), result)
		d.addEvent(ctx, s, time.Now(), eventKindTrust, result)
	}
}

// trustYesCursor is the trust dialog's "Yes" option line under the cursor.
var trustYesCursor = regexp.MustCompile(`^\s*❯\s*(?:\d+\.\s*)?` + regexp.QuoteMeta(trustYes) + `\s*$`)

// yesSelected reports whether capture still is the trust dialog and its
// cursor ('❯') is on the "Yes, I trust this folder" option line itself (not
// on a line that merely contains the phrase).
func yesSelected(capture string) bool {
	if m, ok := screen.Detect(capture); !ok || m.Kind != screen.KindTrust {
		return false
	}
	for _, line := range strings.Split(strings.ReplaceAll(capture, " ", " "), "\n") {
		if trustYesCursor.MatchString(line) {
			return true
		}
	}
	return false
}

// loadTrust restores s.trust / s.trustLaunch from the store. Callers hold
// d.mu (or run before the daemon is ready).
func (d *Daemon) loadTrust(ctx context.Context, s *session) {
	v, err := d.st.GetKV(ctx, kvTrustPrefix+s.rec.ID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			d.log.Printf("load trust flag of %s: %v", short(s.rec.ID), err)
		}
		return
	}
	s.trust = true
	s.trustLaunch, _ = strconv.Atoi(v)
}
