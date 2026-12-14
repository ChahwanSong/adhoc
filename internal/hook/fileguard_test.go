package hook

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/remote"
)

// Tests for plan v0.10 Task 2 (D2): the guard hook protects the guard's
// own input files from file tools and Bash writes.

// filePayload is a PreToolUse payload for a file tool.
func filePayload(tool, key, path string) string {
	b, _ := json.Marshal(map[string]any{
		"session_id":      "abc123",
		"cwd":             "/w",
		"hook_event_name": "PreToolUse",
		"tool_name":       tool,
		"tool_input":      map[string]any{key: path, "old_string": "a", "new_string": "b"},
	})
	return string(b)
}

func TestFileToolGuard(t *testing.T) {
	ge := newGuardEnv(t, guardHostsTOML)
	shown := "~/hosts.toml" // HOME is the temp root that holds hosts.toml
	cases := []struct{ tool, key string }{
		{"Edit", "file_path"}, {"Write", "file_path"}, {"MultiEdit", "file_path"}, {"NotebookEdit", "notebook_path"},
	}
	for _, c := range cases {
		out := runGuardHook(t, ge.vars, filePayload(c.tool, c.key, ge.hosts))
		doc := decodeGuard(t, out)
		want := "adhoc guard: " + shown + " controls the remote guard; confirm this change."
		if doc.HookSpecificOutput.PermissionDecision != "ask" || doc.HookSpecificOutput.PermissionDecisionReason != want {
			t.Errorf("%s: %+v, want ask %q", c.tool, doc, want)
		}
	}
	// Other protected files: config.toml, the hosts cache, the plugin.
	for _, p := range []string{
		ge.p.ConfigFile, remote.HostsCacheFile(ge.p.StateDir), filepath.Join(ge.p.PluginDir, "hooks", "hooks.json"),
	} {
		if out := runGuardHook(t, ge.vars, filePayload("Write", "file_path", p)); !strings.Contains(out, `"ask"`) {
			t.Errorf("Write %s: %q, want ask", p, out)
		}
	}
	// Relative to the payload's cwd.
	b, _ := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Edit", "cwd": filepath.Dir(ge.hosts),
		"tool_input": map[string]any{"file_path": "hosts.toml"}})
	if out := runGuardHook(t, ge.vars, string(b)); !strings.Contains(out, `"ask"`) {
		t.Errorf("relative path: %q", out)
	}
	// Unattended: deny with the exact reason.
	flow := maps(ge.vars)
	flow[EnvFlow] = "1"
	doc := decodeGuard(t, runGuardHook(t, flow, filePayload("Edit", "file_path", ge.hosts)))
	want := "adhoc guard: unattended session, so not run: " + shown + " controls the remote guard; change it from an interactive session."
	if doc.HookSpecificOutput.PermissionDecision != "deny" || doc.HookSpecificOutput.PermissionDecisionReason != want {
		t.Errorf("unattended: %+v, want deny %q", doc, want)
	}
	// An unprotected file: nothing printed (Claude Code decides).
	if out := runGuardHook(t, ge.vars, filePayload("Write", "file_path", "/w/main.go")); out != "" {
		t.Errorf("unprotected: %q", out)
	}
	// A flow worker may not write Claude config outside its worktree (cwd
	// /w) or into a .git directory; inside it the commit gate decides,
	// except for Claude Code's settings (v0.11: hooks and permission rules
	// are protected everywhere).
	for path, want := range map[string]string{
		"/repo/.claude/settings.local.json": "deny", "/repo/.git/hooks/pre-commit": "deny",
		"/w/.claude/settings.json": "deny", "/w/.claude/agents/x.md": "", "/repo/main.go": "",
	} {
		out := runGuardHook(t, flow, filePayload("Write", "file_path", path))
		if want == "" && out != "" || want != "" && decodeGuard(t, out).HookSpecificOutput.PermissionDecision != want {
			t.Errorf("flow Write %s: %q, want %q", path, out, want)
		}
	}
	// Malformed JSON that names a protected file: ask.
	out := runGuardHook(t, ge.vars, `{"tool_name":"Edit","tool_input":{"file_path":"`+ge.hosts+`"`)
	if doc := decodeGuard(t, out); doc.HookSpecificOutput.PermissionDecision != "ask" ||
		!strings.Contains(doc.HookSpecificOutput.PermissionDecisionReason, "malformed hook input") {
		t.Errorf("malformed: %+v", doc)
	}
	if out := runGuardHook(t, ge.vars, `{"tool_name":"Edit","tool_input":{"file_path":"/w/x.go"`); out != "" {
		t.Errorf("malformed, unprotected: %q", out)
	}
	// A Bash write to a protected file asks through the same hook.
	if out := runGuardHook(t, ge.vars, bashPayload("Bash", "sed -i s/critical/normal/ "+ge.hosts)); !strings.Contains(out, "controls the remote guard") {
		t.Errorf("bash write: %q", out)
	}
	if out := runGuardHook(t, ge.vars, bashPayload("Bash", "cat "+ge.hosts)); out != "" {
		t.Errorf("bash read: %q", out)
	}
}

// A file check that does not finish answers ask (deny unattended) within
// guardTimeout.
func TestFileToolGuardTimeout(t *testing.T) {
	ge := newGuardEnv(t, guardHostsTOML)
	oldCheck, oldTimeout := fileGuardCheck, guardTimeout
	t.Cleanup(func() { fileGuardCheck, guardTimeout = oldCheck, oldTimeout })
	guardTimeout = 100 * time.Millisecond
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	fileGuardCheck = func(string, string, *remote.ProtectedFiles, bool) remote.Decision {
		<-release
		return remote.Decision{Action: remote.ActionAllow}
	}
	start := time.Now()
	doc := decodeGuard(t, runGuardHook(t, ge.vars, filePayload("Edit", "file_path", ge.hosts)))
	if el := time.Since(start); el > time.Second {
		t.Errorf("hook took %s", el)
	}
	if doc.HookSpecificOutput.PermissionDecision != "ask" || doc.HookSpecificOutput.HookEventName != PreToolUse {
		t.Errorf("timeout: %+v", doc)
	}
}

// TestCacheFreshChecksIncludes: an edit to a file the ssh config Includes,
// or a new file under an Include pattern, makes the hosts cache stale (it
// used to be noticed only after guardCacheTTL).
func TestCacheFreshChecksIncludes(t *testing.T) {
	root := t.TempDir()
	sshCfg := filepath.Join(root, "ssh_config")
	inc := filepath.Join(root, "inc.conf")
	globDir := filepath.Join(root, "conf.d")
	for _, f := range []struct{ path, body string }{
		{sshCfg, "Include " + inc + "\nInclude " + globDir + "/*.conf\n"},
		{inc, "Host stor1\n  HostName 10.0.1.11\n"},
		{filepath.Join(globDir, "a.conf"), "Host gpu1\n"},
	} {
		if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f.path, []byte(f.body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-time.Hour)
	for _, p := range []string{sshCfg, inc, globDir, filepath.Join(globDir, "a.conf")} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	vars := map[string]string{"HOME": root, "ADHOC_HOME": root, remote.EnvSSHConfig: sshCfg,
		remote.EnvHosts: filepath.Join(root, "none.toml"), EnvSID: "s", EnvPane: "%1"}
	now := time.Now()
	p := mustResolve(t, vars)
	sshCfgPath, hostsPath, _ := remote.InventoryPaths(p, envFunc(vars))
	cachePath := remote.HostsCacheFile(p.StateDir)
	inv, err := remote.Load(sshCfgPath, hostsPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.WriteInventoryCache(cachePath, inv, now); err != nil {
		t.Fatal(err)
	}
	c := mustCache(t, cachePath)
	if len(c.Sources) < 3 || len(c.Globs) != 1 {
		t.Fatalf("cache sources %q globs %q", c.Sources, c.Globs)
	}
	if !cacheFresh(c.Written, now, cacheSources(sshCfgPath, hostsPath, c)...) {
		t.Fatal("new cache is stale")
	}
	writeLater(t, inc, "Host stor1\n  HostName 10.0.1.12\n", c.Written)
	if cacheFresh(c.Written, now, cacheSources(sshCfgPath, hostsPath, c)...) {
		t.Error("edited Include: cache still fresh")
	}
	if err := os.Chtimes(inc, old, old); err != nil {
		t.Fatal(err)
	}
	writeLater(t, filepath.Join(globDir, "b.conf"), "Host n9\n", c.Written)
	mt := c.Written.Add(time.Second)
	if err := os.Chtimes(globDir, mt, mt); err != nil {
		t.Fatal(err)
	}
	if cacheFresh(c.Written, now, cacheSources(sshCfgPath, hostsPath, c)...) {
		t.Error("new file under an Include pattern: cache still fresh")
	}
	// The Include files are protected through the cache's sources.
	if out := runGuardHookAt(t, vars, bashPayload("Bash", "echo 'Host *' > "+inc), now); !strings.Contains(out, "controls the remote guard") {
		t.Errorf("write to an Include: %q", out)
	}
	if out := runGuardHookAt(t, vars, filePayload("Write", "file_path", filepath.Join(globDir, "c.conf")), now); !strings.Contains(out, `"ask"`) {
		t.Errorf("new file under an Include pattern: %q", out)
	}
}

// TestGuardHookFollowsScripts: through the hook, a script in the payload's
// cwd that holds a dangerous remote line asks (the v0.9 hole, D1).
func TestGuardHookFollowsScripts(t *testing.T) {
	ge := newGuardEnv(t, guardHostsTOML)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "fix.sh"), []byte("ssh gpu1 'rm -rf /data'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"bash fix.sh", "./fix.sh", "source fix.sh", "vim -c '!ssh gpu1 rm -rf /data'"} {
		b, _ := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Bash", "cwd": dir,
			"tool_input": map[string]any{"command": cmd}})
		doc := decodeGuard(t, runGuardHook(t, ge.vars, string(b)))
		if doc.HookSpecificOutput.PermissionDecision != "ask" || !strings.Contains(doc.HookSpecificOutput.PermissionDecisionReason, "rm -rf") {
			t.Errorf("%q: %+v", cmd, doc)
		}
		if strings.Contains(doc.HookSpecificOutput.PermissionDecisionReason, "/data") && !strings.Contains(cmd, "/data") {
			t.Errorf("%q quotes the script: %s", cmd, doc.HookSpecificOutput.PermissionDecisionReason)
		}
	}
}

func mustResolve(t *testing.T, vars map[string]string) paths.Paths {
	t.Helper()
	p, err := paths.Resolve(envFunc(vars))
	if err != nil {
		t.Fatal(err)
	}
	return p
}
