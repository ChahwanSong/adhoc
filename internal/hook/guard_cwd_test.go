package hook

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// The guard reads a local script fed to a remote shell relative to the
// payload's cwd.
func TestGuardHookReadsScriptFromCwd(t *testing.T) {
	ge := newGuardEnv(t, guardHostsTOML)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "wipe.sh"), []byte("rm -rf /data\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ok.sh"), []byte("uptime\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	payload := func(cmd string) string {
		b, _ := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Bash", "cwd": dir,
			"tool_input": map[string]any{"command": cmd}})
		return string(b)
	}
	if doc := decodeGuard(t, runGuardHook(t, ge.vars, payload("ssh gpu1 bash -s < wipe.sh"))); doc.HookSpecificOutput.PermissionDecision != "ask" {
		t.Errorf("wipe.sh: %+v", doc)
	}
	if out := runGuardHook(t, ge.vars, payload("ssh gpu1 bash -s < ok.sh")); out != "" {
		t.Errorf("ok.sh: %q", out)
	}
}
