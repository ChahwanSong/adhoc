package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/tmux"
)

// startQuitServer starts a stand-in adhoc tmux server on sock.
func startQuitServer(t *testing.T, sock string) *tmux.Client {
	t.Helper()
	tm := tmux.New(sock)
	tm.ConfigFile = "/dev/null"
	ctx := context.Background()
	if _, err := tm.Run(ctx, "new-session", "-d", "-s", tmux.DefaultSession, "-n", tmux.DaemonWindowName, "sleep 300"); err != nil {
		t.Fatalf("start tmux: %v", err)
	}
	t.Cleanup(func() {
		path, _ := tm.Run(context.Background(), "display-message", "-p", "#{socket_path}")
		_, _ = tm.Run(context.Background(), "kill-server")
		if strings.HasSuffix(path, "/"+sock) {
			_ = os.Remove(path)
		}
	})
	return tm
}

// TestQuit (v0.10.5): `adhoc quit` refuses without --yes off a terminal,
// asks on one (default no), and with a yes calls daemon.quit and makes sure
// the tmux server is gone (killing it itself when the daemon does not).
func TestQuit(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	oldWait, oldOld := quitWait, oldDaemonWait
	quitWait, oldDaemonWait = 300*time.Millisecond, 300*time.Millisecond
	t.Cleanup(func() { quitWait, oldDaemonWait = oldWait, oldOld })
	ta := newTestApp(t)
	sock := fmt.Sprintf("adhoc-test-quit-%d", os.Getpid())
	ta.vars["ADHOC_SOCKET"] = sock

	if code := ta.exec("quit"); code != 2 || !strings.Contains(ta.errb.String(), "refusing without --yes") {
		t.Errorf("quit off a terminal: exit %d, %q", code, ta.errb.String())
	}
	if code := ta.exec("quit", "--yes"); code == 0 || !strings.Contains(ta.errb.String(), "not running") {
		t.Errorf("quit without a server: exit %d, %q", code, ta.errb.String())
	}

	tm := startQuitServer(t, sock)
	ta.d.snap = rpc.Snapshot{Sessions: []rpc.SessionView{
		{ID: "a", State: "working"}, {ID: "b", State: "idle"}, {ID: "c", State: "suspended", Dead: true},
	}}
	ta.d.results = map[string]any{rpc.MethodDaemonQuit: rpc.QuitResult{Running: 2}}

	// On a terminal it asks; anything but y keeps adhoc running.
	ta.interactive = true
	ta.stdin = strings.NewReader("\n")
	if code := ta.exec("quit"); code != 1 {
		t.Errorf("quit answered no: exit %d", code)
	}
	if !strings.Contains(ta.out.String(), "Quit adhoc and stop its 2 running sessions?\nConversations are kept; run adhoc to resume them. Flows and SSH windows stop too. [y/N]") {
		t.Errorf("question %q", ta.out.String())
	}
	if !tm.HasServer(context.Background()) || slices.ContainsFunc(ta.d.taken(), func(c string) bool { return strings.HasPrefix(c, rpc.MethodDaemonQuit) }) {
		t.Fatal("quit answered no stopped adhoc")
	}

	ta.stdin = strings.NewReader("y\n")
	if code := ta.exec("quit"); code != 0 {
		t.Fatalf("quit answered yes: exit %d, %q", code, ta.errb.String())
	}
	if got := ta.out.String(); !strings.HasSuffix(got, "adhoc stopped; its 3 sessions come back with adhoc\n") {
		t.Errorf("output %q", got)
	}
	if !slices.Contains(ta.d.taken(), rpc.MethodDaemonQuit) {
		t.Error("daemon.quit not called")
	}
	if tm.HasServer(context.Background()) {
		t.Error("the tmux server outlived quit")
	}

	// A daemon older than daemon.quit is shut down first (its respawn
	// hook removed), then the server is killed.
	tm = startQuitServer(t, sock)
	ta.interactive = false
	ta.d.errs = map[string]string{rpc.MethodDaemonQuit: fmt.Sprintf("unknown method %q", rpc.MethodDaemonQuit)}
	if code := ta.exec("quit", "--yes"); code != 0 {
		t.Fatalf("quit with an old daemon: exit %d, %q", code, ta.errb.String())
	}
	calls := ta.d.taken()
	if !slices.Contains(calls, rpc.MethodDaemonShutdown) {
		t.Errorf("old daemon not shut down: %q", calls)
	}
	if tm.HasServer(context.Background()) {
		t.Error("the tmux server outlived quit with an old daemon")
	}
}

// TestQuitBusyDaemon (v0.10.5 review): a daemon.quit that does not answer
// in time (a busy daemon) is handled like an unresponsive daemon: the
// daemon is shut down and the server killed here, not reported as a
// failure after which adhoc quits anyway. With --hold a failure waits for
// Enter so the popup keeps the error on screen.
func TestQuitBusyDaemon(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	oldWait, oldOld, oldCall := quitWait, oldDaemonWait, quitCallTimeout
	quitWait, oldDaemonWait, quitCallTimeout = 300*time.Millisecond, 300*time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() { quitWait, oldDaemonWait, quitCallTimeout = oldWait, oldOld, oldCall })
	ta := newTestApp(t)
	sock := fmt.Sprintf("adhoc-test-quitbusy-%d", os.Getpid())
	ta.vars["ADHOC_SOCKET"] = sock

	ta.stdin = strings.NewReader("\n")
	if code := ta.exec("quit", "--yes", "--hold"); code == 0 || !strings.Contains(ta.out.String(), "adhoc is not running\nPress Enter to close.") {
		t.Errorf("--hold without a server: exit %d, out %q", code, ta.out.String())
	}

	tm := startQuitServer(t, sock)
	ta.d.delay = map[string]time.Duration{rpc.MethodDaemonQuit: time.Second}
	if code := ta.exec("quit", "--yes"); code != 0 {
		t.Fatalf("quit with a busy daemon: exit %d, %q", code, ta.errb.String())
	}
	if !strings.Contains(ta.errb.String(), "the daemon did not stop adhoc") {
		t.Errorf("stderr %q", ta.errb.String())
	}
	if calls := ta.d.taken(); !slices.Contains(calls, rpc.MethodDaemonShutdown) {
		t.Errorf("busy daemon not shut down: %q", calls)
	}
	if tm.HasServer(context.Background()) {
		t.Error("the tmux server outlived quit with a busy daemon")
	}
}

// TestQuitWaitsForClaudes (v0.10.5 review): `adhoc quit` waits for the
// claudes daemon.quit stopped, and sends SIGTERM to one that outlives the
// SIGHUP, so "adhoc stopped" means no claude still writes a conversation.
func TestQuitWaitsForClaudes(t *testing.T) {
	oldProc, oldTerm := quitProcWait, quitTermWait
	quitProcWait, quitTermWait = 200*time.Millisecond, 2*time.Second
	t.Cleanup(func() { quitProcWait, quitTermWait = oldProc, oldTerm })
	// sh ignores SIGHUP (a slow SessionEnd) but not SIGTERM.
	cmd := exec.Command("sh", "-c", `trap "" HUP; while :; do sleep 0.1; done`)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	start := ""
	for i := 0; i < 50 && start == ""; i++ {
		b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", cmd.Process.Pid))
		if j := strings.LastIndexByte(string(b), ')'); j >= 0 {
			if f := strings.Fields(string(b[j+1:])); len(f) > 19 {
				start = f[19]
			}
		}
	}
	if start == "" {
		t.Fatal("no start time")
	}
	time.Sleep(100 * time.Millisecond) // the trap is set
	_ = cmd.Process.Signal(syscall.SIGHUP)
	t0 := time.Now()
	exe := claude.ProcExe(cmd.Process.Pid)
	left := waitClaudes([]rpc.ProcRef{{PID: cmd.Process.Pid, Start: start, Exe: exe}, {PID: cmd.Process.Pid, Start: "1", Exe: exe}})
	if len(left) != 0 {
		t.Errorf("left %v", left)
	}
	if el := time.Since(t0); el < quitProcWait {
		t.Errorf("returned after %v, before the SIGHUP grace", el)
	}
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "terminated") {
			t.Errorf("process ended with %v, want SIGTERM", err)
		}
	case <-time.After(3 * time.Second):
		t.Error("the process outlived SIGTERM")
	}
}

// TestWaitClaudesSignalsOnlyTheRecordedProgram (v0.10.5 re-review): a
// process that no longer runs the executable the daemon recorded (or whose
// executable was never recorded) is waited for but never sent SIGTERM.
func TestWaitClaudesSignalsOnlyTheRecordedProgram(t *testing.T) {
	oldProc, oldTerm := quitProcWait, quitTermWait
	quitProcWait, quitTermWait = 100*time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() { quitProcWait, quitTermWait = oldProc, oldTerm })
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	pid := cmd.Process.Pid
	var start string
	for i := 0; i < 50 && start == ""; i++ {
		b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if j := strings.LastIndexByte(string(b), ')'); j >= 0 {
			if f := strings.Fields(string(b[j+1:])); len(f) > 19 {
				start = f[19]
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if start == "" {
		t.Fatal("no start time")
	}
	left := waitClaudes([]rpc.ProcRef{{PID: pid, Start: start, Exe: "/nonexistent/claude"}, {PID: pid, Start: start}})
	if !slices.Equal(left, []int{pid, pid}) {
		t.Errorf("left %v, want %d twice", left, pid)
	}
	select {
	case err := <-done:
		t.Errorf("a process that is not the recorded claude was signalled: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
}
