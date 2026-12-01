package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/store"
	"github.com/ChahwanSong/adhoc/internal/tmux"
)

// fakeClock is Daemon.now and Daemon.after for the suspend tests: time
// moves only on advance, which fires every timer that came due.
type fakeClock struct {
	mu     sync.Mutex
	t      time.Time
	timers []*fakeTimer
}

type fakeTimer struct {
	due time.Time
	d   time.Duration
	ch  chan time.Time
}

func newFakeClock(t time.Time) *fakeClock { return &fakeClock{t: t} }

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) set(t time.Time) {
	c.mu.Lock()
	c.t = t
	c.mu.Unlock()
}

func (c *fakeClock) after(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	if d <= 0 {
		ch <- c.t
		return ch
	}
	c.timers = append(c.timers, &fakeTimer{due: c.t.Add(d), d: d, ch: ch})
	return ch
}

// advance moves the clock by d and fires the timers due by then.
func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
	keep := c.timers[:0]
	for _, tm := range c.timers {
		if tm.due.After(c.t) {
			keep = append(keep, tm)
			continue
		}
		tm.ch <- c.t
	}
	c.timers = keep
}

// armed reports whether a timer of duration d is waiting to fire at due
// (zero due: at any time).
func (c *fakeClock) armed(d time.Duration, due time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, tm := range c.timers {
		if tm.d == d && (due.IsZero() || tm.due.Equal(due)) {
			return true
		}
	}
	return false
}

// sentSignal is one Daemon.signal call.
type sentSignal struct {
	pid int
	sig syscall.Signal
}

// sigRecorder is Daemon.signal: it records every call and, with forward,
// delivers the signal, but only to a fakeclaude this test's tmux server
// started (its pid is in the fakeclaude log).
type sigRecorder struct {
	e       *testEnv
	forward bool
	mu      sync.Mutex
	sent    []sentSignal
}

func (r *sigRecorder) signal(pid int, sig syscall.Signal) error {
	r.mu.Lock()
	r.sent = append(r.sent, sentSignal{pid, sig})
	r.mu.Unlock()
	if !r.forward {
		return nil
	}
	if !slices.Contains(r.e.claudePIDs(), pid) {
		r.e.t.Errorf("signal %d to pid %d, which is no fakeclaude of this test", sig, pid)
		return errors.New("not a test process")
	}
	return syscall.Kill(pid, sig)
}

func (r *sigRecorder) all() []sentSignal {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.sent)
}

// claudePIDs lists the pids of every fakeclaude start this env logged.
func (e *testEnv) claudePIDs() []int {
	f, err := os.Open(e.logPath)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []int
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var l logLine
		if json.Unmarshal(sc.Bytes(), &l) == nil && l.PID > 0 {
			out = append(out, l.PID)
		}
	}
	return out
}

// suspendSeams installs a fake clock and signal recorder on every daemon
// of e; procAlive is the real check except for pids in stale (a start time
// that no longer matches).
type suspendSeams struct {
	clock *fakeClock
	sig   *sigRecorder
	mu    sync.Mutex
	stale map[int]bool
}

func installSeams(e *testEnv, forward bool) *suspendSeams {
	ss := &suspendSeams{clock: newFakeClock(time.Now()), sig: &sigRecorder{e: e, forward: forward}, stale: map[int]bool{}}
	e.beforeRun = func(d *Daemon) {
		d.now, d.after, d.signal = ss.clock.now, ss.clock.after, ss.sig.signal
		d.procAlive = func(pid int, start string) bool {
			ss.mu.Lock()
			stale := ss.stale[pid]
			ss.mu.Unlock()
			return !stale && procRunning(pid, start)
		}
	}
	return ss
}

func (ss *suspendSeams) markStale(pid int) {
	ss.mu.Lock()
	ss.stale[pid] = true
	ss.mu.Unlock()
}

// claudePID waits until the daemon tracks session id's claude (its
// sessions json) and returns that pid.
func (e *testEnv) claudePID(id string) int {
	e.t.Helper()
	pid := 0
	waitFor(e.t, 10*time.Second, "the claude pid of "+id[:8], func() bool {
		e.d.mu.Lock()
		defer e.d.mu.Unlock()
		if s := e.d.byID(id); s != nil && s.proc != nil {
			pid = s.proc.PID
		}
		return pid > 0
	})
	return pid
}

func (e *testEnv) suspend(p rpc.SuspendParams) rpc.SuspendResult {
	e.t.Helper()
	var res rpc.SuspendResult
	e.mustCall(rpc.MethodSessionSuspend, p, &res)
	return res
}

func (e *testEnv) waitSuspended(id string) rpc.SessionView {
	e.t.Helper()
	s := e.waitState("session "+id[:8]+" suspended", 10*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, id)
		return v.State == string(status.Suspended) && v.Detail == detailSuspended
	})
	v, _ := view(s, id)
	return v
}

func (e *testEnv) hasKV(key string) bool {
	e.t.Helper()
	_, err := e.d.st.GetKV(context.Background(), key)
	return err == nil
}

func (e *testEnv) hasPane(paneID string) bool {
	e.t.Helper()
	_, ok := paneByID(e.panes(), paneID)
	return ok
}

func TestSuspendEligibility(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	d := &Daemon{
		lay:   layout{slot: "%1"},
		grid:  gridState{window: "@9"},
		panes: []tmux.Pane{{ID: "%1", WindowID: "@1"}, {ID: "%2", WindowID: "@9"}, {ID: "%3", WindowID: "@3"}},
	}
	mk := func(name string, st status.State, edit func(*session)) *session {
		s := &session{rec: &store.Session{ID: "id-" + name, Name: name, PaneID: "%3"},
			info: status.Info{State: st, Since: now.Add(-time.Hour)}}
		if edit != nil {
			edit(s)
		}
		return s
	}
	cases := []struct {
		s       *session
		idleFor time.Duration
		reason  string
	}{
		{mk("idle", status.Idle, nil), 0, ""},
		{mk("done", status.Done, func(s *session) { s.info.Unread = true }), 0, ""},
		{mk("long", status.Idle, nil), 30 * time.Minute, ""},
		{mk("young", status.Idle, func(s *session) { s.info.Since = now.Add(-29 * time.Minute) }), 30 * time.Minute,
			`session "young" has been idle off screen for less than 30m`},
		{mk("shown", status.Idle, func(s *session) { s.rec.PaneID = "%1" }), 0, `session "shown" is shown; show another session first`},
		{mk("tile", status.Idle, func(s *session) { s.rec.PaneID = "%2" }), 0, `session "tile" is in the grid; leave the grid first`},
		{mk("agents", status.Idle, func(s *session) { s.info.Subagents = map[string]status.Subagent{"a1": {ID: "a1"}} }), 0,
			`session "agents" has running subagents`},
		{mk("busy", status.Working, nil), 0, `session "busy" is working; only an idle or done session can be suspended`},
		{mk("bgwork", status.Working, func(s *session) { s.info.Detail = status.DetailBackground }), 0,
			`session "bgwork" is working; only an idle or done session can be suspended`},
		{mk("asks", status.NeedsInput, func(s *session) { s.info.Detail = "permission: Bash" }), 0,
			`session "asks" needs input; only an idle or done session can be suspended`},
		{mk("starting", status.Starting, nil), 0, `session "starting" is starting; only an idle or done session can be suspended`},
		{mk("restoring", status.Restoring, nil), 0, `session "restoring" is restoring; only an idle or done session can be suspended`},
		{mk("exited", status.Exited, func(s *session) { s.dead = true }), 0, `session "exited" is not running`},
		{mk("bg", status.Idle, func(s *session) { s.rec.Kind = store.KindBG }), 0,
			`session "bg" is attached to a Claude background session; kill it instead`},
		{mk("paused", status.Suspended, func(s *session) { s.missing, s.dead = true, true }), 0, `session "paused" is already suspended`},
		{mk("going", status.Idle, func(s *session) { s.suspending = true }), 0, `session "going" is already suspended`},
	}
	for _, c := range cases {
		ok, reason := d.suspendable(c.s, now, c.idleFor)
		if ok != (c.reason == "") || reason != c.reason {
			t.Errorf("%s: suspendable = %v, %q; want %q", c.s.rec.Name, ok, reason, c.reason)
		}
	}
}

// TestAutoSuspendCountsFromLeavingScreen: a session read for 2h (idle the
// whole time) is not auto-suspend eligible right after the user switches
// away, nor after leaving the grid; only once it has been off screen for
// the threshold.
func TestAutoSuspendCountsFromLeavingScreen(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	d := &Daemon{
		lay:   layout{slot: "%1"},
		grid:  gridState{window: "@9"},
		panes: []tmux.Pane{{ID: "%1", WindowID: "@1"}, {ID: "%2", WindowID: "@9"}, {ID: "%3", WindowID: "@3"}},
	}
	a := &session{rec: &store.Session{ID: "id-a", Name: "a", PaneID: "%1"},
		info: status.Info{State: status.Done, Unread: true, Since: now.Add(-2 * time.Hour)}}
	b := &session{rec: &store.Session{ID: "id-b", Name: "b", PaneID: "%2"}, // tiled in the grid
		info: status.Info{State: status.Idle, Since: now.Add(-3 * time.Hour)}}
	d.sessions = []*session{a, b}
	a.info = status.MarkSeen(a.info) // read: Done -> Idle, Since kept
	d.noteOnScreen(now)
	// The user shows another session and leaves the grid one second later.
	d.lay.slot, d.grid.window = "%3", ""
	d.noteOnScreen(now.Add(time.Second))
	for _, s := range d.sessions {
		if ok, _ := d.suspendable(s, now.Add(2*time.Second), 30*time.Minute); ok {
			t.Errorf("%s: eligible right after leaving the screen", s.rec.Name)
		}
		if ok, why := d.suspendable(s, now.Add(30*time.Minute), 30*time.Minute); !ok {
			t.Errorf("%s: not eligible after 30m off screen: %s", s.rec.Name, why)
		}
	}
	// A session never seen on screen counts from its last state change.
	c := &session{rec: &store.Session{ID: "id-c", Name: "c", PaneID: "%3x"},
		info: status.Info{State: status.Idle, Since: now.Add(-time.Hour)}}
	if ok, why := d.suspendable(c, now, 30*time.Minute); !ok {
		t.Errorf("c: %s", why)
	}
}

// TestAutoSuspendCountsFromDaemonStart: the time on screen is in memory
// only, so after a daemon restart a session idle for hours (and maybe
// read seconds before the restart) is not eligible until it has been off
// screen for the threshold since the daemon started (field demo recovery
// I1: restart-daemon suspended a session 5 s after it left the slot).
func TestAutoSuspendCountsFromDaemonStart(t *testing.T) {
	start := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	d := &Daemon{
		lay:      layout{slot: "%1"},
		panes:    []tmux.Pane{{ID: "%1", WindowID: "@1"}, {ID: "%3", WindowID: "@3"}},
		runSince: start,
	}
	s := &session{rec: &store.Session{ID: "id-a", Name: "a", PaneID: "%3"},
		info: status.Info{State: status.Idle, Since: start.Add(-2 * time.Hour)}}
	d.sessions = []*session{s}
	if ok, _ := d.suspendable(s, start.Add(5*time.Second), time.Minute); ok {
		t.Error("eligible 5 s after the daemon started")
	}
	if ok, why := d.suspendable(s, start.Add(time.Minute), time.Minute); !ok {
		t.Errorf("not eligible 1m after the daemon started: %s", why)
	}
	if got := d.idleSince(s); !got.Equal(start) {
		t.Errorf("idleSince = %v, want the daemon start %v", got, start)
	}
}

func TestIdleText(t *testing.T) {
	for d, want := range map[time.Duration]string{
		31*time.Minute + 59*time.Second: "31m",
		time.Hour:                       "1h",
		2*time.Hour + 5*time.Minute:     "2h5m",
	} {
		if got := idleText(d); got != want {
			t.Errorf("idleText(%v) = %q, want %q", d, got, want)
		}
	}
}

// TestSuspendStopsTrackedProcessOnly: exactly one SIGTERM goes to the
// session's tracked claude pid; a pid whose start time no longer matches
// is never signalled (its pane is killed at once); the pane killed is the
// session's, after exactly suspendWait when claude does not exit.
func TestSuspendStopsTrackedProcessOnly(t *testing.T) {
	e := newEnv(t)
	ss := installSeams(e, false)
	e.startDaemon()
	a := e.newSession("a")
	c := e.newSession("c")
	b := e.newSession("b") // shown
	for _, id := range []string{a, b, c} {
		e.waitReady(id)
	}
	pidA, pidC := e.claudePID(a), e.claudePID(c)
	paneA, paneB, paneC := e.paneOf(a).ID, e.paneOf(b).ID, e.paneOf(c).ID

	res := e.suspend(rpc.SuspendParams{IDs: []string{"a"}})
	if !slices.Equal(res.Suspended, []string{"a"}) || len(res.Refused) != 0 || len(res.Already) != 0 {
		t.Fatalf("suspend a = %+v", res)
	}
	if got := ss.sig.all(); !slices.Equal(got, []sentSignal{{pidA, syscall.SIGTERM}}) {
		t.Fatalf("signals = %+v, want one SIGTERM to %d", got, pidA)
	}
	if !e.hasKV(kvSuspendedPrefix + a) {
		t.Error("no suspend marker before the wait")
	}
	if v := e.stateOf(a); v.Detail != detailSuspending || v.State != string(status.Idle) {
		t.Errorf("a while suspending: %+v", v)
	}
	// claude ignores the (unforwarded) SIGTERM: the pane goes after
	// exactly suspendWait.
	start := ss.clock.now()
	waitFor(t, 5*time.Second, "the suspend wait", func() bool { return ss.clock.armed(suspendWait, time.Time{}) })
	ss.clock.advance(suspendWait - suspendPoll)
	waitFor(t, 5*time.Second, "the last poll", func() bool { return ss.clock.armed(suspendPoll, start.Add(suspendWait)) })
	if !e.hasPane(paneA) || e.stateOf(a).State == string(status.Suspended) {
		t.Fatal("the pane went before suspendWait")
	}
	ss.clock.advance(suspendPoll)
	v := e.waitSuspended(a)
	if !v.Dead || e.hasPane(paneA) || !e.hasPane(paneB) || !e.hasPane(paneC) {
		t.Errorf("after the wait: a %+v, panes a %v b %v c %v", v, e.hasPane(paneA), e.hasPane(paneB), e.hasPane(paneC))
	}

	// A pid whose start time no longer matches is never signalled: the
	// pane is killed without a wait.
	ss.markStale(pidC)
	if res := e.suspend(rpc.SuspendParams{IDs: []string{c}}); !slices.Equal(res.Suspended, []string{"c"}) {
		t.Fatalf("suspend c = %+v", res)
	}
	e.waitSuspended(c)
	if e.hasPane(paneC) || !e.hasPane(paneB) {
		t.Error("c's pane survived, or b's went")
	}
	if got := ss.sig.all(); len(got) != 1 {
		t.Errorf("signals after c = %+v, want only a's", got)
	}
	if s := e.state(); s.Shown != b {
		t.Errorf("shown = %s, want b", s.Shown)
	}
}

// TestSuspendWaitsThenKillsPane: when claude exits during the wait, its
// pane is killed at the next poll, well before suspendWait; the wait runs
// without d.mu (state.get answers meanwhile).
func TestSuspendWaitsThenKillsPane(t *testing.T) {
	e := newEnv(t)
	ss := installSeams(e, false)
	e.startDaemon()
	a := e.newSession("a")
	b := e.newSession("b") // shown
	e.waitReady(a)
	e.waitReady(b)
	pidA, paneA := e.claudePID(a), e.paneOf(a).ID
	if res := e.suspend(rpc.SuspendParams{IDs: []string{"a"}}); !slices.Equal(res.Suspended, []string{"a"}) {
		t.Fatalf("suspend a = %+v", res)
	}
	start := ss.clock.now()
	waitFor(t, 5*time.Second, "the suspend wait", func() bool { return ss.clock.armed(suspendPoll, start.Add(suspendPoll)) })
	// d.mu is free during the wait.
	if v := e.stateOf(a); v.Detail != detailSuspending {
		t.Errorf("a during the wait: %+v", v)
	}
	if !e.hasPane(paneA) {
		t.Fatal("the pane went before claude exited")
	}
	ss.markStale(pidA) // claude exits
	ss.clock.advance(suspendPoll)
	v := e.waitSuspended(a)
	if !v.Dead || e.hasPane(paneA) {
		t.Errorf("after claude exited: %+v, pane %v", v, e.hasPane(paneA))
	}
	if el := ss.clock.now().Sub(start); el >= suspendWait {
		t.Errorf("the pane went after %s, want the first poll after the exit", el)
	}
}

// TestSuspendRefusals: busy, shown and unknown sessions are refused with a
// reason; an already suspended one is reported as such; names and --idle
// are exclusive.
func TestSuspendRefusals(t *testing.T) {
	e := newEnv(t)
	ss := installSeams(e, false)
	e.startDaemon()
	busy := e.newSession("busy")
	idle := e.newSession("idle")
	shown := e.newSession("shown")
	for _, id := range []string{busy, idle, shown} {
		e.waitReady(id)
	}
	e.makeBusy(busy)
	ss.markStale(e.claudePID(idle)) // no wait: the pane goes at once

	res := e.suspend(rpc.SuspendParams{IDs: []string{"busy", "shown", "nope", "idle"}})
	if !slices.Equal(res.Suspended, []string{"idle"}) {
		t.Errorf("suspended = %q, want idle", res.Suspended)
	}
	want := []rpc.SuspendRefusal{
		{ID: busy, Name: "busy", Reason: `session "busy" is working; only an idle or done session can be suspended`, Short: "working: idle/done only"},
		{ID: shown, Name: "shown", Reason: `session "shown" is shown; show another session first`, Short: "shown: switch away first"},
		{ID: "nope", Reason: `no session "nope"`},
	}
	if !slices.Equal(res.Refused, want) {
		t.Errorf("refused = %+v\nwant %+v", res.Refused, want)
	}
	e.waitSuspended(idle)
	if res := e.suspend(rpc.SuspendParams{IDs: []string{idle}}); !slices.Equal(res.Already, []string{"idle"}) || len(res.Suspended) != 0 {
		t.Errorf("suspend again = %+v", res)
	}
	if err := e.call(rpc.MethodSessionSuspend, rpc.SuspendParams{IDs: []string{"busy"}, Idle: true}, nil); err == nil {
		t.Error("names and idle together were accepted")
	}
	// --idle: nothing else is eligible (busy works, shown is shown).
	if res := e.suspend(rpc.SuspendParams{Idle: true}); len(res.Suspended)+len(res.Refused)+len(res.Already) != 0 {
		t.Errorf("suspend --idle = %+v, want nothing", res)
	}
	if got := ss.sig.all(); len(got) != 0 {
		t.Errorf("signals = %+v", got)
	}
}

// TestSuspendIsNotAnExit: claude exits on the SIGTERM (its SessionEnd hook
// arrives, the pane reads dead, pane-died fires) while the session is
// suspending: it never becomes Exited, nothing is notified and no
// interrupted marker is written; the pane goes at the first poll that
// finds the process gone (no 5 s wait), and the daemon lock is free
// during the wait.
func TestSuspendIsNotAnExit(t *testing.T) {
	e := newEnv(t, withHooks())
	ss := installSeams(e, true)
	var notes noteRecorder
	before := e.beforeRun
	e.beforeRun = func(d *Daemon) {
		before(d)
		notes.install(d)
	}
	e.startDaemon()
	a := e.newSession("a")
	b := e.newSession("b")
	e.waitReady(a)
	e.waitReady(b)
	pid := e.claudePID(a)
	procStart := procStartOf(t, e, a)
	pane := e.paneOf(a).ID

	e.suspend(rpc.SuspendParams{IDs: []string{a}})
	waitFor(t, 10*time.Second, "claude to exit on SIGTERM", func() bool { return !procRunning(pid, procStart) })
	waitFor(t, 10*time.Second, "the dead pane", func() bool {
		p, ok := paneByID(e.panes(), pane)
		return ok && p.Dead
	})
	// The daemon lock is free during the wait: a locked handler answers.
	e.mustCall(rpc.MethodSessionRename, rpc.RenameParams{ID: b, Name: "b2"}, nil)
	e.waitState("the dead pane observed", 5*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, a)
		return v.State == string(status.Idle) && v.Detail == detailSuspending
	})
	if !slices.Contains(hookKinds(e.events(a, 50)), "SessionEnd") {
		t.Errorf("no SessionEnd hook in the events: %+v", e.events(a, 50))
	}
	if got := ss.sig.all(); !slices.Equal(got, []sentSignal{{pid, syscall.SIGTERM}}) {
		t.Errorf("signals = %+v", got)
	}
	// The next poll finds the process gone: the pane goes, well before
	// suspendWait (the clock never reaches it).
	waitFor(t, 5*time.Second, "the poll timer", func() bool {
		return ss.clock.armed(suspendPoll, time.Time{}) || e.isSuspending(a) && e.stateOf(a).State == string(status.Suspended)
	})
	ss.clock.advance(suspendPoll)
	v := e.waitSuspended(a)
	if e.hasPane(pane) {
		t.Error("the dead pane was not killed")
	}
	if v.Unread {
		t.Errorf("a suspended unread: %+v", v)
	}
	for _, ev := range e.events(a, 50) {
		if ev.Kind == eventKindStatus && strings.Contains(ev.Detail, string(status.Exited)) {
			t.Errorf("an exit was recorded: %+v", ev)
		}
	}
	if !slices.ContainsFunc(e.events(a, 50), func(ev rpc.EventView) bool {
		return ev.Kind == eventKindSuspend && ev.Detail == "suspended (by the user)"
	}) {
		t.Errorf("no suspend event: %+v", e.events(a, 50))
	}
	// A crash note would have been queued by the tick that saw the dead
	// pane, long before; give notifyLoop a moment to deliver it.
	time.Sleep(200 * time.Millisecond)
	if n := notes.count("exited"); n != 0 {
		t.Errorf("%d exited notifications: %q", n, notes.all())
	}
	if e.hasKV(kvInterruptedPrefix + a) {
		t.Error("an interrupted marker was written")
	}
}

// procStartOf is the /proc start time of session id's claude as the daemon
// tracks it ("" once it is gone).
func procStartOf(t *testing.T, e *testEnv, id string) string {
	t.Helper()
	e.d.mu.Lock()
	defer e.d.mu.Unlock()
	if s := e.d.byID(id); s != nil && s.proc != nil {
		return s.proc.ProcStart
	}
	return ""
}

// TestSuspendSurvivesRestartAndReboot: a suspended session stays Suspended
// (nothing launched) across a daemon restart on the live server and a
// reboot under restore "all" and "active", also as the last shown session.
func TestSuspendSurvivesRestartAndReboot(t *testing.T) {
	e := newEnv(t)
	e.cfg.Claude.StaggerRestoreSeconds = testStagger
	ss := installSeams(e, false)
	e.startDaemon()
	a := e.newSession("a")
	b := e.newSession("b")
	e.prompted(a)
	e.waitReady(b)
	ss.markStale(e.claudePID(a))
	e.suspend(rpc.SuspendParams{IDs: []string{a}})
	e.waitSuspended(a)

	check := func(when string) {
		t.Helper()
		v := e.stateOf(a)
		if v.State != string(status.Suspended) || v.Detail != detailSuspended || !v.Dead {
			t.Errorf("%s: a = %+v, want suspended", when, v)
		}
		if n := len(e.starts(a)); n != 1 {
			t.Errorf("%s: a started %d times", when, n)
		}
		if !e.hasKV(kvSuspendedPrefix + a) {
			t.Errorf("%s: the suspend marker is gone", when)
		}
	}
	e.stopDaemon()
	e.startDaemon()
	check("daemon restart")

	for _, policy := range []string{config.RestoreAll, config.RestoreActive} {
		e.reboot()
		st, err := store.Open(e.p.DBFile)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SetKV(context.Background(), kvLastShown, a); err != nil {
			t.Fatal(err)
		}
		st.Close()
		e.cfg.Claude.Restore = policy
		e.startDaemon()
		e.waitRestored()
		check("reboot, restore " + policy)
		// The reboot's restore records that it kept a suspended (field
		// demo recovery N3).
		if !slices.ContainsFunc(e.events(a, 50), func(ev rpc.EventView) bool {
			return ev.Kind == eventKindRestore && strings.Contains(ev.Detail, "kept it suspended")
		}) {
			t.Errorf("reboot, restore %s: no restore event for the suspended session: %+v", policy, e.events(a, 50))
		}
	}
}

// TestSuspendDiesMidWait: a daemon that stops during the suspend's wait
// leaves the marker; the next daemon kills the pane and keeps the session
// Suspended instead of reporting an exit or relaunching it.
func TestSuspendDiesMidWait(t *testing.T) {
	e := newEnv(t)
	installSeams(e, false)
	e.startDaemon()
	a := e.newSession("a")
	e.newSession("b")
	e.waitReady(a)
	e.claudePID(a)
	pane := e.paneOf(a).ID
	e.suspend(rpc.SuspendParams{IDs: []string{a}})
	e.stopDaemon() // the wait never ends: the clock does not move
	if !e.hasPane(pane) {
		t.Fatal("the pane went with the daemon")
	}
	e.startDaemon()
	e.waitSuspended(a)
	if e.hasPane(pane) {
		t.Error("the new daemon left the pane")
	}
	if n := len(e.starts(a)); n != 1 {
		t.Errorf("a started %d times", n)
	}
}

// TestShowResumesSuspendedWithoutPrompt: showing a suspended session
// launches claude --resume <uuid> with no positional prompt, even when a
// resume prompt was pending before the suspend, and drops the marker.
func TestShowResumesSuspendedWithoutPrompt(t *testing.T) {
	e := newEnv(t)
	ss := installSeams(e, false)
	e.startDaemon()
	a := e.newSession("a")
	e.prompted(a)
	e.newSession("b")
	ss.markStale(e.claudePID(a))
	// A resume prompt still owed (as after an interrupted launch) is
	// dropped: a suspend is no interruption.
	e.d.mu.Lock()
	e.d.markResumePending(context.Background(), e.d.byID(a))
	e.d.mu.Unlock()
	e.suspend(rpc.SuspendParams{IDs: []string{a}})
	e.waitSuspended(a)

	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: a}, nil)
	e.waitReady(a)
	l := e.starts(a)
	if len(l) != 2 || !slices.Equal(l[1].Argv, []string{"--resume", a, "-n", "a"}) {
		t.Fatalf("starts of a: %+v, want a second start --resume %s -n a", l, a)
	}
	if e.hasKV(kvSuspendedPrefix + a) {
		t.Error("the suspend marker survived the launch")
	}
	if s := e.state(); s.Shown != a {
		t.Errorf("shown = %s, want a", s.Shown)
	}
}

// TestResumeSuspendedNeverPrompted: a session that never got a prompt (no
// transcript) comes back with --session-id.
func TestResumeSuspendedNeverPrompted(t *testing.T) {
	e := newEnv(t)
	ss := installSeams(e, false)
	e.startDaemon()
	a := e.newSession("a")
	e.newSession("b")
	e.waitReady(a)
	ss.markStale(e.claudePID(a))
	e.suspend(rpc.SuspendParams{IDs: []string{a}})
	e.waitSuspended(a)
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: a}, nil)
	e.waitReady(a)
	if l := e.starts(a); len(l) != 2 || !slices.Equal(l[1].Argv, []string{"--session-id", a, "-n", "a"}) {
		t.Fatalf("starts of a: %+v", l)
	}
}

// autoPass sets the clock to now and the sessions' Since, then runs one
// suspend_idle_after pass, as the status loop's tick does.
func (e *testEnv) autoPass(clock *fakeClock, now time.Time, since map[string]time.Time) {
	e.t.Helper()
	e.d.mu.Lock()
	defer e.d.mu.Unlock()
	clock.set(now)
	for id, t := range since {
		e.d.byID(id).info.Since = t
	}
	e.d.autoSuspend(context.Background())
}

func (e *testEnv) isSuspending(id string) bool {
	e.d.mu.Lock()
	defer e.d.mu.Unlock()
	s := e.d.byID(id)
	return s.suspending || s.info.State == status.Suspended
}

// TestAutoSuspendIdleAfter: with suspend_idle_after = 30m an idle session
// idle for 31m is suspended, one idle for 29m and the shown one are not;
// 0 turns it off.
func TestAutoSuspendIdleAfter(t *testing.T) {
	e := newEnv(t)
	ss := installSeams(e, false)
	e.startDaemon()
	old := e.newSession("old")
	young := e.newSession("young")
	shown := e.newSession("shown")
	for _, id := range []string{old, young, shown} {
		e.waitReady(id)
	}
	ss.markStale(e.claudePID(old))
	base := time.Now().Add(time.Hour)
	since := map[string]time.Time{old: base.Add(-31 * time.Minute), young: base.Add(-29 * time.Minute), shown: base.Add(-2 * time.Hour)}

	e.autoPass(ss.clock, base, since) // limits.suspend_idle_after = 0: off
	for _, id := range []string{old, young, shown} {
		if e.isSuspending(id) {
			t.Fatalf("%s suspended with suspend_idle_after = 0", id[:8])
		}
	}
	e.d.mu.Lock()
	e.d.cfg.Limits.SuspendIdleAfter = 30 * time.Minute
	e.d.mu.Unlock()
	e.autoPass(ss.clock, base, since)
	e.waitSuspended(old)
	if e.isSuspending(young) || e.isSuspending(shown) {
		t.Error("young or shown was suspended")
	}
	if !slices.ContainsFunc(e.events(old, 20), func(ev rpc.EventView) bool {
		return ev.Kind == eventKindSuspend && ev.Detail == "suspended (idle 31m)"
	}) {
		t.Errorf("no auto-suspend event: %+v", e.events(old, 20))
	}
}

// TestAutoSuspendOncePerMinute: the idle check runs at most once per
// suspendCheckInterval of the daemon's clock.
func TestAutoSuspendOncePerMinute(t *testing.T) {
	e := newEnv(t)
	e.cfg.Limits.SuspendIdleAfter = 30 * time.Minute
	ss := installSeams(e, false)
	base := time.Now().Add(time.Hour)
	ss.clock.set(base.Add(-time.Hour)) // ticks before the test's passes find nothing idle long enough
	e.startDaemon()
	a := e.newSession("a")
	e.newSession("b")
	e.waitReady(a)
	ss.markStale(e.claudePID(a))

	e.autoPass(ss.clock, base, map[string]time.Time{a: base.Add(-10 * time.Minute)})
	e.autoPass(ss.clock, base.Add(59*time.Second), map[string]time.Time{a: base.Add(-time.Hour)})
	if e.isSuspending(a) {
		t.Fatal("a second check ran within a minute")
	}
	e.autoPass(ss.clock, base.Add(time.Minute), nil)
	e.waitSuspended(a)
}
