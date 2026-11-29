package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

// decisionOutput is a sync PreToolUse hook's documented decision JSON.
func decisionOutput(decision, reason string) string {
	b, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName": evPreToolUse, "permissionDecision": decision, "permissionDecisionReason": reason}})
	return string(b)
}

// guardHooks is adhocHooks plus a sync PreToolUse entry for Bash (like
// adhoc's guard) whose recorder prints stdout.
func guardHooks(stdout string) map[string]any {
	hooks := adhocHooks(nil)
	guard := map[string]any{"matcher": "Bash", "hooks": []any{map[string]any{
		"type": "command", "command": "${CLAUDE_PLUGIN_ROOT}/bin/rec",
		"args": []string{evPreToolUse, "guard", "--stdout=" + stdout}, "timeout": 10}}}
	hooks[evPreToolUse] = append(hooks[evPreToolUse].([]any), guard)
	return hooks
}

func readDecisions(t *testing.T, path string) []decisionRecord {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []decisionRecord
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var r decisionRecord
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("decision record %q: %v", line, err)
		}
		out = append(out, r)
	}
	return out
}

// TestFakeBashDecision: "/fake bash" sends the command verbatim and acts
// on the sync PreToolUse decision like claude: deny skips the tool, ask
// shows the permission dialog with the reason, none runs the tool.
func TestFakeBashDecision(t *testing.T) {
	const command = `ssh gpu1 'rm -rf /data'`
	for _, tc := range []struct {
		name, stdout, want string
	}{
		{"deny", decisionOutput(decisionDeny, "adhoc guard: no"), decisionDeny},
		{"ask", decisionOutput(decisionAsk, "adhoc guard: sure?"), decisionAsk},
		{"none", "", ""},
		{"plain text", "not json", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			pl := newTestPlugin(t, guardHooks(tc.stdout))
			p := start(t, e, pl.env("FAKECLAUDE_PERM_NOTIFY_SECS=0"), "--session-id", testUUID)
			p.waitStatus("idle", 5*time.Second)
			p.send("/fake bash " + command)
			if tc.want == decisionAsk {
				p.waitStatus("waiting", 3*time.Second)
				waitFor(t, 2*time.Second, func() (bool, string) {
					out := p.stdout.String()
					return strings.Contains(out, "Hook PreToolUse:Bash requires confirmation for this command:") &&
						strings.Contains(out, "│ adhoc guard: sure?") &&
						strings.Contains(out, "Do you want to proceed?"), out
				})
				p.send("y")
			}
			recs := pl.waitCount(t, evStop, 1)
			p.waitStatus("idle", 3*time.Second)

			var guard hookRecord
			for _, r := range recs {
				if r.event() == evPreToolUse && len(r.Args) > 1 && r.Args[1] == "guard" {
					guard = r
				}
			}
			if in, _ := guard.payload(t)["tool_input"].(map[string]any); in["command"] != command {
				t.Errorf("guard hook tool_input = %v", guard.payload(t)["tool_input"])
			}
			ran := count(recs, evPostToolUse) == 1
			if wantRun := tc.want != decisionDeny; ran != wantRun {
				t.Errorf("PostToolUse fired = %v, want %v (events %v)", ran, wantRun, eventNames(recs))
			}
			if tc.want == decisionDeny && !strings.Contains(p.stdout.String(), "denied this tool call: adhoc guard: no") {
				t.Errorf("deny reason not shown:\n%s", p.stdout.String())
			}
			ds := readDecisions(t, e.log+".decisions")
			if len(ds) != 1 || ds[0].Decision != tc.want || ds[0].Command != command || ds[0].Tool != "Bash" {
				t.Errorf("decision records = %+v, want one %q", ds, tc.want)
			}
		})
	}
}

func TestHookDecisionParse(t *testing.T) {
	for _, tc := range []struct {
		name, event, out string
		want             permDecision
	}{
		{"ask", evPreToolUse, decisionOutput("ask", "r"), permDecision{"ask", "r"}},
		{"deny", evPreToolUse, decisionOutput("deny", ""), permDecision{"deny", ""}},
		{"unknown decision", evPreToolUse, decisionOutput("maybe", "r"), permDecision{}},
		{"other event", evPreToolUse, hookOutput(evUserPromptSubmit, "ctx"), permDecision{}},
		{"empty", evPreToolUse, "", permDecision{}},
	} {
		if got := hookDecision(tc.event, []byte(tc.out)); got != tc.want {
			t.Errorf("%s: hookDecision = %+v, want %+v", tc.name, got, tc.want)
		}
	}
}
