package daemon

// This file keeps the token usage of every session (v0.9, plan Task 2):
// the usage package tail-parses each session's transcripts with an offset
// cache persisted in KV (usage.KVPrefix + session id), on Stop and
// SubagentStop and every usagePoll for working sessions. The parse reads
// only the bytes appended since the last pass.
//
// Concurrency: transcript reads and KV writes happen in usageLoop (or the
// usage.get handler) under usageState.io, never under d.mu. The views the
// snapshot shows are guarded by usageState.mu, a leaf lock taken after
// d.mu (buildSnapshot) or after io (the updater), never before either.

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/store"
	"github.com/ChahwanSong/adhoc/internal/usage"
)

const (
	// usagePoll is how often working sessions are re-read (their Stop
	// events trigger a read too).
	usagePoll = 60 * time.Second
	// usageQueue bounds the pending update requests; when it is full the
	// request is dropped (the next poll or Stop catches up).
	usageQueue = 256
	// maxUsagePaths caps the transcripts whose usage is kept one by one
	// per session (the main transcript, those of earlier conversations
	// after /clear, subagent transcripts). Beyond it the usage of the
	// least recently grown ones is folded into the session's archive;
	// their entries keep only their read position, so they are neither
	// lost from the totals nor read again from the start.
	maxUsagePaths = 64
	// maxUsageEntries caps all entries of a session, folded ones
	// included; beyond it folded entries of files no longer listed are
	// dropped.
	maxUsageEntries = 2048
	// kvUsageKilled holds the usage of killed sessions (a usage.Cache:
	// totals and hourly buckets), so today's total and usage.get's window
	// keep counting tokens a session spent before it was killed.
	kvUsageKilled = "usage.killed"
)

// usageTarget is one session to read: its id, its known transcript (may
// be "") and its claude session id (to find the transcript when unknown).
type usageTarget struct {
	id, transcript, claudeID string
	forget                   bool // the session was killed: drop its cache
	// restored: the killed session came back (v0.10.5). Its tokens up
	// to now are in the killed total, so its count starts again at zero.
	restored bool
}

// sessionUsage is what KV stores per session: one cache per transcript,
// and the archive of the caches folded away (see maxUsagePaths).
type sessionUsage struct {
	Caches  []*usage.Cache `json:"caches"`
	Archive *usage.Cache   `json:"archive,omitempty"`
}

// all is every cache whose usage counts: the per-transcript ones and the
// archive.
func (su *sessionUsage) all() []*usage.Cache {
	if su.Archive == nil {
		return su.Caches
	}
	return append(slices.Clip(su.Caches), su.Archive)
}

// usageState holds the caches and the views built from them.
type usageState struct {
	reqs chan usageTarget

	io     sync.Mutex               // serializes cache updates (file I/O)
	caches map[string]*sessionUsage // guarded by io
	loaded map[string]bool          // guarded by io
	killed *usage.Cache             // usage of killed sessions (guarded by io; nil until loaded)
	// forgotten holds the sessions killed since the daemon started
	// (guarded by io). A read that was listed before the kill but runs
	// after it must not read the transcript again from the start or
	// recreate the deleted KV row; ids are UUIDs, never reused.
	forgotten map[string]bool

	mu          sync.Mutex
	total       map[string]rpc.Usage // session id -> all-time usage
	today       map[string]rpc.Usage // session id -> usage since local midnight
	killedToday rpc.Usage            // killed sessions' usage since local midnight
}

func newUsageState() *usageState {
	return &usageState{
		reqs:      make(chan usageTarget, usageQueue),
		caches:    map[string]*sessionUsage{},
		loaded:    map[string]bool{},
		forgotten: map[string]bool{},
		total:     map[string]rpc.Usage{},
		today:     map[string]rpc.Usage{},
	}
}

// request queues a read of t (never blocks).
func (u *usageState) request(t usageTarget) {
	select {
	case u.reqs <- t:
	default:
	}
}

func toRPC(t usage.Tokens) rpc.Usage {
	return rpc.Usage{Input: t.Input, Output: t.Output, CacheRead: t.CacheRead, CacheWrite: t.CacheWrite}
}

// sessionView returns session id's usage for its SessionView (nil when
// nothing is known yet). Callers may hold d.mu.
func (u *usageState) sessionView(id string) *rpc.Usage {
	u.mu.Lock()
	defer u.mu.Unlock()
	v, ok := u.total[id]
	if !ok || v.IsZero() {
		return nil
	}
	return &v
}

// todayOf sums today's usage of the sessions ids and of the sessions
// killed today (nil when zero).
func (u *usageState) todayOf(ids []string) *rpc.Usage {
	u.mu.Lock()
	defer u.mu.Unlock()
	sum := u.killedToday
	for _, id := range ids {
		t := u.today[id]
		sum.Input += t.Input
		sum.Output += t.Output
		sum.CacheRead += t.CacheRead
		sum.CacheWrite += t.CacheWrite
	}
	if sum.IsZero() {
		return nil
	}
	return &sum
}

// requestUsage queues a usage read of s after ev (Stop, SubagentStop).
// Callers hold d.mu.
func (d *Daemon) requestUsage(s *session, transcript string) {
	if d.usage == nil {
		return
	}
	if transcript == "" {
		transcript = s.rec.TranscriptPath
	}
	d.usage.request(usageTarget{id: s.rec.ID, transcript: transcript, claudeID: s.rec.ClaudeSessionID})
}

// forgetUsage drops a killed session's usage. Callers hold d.mu.
func (d *Daemon) forgetUsage(id string) {
	if d.usage != nil {
		d.usage.request(usageTarget{id: id, forget: true})
	}
}

// restartUsage starts the usage of a restored session from zero (see
// usageTarget.restored). It shares forget's queue, so a kill and a
// restore in quick succession are handled in order. Callers hold d.mu.
func (d *Daemon) restartUsage(s *session) {
	if d.usage != nil {
		d.usage.request(usageTarget{id: s.rec.ID, transcript: s.rec.TranscriptPath, claudeID: s.rec.ClaudeSessionID, restored: true})
	}
}

// usageTargets lists the sessions to read: every session (all) or the
// working ones.
func (d *Daemon) usageTargets(all bool) []usageTarget {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []usageTarget
	for _, s := range d.sessions {
		if all || s.info.State == status.Working {
			out = append(out, usageTarget{id: s.rec.ID, transcript: s.rec.TranscriptPath, claudeID: s.rec.ClaudeSessionID})
		}
	}
	return out
}

// usageLoop reads every session once at startup, then the working ones
// every usagePoll and any session a Stop asks for.
func (d *Daemon) usageLoop(ctx context.Context) {
	if d.updateUsage(ctx, d.usageTargets(true)) {
		d.kickTick()
	}
	t := time.NewTicker(usagePoll)
	defer t.Stop()
	for {
		var targets []usageTarget
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			// updateUsage also rebuilds today's sums, which move past
			// midnight without any new usage.
			targets = d.usageTargets(false)
		case req := <-d.usage.reqs:
			targets = append(targets, req)
		}
		// Take whatever else is queued (a burst of Stops).
	drain:
		for {
			select {
			case req := <-d.usage.reqs:
				targets = append(targets, req)
			default:
				break drain
			}
		}
		if d.updateUsage(ctx, targets) {
			d.kickTick()
		}
	}
}

// updateUsage reads targets (once per session) and reports whether any
// view changed.
func (d *Daemon) updateUsage(ctx context.Context, targets []usageTarget) bool {
	u := d.usage
	u.io.Lock()
	defer u.io.Unlock()
	now := time.Now()
	d.loadKilled(ctx)
	seen := map[string]bool{}
	for _, t := range targets {
		if ctx.Err() != nil {
			break
		}
		if t.forget {
			d.archiveKilled(ctx, t.id, now)
			delete(u.caches, t.id)
			delete(u.loaded, t.id)
			d.deleteUsageKV(ctx, t.id)
			u.forgotten[t.id] = true
			continue
		}
		if t.restored {
			d.restartSessionUsage(ctx, t, now)
			seen[t.id] = true
			continue
		}
		if seen[t.id] || u.forgotten[t.id] {
			continue
		}
		seen[t.id] = true
		d.updateSessionUsage(ctx, t, now)
	}
	return d.refreshUsageViews(now)
}

// updateSessionUsage folds the new lines of session t's transcripts into
// its caches and persists them when they moved (reported). Callers hold
// u.io.
func (d *Daemon) updateSessionUsage(ctx context.Context, t usageTarget, now time.Time) bool {
	u := d.usage
	su := d.loadUsage(ctx, t.id)
	main := t.transcript
	if main == "" || !filepath.IsAbs(main) {
		main, _ = claude.FindTranscript(d.p.ClaudeHome, t.claudeID)
	}
	if main == "" {
		return false
	}
	paths := []string{main}
	// Subagent transcripts (claude 2.x): <transcript without .jsonl>/subagents/*.jsonl.
	if subs, err := filepath.Glob(filepath.Join(strings.TrimSuffix(main, ".jsonl"), "subagents", "*.jsonl")); err == nil {
		slices.Sort(subs)
		paths = append(paths, subs...)
	}
	moved := false
	current := make(map[string]bool, len(paths))
	for _, p := range paths {
		current[p] = true
		c, have := su.cache(p)
		if have && c.Folded() {
			// Folded (or never counted): only a grown file needs a read.
			if fi, err := os.Stat(p); err == nil && fi.Size() == c.Size {
				continue
			}
		}
		before := c.Offset
		st, err := c.Update(p, now)
		if err != nil {
			continue // missing or unreadable now; a later pass retries
		}
		if !have {
			su.Caches = append(su.Caches, c)
		}
		if !have || c.Offset != before || st.Rescanned || st.Records > 0 {
			moved = true
		}
	}
	if su.trim(current, now) {
		moved = true
	}
	if !moved {
		return false
	}
	b, err := json.Marshal(su)
	if err == nil {
		err = d.st.SetKV(ctx, usage.KVPrefix+t.id, string(b))
	}
	if err != nil {
		d.logOnce("usage: save cache of %s: %v", short(t.id), err)
	}
	u.caches[t.id] = su
	return true
}

// restartSessionUsage handles a restored session (usageTarget.restored):
// its transcripts are read to the end as they are now and their counts
// dropped (they were folded into the killed total at the kill), so only
// what the session spends from now on counts for it. The per-response
// memory (Recent) is kept so a response streamed across the restore is
// not counted again. Callers hold u.io.
func (d *Daemon) restartSessionUsage(ctx context.Context, t usageTarget, now time.Time) {
	u := d.usage
	delete(u.forgotten, t.id)
	delete(u.caches, t.id)
	u.loaded[t.id] = true // kill deleted its KV row: start empty
	d.updateSessionUsage(ctx, t, now)
	su := d.loadUsage(ctx, t.id)
	for _, c := range su.Caches {
		c.Totals, c.Hours = usage.Totals{}, nil
	}
	su.Archive = nil
	b, err := json.Marshal(su)
	if err == nil {
		err = d.st.SetKV(ctx, usage.KVPrefix+t.id, string(b))
	}
	if err != nil {
		d.logOnce("usage: save cache of %s: %v", short(t.id), err)
	}
}

// cache returns the cache of transcript p, or a new one (have false) the
// caller adds once it read p.
func (su *sessionUsage) cache(p string) (c *usage.Cache, have bool) {
	for _, c := range su.Caches {
		if c.Path == p {
			return c, true
		}
	}
	return &usage.Cache{}, false
}

// trim keeps the usage of the maxUsagePaths caches that grew last one by
// one and folds the others into the archive (their entries keep their
// read position). Past maxUsageEntries it drops folded entries of files
// not in current. It reports whether anything changed.
func (su *sessionUsage) trim(current map[string]bool, now time.Time) bool {
	changed := false
	live := 0
	for _, c := range su.Caches {
		if !c.Folded() {
			live++
		}
	}
	if live > maxUsagePaths {
		slices.SortStableFunc(su.Caches, func(a, b *usage.Cache) int {
			return b.Totals.Last.Compare(a.Totals.Last)
		})
		if su.Archive == nil {
			su.Archive = &usage.Cache{Version: usage.CacheVersion}
		}
		n := 0
		for _, c := range su.Caches {
			if c.Folded() {
				continue
			}
			if n++; n > maxUsagePaths {
				su.Archive.Fold(c, now)
			}
		}
		changed = true
	}
	if over := len(su.Caches) - maxUsageEntries; over > 0 {
		su.Caches = slices.DeleteFunc(su.Caches, func(c *usage.Cache) bool {
			if over > 0 && c.Folded() && !current[c.Path] {
				over--
				return true
			}
			return false
		})
		changed = true
	}
	return changed
}

// loadUsage returns session id's caches, reading KV the first time; a
// killed session has none (and none is kept for it). Callers hold u.io.
func (d *Daemon) loadUsage(ctx context.Context, id string) *sessionUsage {
	u := d.usage
	if u.forgotten[id] {
		return &sessionUsage{}
	}
	if su, ok := u.caches[id]; ok {
		return su
	}
	su := &sessionUsage{}
	if !u.loaded[id] {
		u.loaded[id] = true
		if v, err := d.st.GetKV(ctx, usage.KVPrefix+id); err == nil {
			var stored sessionUsage
			if json.Unmarshal([]byte(v), &stored) == nil {
				for _, c := range stored.Caches {
					// An outdated cache version is dropped: the
					// transcript is rescanned.
					if c != nil && c.Version == usage.CacheVersion {
						su.Caches = append(su.Caches, c)
					}
				}
				if a := stored.Archive; a != nil && a.Version == usage.CacheVersion {
					su.Archive = a
				}
			}
		} else if !errors.Is(err, store.ErrNotFound) {
			d.logOnce("usage: load cache of %s: %v", short(id), err)
		}
	}
	u.caches[id] = su
	return su
}

// loadKilled reads the killed sessions' usage from KV the first time.
// Callers hold u.io.
func (d *Daemon) loadKilled(ctx context.Context) *usage.Cache {
	u := d.usage
	if u.killed != nil {
		return u.killed
	}
	u.killed = &usage.Cache{Version: usage.CacheVersion}
	if v, err := d.st.GetKV(ctx, kvUsageKilled); err == nil {
		if c := usage.LoadCache(v); c.Version == usage.CacheVersion {
			u.killed = c
		}
	} else if !errors.Is(err, store.ErrNotFound) {
		d.logOnce("usage: load killed sessions' usage: %v", err)
	}
	return u.killed
}

// archiveKilled folds killed session id's usage into the killed
// sessions' archive and persists it. Callers hold u.io.
func (d *Daemon) archiveKilled(ctx context.Context, id string, now time.Time) {
	su := d.loadUsage(ctx, id)
	all := su.all()
	if len(all) == 0 {
		return
	}
	k := d.loadKilled(ctx)
	for _, c := range all {
		k.Fold(c, now)
	}
	s, err := k.Marshal()
	if err == nil {
		err = d.st.SetKV(ctx, kvUsageKilled, s)
	}
	if err != nil {
		d.logOnce("usage: save killed sessions' usage: %v", err)
	}
}

func (d *Daemon) deleteUsageKV(ctx context.Context, id string) {
	if err := d.st.DeleteKV(ctx, usage.KVPrefix+id); err != nil {
		d.logOnce("usage: delete cache of %s: %v", short(id), err)
	}
}

// refreshUsageViews rebuilds the per-session totals and today's sums and
// reports whether they changed. Callers hold u.io.
func (d *Daemon) refreshUsageViews(now time.Time) bool {
	u := d.usage
	total := make(map[string]rpc.Usage, len(u.caches))
	today := make(map[string]rpc.Usage, len(u.caches))
	for id, su := range u.caches {
		all := su.all()
		total[id] = toRPC(usage.Sum(all...).Tokens)
		today[id] = toRPC(usage.Today(now, all...))
	}
	killedToday := toRPC(usage.Today(now, u.killed))
	u.mu.Lock()
	defer u.mu.Unlock()
	changed := !maps.Equal(total, u.total) || !maps.Equal(today, u.today) || killedToday != u.killedToday
	u.total, u.today, u.killedToday = total, today, killedToday
	return changed
}

// usageGet is usage.get: every session read now, with its totals and its
// usage since p.Since (default: local midnight).
func (d *Daemon) usageGet(ctx context.Context, p rpc.UsageParams) rpc.UsageResult {
	return d.usageGetFor(ctx, p, d.usageTargets(true))
}

// usageGetFor is usageGet over the sessions targets.
func (d *Daemon) usageGetFor(ctx context.Context, p rpc.UsageParams, targets []usageTarget) rpc.UsageResult {
	now := time.Now()
	since := p.Since
	if since.IsZero() {
		since = usage.StartOfDay(now)
	}
	if d.updateUsage(ctx, targets) {
		d.kickTick()
	}
	d.mu.Lock()
	names := make(map[string]string, len(d.sessions))
	for _, s := range d.sessions {
		names[s.rec.ID] = s.rec.Name
	}
	d.mu.Unlock()

	u := d.usage
	u.io.Lock()
	defer u.io.Unlock()
	res := rpc.UsageResult{Since: since, Sessions: []rpc.SessionUsage{}}
	add := func(a *rpc.Usage, b rpc.Usage) {
		a.Input += b.Input
		a.Output += b.Output
		a.CacheRead += b.CacheRead
		a.CacheWrite += b.CacheWrite
	}
	for _, t := range targets {
		if u.forgotten[t.id] {
			continue // killed meanwhile: counted in res.Killed
		}
		su := d.loadUsage(ctx, t.id)
		all := su.all()
		tot := usage.Sum(all...)
		row := rpc.SessionUsage{
			ID: t.id, Name: names[t.id], Total: toRPC(tot.Tokens),
			Since: toRPC(usage.SumSince(since, all...)), Messages: tot.Messages, Last: tot.Last,
		}
		if len(tot.Models) > 0 {
			row.Models = make(map[string]rpc.Usage, len(tot.Models))
			for m, tk := range tot.Models {
				row.Models[m] = toRPC(tk)
			}
		}
		add(&res.Total, row.Total)
		add(&res.SinceTotal, row.Since)
		add(&res.Today, toRPC(usage.Today(now, all...)))
		res.Sessions = append(res.Sessions, row)
	}
	// Tokens spent by sessions killed since (they are no longer listed).
	k := d.loadKilled(ctx)
	res.Killed = toRPC(k.Since(since))
	add(&res.SinceTotal, res.Killed)
	add(&res.Today, toRPC(usage.Today(now, k)))
	return res
}
