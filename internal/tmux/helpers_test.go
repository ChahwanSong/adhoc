package tmux

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// newTestClient returns a Client on a fresh adhoc-test-* socket that ignores
// ~/.tmux.conf and starts its server with a minimal environment. The server
// is killed in t.Cleanup.
func newTestClient(t *testing.T) *Client {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	c := New("adhoc-test-" + hex.EncodeToString(b))
	c.ConfigFile = "/dev/null"
	c.Env = []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C.UTF-8"}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		// A test may have shortened c.Timeout; cleanup needs the default.
		killer := *c
		killer.Timeout = DefaultTimeout
		if _, err := killer.Run(ctx, "kill-server"); err != nil && killer.HasServer(ctx) {
			t.Errorf("cleanup: kill-server on %s: %v", c.Socket, err)
			return
		}
		// tmux 3.4 leaves the socket file behind after kill-server.
		_ = os.Remove(socketPath(c.Socket))
	})
	return c
}

func socketPath(name string) string {
	dir := os.Getenv("TMUX_TMPDIR")
	if dir == "" {
		dir = "/tmp"
	}
	return filepath.Join(dir, fmt.Sprintf("tmux-%d", os.Getuid()), name)
}

// startServer starts c's server with one `sleep` pane in session "adhoc".
func startServer(t *testing.T, c *Client) {
	t.Helper()
	err := c.StartServer(context.Background(), ServerOpts{
		Session: DefaultSession, Window: MainWindowName, Cwd: t.TempDir(),
		Command: "sleep 1000", Width: 120, Height: 40,
	})
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
}

// waitFor polls cond every 20ms until it is true or d elapses.
func waitFor(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %v waiting for %s", d, what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func paneByID(panes []Pane, id string) (Pane, bool) {
	for _, p := range panes {
		if p.ID == id {
			return p, true
		}
	}
	return Pane{}, false
}

func mustRun(t *testing.T, c *Client, args ...string) string {
	t.Helper()
	out, err := c.Run(context.Background(), args...)
	if err != nil {
		t.Fatalf("tmux %s: %v", strings.Join(args, " "), err)
	}
	return out
}
