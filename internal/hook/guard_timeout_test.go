package hook

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/remote"
)

// A check that does not finish in time answers ask (deny unattended)
// before Claude Code's hook timeout would let the command run unchecked;
// so does one that panics.
func TestGuardHookTimeoutFailsClosed(t *testing.T) {
	ge := newGuardEnv(t, guardHostsTOML)
	oldCheck, oldTimeout := guardCheck, guardTimeout
	t.Cleanup(func() { guardCheck, guardTimeout = oldCheck, oldTimeout })
	guardTimeout = 100 * time.Millisecond
	guardCheck = func(string, []remote.Host, remote.CheckOptions) remote.Decision {
		time.Sleep(2 * time.Second)
		return remote.Decision{Action: remote.ActionAllow}
	}
	b, _ := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Bash",
		"tool_input": map[string]any{"command": "ls"}})
	start := time.Now()
	doc := decodeGuard(t, runGuardHook(t, ge.vars, string(b)))
	if el := time.Since(start); el > time.Second {
		t.Errorf("hook took %s", el)
	}
	if doc.HookSpecificOutput.PermissionDecision != "ask" {
		t.Errorf("timeout: %+v", doc)
	}
	vars := map[string]string{}
	for k, v := range ge.vars {
		vars[k] = v
	}
	vars[EnvFlow] = "1"
	if doc := decodeGuard(t, runGuardHook(t, vars, string(b))); doc.HookSpecificOutput.PermissionDecision != "deny" {
		t.Errorf("unattended timeout: %+v", doc)
	}
	guardCheck = func(string, []remote.Host, remote.CheckOptions) remote.Decision { panic("boom") }
	if doc := decodeGuard(t, runGuardHook(t, ge.vars, string(b))); doc.HookSpecificOutput.PermissionDecision != "ask" {
		t.Errorf("panic: %+v", doc)
	}
}
