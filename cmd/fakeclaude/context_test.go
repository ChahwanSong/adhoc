package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// readContexts returns the context log records so far.
func readContexts(t *testing.T, path string) []contextRecord {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []contextRecord
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var r contextRecord
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("context record %q: %v", line, err)
		}
		out = append(out, r)
	}
	return out
}

// hookOutput is a sync hook's documented JSON output adding context.
func hookOutput(event, context string) string {
	b, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName": event, "additionalContext": context}})
	return string(b)
}

func TestHookContextLogged(t *testing.T) {
	e := newEnv(t)
	const protocol = orchestrationMarker + " for this session.\nYou are the ORCHESTRATOR."
	pl := newTestPlugin(t, adhocHooks(map[string][]string{
		evSessionStart:     {"--stdout=" + hookOutput(evSessionStart, "start context")},
		evUserPromptSubmit: {"--stdout=" + hookOutput(evUserPromptSubmit, protocol)},
		// Async hooks never add context, whatever they print.
		evStop: {"--stdout=" + hookOutput(evStop, "ignored")},
	}))
	p := start(t, e, pl.env(), "--session-id", testUUID)
	p.waitStatus("idle", 5*time.Second)
	p.send("hello")
	pl.waitCount(t, evStop, 1)
	p.waitStatus("idle", 3*time.Second)

	got := readContexts(t, e.log+".context")
	if len(got) != 2 {
		t.Fatalf("context records = %+v, want SessionStart and UserPromptSubmit", got)
	}
	ss, ups := got[0], got[1]
	if ss.Event != evSessionStart || ss.Source != "startup" || ss.Orchestration || ss.Context != "start context" ||
		ss.SessionID != testUUID || ss.AdhocSid != "sid-1" || ss.PID != p.cmd.Process.Pid {
		t.Errorf("SessionStart record = %+v", ss)
	}
	if ups.Event != evUserPromptSubmit || ups.Prompt != "hello" || !ups.Orchestration || ups.Context != protocol {
		t.Errorf("UserPromptSubmit record = %+v", ups)
	}
	waitFor(t, 2*time.Second, func() (bool, string) {
		return strings.Contains(p.stdout.String(), "UserPromptSubmit hook context ("), p.stdout.String()
	})

	// $FAKECLAUDE_CONTEXTLOG overrides the default path.
	other := filepath.Join(t.TempDir(), "ctx.jsonl")
	p2 := start(t, e, pl.env("FAKECLAUDE_CONTEXTLOG="+other), "--session-id", "6f1d2c3b-0a9e-4c8d-9b7a-1e2f3a4b5c6d")
	p2.waitStatus("idle", 5*time.Second)
	waitFor(t, 3*time.Second, func() (bool, string) {
		recs := readContexts(t, other)
		return len(recs) == 1 && recs[0].Event == evSessionStart, fmt.Sprint(recs)
	})
}

func TestHookContextIgnoredOutput(t *testing.T) {
	e := newEnv(t)
	pl := newTestPlugin(t, adhocHooks(map[string][]string{
		// Plain text, and the documented JSON from a hook that fails.
		evSessionStart:     {"--stdout=plain text is not context"},
		evUserPromptSubmit: {"--stdout=" + hookOutput(evUserPromptSubmit, "from a failed hook"), "--exit=1"},
	}))
	p := start(t, e, pl.env(), "--session-id", testUUID)
	p.waitStatus("idle", 5*time.Second)
	p.send("hello")
	pl.waitCount(t, evStop, 1)
	p.waitStatus("idle", 3*time.Second)
	if got := readContexts(t, e.log+".context"); len(got) != 0 {
		t.Errorf("context records = %+v, want none", got)
	}
}

func TestHookContextParse(t *testing.T) {
	for _, tc := range []struct {
		name, event, out, want string
	}{
		{"documented", evUserPromptSubmit, hookOutput(evUserPromptSubmit, "ctx"), "ctx"},
		{"whitespace", evSessionStart, "\n  " + hookOutput(evSessionStart, "a\nb") + "\n", "a\nb"},
		{"empty", evUserPromptSubmit, "", ""},
		{"plain text", evUserPromptSubmit, "some text", ""},
		{"invalid json", evUserPromptSubmit, `{"hookSpecificOutput":`, ""},
		{"other event", evUserPromptSubmit, hookOutput(evSessionStart, "ctx"), ""},
		{"no event name", evUserPromptSubmit, `{"hookSpecificOutput":{"additionalContext":"ctx"}}`, ""},
	} {
		if got := hookContext(tc.event, []byte(tc.out)); got != tc.want {
			t.Errorf("%s: hookContext = %q, want %q", tc.name, got, tc.want)
		}
	}
	b := &limitedBuffer{max: 4}
	if n, err := b.Write([]byte("abcdef")); n != 6 || err != nil || string(b.Bytes()) != "abcd" {
		t.Errorf("limitedBuffer: n=%d err=%v kept %q", n, err, b.Bytes())
	}
}

func TestFakeOrchestrateHooks(t *testing.T) {
	e := newEnv(t)
	pl := newTestPlugin(t, adhocHooks(nil))
	p := start(t, e, pl.env(), "--session-id", testUUID)
	p.send("/fake orchestrate 0.3")
	recs := pl.waitRecords(t, 8*time.Second, "both agents done and the automatic turn", func(r []hookRecord) bool {
		return count(r, evStop) == 2 && count(r, evSubagentStop) == 3
	})
	p.waitStatus("idle", 3*time.Second)
	var starts, stops, agentTools []string
	for _, r := range recs {
		switch r.event() {
		case evSubagentStart:
			starts = append(starts, r.str(t, "agent_type"))
		case evSubagentStop:
			stops = append(stops, r.str(t, "agent_type"))
		case evPreToolUse:
			in, _ := r.payload(t)["tool_input"].(map[string]any)
			agentTools = append(agentTools, r.str(t, "tool_name")+":"+fmt.Sprint(in["subagent_type"]))
		}
	}
	want := []string{"adhoc:implementer", "adhoc:reviewer"}
	slices.Sort(stops)
	if !reflect.DeepEqual(starts, want) || !reflect.DeepEqual(stops, append([]string{""}, want...)) {
		t.Errorf("SubagentStart %q, SubagentStop %q", starts, stops)
	}
	if !reflect.DeepEqual(agentTools, []string{"Agent:adhoc:implementer", "Agent:adhoc:reviewer"}) {
		t.Errorf("PreToolUse = %q", agentTools)
	}
}
