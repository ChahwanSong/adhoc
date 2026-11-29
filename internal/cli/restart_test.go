package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/tmux"
)

// TestRestartDaemon: `adhoc restart-daemon` respawns the daemon window's
// pane with this binary's `daemon` command and waits until the daemon
// answers; without a server it says adhoc is not running.
func TestRestartDaemon(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	ta := newTestApp(t)
	sock := fmt.Sprintf("adhoc-test-restart-%d", os.Getpid())
	ta.vars["ADHOC_SOCKET"] = sock

	if code := ta.exec("restart-daemon"); code == 0 || !strings.Contains(ta.errb.String(), "not running") {
		t.Fatalf("without a server: exit %d, %q", code, ta.errb.String())
	}

	// A stand-in daemon binary: it records its argv and sleeps.
	dir := t.TempDir()
	argvFile := filepath.Join(dir, "argv")
	fake := filepath.Join(dir, "fake-adhoc")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\necho \"$@\" > "+argvFile+"\nexec sleep 300\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := restartExe
	restartExe = func() (string, error) { return fake, nil }
	t.Cleanup(func() { restartExe = old })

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
	// The fake RPC server keeps answering as the old daemon (PID 1) until
	// the stand-in was respawned; only then does a "new" PID answer.
	codes := make(chan int, 1)
	go func() { codes <- ta.exec("restart-daemon") }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		b, _ := os.ReadFile(argvFile)
		if strings.TrimSpace(string(b)) == "daemon" {
			break
		}
		select {
		case code := <-codes:
			t.Fatalf("restart-daemon returned (exit %d, out %q) while only the old daemon answered", code, ta.out.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon window not respawned with `<adhoc> daemon` (argv %q)", b)
		}
		time.Sleep(20 * time.Millisecond)
	}
	ta.d.setPID(2)
	if code := <-codes; code != 0 || !strings.Contains(ta.out.String(), "daemon restarted") {
		t.Fatalf("restart-daemon: exit %d, out %q, err %q", code, ta.out.String(), ta.errb.String())
	}

	// Only the old daemon ever answers (the new one failed to start):
	// no false success.
	oldWait := restartWait
	restartWait = 500 * time.Millisecond
	t.Cleanup(func() { restartWait = oldWait })
	if code := ta.exec("restart-daemon"); code == 0 || !strings.Contains(ta.errb.String(), "does not answer") {
		t.Fatalf("restart-daemon with only the old daemon answering: exit %d, out %q, err %q", code, ta.out.String(), ta.errb.String())
	}
}
