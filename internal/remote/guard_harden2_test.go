package remote

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The hardening of v0.10 must not turn ordinary commands into prompts:
// reading guard inputs, copying from them, scripts in directories the
// guard knows, harmless tmux keys, and a flow worker's Claude config inside
// its own worktree (the commit gate decides there).
func TestGuardHardenNoFalseAsks(t *testing.T) {
	_, set, work, _ := hardenProt(t)
	writeExecFile(t, work, "ok.sh", "echo fine\n", 0o755)
	writeExecFile(t, work, "Makefile", "build:\n\tgo build ./...\n", 0o644)
	writeExecFile(t, work, "tool.py", "print('hi')\n", 0o644)
	for _, c := range []string{
		`cat ~/.config/adhoc/hosts.toml`,
		`grep -n critical ~/.config/adhoc/hosts.toml`,
		`cp ~/.config/adhoc/hosts.toml /tmp/hosts.bak`,
		`diff ~/.ssh/config ~/.ssh/config.bak`,
		`ssh -F ~/.ssh/config stor1 uptime`,
		`git diff ~/.config/adhoc/config.toml`,
		`sort ~/.config/adhoc/hosts.toml`,
		`tar -czf /tmp/b.tgz -C ~/.config adhoc`,
		`bash "$PWD/ok.sh"`,
		`cd "$(dirname ok.sh)" && ./ok.sh`,
		`make build`,
		`python3 -m tool`,
		`python3 -m json.tool x.json`,
		`tmux send-keys -t work 'make test' Enter`,
		`tmux send-keys -t ssh-stor1 'df -h' Enter`,
		`tmux send-keys -t ssh-stor1 C-c`,
		`vim -c 'set nu' notes.txt`,
		`echo x > /tmp/out.txt`,
		`curl -s http://intranet/x -o /tmp/x`,
	} {
		if d := CheckWith(c, normalHosts(), CheckOptions{Cwd: work, Protected: set}); d.Action != ActionAllow {
			t.Errorf("%q: %s (%s), want allow", c, d.Action, d.Reason)
		}
	}
	wt := t.TempDir()
	for _, c := range []string{
		`mkdir -p .claude && echo '{}' > .claude/settings.json`,
		`echo '{}' > ` + wt + `/.mcp.json`,
		`cat /repo/.claude/settings.json`,
		`git -C /repo log --oneline`,
	} {
		if d := CheckWith(c, nil, CheckOptions{Cwd: wt, Flow: true, Unattended: true}); d.Action != ActionAllow {
			t.Errorf("flow %q: %s (%s), want allow", c, d.Action, d.Reason)
		}
	}
}

// A dangerous script in a directory the guard knows is followed whichever
// way the line reaches it; tmux paste of a buffer set earlier (unknown
// content) into an SSH window asks.
func TestGuardHardenMoreForms(t *testing.T) {
	dir := t.TempDir()
	writeExecFile(t, dir, "fix.sh", dangerLine+"\n", 0o755)
	writeExecFile(t, dir, "pkg/__main__.py", "import os\nos.system('ssh stor1 zpool destroy tank')\n", 0o644)
	writeExecFile(t, dir, "sub/Makefile", "clean:\n\tssh stor1 'zpool destroy tank'\n", 0o644)
	hardenAsk(t, dir, execHosts(), nil,
		`D=$(pwd); bash "$D/fix.sh"`,
		`X=$(cd sub && pwd); bash "$X/../fix.sh"`,
		`python3 -m pkg`,
		`make -C sub clean`,
		`make -f sub/Makefile clean`,
		`tmux paste-buffer -t ssh-stor1`,
		`tmux send-keys -t ssh-stor1 Up Enter`,
		`tmux setb 'zpool destroy tank'; tmux pasteb -t ssh-stor1`,
		`BASH_ENV=fix.sh bash -c true`,
		`export BASH_ENV=fix.sh; bash -c true`,
	)
}

// Reasons say which launcher typed or ran the text, where a followed
// script's finding is (never its content), and an unattended protected
// write is denied without being told to confirm it.
func TestGuardHardenReasons(t *testing.T) {
	e, set, work, _ := hardenProt(t)
	writeExecFile(t, work, "fix.sh", "echo secret-token\n"+dangerLine+"\n", 0o755)
	cases := []struct {
		cmd        string
		unattended bool
		want       []string
		not        []string
	}{
		{cmd: `tmux send-keys -t ssh-stor1 'zpool destroy tank' Enter`, want: []string{"typed into tmux pane ssh-stor1: `zpool destroy tank`"}},
		{cmd: `vim -c '!ssh stor1 zpool destroy tank'`, want: []string{"run by vim: `zpool destroy tank`"}},
		{cmd: `watch -n5 ssh stor1 zpool destroy tank`, want: []string{"run by watch:"}},
		{cmd: `bash fix.sh`, want: []string{"`bash fix.sh` runs a remote command on stor1 at fix.sh:2", "open fix.sh:2 to check"}, not: []string{"secret-token"}},
		{cmd: `echo x >> ~/.config/adhoc/hosts.toml`, unattended: true,
			want: []string{"unattended session, so not run: ~/.config/adhoc/hosts.toml controls the remote guard: ", "Change it from an interactive session."},
			not:  []string{"confirm"}},
		{cmd: `tee ` + filepath.Join(e.plugin, "hooks", "hooks.json") + ` </dev/null`,
			want: []string{"~/.local/share/adhoc/plugin/hooks/hooks.json (in ~/.local/share/adhoc/plugin) controls the remote guard"}},
	}
	for _, c := range cases {
		d := CheckWith(c.cmd, execHosts(), CheckOptions{Cwd: work, Protected: set, Unattended: c.unattended})
		for _, w := range c.want {
			if !strings.Contains(d.Reason, w) {
				t.Errorf("%q: reason %q, want %q", c.cmd, d.Reason, w)
			}
		}
		for _, n := range c.not {
			if strings.Contains(d.Reason, n) {
				t.Errorf("%q: reason %q must not contain %q", c.cmd, d.Reason, n)
			}
		}
	}
	d := CheckFileWrite(filepath.Join(e.sshDir, "config.d", "new.conf"), work, set, false)
	if want := "adhoc guard: ~/.ssh/config.d/new.conf (matches ~/.ssh/config.d/*.conf) controls the remote guard; confirm this change."; d.Reason != want {
		t.Errorf("file tool reason %q, want %q", d.Reason, want)
	}
}

// CheckFlowFileWrite: a flow worker's file tool may not write into .git or
// Claude config outside its working directory.
func TestCheckFlowFileWrite(t *testing.T) {
	wt := t.TempDir()
	for path, deny := range map[string]bool{
		"/repo/.claude/settings.local.json": true,
		"/repo/.mcp.json":                   true,
		"/repo/.git/hooks/pre-commit":       true,
		".git/config":                       true,
		"/repo/.CLAUDE/x.json":              true,
		".claude/settings.json":             false, // its own tree: the commit gate decides
		wt + "/.mcp.json":                   false,
		"/repo/src/main.go":                 false,
		"/repo/.gitignore":                  false,
	} {
		d := CheckFlowFileWrite(path, wt)
		if got := d.Action == ActionDeny; got != deny {
			t.Errorf("CheckFlowFileWrite(%q) = %s (%s), want deny %v", path, d.Action, d.Reason, deny)
		}
	}
	if d := CheckFlowFileWrite("/repo/.mcp.json", wt); !strings.Contains(d.Reason, "flows may not change Claude config") {
		t.Errorf("reason %q", d.Reason)
	}
}

// A hard link made before the check (by an earlier command) is still the
// protected file.
func TestProtectedFilesHardLink(t *testing.T) {
	e := newProtEnv(t, nil)
	set := e.set(t)
	h := filepath.Join(t.TempDir(), "h.toml")
	if err := os.Link(filepath.Join(e.cfgDir, "hosts.toml"), h); err != nil {
		t.Skip("hard link:", err)
	}
	if shown, ok := set.Match(h); !ok || shown != "~/.config/adhoc/hosts.toml" {
		t.Errorf("Match(hard link) = %q, %v", shown, ok)
	}
	other := writeExecFile(t, t.TempDir(), "hosts.toml", "x\n", 0o644)
	if _, ok := set.Match(other); ok {
		t.Errorf("Match(unrelated file) = true")
	}
}
