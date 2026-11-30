package paths

import (
	"os"
	"path/filepath"
	"testing"
)

func env(kv map[string]string) func(string) string {
	return func(k string) string { return kv[k] }
}

// TestResolveWorktreesDir: the default [worktree] root is under the data
// directory, which ADHOC_HOME isolates (v0.10).
func TestResolveWorktreesDir(t *testing.T) {
	for _, c := range []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{"HOME": "/h"}, "/h/.local/share/adhoc/worktrees"},
		{map[string]string{"HOME": "/h", "ADHOC_HOME": "/t"}, "/t/data/worktrees"},
	} {
		p, err := Resolve(env(c.env))
		if err != nil || p.WorktreesDir != c.want {
			t.Errorf("Resolve(%v).WorktreesDir = %q, %v; want %q", c.env, p.WorktreesDir, err, c.want)
		}
	}
}

func TestResolveDefaults(t *testing.T) {
	p, err := Resolve(env(map[string]string{"HOME": "/h", "XDG_RUNTIME_DIR": "/run/user/1"}))
	if err != nil {
		t.Fatal(err)
	}
	want := Paths{
		Home:         "/h",
		ConfigDir:    "/h/.config/adhoc",
		StateDir:     "/h/.local/state/adhoc",
		DataDir:      "/h/.local/share/adhoc",
		RuntimeDir:   "/run/user/1/adhoc",
		ConfigFile:   "/h/.config/adhoc/config.toml",
		DBFile:       "/h/.local/state/adhoc/adhoc.db",
		LogDir:       "/h/.local/state/adhoc/logs",
		SpoolFile:    "/h/.local/state/adhoc/spool.jsonl",
		FlowsDir:     "/h/.local/state/adhoc/flows",
		FlowSlotsDir: "/h/.local/state/adhoc/flow-slots",
		CtlSocket:    "/run/user/1/adhoc/ctl.sock",
		PluginDir:    "/h/.local/share/adhoc/plugin",
		TmuxConf:     "/h/.local/share/adhoc/tmux.conf",
		WorktreesDir: "/h/.local/share/adhoc/worktrees",
		Socket:       "adhoc",
		ClaudeBin:    "claude",
		ClaudeHome:   "/h/.claude",
		ClaudeJSON:   "/h/.claude.json",
	}
	p.claudeBinSet = false
	if p != want {
		t.Fatalf("got  %+v\nwant %+v", p, want)
	}
}

func TestResolveAdhocHome(t *testing.T) {
	p, err := Resolve(env(map[string]string{
		"HOME":              "/h",
		"XDG_RUNTIME_DIR":   "/run/user/1",
		"ADHOC_HOME":        "/t",
		"ADHOC_SOCKET":      "x",
		"ADHOC_CLAUDE":      "/bin/fc",
		"ADHOC_CLAUDE_HOME": "/c",
	}))
	if err != nil {
		t.Fatal(err)
	}
	checks := map[string][2]string{
		"ConfigDir":    {p.ConfigDir, "/t/config"},
		"StateDir":     {p.StateDir, "/t/state"},
		"DataDir":      {p.DataDir, "/t/data"},
		"WorktreesDir": {p.WorktreesDir, "/t/data/worktrees"},
		"RuntimeDir":   {p.RuntimeDir, "/t/run"},
		"CtlSocket":    {p.CtlSocket, "/t/run/ctl.sock"},
		"DBFile":       {p.DBFile, "/t/state/adhoc.db"},
		"ConfigFile":   {p.ConfigFile, "/t/config/config.toml"},
		"Socket":       {p.Socket, "x"},
		"ClaudeBin":    {p.ClaudeBin, "/bin/fc"},
		"ClaudeHome":   {p.ClaudeHome, "/c"},
		"ClaudeJSON":   {p.ClaudeJSON, "/c/.claude.json"},
	}
	for name, c := range checks {
		if c[0] != c[1] {
			t.Errorf("%s = %q, want %q", name, c[0], c[1])
		}
	}
}

func TestResolveNoRuntimeDir(t *testing.T) {
	p, err := Resolve(env(map[string]string{"HOME": "/h"}))
	if err != nil {
		t.Fatal(err)
	}
	if want := p.StateDir + "/run"; p.RuntimeDir != want {
		t.Fatalf("RuntimeDir = %q, want %q", p.RuntimeDir, want)
	}
	if want := p.StateDir + "/run/ctl.sock"; p.CtlSocket != want {
		t.Fatalf("CtlSocket = %q, want %q", p.CtlSocket, want)
	}
}

func TestResolveConfigOverride(t *testing.T) {
	p, err := Resolve(env(map[string]string{"HOME": "/h", "ADHOC_CONFIG": "/etc/a.toml"}))
	if err != nil {
		t.Fatal(err)
	}
	if p.ConfigFile != "/etc/a.toml" {
		t.Fatalf("ConfigFile = %q", p.ConfigFile)
	}
}

func TestResolveClaudeConfigDir(t *testing.T) {
	p, err := Resolve(env(map[string]string{"HOME": "/h", "CLAUDE_CONFIG_DIR": "/cc"}))
	if err != nil {
		t.Fatal(err)
	}
	if p.ClaudeHome != "/cc" || p.ClaudeJSON != "/cc/.claude.json" {
		t.Fatalf("ClaudeHome=%q ClaudeJSON=%q", p.ClaudeHome, p.ClaudeJSON)
	}
	p, err = Resolve(env(map[string]string{"HOME": "/h", "CLAUDE_CONFIG_DIR": "/cc", "ADHOC_CLAUDE_HOME": "/c"}))
	if err != nil {
		t.Fatal(err)
	}
	if p.ClaudeHome != "/c" {
		t.Fatalf("ADHOC_CLAUDE_HOME must win, got %q", p.ClaudeHome)
	}
}

func TestResolveRequiresHome(t *testing.T) {
	if _, err := Resolve(env(nil)); err == nil {
		t.Fatal("expected error without HOME")
	}
	p, err := Resolve(env(map[string]string{"ADHOC_HOME": "/t", "ADHOC_CLAUDE_HOME": "/c"}))
	if err != nil {
		t.Fatalf("HOME not needed when fully overridden: %v", err)
	}
	if p.Home != "" {
		t.Fatalf("Home = %q", p.Home)
	}
}

func TestResolveRelativeRejected(t *testing.T) {
	if _, err := Resolve(env(map[string]string{"HOME": "/h", "ADHOC_HOME": "rel"})); err == nil {
		t.Fatal("expected error for relative ADHOC_HOME")
	}
}

func TestClaudeBinary(t *testing.T) {
	p, _ := Resolve(env(map[string]string{"HOME": "/h"}))
	if got := p.ClaudeBinary(""); got != "claude" {
		t.Errorf("default = %q", got)
	}
	if got := p.ClaudeBinary("/opt/claude"); got != "/opt/claude" {
		t.Errorf("configured = %q", got)
	}
	p, _ = Resolve(env(map[string]string{"HOME": "/h", "ADHOC_CLAUDE": "/bin/fc"}))
	if got := p.ClaudeBinary("/opt/claude"); got != "/bin/fc" {
		t.Errorf("env override = %q", got)
	}
}

func TestEnsure(t *testing.T) {
	root := t.TempDir()
	p, err := Resolve(env(map[string]string{"HOME": "/h", "ADHOC_HOME": root}))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(p.RuntimeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := p.Ensure(); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{p.ConfigDir, p.StateDir, p.DataDir, p.RuntimeDir, p.LogDir} {
		if fi, err := os.Stat(d); err != nil || !fi.IsDir() {
			t.Errorf("%s not created: %v", d, err)
		}
	}
	for _, d := range []string{p.StateDir, p.RuntimeDir} {
		fi, err := os.Stat(d)
		if err != nil {
			t.Fatal(err)
		}
		if perm := fi.Mode().Perm(); perm != 0o700 {
			t.Errorf("%s perm = %o, want 700", filepath.Base(d), perm)
		}
	}
	if err := p.Ensure(); err != nil {
		t.Fatalf("second Ensure: %v", err)
	}
}
