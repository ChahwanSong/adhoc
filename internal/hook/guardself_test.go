package hook

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Tests for the v0.11 Phase 0 hook parts: the self-protection context
// built from the hook's environment, the new payload fields, and the
// guard-ask spool line.

// inPane makes vars a claude in an adhoc pane: TMUX names the (fake)
// adhoc server socket.
func inPane(vars map[string]string) map[string]string {
	vars["TMUX"] = fmt.Sprintf("/tmp/tmux-%d/adhoc-test-guardself,4242,0", os.Getuid())
	return vars
}

func TestGuardSelfFromEnv(t *testing.T) {
	e := newGuardEnv(t, guardHostsTOML)
	vars := inPane(e.vars)
	for _, cmd := range []string{
		"tmux send-keys -K M-i",
		"tmux -L adhoc-test-guardself run-shell true",
		"tmux send-keys 1 Enter",
		"adhoc kill other",
		"socat - UNIX-CONNECT:" + e.p.CtlSocket,
		"sqlite3 " + e.p.DBFile + " 'delete from events'",
	} {
		out := runGuardHook(t, vars, bashPayload("Bash", cmd))
		if out == "" {
			t.Errorf("%q: no decision", cmd)
			continue
		}
		if doc := decodeGuard(t, out); doc.HookSpecificOutput.PermissionDecision != "ask" {
			t.Errorf("%q: %s", cmd, doc.HookSpecificOutput.PermissionDecision)
		}
	}
	for _, cmd := range []string{"tmux ls", "tmux send-keys -t build make Enter", "adhoc list", "env -u TMUX tmux kill-server"} {
		if out := runGuardHook(t, vars, bashPayload("Bash", cmd)); out != "" {
			t.Errorf("%q: %s", cmd, out)
		}
	}
	// A flow worker: denied.
	flow := map[string]string{}
	for k, v := range e.vars {
		flow[k] = v
	}
	flow[EnvFlow] = "f1"
	delete(flow, "TMUX")
	if doc := decodeGuard(t, runGuardHook(t, flow, bashPayload("Bash", "adhoc kill other"))); doc.HookSpecificOutput.PermissionDecision != "deny" {
		t.Errorf("flow: %s", doc.HookSpecificOutput.PermissionDecision)
	}
	// Claude settings through a file tool.
	pl, _ := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Write", "cwd": "/w",
		"tool_input": map[string]any{"file_path": "/w/proj/.claude/settings.local.json", "content": "{}"}})
	doc := decodeGuard(t, runGuardHook(t, vars, string(pl)))
	if doc.HookSpecificOutput.PermissionDecision != "ask" || !strings.Contains(doc.HookSpecificOutput.PermissionDecisionReason, "Claude Code's hooks") {
		t.Errorf("settings write: %+v", doc)
	}
}

// spooled reads the GuardAsk lines of the spool.
func spooled(t *testing.T, path string) []Event {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []Event
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if l == "" {
			continue
		}
		var ev Event
		if err := json.Unmarshal([]byte(l), &ev); err != nil {
			t.Fatal(err)
		}
		out = append(out, ev)
	}
	return out
}

func TestGuardAskSpooled(t *testing.T) {
	e := newGuardEnv(t, guardHostsTOML)
	if err := os.MkdirAll(filepath.Dir(e.p.SpoolFile), 0o700); err != nil {
		t.Fatal(err)
	}
	payload := func(cmd string, extra map[string]any) string {
		m := map[string]any{"session_id": "abc123", "cwd": "/w", "permission_mode": "bypassPermissions",
			"hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_input": map[string]any{"command": cmd}}
		for k, v := range extra {
			m[k] = v
		}
		b, _ := json.Marshal(m)
		return string(b)
	}
	runGuardHook(t, e.vars, payload("ssh gpu1 'rm -rf /x'", nil))
	evs := spooled(t, e.p.SpoolFile)
	if len(evs) != 1 {
		t.Fatalf("spool: %+v", evs)
	}
	ev := evs[0]
	if ev.Event != GuardAsk || ev.SID != "sid-guard" || ev.Pane != "%3" || ev.PermissionMode != "bypassPermissions" ||
		ev.SessionID != "abc123" || ev.ToolName != "Bash" || ev.Message != "gpu1 · rm -rf · ssh gpu1 'rm -rf /x'" {
		t.Fatalf("event %+v", ev)
	}
	// A subagent's ask carries its agent fields; a missing mode stays "".
	runGuardHook(t, e.vars, strings.Replace(payload("ssh gpu1 reboot", map[string]any{"agent_id": "a1", "agent_type": "adhoc:remote-ops"}),
		`"permission_mode":"bypassPermissions",`, "", 1))
	evs = spooled(t, e.p.SpoolFile)
	if len(evs) != 2 || evs[1].AgentID != "a1" || evs[1].AgentType != "adhoc:remote-ops" || evs[1].PermissionMode != "" {
		t.Fatalf("spool: %+v", evs)
	}
	// Allow and deny write nothing.
	runGuardHook(t, e.vars, payload("ssh gpu1 uptime", nil))
	flow := map[string]string{}
	for k, v := range e.vars {
		flow[k] = v
	}
	flow[EnvFlow] = "f1"
	runGuardHook(t, flow, payload("ssh gpu1 'rm -rf /x'", nil))
	if evs = spooled(t, e.p.SpoolFile); len(evs) != 2 {
		t.Fatalf("allow/deny spooled: %+v", evs)
	}
}

func TestGuardAskSpoolHung(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "spool.jsonl")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skip(err)
	}
	start := time.Now()
	spoolGuardAsk(fifo, Event{Event: GuardAsk, TS: 1}, guardLogBudget)
	if d := time.Since(start); d > time.Second {
		t.Fatalf("waited %v on a hung spool", d)
	}
	// Unblock the writer goroutine.
	if f, err := os.OpenFile(fifo, os.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil {
		_ = f.Close()
	}
}

func TestParsePermissionMode(t *testing.T) {
	ev, err := Parse(PreToolUse, []byte(`{"hook_event_name":"PreToolUse","permission_mode":"acceptEdits","tool_name":"Bash"}`),
		envFunc(nil), 10, time.Unix(1, 0))
	if err != nil || ev.PermissionMode != "acceptEdits" {
		t.Fatalf("%+v %v", ev, err)
	}
	var pl guardPayload
	_ = json.Unmarshal([]byte(`{"tool_name":"Bash"}`), &pl)
	if pl.PermissionMode != nil {
		t.Fatal("missing permission_mode decoded as set")
	}
}
