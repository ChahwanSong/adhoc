package daemon

// This file holds the git poller (spec §6.11, plan v0.6 Task 2): the git
// state of every session's cwd (branch, dirty, ahead/behind) for the
// sidebar badge, the snapshot (rpc.SessionView.Git) and the border label.
//
// One scheduler goroutine and a fixed pool of gitWorkers workers; no
// goroutine per session. Sessions sharing a cwd share one entry, so ten
// sessions in one repo cost one `git status`. An entry is polled every
// gitShownEvery while any of its sessions is on screen (the slot or a grid
// tile), every gitOtherEvery otherwise, and gitDebounce after a tool call
// that may change files (refresh: PostToolUse of Edit, Write, ...; requests
// within that second coalesce into one poll). A cwd that is not in a work
// tree is skipped for gitNotRepoBackoff after each miss; a poll that times
// out marks the badge stale and is retried after gitSlowBackoff. A
// repository whose status is merely slow (gitSlowPoll or more, e.g. a huge
// tree or one on a Windows drive under WSL) is polled less often: after a
// poll that took d the next one, refreshes included, waits at least
// (gitSlowFactor-1)·d, so one repository keeps a worker busy at most
// 1/gitSlowFactor of the time.
//
// Concurrency: the poller has its own mutex and never takes d.mu, so a
// slow or hung git never holds up the daemon. The daemon tells it the
// sessions in publishLocked (track, under d.mu, then g.mu: d.mu is always
// taken first) and reads the views from there; a finished poll that
// changed a view only kicks the status loop, which publishes it.

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ChahwanSong/adhoc/internal/gitx"
	"github.com/ChahwanSong/adhoc/internal/hook"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

const (
	gitWorkers        = 4                // most git processes at a time
	gitShownEvery     = 5 * time.Second  // on-screen sessions
	gitOtherEvery     = 30 * time.Second // everything else
	gitDebounce       = time.Second      // refresh delay after a file-changing tool call
	gitNotRepoBackoff = 5 * time.Minute  // a cwd outside any work tree is skipped this long
	// gitSlowBackoff: after a poll timed out, the next one waits at least
	// this long and refresh requests are ignored until then, so a huge
	// repository does not keep a worker busy.
	gitSlowBackoff = time.Minute
	// gitSlowPoll and gitSlowFactor: a poll that took d >= gitSlowPoll
	// (and did not time out) delays the next one by at least
	// (gitSlowFactor-1)·d, so a slow repository keeps a worker busy at most
	// 1/gitSlowFactor of the time. Faster polls keep the plain schedule.
	gitSlowPoll   = time.Second
	gitSlowFactor = 10
	// gitPollTimeout bounds one poll (both git calls of gitx.GetStatus).
	gitPollTimeout = gitx.DefaultTimeout
	// gitIdleWait is how long the scheduler sleeps with nothing scheduled
	// (track, refresh and finished polls wake it earlier).
	gitIdleWait = time.Hour
	// shortHead is how many hex digits of HEAD a detached badge shows.
	shortHead = 7
)

// gitRefreshTools are the tools whose PostToolUse(Failure) refreshes the
// session's git state: they write files, and Bash may run git itself.
var gitRefreshTools = map[string]bool{
	"Edit": true, "Write": true, "MultiEdit": true, "NotebookEdit": true, "Bash": true,
}

// gitRefreshEvent reports whether hook event ev may have changed the files
// of its session's cwd.
func gitRefreshEvent(ev hook.Event) bool {
	return (ev.Event == hook.PostToolUse || ev.Event == hook.PostToolUseFailure) && gitRefreshTools[ev.ToolName]
}

// gitTarget is one session as the poller sees it.
type gitTarget struct {
	dir      string // the session's cwd
	onScreen bool   // in the slot or a grid tile
}

// gitEntry is the polling state of one directory.
type gitEntry struct {
	dir      string
	onScreen bool      // any session in dir is on screen (last track)
	next     time.Time // when the next poll is due (zero = now)
	running  bool      // a worker is polling it
	started  time.Time // when the running poll was handed out (zero = none)
	// notBefore: no poll starts before then, whatever asks for one; it is
	// (gitSlowFactor-1) times the last poll's duration after it finished.
	notBefore time.Time
	lastDone  time.Time // when the last poll finished (zero = never)
	// reqAt is the last refresh request not yet covered by a poll that
	// started after it (zero = none).
	reqAt time.Time
	// quietUntil: refresh requests are ignored until then (slow repo).
	quietUntil time.Time
	view       *rpc.GitView // last result; nil = not a repo / not known yet
	failing    bool         // the last poll failed (logged once per streak)
}

// gitPoller schedules `git status` polls. The zero value is not usable;
// see newGitPoller.
type gitPoller struct {
	// Set before run and never changed.
	status  func(ctx context.Context, dir string) (gitx.Status, error)
	changed func()                           // a view changed (kicks the status loop)
	logf    func(format string, args ...any) // goroutine-safe
	now     func() time.Time
	workers int

	// The schedule (the git* constants; tests shorten them).
	timeout, shown, other, debounce, notRepo, slow time.Duration

	wake chan struct{} // cap 1: reschedule now

	mu       sync.Mutex
	entries  map[string]*gitEntry // by cleaned directory
	inflight int
	polls    int // polls started (tests)
}

func newGitPoller(changed func(), logf func(string, ...any)) *gitPoller {
	return &gitPoller{
		status:   gitx.GetStatus,
		changed:  changed,
		logf:     logf,
		now:      time.Now,
		workers:  gitWorkers,
		timeout:  gitPollTimeout,
		shown:    gitShownEvery,
		other:    gitOtherEvery,
		debounce: gitDebounce,
		notRepo:  gitNotRepoBackoff,
		slow:     gitSlowBackoff,
		wake:     make(chan struct{}, 1),
		entries:  map[string]*gitEntry{},
	}
}

func gitKey(dir string) string {
	if dir == "" {
		return ""
	}
	return filepath.Clean(dir)
}

func (g *gitPoller) poke() {
	select {
	case g.wake <- struct{}{}:
	default:
	}
}

// interval is e's polling period.
func (g *gitPoller) interval(e *gitEntry) time.Duration {
	if e.onScreen {
		return g.shown
	}
	return g.other
}

// track replaces the polled directories with those of targets at now: new
// directories are due at once, gone ones are dropped, and a directory that
// came on screen is due gitShownEvery after its last poll. Callers may hold
// d.mu.
func (g *gitPoller) track(now time.Time, targets []gitTarget) {
	want := make(map[string]bool, len(targets))
	for _, t := range targets {
		if k := gitKey(t.dir); k != "" {
			want[k] = want[k] || t.onScreen
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	poke := false
	for k := range g.entries {
		if _, ok := want[k]; !ok {
			delete(g.entries, k) // a running poll finds itself orphaned
		}
	}
	for k, on := range want {
		e, ok := g.entries[k]
		if !ok {
			g.entries[k] = &gitEntry{dir: k, onScreen: on, next: now}
			poke = true
			continue
		}
		if on && !e.onScreen && !e.running && e.view != nil {
			// Shown now: poll at the shown rate from the last poll (a
			// non-repo keeps its backoff).
			if due := laterOf(e.lastDone.Add(g.shown), e.notBefore); due.Before(e.next) {
				e.next = due
				poke = true
			}
		}
		e.onScreen = on
	}
	if poke {
		g.poke()
	}
}

// view is the last git state of dir (nil = not a work tree, or not polled
// yet). The result is shared and must not be modified.
func (g *gitPoller) view(dir string) *rpc.GitView {
	g.mu.Lock()
	defer g.mu.Unlock()
	if e := g.entries[gitKey(dir)]; e != nil {
		return e.view
	}
	return nil
}

// refreshCause is why a poll is requested.
type refreshCause int

const (
	// causeEdit: a file-changing tool call. Non-repos (inside their
	// backoff) and slow repos ignore it.
	causeEdit refreshCause = iota
	// causeShell: a Bash tool call, which may also have run `git init` or
	// `git clone`: it probes a non-repo too (still debounced).
	causeShell
	// causeUser: the git popup changed the repository (commit, push,
	// tig/lazygit) or closed: no debounce, and every backoff but a slow
	// repository's notBefore is lifted.
	causeUser
)

// refresh asks for a poll of dir gitDebounce after now (a file-changing
// tool call ran there). Requests coalesce: one poll covers every request
// made before it started. Non-repos (inside their backoff) and slow repos
// ignore requests.
func (g *gitPoller) refresh(now time.Time, dir string) { g.request(now, dir, causeEdit) }

// request asks for a poll of dir for cause (see refreshCause).
func (g *gitPoller) request(now time.Time, dir string, cause refreshCause) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if e := g.entries[gitKey(dir)]; e != nil {
		g.requestLocked(now, e, cause)
	}
}

// refreshUnder is a causeUser request for the entry of cwd and for every
// entry inside repo (the work tree top; "" = cwd only).
func (g *gitPoller) refreshUnder(now time.Time, cwd, repo string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	c, r := gitKey(cwd), gitKey(repo)
	for k, e := range g.entries {
		if k == c || (r != "" && (k == r || strings.HasPrefix(k, r+"/"))) {
			g.requestLocked(now, e, causeUser)
		}
	}
}

func (g *gitPoller) requestLocked(now time.Time, e *gitEntry, cause refreshCause) {
	notRepo := e.view == nil && !e.lastDone.IsZero()
	quiet := now.Before(e.quietUntil)
	switch cause {
	case causeEdit:
		if quiet || notRepo {
			return
		}
	case causeShell:
		if quiet && !notRepo {
			return
		}
	case causeUser:
		e.quietUntil = time.Time{}
	}
	e.reqAt = now
	delay := g.debounce
	if cause == causeUser {
		delay = 0
	}
	if due := laterOf(now.Add(delay), e.notBefore); !e.running && due.Before(e.next) {
		e.next = due
		g.poke()
	}
}

// due marks the entries to poll at now as running and returns them, at
// most as many as there are idle workers: on-screen entries first, then by
// due time.
func (g *gitPoller) due(now time.Time) []*gitEntry {
	g.mu.Lock()
	defer g.mu.Unlock()
	free := g.workers - g.inflight
	if free <= 0 {
		return nil
	}
	var out []*gitEntry
	for _, e := range g.entries {
		if !e.running && !e.next.After(now) {
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b *gitEntry) int {
		if a.onScreen != b.onScreen {
			if a.onScreen {
				return -1
			}
			return 1
		}
		if c := a.next.Compare(b.next); c != 0 {
			return c
		}
		if a.dir < b.dir {
			return -1
		}
		return 1
	})
	if len(out) > free {
		out = out[:free]
	}
	for _, e := range out {
		e.running = true
		e.started = now
		e.reqAt = time.Time{} // this poll covers the requests so far
		g.inflight++
		g.polls++
	}
	return out
}

// wait is how long the scheduler may sleep at now: until the earliest due
// entry, or gitIdleWait when nothing is scheduled or every worker is busy
// (a finishing poll wakes it).
func (g *gitPoller) wait(now time.Time) time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.inflight >= g.workers {
		return gitIdleWait
	}
	d := gitIdleWait
	for _, e := range g.entries {
		if !e.running {
			d = min(d, max(e.next.Sub(now), 0))
		}
	}
	return d
}

// gitOutcome classifies a poll result.
type gitOutcome int

const (
	gitOK      gitOutcome = iota
	gitNoRepo             // not a work tree (or no git binary)
	gitTimeout            // the poll ran out of time
	gitFailed             // any other git error
)

func classify(err error) gitOutcome {
	switch {
	case err == nil:
		return gitOK
	case errors.Is(err, gitx.ErrNotRepo), errors.Is(err, exec.ErrNotFound):
		return gitNoRepo
	case errors.Is(err, context.DeadlineExceeded):
		return gitTimeout
	}
	return gitFailed
}

// finish records the result of e's poll at now and reports whether the
// view changed.
func (g *gitPoller) finish(now time.Time, e *gitEntry, st gitx.Status, err error) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.inflight--
	e.running = false
	started := e.started
	e.started = time.Time{}
	if g.entries[e.dir] != e {
		return false // the directory left while it was polled
	}
	e.lastDone = now
	prev := e.view
	out := classify(err)
	if out == gitOK || out == gitFailed {
		// A timed-out poll backs off by gitSlowBackoff instead.
		if cost := now.Sub(started); !started.IsZero() && cost >= gitSlowPoll {
			e.notBefore = now.Add(cost * (gitSlowFactor - 1))
		}
	}
	switch out {
	case gitOK:
		e.view = viewOf(st)
		e.next = now.Add(g.interval(e))
	case gitNoRepo:
		e.view = nil
		e.next = now.Add(g.notRepo)
		e.reqAt = time.Time{}
	case gitTimeout:
		e.view = staleView(prev)
		e.quietUntil = now.Add(g.slow)
		e.next = now.Add(max(g.interval(e), g.slow))
		e.reqAt = time.Time{}
	case gitFailed:
		e.view = staleView(prev)
		e.next = now.Add(g.interval(e))
	}
	if !e.reqAt.IsZero() {
		// A refresh came in while git ran (it may have read the files
		// before the change): poll again once its debounce is over.
		due := e.reqAt.Add(g.debounce)
		if due.Before(now) {
			due = now
		}
		if due.Before(e.next) {
			e.next = due
		}
	}
	e.next = laterOf(e.next, e.notBefore)
	if fail := out == gitTimeout || out == gitFailed; fail != e.failing {
		e.failing = fail
		if fail && g.logf != nil {
			g.logf("git status in %s: %v", e.dir, err)
		}
	}
	return !gitViewEqual(prev, e.view)
}

func laterOf(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// viewOf turns a gitx status into the snapshot's badge.
func viewOf(st gitx.Status) *rpc.GitView {
	v := &rpc.GitView{
		Branch:    st.Branch,
		Detached:  st.Detached,
		Dirty:     st.Dirty(),
		Conflicts: st.Conflicts,
		Ahead:     st.Ahead,
		Behind:    st.Behind,
		Gone:      st.Gone,
		// Unpublished commits need a push as much as ahead ones do.
		Unpublished: st.Unpublished,
	}
	if st.Detached {
		v.Branch = st.Head[:min(len(st.Head), shortHead)]
	}
	return v
}

// staleView is prev marked stale (a new value: views are shared).
func staleView(prev *rpc.GitView) *rpc.GitView {
	v := rpc.GitView{}
	if prev != nil {
		v = *prev
	}
	v.Stale = true
	return &v
}

func gitViewEqual(a, b *rpc.GitView) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// run is the scheduler: it hands due entries to the workers and sleeps
// until the next one is due. It returns when ctx is done, after the
// workers (whose git calls ctx cancels) have stopped.
func (g *gitPoller) run(ctx context.Context) {
	jobs := make(chan *gitEntry)
	var wg sync.WaitGroup
	for range g.workers {
		wg.Go(func() {
			for e := range jobs {
				g.poll(ctx, e)
			}
		})
	}
	defer wg.Wait()
	defer close(jobs)
	timer := time.NewTimer(gitIdleWait)
	defer timer.Stop()
	for {
		for _, e := range g.due(g.now()) {
			// A worker is idle or about to be (due never hands out more
			// entries than there are free workers).
			select {
			case jobs <- e:
			case <-ctx.Done():
				return
			}
		}
		timer.Reset(g.wait(g.now()))
		select {
		case <-ctx.Done():
			return
		case <-g.wake:
		case <-timer.C:
		}
	}
}

// poll runs one `git status` for e (bounded by g.timeout) and records it.
func (g *gitPoller) poll(ctx context.Context, e *gitEntry) {
	pctx, cancel := context.WithTimeout(ctx, g.timeout)
	st, err := g.status(pctx, e.dir)
	cancel()
	if ctx.Err() != nil {
		g.mu.Lock()
		g.inflight--
		e.running = false
		e.started = time.Time{}
		g.mu.Unlock()
		return // shutting down: the result means nothing
	}
	if g.finish(g.now(), e, st, err) && g.changed != nil {
		g.changed()
	}
	g.poke()
}

// gitTargets lists every session's cwd for the poller. Callers hold d.mu.
func (d *Daemon) gitTargets() []gitTarget {
	out := make([]gitTarget, 0, len(d.sessions))
	for _, s := range d.sessions {
		if s.rec.Cwd != "" {
			out = append(out, gitTarget{dir: s.rec.Cwd, onScreen: d.onScreen(s)})
		}
	}
	return out
}

// gitLabel is v as border label text: "⎇ main*", "⎇ (1a2b3c4)" detached,
// "!" instead of "*" with conflicts, " ↑2↓1" ahead/behind, " ↑3 (no
// upstream)" for commits not pushed anywhere, " (upstream gone)", "?" when
// stale; "" for nil. The caller escapes it for tmux.
func gitLabel(ic theme.Icons, v *rpc.GitView) string {
	if v == nil {
		return ""
	}
	b := oneLine(v.Branch)
	if v.Detached && b != "" {
		b = "(" + b + ")"
	}
	switch {
	case v.Conflicts > 0:
		b += "!"
	case v.Dirty:
		b += "*"
	}
	if v.Stale {
		b += "?"
	}
	out := ic.Branch + " " + b
	switch {
	case v.Ahead > 0 || v.Behind > 0:
		out += " "
		if v.Ahead > 0 {
			out += ic.Ahead + strconv.Itoa(v.Ahead)
		}
		if v.Behind > 0 {
			out += ic.Behind + strconv.Itoa(v.Behind)
		}
	case v.Unpublished > 0:
		out += " " + ic.Ahead + strconv.Itoa(v.Unpublished) + " (no upstream)"
	case v.Gone:
		out += " (upstream gone)"
	}
	return out
}

// gitView is s's git badge (nil = none). Callers hold d.mu.
func (d *Daemon) gitView(s *session) *rpc.GitView {
	if d.git == nil {
		return nil
	}
	return d.git.view(s.rec.Cwd)
}
