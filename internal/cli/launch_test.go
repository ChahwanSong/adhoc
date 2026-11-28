package cli

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/tmux"
)

// TestEnsureServerLostRace: a launcher that saw no server but lost the
// start to another launcher (tmux reports "duplicate session") uses the
// other launcher's server instead of failing, and adds no second daemon
// window.
func TestEnsureServerLostRace(t *testing.T) {
	real, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux not installed")
	}
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	tm := tmux.New("adhoc-test-race-" + hex.EncodeToString(b))
	tm.ConfigFile = "/dev/null"
	tm.Env = []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C.UTF-8"}
	ctx := context.Background()
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		tm.Bin = real
		if _, err := tm.Run(cctx, "kill-server"); err != nil && tm.HasServer(cctx) {
			t.Errorf("cleanup: kill-server on %s: %v", tm.Socket, err)
		}
		tmpdir := os.Getenv("TMUX_TMPDIR")
		if tmpdir == "" {
			tmpdir = "/tmp"
		}
		_ = os.Remove(filepath.Join(tmpdir, fmt.Sprintf("tmux-%d", os.Getuid()), tm.Socket))
	})
	// The other launcher's server, with its daemon window.
	if err := tm.StartServer(ctx, tmux.ServerOpts{
		Session: tmux.DefaultSession, Window: tmux.MainWindowName, Cwd: dir,
		Command: "sleep 1000", Width: 80, Height: 24,
	}); err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	pane, _, err := tm.NewWindow(ctx, tmux.WindowOpts{Session: tmux.DefaultSession, Name: tmux.DaemonWindowName,
		Command: "sleep 1000", Detached: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := tm.SetPaneOption(ctx, pane, tmux.OptRole, tmux.RoleDaemon); err != nil {
		t.Fatal(err)
	}
	before, err := tm.ListPanes(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// This launcher's first look finds no server (the other one had not
	// started it yet); everything else is real tmux.
	mark := filepath.Join(dir, "looked")
	wrapper := filepath.Join(dir, "tmux")
	script := "#!/bin/sh\ncase \" $* \" in *\" list-clients \"*) if [ ! -e '" + mark + "' ]; then : > '" + mark +
		"'; exit 1; fi;; esac\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	tm.Bin = wrapper
	a := &app{getenv: func(k string) string { return os.Getenv(k) }, stderr: os.Stderr}
	if err := a.ensureServer(ctx, tm, "/bin/true"); err != nil {
		t.Fatalf("ensureServer after losing the start race: %v", err)
	}
	if _, err := os.Stat(mark); err != nil {
		t.Fatal("the wrapper never hid the server; the test did not exercise the race")
	}
	after, err := tm.ListPanes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Errorf("panes after ensureServer: %d, want %d (no second daemon window)", len(after), len(before))
	}
}

func TestLockLaunch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "launch.lock")
	unlock := lockLaunch(path, time.Second)
	got := make(chan time.Time, 1)
	go func() {
		u := lockLaunch(path, 5*time.Second)
		got <- time.Now()
		u()
	}()
	time.Sleep(200 * time.Millisecond)
	released := time.Now()
	unlock()
	select {
	case at := <-got:
		if at.Before(released) {
			t.Error("second launcher took the lock while the first held it")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second launcher never got the lock")
	}

	// A launcher stuck holding it only delays the next one by wait.
	unlock = lockLaunch(path, time.Second)
	defer unlock()
	start := time.Now()
	lockLaunch(path, 100*time.Millisecond)()
	if el := time.Since(start); el > 2*time.Second {
		t.Errorf("waited %v for a held lock, want about 100ms", el)
	}
}
