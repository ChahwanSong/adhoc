package cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/hook"
	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/plugin"
	"github.com/ChahwanSong/adhoc/internal/testutil"
	"github.com/ChahwanSong/adhoc/internal/tmux"
)

func TestHookCommandForwards(t *testing.T) {
	ta := newTestApp(t)
	ta.vars[hook.EnvSID] = "sid-cli"
	ta.stdin = strings.NewReader(`{"hook_event_name":"Stop","session_id":"cs"}`)
	if code := ta.exec("hook", "Stop"); code != 0 {
		t.Fatalf("exit %d: %s", code, ta.errb.String())
	}
	if ta.out.Len() != 0 || ta.errb.Len() != 0 {
		t.Errorf("hook printed stdout %q stderr %q", ta.out.String(), ta.errb.String())
	}
	calls := ta.d.taken()
	if len(calls) != 1 || !strings.HasPrefix(calls[0], "hook.ingest ") ||
		!strings.Contains(calls[0], `"sid":"sid-cli"`) || !strings.Contains(calls[0], `"session_id":"cs"`) {
		t.Errorf("daemon calls = %q", calls)
	}
}

func TestHookCommandNoDaemonNoConfig(t *testing.T) {
	root := testutil.ShortTempDir(t)
	vars := map[string]string{"HOME": root, "ADHOC_HOME": root}
	p, err := paths.Resolve(func(k string) string { return vars[k] })
	if err != nil {
		t.Fatal(err)
	}
	// A broken config must not even be looked at.
	if err := os.MkdirAll(filepath.Dir(p.ConfigFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.ConfigFile, []byte("this is [not toml"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	a := &app{
		version: "test", stdin: strings.NewReader(`{"tool_name":"Bash"}`),
		stdout: &out, stderr: &errb,
		getenv:  func(k string) string { return vars[k] },
		environ: func() []string { return nil },
	}
	for _, args := range [][]string{{"hook", "PreToolUse"}, {"hook"}} {
		if code := a.exitCode(args, a.run(args)); code != 0 {
			t.Errorf("%v: exit %d", args, code)
		}
	}
	if out.Len() != 0 || errb.Len() != 0 {
		t.Errorf("hook printed stdout %q stderr %q", out.String(), errb.String())
	}
	evs, err := hook.ReadSpool(p.SpoolFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Event != hook.PreToolUse || evs[0].ToolName != "Bash" {
		t.Errorf("spool = %+v", evs)
	}
	if _, err := os.Stat(p.DBFile); !os.IsNotExist(err) {
		t.Errorf("hook touched the database: %v", err)
	}
}

func TestInstallPluginDirs(t *testing.T) {
	root := testutil.ShortTempDir(t)
	vars := map[string]string{
		"HOME": root, "ADHOC_HOME": root,
		plugin.EnvPluginDirs: "/opt/mine::/opt/other",
	}
	getenv := func(k string) string { return vars[k] }
	p, err := paths.Resolve(getenv)
	if err != nil {
		t.Fatal(err)
	}
	var errb bytes.Buffer
	a := &app{version: "9.9.9", stderr: &errb, getenv: getenv}
	exe := "/usr/local/bin/adhoc"

	if got := a.installPlugin(p, exe, nil); got != p.PluginDir {
		t.Errorf("installPlugin = %q, want %q", got, p.PluginDir)
	}
	if target, err := os.Readlink(filepath.Join(p.PluginDir, plugin.BinLink)); err != nil || target != exe {
		t.Errorf("bin link = %q, %v", target, err)
	}
	// The user's own dirs follow ours only when passed through.
	want := p.PluginDir + ":/opt/mine:/opt/other"
	if got := a.installPlugin(p, exe, []string{plugin.EnvPluginDirs}); got != want {
		t.Errorf("installPlugin(passthrough) = %q, want %q", got, want)
	}
	// A failed install warns and disables the plugin instead of failing.
	if got := a.installPlugin(p, "relative/adhoc", nil); got != "" {
		t.Errorf("installPlugin(bad bin) = %q, want empty", got)
	}
	if !strings.Contains(errb.String(), "warning") {
		t.Errorf("no warning on failed install: %q", errb.String())
	}
}

func TestExportPluginDirsServerEnv(t *testing.T) {
	// No server runs on this socket, so only the start environment changes.
	tm := tmux.New("adhoc-test-plugin-env-none")
	tm.Env = []string{"HOME=/h", plugin.EnvPluginDirs + "=/user"}
	if err := exportPluginDirs(context.Background(), tm, "/data/plugin:/user"); err != nil {
		t.Fatal(err)
	}
	want := []string{"HOME=/h", plugin.EnvPluginDirs + "=/data/plugin:/user"}
	if !slices.Equal(tm.Env, want) {
		t.Errorf("Env = %q, want %q", tm.Env, want)
	}
	tm.Env = []string{"HOME=/h"}
	if err := exportPluginDirs(context.Background(), tm, ""); err != nil || !slices.Equal(tm.Env, []string{"HOME=/h"}) {
		t.Errorf("empty dirs changed Env to %q (%v)", tm.Env, err)
	}
}

func TestExportPluginDirsRunningServer(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	tm := tmux.New("adhoc-test-" + hex.EncodeToString(b))
	tm.ConfigFile = "/dev/null"
	tm.Env = []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C.UTF-8"}
	ctx := context.Background()
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := tm.Run(cctx, "kill-server"); err != nil && tm.HasServer(cctx) {
			t.Errorf("cleanup: kill-server on %s: %v", tm.Socket, err)
		}
		dir := os.Getenv("TMUX_TMPDIR")
		if dir == "" {
			dir = "/tmp"
		}
		// tmux 3.4 leaves the socket file behind after kill-server.
		_ = os.Remove(filepath.Join(dir, fmt.Sprintf("tmux-%d", os.Getuid()), tm.Socket))
	})
	if err := tm.StartServer(ctx, tmux.ServerOpts{
		Session: tmux.DefaultSession, Window: tmux.MainWindowName, Cwd: t.TempDir(),
		Command: "sleep 1000", Width: 80, Height: 24,
	}); err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	// Characters tmux would treat specially in a format or command line.
	dirs := "/data/#{pane_id}/plugin:/x;"
	if err := exportPluginDirs(ctx, tm, dirs); err != nil {
		t.Fatal(err)
	}
	got, err := tm.Run(ctx, "show-environment", "-g", plugin.EnvPluginDirs)
	if err != nil {
		t.Fatal(err)
	}
	if want := plugin.EnvPluginDirs + "=" + dirs; got != want {
		t.Errorf("global env = %q, want %q", got, want)
	}
}
