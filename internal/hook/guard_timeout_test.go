package hook

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/paths"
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

// The guard never writes the hosts cache, whatever state it is in: the
// write's fsync takes seconds on a busy disk, which turned an everyday
// `ssh host 'sar …'` into "did not finish in time" (field case
// 2026-12-14) and kept the process from exiting. A command that is allowed
// leaves the state directory as it was.
func TestGuardHookNeverWritesCache(t *testing.T) {
	ge := newGuardEnv(t, guardHostsTOML)
	cachePath := remote.HostsCacheFile(ge.p.StateDir)
	const sar = `ssh gpu1 'sar -q -f /var/log/sa/sa01'`
	run := func(state string) {
		t.Helper()
		if out := runGuardHook(t, ge.vars, bashPayload("Bash", sar)); out != "" {
			t.Errorf("%s: %q, want no decision", state, out)
		}
	}
	run("no cache")
	if ents, err := os.ReadDir(ge.p.StateDir); err == nil && len(ents) != 0 {
		t.Errorf("no cache: the hook wrote %v", ents)
	}
	old := time.Now().Add(-time.Hour)
	if err := remote.WriteHostsCacheAt(cachePath, []remote.Host{{Name: "gpu1", Port: 22}}, old); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(cachePath)
	if err != nil {
		t.Fatal(err)
	}
	run("stale cache")
	after, err := os.Stat(cachePath)
	if err != nil || !os.SameFile(before, after) || !after.ModTime().Equal(before.ModTime()) {
		t.Errorf("stale cache rewritten by the hook (%v)", err)
	}
	if ents, _ := os.ReadDir(ge.p.StateDir); len(ents) != 1 {
		t.Errorf("stale cache: state dir holds %v", ents)
	}
}

// The timeout reason says which part was slow, so a report tells a slow
// disk from a slow check.
func TestGuardHookTimeoutNamesStage(t *testing.T) {
	ge := newGuardEnv(t, guardHostsTOML)
	oldCheck, oldInputs, oldTimeout := guardCheck, guardInputsFor, guardTimeout
	t.Cleanup(func() { guardCheck, guardInputsFor, guardTimeout = oldCheck, oldInputs, oldTimeout })
	guardTimeout = 100 * time.Millisecond
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	reason := func() string {
		return decodeGuard(t, runGuardHook(t, ge.vars, bashPayload("Bash", "ls"))).HookSpecificOutput.PermissionDecisionReason
	}

	guardCheck = func(string, []remote.Host, remote.CheckOptions) remote.Decision { <-release; return remote.Decision{} }
	if r := reason(); !strings.Contains(r, "did not finish in time") || !strings.Contains(r, "reading the command") || strings.Contains(r, "host list") {
		t.Errorf("slow check: %q", r)
	}
	guardCheck = func(string, []remote.Host, remote.CheckOptions) remote.Decision { panic("boom") }
	if r := reason(); !strings.Contains(r, "failed") || strings.Contains(r, "in time") {
		t.Errorf("panic: %q", r)
	}
	guardCheck = oldCheck
	guardInputsFor = func(paths.Paths, func(string) string, time.Time) guardInputs { <-release; return guardInputs{} }
	if r := reason(); !strings.Contains(r, "did not finish in time") || !strings.Contains(r, "host list") {
		t.Errorf("slow inputs: %q", r)
	}
}
