package flow

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
)

func parseFixture(t *testing.T, name string) (Result, []StreamEvent) {
	t.Helper()
	var evs []StreamEvent
	r, err := ParseStream(bytes.NewReader(fixture(t, name)), func(e StreamEvent) { evs = append(evs, e) })
	if err != nil {
		t.Fatal(err)
	}
	return r, evs
}

func kinds(evs []StreamEvent) []string {
	out := make([]string, len(evs))
	for i, e := range evs {
		out[i] = e.Type + "/" + e.Subtype
	}
	return out
}

func TestParseStreamMultipleResults(t *testing.T) {
	r, evs := parseFixture(t, "p-stream-subagent-background-forwarded.jsonl")
	if r.Results != 2 {
		t.Errorf("Results = %d, want 2", r.Results)
	}
	if !r.OK || r.Class != ClassOK {
		t.Errorf("result = %+v", r)
	}
	if r.Text != "Yes, 3 is prime. Its only positive divisors are 1 and 3." {
		t.Errorf("text = %q (last result must win)", r.Text)
	}
	k := kinds(evs)
	// SessionStart hooks precede init and must be tolerated.
	if len(k) == 0 || k[0] != "system/hook_started" {
		t.Errorf("first event = %v", k)
	}
	for _, want := range []string{"system/init", "system/task_started", "system/task_updated", "system/task_notification", "system/background_tasks_changed", "assistant/"} {
		if !slices.Contains(k, want) {
			t.Errorf("events %v lack %s", k, want)
		}
	}
	var results, inits int
	for _, e := range evs {
		switch e.Type + "/" + e.Subtype {
		case "result/success":
			results++
		case "system/init":
			inits++
			if !slices.Contains(e.Tools, "Agent") && !slices.Contains(e.Tools, "Task") {
				t.Errorf("init tools = %v", e.Tools)
			}
		case "system/task_started":
			if e.TaskID == "" || e.SubagentType != "tester" || e.TaskType != "local_agent" || e.Description == "" || e.ToolUseID == "" {
				t.Errorf("task_started = %+v", e)
			}
		case "system/task_updated":
			if e.Status != "completed" {
				t.Errorf("task_updated status = %q", e.Status)
			}
		case "system/task_notification":
			if e.Status != "completed" || e.Summary == "" {
				t.Errorf("task_notification = %+v", e)
			}
		}
		if e.Type == "user" || e.Type == "rate_limit_event" || e.Type == "stream_event" {
			t.Errorf("unexpected surfaced event %s", e.Type)
		}
	}
	if results != 2 || inits != 2 {
		t.Errorf("results=%d inits=%d, want 2 and 2", results, inits)
	}

	// The json output of the same kind of run carries only the final one.
	if r := Classify(0, fixture(t, "p-json-background-subagent-final.json"), ""); r.Results != 1 || !strings.HasPrefix(r.Text, "FINAL:") {
		t.Errorf("json final = %+v", r)
	}
	// A workflow run also produces two results; the last one is the answer.
	r, _ = parseFixture(t, "p-gw-workflow.jsonl")
	if r.Results != 2 || !strings.Contains(r.Text, "ALPHA") || !strings.Contains(r.Text, "BETA") {
		t.Errorf("workflow = %+v", r)
	}
}

func TestParseStreamEvents(t *testing.T) {
	_, evs := parseFixture(t, "p-gw-workflow.jsonl")
	var progress int
	for _, e := range evs {
		if e.Subtype == "task_progress" {
			progress++
			if e.TaskType != "" && e.TaskType != "local_workflow" {
				t.Errorf("task type = %q", e.TaskType)
			}
			if e.Summary == "" || e.TaskID == "" {
				t.Errorf("task_progress = %+v", e)
			}
		}
	}
	if progress == 0 {
		t.Error("no task_progress events")
	}

	_, evs = parseFixture(t, "p-stream-subagent-foreground.jsonl")
	var agentTool bool
	for _, e := range evs {
		if e.Type == "assistant" && e.Tool == "Agent" && e.ParentToolUseID == "" {
			agentTool = true
		}
	}
	if !agentTool {
		t.Error("no assistant event with tool Agent")
	}

	r, evs := parseFixture(t, "p-stream-permission-denied.jsonl")
	var denied bool
	for _, e := range evs {
		if e.Subtype == "permission_denied" {
			denied = e.Tool == "Bash" && strings.Contains(e.Text, "denied") && e.ToolUseID != ""
		}
	}
	if !denied || r.Class != ClassDenied {
		t.Errorf("permission_denied event missing or wrong (class %q)", r.Class)
	}

	_, evs = parseFixture(t, "p-stream-plugin-agent-hooks.jsonl")
	var hooks []string
	for _, e := range evs {
		if e.Subtype == "hook_started" {
			hooks = append(hooks, e.Hook)
		}
	}
	if !slices.Contains(hooks, "SessionStart") || !slices.Contains(hooks, "SubagentStart") {
		t.Errorf("hooks = %v", hooks)
	}
}

func TestParseStreamAllFixtures(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(headlessFixtures, "p-*.jsonl"))
	if err != nil || len(files) == 0 {
		t.Fatalf("fixtures: %v %v", files, err)
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			n := 0
			r, err := ParseStream(bytes.NewReader(b), func(StreamEvent) { n++ })
			if err != nil || r.Results == 0 || n == 0 || r.SessionID == "" {
				t.Errorf("result %+v events %d err %v", r, n, err)
			}
			// ParseStream and Classify agree on stream output.
			if c := Classify(0, b, ""); c.Class != r.Class || c.Text != r.Text {
				t.Errorf("Classify %q/%q != ParseStream %q/%q", c.Class, c.Text, r.Class, r.Text)
			}
		})
	}
}

func TestParseStreamTolerant(t *testing.T) {
	old := maxLine
	maxLine = 1024
	t.Cleanup(func() { maxLine = old })

	in := strings.Join([]string{
		`{"type":"system","subtype":"hook_started","hook_event":"SessionStart","session_id":"sess"}`,
		``,
		`warning: something on stdout`,
		`{"type":"system","subtype":"init","session_id":"sess","tools":["Bash"]}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"` + strings.Repeat("x", 2000) + `"}]}}`,
		`{broken json`,
		`{"type":"user","message":{"content":"ignored"}}`,
		`{"type":"result","subtype":"success","is_error":false,"result":"first","session_id":"sess","total_cost_usd":0.01}`,
		`{"type":"result","subtype":"success","is_error":false,"terminal_reason":"completed","result":"second","session_id":"sess","total_cost_usd":0.02}`,
	}, "\n") // no trailing newline on the last line
	var evs []StreamEvent
	r, err := ParseStream(strings.NewReader(in), func(e StreamEvent) { evs = append(evs, e) })
	if err != nil {
		t.Fatal(err)
	}
	if !r.OK || r.Text != "second" || r.CostUSD != 0.02 || r.Results != 2 || r.SessionID != "sess" {
		t.Errorf("result = %+v", r)
	}
	want := []string{"system/hook_started", "system/init", "result/success", "result/success"}
	if got := kinds(evs); !slices.Equal(got, want) {
		t.Errorf("events = %v, want %v (over-long line skipped)", got, want)
	}
}

func TestParseStreamNoResult(t *testing.T) {
	in := `{"type":"system","subtype":"hook_started","session_id":"s0"}
{"type":"system","subtype":"init","session_id":"abc"}
{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash"}]}}
`
	var evs []StreamEvent
	r, err := ParseStream(strings.NewReader(in), func(e StreamEvent) { evs = append(evs, e) })
	if err != nil {
		t.Fatal(err)
	}
	if r.OK || r.Class != ClassCrash || r.Results != 0 {
		t.Errorf("result = %+v", r)
	}
	// The init session id survives so a crashed worker can be resumed.
	if r.SessionID != "abc" {
		t.Errorf("session = %q, want abc", r.SessionID)
	}
	if len(evs) != 3 || evs[2].Tool != "Bash" {
		t.Errorf("events = %+v", evs)
	}
	r = r.WithExit(137, "Killed")
	if r.Class != ClassCrash || r.SessionID != "abc" || r.Text != "Killed" || r.ExitCode != 137 {
		t.Errorf("WithExit = %+v", r)
	}

	if r, err := ParseStream(strings.NewReader(""), nil); err != nil || r.Class != ClassCrash {
		t.Errorf("empty = %+v %v", r, err)
	}
}

func TestParseStreamReadError(t *testing.T) {
	boom := errors.New("boom")
	r, err := ParseStream(io.MultiReader(strings.NewReader(`{"type":"result","is_error":false,"result":"x"}`+"\n"), iotest.ErrReader(boom)), nil)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if r.Results != 1 || r.Text != "x" {
		t.Errorf("result before the error = %+v", r)
	}
}

func TestClip(t *testing.T) {
	s := strings.Repeat("가", maxEventText) // 3 bytes per rune
	c := clip(s)
	if !strings.HasSuffix(c, "…") || len(c) > maxEventText+len("…") {
		t.Errorf("clip len %d", len(c))
	}
	if !strings.HasPrefix(s, strings.TrimSuffix(c, "…")) {
		t.Error("clip cut inside a rune")
	}
	if clip("short") != "short" {
		t.Error("short clipped")
	}
}
