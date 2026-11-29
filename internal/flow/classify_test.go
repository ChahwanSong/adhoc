package flow

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const headlessFixtures = "../../testdata/fixtures/headless"

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(headlessFixtures, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// resultJSON is a minimal one-line --output-format json result.
func resultJSON(t *testing.T, fields map[string]any) []byte {
	t.Helper()
	m := map[string]any{"type": "result", "subtype": "success", "is_error": false, "terminal_reason": "completed", "session_id": "s-1", "result": "done", "permission_denials": []any{}}
	for k, v := range fields {
		m[k] = v
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestClassifyErrors(t *testing.T) {
	cases := []struct {
		name      string
		exit      int
		stdout    []byte
		stderr    string
		class     string
		text      string // substring
		session   string
		retryable bool
		fatal     bool
	}{
		{name: "bad model fixture", exit: 1, stdout: fixture(t, "p-json-error-bad-model.json"), class: ClassModel, text: "claude-nonexistent-9", session: "7dbcc1d0-0f78-4560-b122-6156bb23458e", fatal: true},
		{name: "gateway 401 fixture", exit: 1, stdout: fixture(t, "p-json-error-gateway-401.json"), stderr: "⚠ claude.ai connectors are disabled", class: ClassAuth, text: "Invalid bearer token", session: "4c229c6d-38a4-4912-9685-bc43678a7a24", fatal: true},
		{name: "401 in stream", exit: 1, stdout: fixture(t, "p-stream-bare-init-tools.jsonl"), class: ClassAuth, text: "401", fatal: true},
		{name: "budget fixture", exit: 1, stdout: fixture(t, "p-json-error-max-budget.json"), class: ClassBudget, text: "Reached maximum budget", session: "b1d46d7f-494f-4af5-b717-507d4130d5e2"},
		{name: "403", exit: 1, stdout: resultJSON(t, map[string]any{"is_error": true, "api_error_status": 403, "terminal_reason": "api_error"}), class: ClassAuth, fatal: true},
		{name: "429", exit: 1, stdout: resultJSON(t, map[string]any{"is_error": true, "api_error_status": 429, "terminal_reason": "api_error", "result": "API Error: 429"}), class: ClassRate, retryable: true},
		{name: "529", exit: 1, stdout: resultJSON(t, map[string]any{"is_error": true, "api_error_status": 529, "terminal_reason": "api_error"}), class: ClassOverload, retryable: true},
		{name: "503 gateway", exit: 1, stdout: resultJSON(t, map[string]any{"is_error": true, "api_error_status": 503, "terminal_reason": "api_error"}), class: ClassOverload, retryable: true},
		{name: "400 extra inputs", exit: 1, stdout: resultJSON(t, map[string]any{"is_error": true, "api_error_status": 400, "terminal_reason": "api_error", "result": "Extra inputs are not permitted"}), class: ClassUnknown, text: "Extra inputs"},
		{name: "overload text without status", exit: 1, stdout: resultJSON(t, map[string]any{"is_error": true, "api_error_status": nil, "terminal_reason": "api_error", "result": "API Error: Overloaded"}), class: ClassOverload, retryable: true},
		{name: "budget terminal reason only", exit: 1, stdout: resultJSON(t, map[string]any{"is_error": true, "terminal_reason": "budget_exhausted", "result": nil}), class: ClassBudget},
		{name: "is_error with exit 0", exit: 0, stdout: resultJSON(t, map[string]any{"is_error": true}), class: ClassUnknown},
		{name: "other terminal reason", exit: 0, stdout: resultJSON(t, map[string]any{"terminal_reason": "max_turns"}), class: ClassUnknown},
		{name: "killed after result", exit: -1, stdout: resultJSON(t, nil), class: ClassCrash, text: "done"},
		{name: "model answer mentioning rate limit is not an error", exit: 0, stdout: resultJSON(t, map[string]any{"result": "I added a rate limit middleware"}), class: ClassOK},
		{name: "duplicate session id", exit: 1, stderr: "Error: Session ID 3e1bb18f-28e1-4309-99ae-dcc5803decb7 is already in use.\n", class: ClassCrash, text: "is already in use"},
		{name: "empty stdout exit 0", exit: 0, class: ClassCrash, text: "without a result"},
		{name: "stderr rate limit no json", exit: 1, stderr: "API Error: 429 Too Many Requests", class: ClassRate, retryable: true},
		{name: "stderr auth no json", exit: 1, stderr: "Failed to authenticate. API Error: 401", class: ClassAuth, fatal: true},
		{name: "garbage stdout", exit: 2, stdout: []byte("panic: boom\n{not json"), stderr: "segfault", class: ClassCrash, text: "segfault"},
		{name: "sayhi ok", exit: 0, stdout: fixture(t, "p-stream-json-sayhi.jsonl"), stderr: "⚠ claude.ai connectors are disabled", class: ClassOK},
		{name: "json ok", exit: 0, stdout: fixture(t, "p-json-resume-result.json"), class: ClassOK},
		{name: "background final json", exit: 0, stdout: fixture(t, "p-json-background-subagent-final.json"), class: ClassOK, text: "FINAL: Yes, 5 is prime"},
		{name: "acceptEdits ok", exit: 0, stdout: fixture(t, "p-perm-T-acceptEdits.json"), class: ClassOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := Classify(tc.exit, tc.stdout, tc.stderr)
			if r.Class != tc.class {
				t.Fatalf("class = %q, want %q (result %+v)", r.Class, tc.class, r)
			}
			if r.OK != (tc.class == ClassOK) {
				t.Errorf("OK = %v", r.OK)
			}
			if r.ExitCode != tc.exit {
				t.Errorf("ExitCode = %d", r.ExitCode)
			}
			if !strings.Contains(r.Text, tc.text) {
				t.Errorf("text = %q, want it to contain %q", r.Text, tc.text)
			}
			if tc.session != "" && r.SessionID != tc.session {
				t.Errorf("session = %q, want %q", r.SessionID, tc.session)
			}
			if r.Retryable() != tc.retryable {
				t.Errorf("Retryable = %v", r.Retryable())
			}
			if r.Fatal() != tc.fatal {
				t.Errorf("Fatal = %v", r.Fatal())
			}
			if tc.fatal && !strings.Contains(r.Hint(), "adhoc doctor --probe") {
				t.Errorf("hint = %q", r.Hint())
			}
		})
	}
}

func TestClassifyFields(t *testing.T) {
	r := Classify(1, fixture(t, "p-json-error-max-budget.json"), "")
	if r.CostUSD != 0.00510291 || r.Subtype != "error_max_budget_usd" || r.TerminalReason != "budget_exhausted" || !r.IsError || r.Results != 1 {
		t.Errorf("budget result = %+v", r)
	}
	r = Classify(1, fixture(t, "p-json-error-bad-model.json"), "")
	if r.APIErrorStatus != 404 {
		t.Errorf("api status = %d", r.APIErrorStatus)
	}

	// --json-schema puts the object in structured_output.
	r = Classify(0, fixture(t, "p-json-schema-result.json"), "")
	if !r.OK || r.Structured == nil {
		t.Fatalf("schema result = %+v", r)
	}
	var so struct {
		Tasks []struct{ ID, Role string } `json:"tasks"`
	}
	if err := json.Unmarshal(r.Structured, &so); err != nil || len(so.Tasks) != 3 || so.Tasks[0].Role != "implementer" {
		t.Errorf("structured = %s (%v)", r.Structured, err)
	}
	if _, err := ParsePlan(r.Structured); err != nil {
		t.Errorf("ParsePlan(structured): %v", err)
	}
	if r := Classify(0, resultJSON(t, map[string]any{"structured_output": nil}), ""); r.Structured != nil {
		t.Errorf("null structured_output = %s", r.Structured)
	}

	// --output-format json --verbose prints one array of all messages.
	arr := []byte(`[{"type":"system","subtype":"init","session_id":"arr"},` + string(resultJSON(t, map[string]any{"result": "one"})) + `,` + string(resultJSON(t, map[string]any{"result": "two", "session_id": "arr"})) + `]`)
	if a := Classify(0, arr, ""); !a.OK || a.Text != "two" || a.Results != 2 || a.SessionID != "arr" {
		t.Errorf("array = %+v", a)
	}

	// The journal stores Result as JSON; it must round-trip.
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var back Result
	if err := json.Unmarshal(b, &back); err != nil || !reflect.DeepEqual(back, r) {
		t.Errorf("round trip: %+v (%v), want %+v", back, err, r)
	}
}

func TestDenialsExtracted(t *testing.T) {
	r := Classify(0, fixture(t, "p-perm-T-default.json"), "")
	if r.OK || r.Class != ClassDenied {
		t.Fatalf("class = %q OK = %v, want denied", r.Class, r.OK)
	}
	want := []Denial{{Tool: "Bash", Input: "touch z.txt"}}
	if !reflect.DeepEqual(r.Denials, want) {
		t.Errorf("denials = %+v, want %+v", r.Denials, want)
	}
	if r.Text != "DENIED" || r.SessionID != "067854e0-bf18-4eff-aeb2-55a5e851c857" {
		t.Errorf("text/session = %q %q", r.Text, r.SessionID)
	}
	if !strings.Contains(r.Hint(), "approve") {
		t.Errorf("hint = %q", r.Hint())
	}

	// The same denial in stream-json form.
	r = Classify(0, fixture(t, "p-stream-permission-denied.jsonl"), "")
	if r.Class != ClassDenied || len(r.Denials) != 1 || r.Denials[0].Tool != "Bash" || !strings.Contains(r.Denials[0].Input, "touch") {
		t.Errorf("stream denial = %+v", r)
	}

	// Allowed by a rule: no denials, ok.
	if r := Classify(0, fixture(t, "p-perm-T-default-allowed-touch.json"), ""); r.Class != ClassOK || r.Denials != nil {
		t.Errorf("allowed = %+v", r)
	}

	// A hard error outranks denials, which are still reported.
	r = Classify(1, resultJSON(t, map[string]any{"is_error": true, "api_error_status": 429,
		"permission_denials": []any{map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "rm -rf x"}}}}), "")
	if r.Class != ClassRate || len(r.Denials) != 1 {
		t.Errorf("error+denial = %+v", r)
	}
}

func TestDenialInput(t *testing.T) {
	cases := map[string]string{
		`{"command":"touch z.txt","description":"x"}`: "touch z.txt",
		`{"file_path":"/repo/a.go","content":"..."}`:  "/repo/a.go",
		`{"url":"https://example.invalid"}`:           "https://example.invalid",
		`{ "subagent_type": "x",  "prompt": "p" }`:    `{"subagent_type":"x","prompt":"p"}`,
		`"plain"`: `"plain"`,
		``:        ``,
	}
	for in, want := range cases {
		if got := denialInput(json.RawMessage(in)); got != want {
			t.Errorf("denialInput(%s) = %q, want %q", in, got, want)
		}
	}
}

func TestWithExit(t *testing.T) {
	ok := Classify(0, resultJSON(t, nil), "")
	if !ok.OK {
		t.Fatalf("%+v", ok)
	}
	if r := ok.WithExit(1, "boom"); r.OK || r.Class != ClassCrash || r.ExitCode != 1 {
		t.Errorf("exit 1 = %+v", r)
	}
	if r := ok.WithExit(0, ""); !r.OK {
		t.Errorf("exit 0 = %+v", r)
	}
	none := Classify(0, nil, "")
	if r := none.WithExit(1, "Error: Session ID x is already in use."); r.Class != ClassCrash || !strings.Contains(r.Text, "already in use") {
		t.Errorf("no result = %+v", r)
	}
	long := strings.Repeat("é", maxErrText)
	if r := none.WithExit(1, long); len(r.Text) > maxErrText+len("…") || !strings.HasPrefix(r.Text, "…") {
		t.Errorf("long stderr not clipped: %d bytes", len(r.Text))
	}
}
