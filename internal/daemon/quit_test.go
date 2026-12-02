package daemon

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/store"
)

// awaitQuit waits for daemon.quit to stop the tmux server and the daemon,
// which must stop cleanly.
func (e *testEnv) awaitQuit() {
	e.t.Helper()
	ctx := context.Background()
	waitFor(e.t, 10*time.Second, "tmux server gone", func() bool { return !e.tm.HasServer(ctx) })
	select {
	case err := <-e.done:
		if err != nil {
			e.t.Errorf("daemon Run after quit: %v", err)
		}
	case <-time.After(10 * time.Second):
		e.t.Fatal("daemon did not stop after quit")
	}
	if e.c != nil {
		e.c.Close()
		e.c = nil
	}
	e.cancel() // releases the context; Run has returned
	e.cancel = nil
}

// TestQuitStopsAllRestorable (v0.10.5): daemon.quit stops every session
// with the tmux server, records nothing on the way (the sessions stay in
// the list, wanted running) and the next start restores them like after a
// reboot: the interrupted turn resumes with the resume prompt, the rest
// start when shown, a suspended session stays suspended.
func TestQuitStopsAllRestorable(t *testing.T) {
	e := newEnv(t)
	e.cfg.Claude.StaggerRestoreSeconds = testStagger
	e.startDaemon()
	paused := e.newSession("paused")
	e.waitReady(paused)
	busy, idle, fresh := e.threeSessions() // busy is shown last
	var sr rpc.SuspendResult
	e.mustCall(rpc.MethodSessionSuspend, rpc.SuspendParams{IDs: []string{paused}}, &sr)
	if len(sr.Refused) > 0 {
		t.Fatalf("suspend refused: %+v", sr.Refused)
	}
	e.waitState("paused suspended", 10*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, paused)
		return v.State == string(status.Suspended)
	})

	var res rpc.QuitResult
	e.mustCall(rpc.MethodDaemonQuit, nil, &res)
	if res.Running != 3 {
		t.Errorf("quit result %+v, want 3 running", res)
	}
	e.awaitQuit()

	// Nothing was archived or marked exited.
	st, err := store.Open(e.p.DBFile)
	if err != nil {
		t.Fatal(err)
	}
	recs, err := st.ListSessions(context.Background(), false)
	st.Close()
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 4 {
		t.Fatalf("%d sessions in the store after quit, want 4", len(recs))
	}
	for _, r := range recs {
		if r.Status == string(status.Exited) || r.DesiredState != store.DesiredRunning {
			t.Errorf("session %s after quit: status %s, desired %s", r.Name, r.Status, r.DesiredState)
		}
	}

	e.startServer()
	e.startDaemon()
	if st := e.waitRestored(); st.Total != 1 || st.Done != 1 {
		t.Fatalf("restore status = %+v, want 1 of 1 (the interrupted session)", st)
	}
	l := e.starts(busy)
	want := []string{"--resume", busy, "-n", "busy", config.DefaultResumePrompt}
	if len(l) != 2 || !slices.Equal(l[1].Argv, want) {
		t.Fatalf("starts of busy: %+v, want a second start %q", l, want)
	}
	for _, id := range []string{idle, fresh, paused} {
		if v := e.stateOf(id); v.State != string(status.Suspended) || !v.Dead {
			t.Errorf("session %s after the restart: %+v, want suspended", v.Name, v)
		}
	}
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: idle}, nil)
	e.waitReady(idle)
	if l := e.starts(idle); len(l) != 2 || !slices.Equal(l[1].Argv, []string{"--resume", idle, "-n", "idle"}) {
		t.Errorf("starts of idle: %+v", l)
	}
}

// heldClaude makes the next daemons of e see claude pid as still alive
// (shutting down after the quit's SIGHUP) until release, and records the
// signals they send it.
type heldClaude struct {
	mu   sync.Mutex
	pid  int
	held bool
	sigs []syscall.Signal
}

func holdClaude(e *testEnv, pid int) *heldClaude {
	h := &heldClaude{pid: pid, held: true}
	e.beforeRun = func(d *Daemon) {
		d.procAlive = func(p int, start string) bool {
			h.mu.Lock()
			held := h.held && p == h.pid
			h.mu.Unlock()
			return held || procRunning(p, start)
		}
		// The real claude died with the server: only the held pid
		// passes for the program adhoc recorded.
		d.stillClaude = func(r procRef) bool {
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.held && r.pid == h.pid
		}
		d.signal = func(p int, sig syscall.Signal) error {
			h.mu.Lock()
			defer h.mu.Unlock()
			if p == h.pid {
				h.sigs = append(h.sigs, sig)
				return nil
			}
			return syscall.Kill(p, sig)
		}
	}
	return h
}

func (h *heldClaude) release() {
	h.mu.Lock()
	h.held = false
	h.mu.Unlock()
}

func (h *heldClaude) signals() []syscall.Signal {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]syscall.Signal(nil), h.sigs...)
}

// quitHolding quits with busy's claude recorded as dying and checks the
// record (QuitResult.Procs and kvDying); it returns that claude's pid.
func (e *testEnv) quitHolding(busy string) int {
	e.t.Helper()
	pid := e.claudePID(busy)
	var res rpc.QuitResult
	e.mustCall(rpc.MethodDaemonQuit, nil, &res)
	if !slices.ContainsFunc(res.Procs, func(p rpc.ProcRef) bool { return p.PID == pid && p.Start != "" }) {
		e.t.Errorf("quit result %+v lacks claude pid %d", res, pid)
	}
	e.awaitQuit()
	st, err := store.Open(e.p.DBFile)
	if err != nil {
		e.t.Fatal(err)
	}
	v, err := st.GetKV(context.Background(), kvDying)
	st.Close()
	if err != nil || !strings.Contains(v, `"pid":`+strconv.Itoa(pid)) || !strings.Contains(v, busy) {
		e.t.Errorf("%s after quit = %q, %v; want claude pid %d of %s", kvDying, v, err, pid, busy)
	}
	return pid
}

// TestQuitRestoreWaitsForDyingClaude (v0.10.5 review): adhoc quit and an
// immediate adhoc must not start a second claude on a conversation whose
// old claude is still shutting down (its SessionEnd hooks): quit records
// the dying claudes in the store and the next daemon's restore waits for
// them before it launches claude --resume.
func TestQuitRestoreWaitsForDyingClaude(t *testing.T) {
	e := newEnv(t)
	e.cfg.Claude.StaggerRestoreSeconds = testStagger
	e.startDaemon()
	busy, _, _ := e.threeSessions()
	pid := e.quitHolding(busy)

	h := holdClaude(e, pid)
	e.startServer()
	e.startDaemon()
	time.Sleep(1500 * time.Millisecond)
	if l := e.starts(busy); len(l) != 1 {
		t.Fatalf("busy relaunched while its old claude still runs: %+v", l)
	}
	h.release()
	if st := e.waitRestored(); st.Total != 1 || st.Done != 1 {
		t.Fatalf("restore status = %+v", st)
	}
	if l := e.starts(busy); len(l) != 2 || l[1].Argv[0] != "--resume" {
		t.Fatalf("starts of busy after the old claude exited: %+v", l)
	}
	if s := h.signals(); len(s) != 0 {
		t.Errorf("signals %v sent to a claude that exited in time", s)
	}
}

// TestQuitRestoreClaudeOutlivesSIGHUP (v0.10.5 review): a claude that
// outlives the quit's SIGHUP by suspendWait gets SIGTERM; one still there
// after that is never joined by a second claude: its session is left
// suspended (it starts when shown, once the old claude is gone).
func TestQuitRestoreClaudeOutlivesSIGHUP(t *testing.T) {
	e := newEnv(t)
	e.cfg.Claude.StaggerRestoreSeconds = testStagger
	e.startDaemon()
	busy, _, _ := e.threeSessions()
	pid := e.quitHolding(busy)

	h := holdClaude(e, pid)
	e.startServer()
	e.startDaemon()
	waitFor(t, suspendWait+quitTermWait+10*time.Second, "restore done", func() bool {
		st := e.restoreStatus()
		return !st.Running && st.Done == st.Total
	})
	if s := h.signals(); !slices.Equal(s, []syscall.Signal{syscall.SIGTERM}) {
		t.Errorf("signals to the lingering claude = %v, want one SIGTERM", s)
	}
	if l := e.starts(busy); len(l) != 1 {
		t.Fatalf("busy launched next to its lingering claude: %+v", l)
	}
	if v := e.stateOf(busy); v.State != string(status.Suspended) {
		t.Errorf("busy after the refused launch: %+v, want suspended", v)
	}
	err := e.call(rpc.MethodSessionShow, rpc.IDParams{ID: busy}, nil)
	if err == nil || !strings.Contains(err.Error(), "is still running on its conversation") {
		t.Errorf("show while the old claude runs = %v", err)
	}
	h.release()
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: busy}, nil)
	waitFor(t, 10*time.Second, "busy launched once the old claude is gone", func() bool { return len(e.starts(busy)) == 2 })
	if l := e.starts(busy); !slices.Contains(l[1].Argv, config.DefaultResumePrompt) {
		t.Errorf("the interrupted turn lost its resume prompt: %+v", l[1].Argv)
	}
}
