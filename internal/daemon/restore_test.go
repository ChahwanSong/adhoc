package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/hook"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/store"
	"github.com/ChahwanSong/adhoc/internal/tmux"
)

// testStagger is claude.stagger_restore_seconds in restore tests.
const testStagger = 0.2

// reboot simulates a reboot or WSL shutdown: the daemon stops, the tmux
// server dies with every claude in it, and a fresh server is laid out the
// way the launcher does. The store and claude's files survive.
func (e *testEnv) reboot() {
	e.t.Helper()
	e.stopDaemon()
	ctx := context.Background()
	if _, err := e.tm.Run(ctx, "kill-server"); err != nil && e.tm.HasServer(ctx) {
		e.t.Fatalf("kill-server: %v", err)
	}
	waitFor(e.t, 5*time.Second, "tmux server gone", func() bool { return !e.tm.HasServer(ctx) })
	e.startServer()
}

func (e *testEnv) restoreStatus() rpc.RestoreStatus {
	e.t.Helper()
	var st rpc.RestoreStatus
	e.mustCall(rpc.MethodDaemonRestoreStatus, nil, &st)
	return st
}

// waitRestored waits until the restore reconciler has handled every
// planned launch.
func (e *testEnv) waitRestored() rpc.RestoreStatus {
	e.t.Helper()
	var st rpc.RestoreStatus
	waitFor(e.t, 15*time.Second, "restore done", func() bool {
		st = e.restoreStatus()
		return !st.Running && st.Done == st.Total
	})
	return st
}

// prompted makes session id produce a transcript ending in a complete
// turn, and leaves it idle.
func (e *testEnv) prompted(id string) {
	e.t.Helper()
	e.waitReady(id)
	e.typeLine(id, "hello")
	waitFor(e.t, 10*time.Second, "reply in the transcript of "+id[:8], func() bool {
		path, ok := claude.FindTranscript(e.p.ClaudeHome, id)
		if !ok {
			return false
		}
		data, err := os.ReadFile(path)
		return err == nil && strings.Contains(string(data), `"type":"assistant"`)
	})
	e.waitState("session "+id[:8]+" settled", 10*time.Second, func(s rpc.Snapshot) bool {
		v, ok := view(s, id)
		return ok && (v.State == string(status.Idle) || v.State == string(status.Done))
	})
}

// makeBusy starts a 30 s turn in session id and waits until it is working.
func (e *testEnv) makeBusy(id string) {
	e.t.Helper()
	e.typeLine(id, "/fake busy 30")
	e.waitState("session "+id[:8]+" working", 5*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, id)
		return v.State == string(status.Working)
	})
}

// threeSessions creates the plan's trio: busy (prompted, then mid-turn,
// shown last), idle (prompted, turn complete) and fresh (never prompted).
func (e *testEnv) threeSessions() (busy, idle, fresh string) {
	e.t.Helper()
	busy = e.newSession("busy")
	e.prompted(busy)
	idle = e.newSession("idle")
	e.prompted(idle)
	fresh = e.newSession("fresh")
	e.waitReady(fresh)
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: busy}, nil)
	e.makeBusy(busy)
	return busy, idle, fresh
}

func (e *testEnv) stateOf(id string) rpc.SessionView {
	e.t.Helper()
	v, ok := view(e.state(), id)
	if !ok {
		e.t.Fatalf("no session %s in the snapshot", id)
	}
	return v
}

func lastArg(l logLine) string {
	if len(l.Argv) == 0 {
		return ""
	}
	return l.Argv[len(l.Argv)-1]
}

func TestRestoreActivePolicy(t *testing.T) {
	e := newEnv(t)
	e.cfg.Claude.StaggerRestoreSeconds = testStagger
	e.startDaemon()
	busy, idle, fresh := e.threeSessions()

	e.reboot()
	e.startDaemon()
	if st := e.waitRestored(); st.Total != 1 || st.Done != 1 {
		t.Fatalf("restore status = %+v, want 1 of 1 (only the interrupted session)", st)
	}

	// The interrupted session is relaunched at once with --resume and the
	// resume prompt as the last argument, and shown (it was shown last).
	l := e.starts(busy)
	want := []string{"--resume", busy, "-n", "busy", config.DefaultResumePrompt}
	if len(l) != 2 || !slices.Equal(l[1].Argv, want) {
		t.Fatalf("starts of busy: %+v, want a second start %q", l, want)
	}
	e.waitState("busy shown and alive", 5*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, busy)
		return s.Shown == busy && !v.Dead && v.State != string(status.Suspended)
	})
	// The rest are suspended without a process.
	for _, id := range []string{idle, fresh} {
		if v := e.stateOf(id); v.State != string(status.Suspended) || !v.Dead {
			t.Errorf("session %s after restore: %+v, want suspended", v.Name, v)
		}
		if l := e.starts(id); len(l) != 1 {
			t.Errorf("session %s started again: %+v", id[:8], l)
		}
	}
	if s := e.state(); s.Restore != nil || s.Counts[string(status.Suspended)] != 2 {
		t.Errorf("snapshot after restore: restore %+v, counts %v", s.Restore, s.Counts)
	}
	if !slices.Contains(hookKinds(e.events(busy, 10)), eventKindRestore) {
		t.Errorf("no restore event for busy: %+v", e.events(busy, 10))
	}

	// Showing a suspended session starts it: --resume without the prompt.
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: idle}, nil)
	if e.state().Shown != idle {
		t.Fatal("show did not show the suspended session")
	}
	e.waitReady(idle)
	if l := e.starts(idle); len(l) != 2 || !slices.Equal(l[1].Argv, []string{"--resume", idle, "-n", "idle"}) {
		t.Errorf("starts of idle: %+v", l)
	}
	// So does resume; the never-prompted session gets --session-id.
	e.mustCall(rpc.MethodSessionResume, rpc.IDParams{ID: fresh}, nil)
	e.waitReady(fresh)
	if l := e.starts(fresh); len(l) != 2 || !slices.Equal(l[1].Argv, []string{"--session-id", fresh, "-n", "fresh"}) {
		t.Errorf("starts of fresh: %+v", l)
	}
	if e.state().Shown != fresh {
		t.Error("resume did not show fresh")
	}
}

func TestRestoreAllPolicy(t *testing.T) {
	e := newEnv(t)
	e.cfg.Claude.StaggerRestoreSeconds = testStagger
	e.cfg.Claude.Restore = config.RestoreAll
	e.startDaemon()
	busy, idle, fresh := e.threeSessions()

	e.reboot()
	e.startDaemon()
	if st := e.waitRestored(); st.Total != 3 || st.Done != 3 {
		t.Fatalf("restore status = %+v, want 3 of 3", st)
	}
	for id, want := range map[string][]string{
		busy:  {"--resume", busy, "-n", "busy", config.DefaultResumePrompt},
		idle:  {"--resume", idle, "-n", "idle"},
		fresh: {"--session-id", fresh, "-n", "fresh"},
	} {
		if l := e.starts(id); len(l) != 2 || !slices.Equal(l[1].Argv, want) {
			t.Errorf("starts of %s: %+v, want a second start %q", id[:8], l, want)
		}
	}
	for _, id := range []string{idle, fresh} {
		e.waitReady(id)
	}
	if s := e.state(); s.Shown != busy || s.Counts[string(status.Suspended)] != 0 {
		t.Errorf("after restore: shown %s, counts %v", s.Shown, s.Counts)
	}
}

func TestRestoreNonePolicy(t *testing.T) {
	e := newEnv(t)
	e.cfg.Claude.StaggerRestoreSeconds = testStagger
	e.cfg.Claude.Restore = config.RestoreNone
	e.startDaemon()
	busy, idle, fresh := e.threeSessions()

	e.reboot()
	e.startDaemon()
	if st := e.waitRestored(); st.Total != 0 {
		t.Fatalf("restore status = %+v, want nothing launched", st)
	}
	for _, id := range []string{busy, idle, fresh} {
		if v := e.stateOf(id); v.State != string(status.Suspended) {
			t.Errorf("%s: %+v, want suspended", v.Name, v)
		}
		if l := e.starts(id); len(l) != 1 {
			t.Errorf("%s started: %+v", id[:8], l)
		}
	}
	if e.state().Shown != "" {
		t.Error("policy none showed a session")
	}
}

func TestRestoreStagger(t *testing.T) {
	e := newEnv(t)
	e.cfg.Claude.StaggerRestoreSeconds = testStagger
	e.cfg.Claude.Restore = config.RestoreAll
	e.startDaemon()
	ids := []string{e.newSession("s1"), e.newSession("s2"), e.newSession("s3"), e.newSession("s4")}
	for _, id := range ids {
		e.waitReady(id)
	}
	// s3 is shown last; s4 is interrupted.
	e.makeBusy(ids[3])
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: ids[2]}, nil)

	e.reboot()
	e.startDaemon()
	sawRunning := false
	waitFor(t, 15*time.Second, "restore done", func() bool {
		st := e.restoreStatus()
		if st.Running {
			sawRunning = true
			if s := e.state(); s.Restore == nil || s.Restore.Total != 4 {
				t.Errorf("snapshot while restoring: %+v", s.Restore)
			}
		}
		return !st.Running && st.Done == 4
	})
	if !sawRunning {
		t.Error("restoreStatus never reported a running restore")
	}

	// Order: last shown, then interrupted, then the rest in sidebar order;
	// at least the stagger apart.
	order := []string{ids[2], ids[3], ids[0], ids[1]}
	var prev int64
	for i, id := range order {
		l := e.starts(id)
		if len(l) != 2 {
			t.Fatalf("starts of %s: %+v", id[:8], l)
		}
		ts := l[1].TS
		if i > 0 {
			// The stagger runs between launch calls; process start-up adds
			// a few ms of jitter either way.
			if gap := time.Duration(ts - prev); gap < time.Duration(testStagger*float64(time.Second))-20*time.Millisecond {
				t.Errorf("launch %d (%s) only %v after the previous one", i, id[:8], gap)
			}
		}
		prev = ts
	}
	if s := e.state(); s.Shown != ids[2] {
		t.Errorf("shown after restore = %s, want the last shown s3", s.Shown)
	}
}

func TestRestoreMissingCwd(t *testing.T) {
	e := newEnv(t)
	e.cfg.Claude.StaggerRestoreSeconds = testStagger
	e.startDaemon()
	gone := filepath.Join(e.cwd, "gone")
	later := filepath.Join(e.cwd, "later")
	for _, dir := range []string{gone, later} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	newIn := func(name, cwd string) string {
		var res rpc.NewResult
		e.mustCall(rpc.MethodSessionNew, rpc.NewParams{Name: name, Cwd: cwd}, &res)
		e.waitReady(res.ID)
		return res.ID
	}
	g := newIn("g", gone)
	e.makeBusy(g)
	k := newIn("k", e.cwd)
	e.prompted(k)
	e.makeBusy(k)
	l := newIn("l", later)
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: k}, nil)

	e.reboot()
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}
	e.startDaemon()
	if st := e.waitRestored(); st.Total != 1 || st.Done != 1 {
		t.Fatalf("restore status = %+v, want k only", st)
	}
	if v := e.stateOf(g); v.State != string(status.Exited) || v.Detail != detailCwdMissing || !v.Dead {
		t.Errorf("g: %+v, want exited/cwd missing", v)
	}
	if n := len(e.starts(g)); n != 1 {
		t.Errorf("g started again (%d starts)", n)
	}
	if l := e.starts(k); len(l) != 2 || lastArg(l[1]) != config.DefaultResumePrompt {
		t.Errorf("starts of k: %+v", l)
	}
	if v := e.stateOf(l); v.State != string(status.Suspended) {
		t.Errorf("l: %+v, want suspended", v)
	}
	// Showing the cwd-missing session is refused; resuming it fails.
	if err := e.call(rpc.MethodSessionShow, rpc.IDParams{ID: g}, nil); err == nil {
		t.Error("show of a session whose cwd is gone succeeded")
	}
	if err := e.call(rpc.MethodSessionResume, rpc.IDParams{ID: g}, nil); err == nil || !strings.Contains(err.Error(), "no longer exists") {
		t.Errorf("resume of a session whose cwd is gone: %v", err)
	}
	// A suspended session whose cwd disappears later fails on first view.
	if err := os.RemoveAll(later); err != nil {
		t.Fatal(err)
	}
	if err := e.call(rpc.MethodSessionShow, rpc.IDParams{ID: l}, nil); err == nil || !strings.Contains(err.Error(), "no longer exists") {
		t.Errorf("show of a suspended session whose cwd is gone: %v", err)
	}
	if v := e.stateOf(l); v.State != string(status.Exited) || v.Detail != detailCwdMissing {
		t.Errorf("l after show: %+v, want exited/cwd missing", v)
	}
	if n := len(e.starts(l)); n != 1 {
		t.Errorf("l started again (%d starts)", n)
	}
	// It stays so (observe must not relabel it "not running").
	time.Sleep(2 * tickInterval)
	if v := e.stateOf(g); v.Detail != detailCwdMissing {
		t.Errorf("g relabelled: %+v", v)
	}
}

func TestRestoreIdempotentAcrossDaemonRestart(t *testing.T) {
	e := newEnv(t)
	e.cfg.Claude.StaggerRestoreSeconds = 1.5 // room to stop the daemon mid-restore
	e.startDaemon()
	a := e.newSession("a")
	e.prompted(a)
	b := e.newSession("b")
	e.prompted(b)
	c := e.newSession("c")
	e.waitReady(c)
	e.makeBusy(b)
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: a}, nil)
	e.makeBusy(a)

	// The daemon dies right after the first launch (a, shown last); b is
	// still queued.
	e.reboot()
	e.startDaemon()
	waitFor(t, 10*time.Second, "a relaunched", func() bool { return len(e.starts(a)) == 2 })
	e.stopDaemon()
	if n := len(e.starts(b)); n != 1 {
		t.Fatalf("b launched before the daemon stopped (%d starts); widen the stagger", n)
	}
	st, err := store.Open(e.p.DBFile)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	rec, err := st.GetSession(ctx, b)
	if err != nil {
		t.Fatal(err)
	}
	kind, err := st.GetKV(ctx, kvRestorePrefix+b)
	st.Close()
	if rec.Status != string(status.Restoring) || kind != string(claude.RestoreInterrupted) {
		t.Fatalf("b mid-restore: status %q, marker %q (%v)", rec.Status, kind, err)
	}

	// The next daemon does not relaunch a (its pane lives) and launches b
	// once, still with the resume prompt although its stored status no
	// longer says working.
	e.startDaemon()
	if st := e.waitRestored(); st.Total != 1 {
		t.Fatalf("second restore status = %+v, want b only", st)
	}
	if n := len(e.starts(a)); n != 2 {
		t.Errorf("a launched again (%d starts)", n)
	}
	if l := e.starts(b); len(l) != 2 || lastArg(l[1]) != config.DefaultResumePrompt {
		t.Fatalf("starts of b: %+v", l)
	}
	if n := len(e.starts(c)); n != 1 {
		t.Errorf("c (suspended) started (%d starts)", n)
	}
	if _, err := e.d.st.GetKV(ctx, kvRestorePrefix+b); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("restore marker of b not cleared: %v", err)
	}

	// A daemon that died between creating c's window and tagging it:
	// the next one adopts the window instead of launching c again.
	e.stopDaemon()
	st, err = store.Open(e.p.DBFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKV(ctx, kvRestorePrefix+c, string(claude.RestoreFresh)); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if _, _, err := e.tm.NewWindow(ctx, tmux.WindowOpts{
		Session: tmux.DefaultSession, Name: "s-" + short(c), Cwd: e.cwd,
		Command:  claude.ShellQuote([]string{fakeBin, "--session-id", c, "-n", "c"}),
		Env:      map[string]string{"ADHOC_SID": c},
		Detached: true,
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "orphan c started", func() bool { return len(e.starts(c)) == 2 })
	e.startDaemon()
	e.waitRestored()
	if p := e.paneOf(c); p.Dead {
		t.Errorf("adopted pane of c is dead: %+v", p)
	}
	e.waitReady(c)
	if n := len(e.starts(c)); n != 2 {
		t.Errorf("c launched again despite its orphan window (%d starts)", n)
	}

	// And a plain daemon restart launches nothing at all.
	e.stopDaemon()
	e.startDaemon()
	if st := e.waitRestored(); st.Total != 0 {
		t.Errorf("third restore status = %+v", st)
	}
	time.Sleep(500 * time.Millisecond)
	for id, want := range map[string]int{a: 2, b: 2, c: 2} {
		if n := len(e.starts(id)); n != want {
			t.Errorf("%s: %d starts, want %d", id[:8], n, want)
		}
	}
}

func TestNoRestoreWhenPanesAlive(t *testing.T) {
	e := newEnv(t)
	e.cfg.Claude.StaggerRestoreSeconds = testStagger
	e.cfg.Claude.Restore = config.RestoreAll
	e.startDaemon()
	busy, idle, fresh := e.threeSessions()
	crashed := e.newSession("crashed")
	e.waitReady(crashed)
	e.typeLine(crashed, "/fake exit 3")
	e.waitState("crashed exited", 5*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, crashed)
		return v.State == string(status.Exited) && v.Detail == "exit 3"
	})

	// The daemon dies and is respawned; the tmux server and every claude
	// live on.
	e.stopDaemon()
	e.startDaemon()
	if st := e.waitRestored(); st.Total != 0 {
		t.Fatalf("restore status after a daemon respawn = %+v, want nothing", st)
	}
	time.Sleep(600 * time.Millisecond) // a few ticks
	for _, id := range []string{busy, idle, fresh, crashed} {
		if l := e.starts(id); len(l) != 1 {
			t.Errorf("%s started again after a daemon respawn: %+v", id[:8], l)
		}
	}
	s := e.state()
	if s.Counts[string(status.Suspended)] != 0 || s.Counts[string(status.Restoring)] != 0 {
		t.Errorf("counts after a daemon respawn: %v", s.Counts)
	}
	if v, _ := view(s, busy); v.State != string(status.Working) {
		t.Errorf("busy after a daemon respawn: %+v", v)
	}
	if v, _ := view(s, crashed); v.State != string(status.Exited) || v.Detail != "exit 3" {
		t.Errorf("crashed after a daemon respawn: %+v", v)
	}
}

// TestRestoreAfterHangupSessionEnd: on a reboot or tmux kill-server claude
// gets SIGHUP and runs its SessionEnd hook (reason "other",
// docs/research/spikes/plugin.md), which can reach the daemon before it
// sees the pane go. The Exited status it writes must not hide that the
// session was mid-turn: the restore still relaunches it with the resume
// prompt, although its transcript tail looks complete.
func TestRestoreAfterHangupSessionEnd(t *testing.T) {
	e := newEnv(t)
	e.cfg.Claude.StaggerRestoreSeconds = testStagger
	e.startDaemon()
	busy, idle, fresh := e.threeSessions()
	// Not the last shown session, which is launched anyway.
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: fresh}, nil)

	pane := e.paneOf(busy)
	e.ingest(hook.Event{Event: hook.SessionEnd, TS: time.Now().UnixNano(), SID: busy, Pane: pane.ID,
		ClaudePID: pane.PID, SessionID: busy, Reason: hook.ReasonOther})
	e.waitState("busy exited by its SessionEnd", 5*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, busy)
		return v.State == string(status.Exited) && v.Detail == hook.ReasonOther
	})

	e.reboot()
	e.startDaemon()
	if st := e.waitRestored(); st.Total != 2 {
		t.Fatalf("restore status = %+v, want busy and fresh (shown last)", st)
	}
	if l := e.starts(busy); len(l) != 2 || lastArg(l[1]) != config.DefaultResumePrompt {
		t.Fatalf("starts of busy: %+v, want a relaunch with the resume prompt", l)
	}
	if v := e.stateOf(idle); v.State != string(status.Suspended) {
		t.Errorf("idle: %+v, want suspended", v)
	}

	// A deliberate exit of a mid-turn session (/exit, logout) is not an
	// interruption.
	e.waitState("busy's resumed turn", 10*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, busy)
		return v.State == string(status.Idle) || v.State == string(status.Done)
	})
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: busy}, nil)
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: fresh}, nil)
	e.makeBusy(busy)
	pane = e.paneOf(busy)
	e.ingest(hook.Event{Event: hook.SessionEnd, TS: time.Now().UnixNano(), SID: busy, Pane: pane.ID,
		ClaudePID: pane.PID, SessionID: busy, Reason: hook.ReasonPromptInputExit})
	e.waitState("busy exited by /exit", 5*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, busy)
		return v.State == string(status.Exited) && v.Detail == hook.ReasonPromptInputExit
	})
	e.reboot()
	e.startDaemon()
	e.waitRestored()
	if l := e.starts(busy); len(l) != 2 {
		t.Errorf("busy relaunched after a deliberate exit: %+v", l)
	}
	if v := e.stateOf(busy); v.State != string(status.Suspended) {
		t.Errorf("busy after a deliberate exit and a reboot: %+v, want suspended", v)
	}
}

func TestLastShownRestored(t *testing.T) {
	e := newEnv(t)
	e.cfg.Claude.StaggerRestoreSeconds = testStagger
	e.startDaemon()
	ids := []string{e.newSession("one"), e.newSession("two"), e.newSession("three")}
	for _, id := range ids {
		e.waitReady(id)
	}
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: ids[1]}, nil)
	if v, err := e.d.st.GetKV(context.Background(), kvLastShown); err != nil || v != ids[1] {
		t.Fatalf("last_shown = %q, %v; want two", v, err)
	}

	e.reboot()
	e.startDaemon()
	e.waitRestored()
	s := e.waitState("two shown", 5*time.Second, func(s rpc.Snapshot) bool { return s.Shown == ids[1] })
	if s.Focus != rpc.FocusSlot {
		t.Errorf("focus after restore = %s, want slot", s.Focus)
	}
	if l := e.starts(ids[1]); len(l) != 2 || l[1].Argv[0] != "--session-id" {
		t.Errorf("starts of two: %+v", l)
	}
	for _, id := range []string{ids[0], ids[2]} {
		if v := e.stateOf(id); v.State != string(status.Suspended) {
			t.Errorf("%s: %+v, want suspended", v.Name, v)
		}
	}
	e.waitReady(ids[1])
}

// TestRestoreWithHooks: with the plugin's hooks, restored sessions start in
// Restoring (queued ones with detail "queued") until claude reports in, and
// the hooks the killed claudes spooled on their way out do not disturb the
// restore.
func TestRestoreWithHooks(t *testing.T) {
	e := newEnv(t, withHooks())
	e.cfg.Claude.StaggerRestoreSeconds = testStagger
	e.cfg.Claude.Restore = config.RestoreAll
	e.startDaemon()
	busy, idle, fresh := e.threeSessions()

	e.reboot()
	e.startDaemon()
	if v := e.stateOf(fresh); v.State != string(status.Restoring) || v.Detail != detailQueued || !v.Dead {
		t.Errorf("fresh right after the daemon start: %+v, want restoring/queued", v)
	}
	e.waitRestored()
	for _, id := range []string{idle, fresh} {
		e.waitReady(id)
	}
	// The resume prompt runs a turn in busy, reported by hooks.
	e.waitState("busy's resumed turn", 10*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, busy)
		return v.State == string(status.Idle) || v.State == string(status.Done)
	})
	evs := hookKinds(e.events(busy, 20))
	if !slices.Contains(evs, "UserPromptSubmit") || !slices.Contains(evs, eventKindLaunch) {
		t.Errorf("events of busy: %v", evs)
	}
	for _, id := range []string{busy, idle, fresh} {
		if n := len(e.starts(id)); n != 2 {
			t.Errorf("%s: %d starts, want 2", id[:8], n)
		}
	}
}
