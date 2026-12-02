package doctor

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// schemaJSON builds an --output-format json result. structured is raw JSON
// ("" = no structured_output); cost nil = no total_cost_usd.
func schemaJSON(t *testing.T, structured string, models []string, cost *float64) []byte {
	t.Helper()
	m := map[string]any{"type": "result", "subtype": "success", "is_error": false, "result": "", "num_turns": 2}
	if structured != "" {
		m["structured_output"] = json.RawMessage(structured)
	}
	if models != nil {
		usage := map[string]any{}
		for _, name := range models {
			usage[name] = map[string]any{"inputTokens": 3, "outputTokens": 9}
		}
		m["modelUsage"] = usage
	}
	if cost != nil {
		m["total_cost_usd"] = *cost
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// schemaFake answers `claude --version`, the plain probe (the gateway
// workflow fixture) and the structured-output probe (out, err), and records
// the structured probe's arguments.
type schemaFake struct {
	mu   sync.Mutex
	args [][]string
}

func (s *schemaFake) install(t *testing.T, f *fakeEnv, out []byte, err error) {
	t.Helper()
	plain := fixture(t, "p-gw-workflow.jsonl")
	f.cmds["claude"] = func(_ context.Context, args []string) ([]byte, error) {
		switch {
		case args[0] == "--version":
			return []byte("2.1.332 (Claude Code)\n"), nil
		case slices.Contains(args, "--json-schema"):
			s.mu.Lock()
			s.args = append(s.args, args)
			s.mu.Unlock()
			return out, err
		}
		return plain, nil
	}
}

func (s *schemaFake) calls() [][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.args)
}

// schemaCheck runs doctor --probe with the structured probe answering
// (out, err) and returns check probe.schema.
func schemaCheck(t *testing.T, f *fakeEnv, out []byte, err error) Check {
	t.Helper()
	return schemaCheckFlow(t, f, "", out, err)
}

// schemaCheckFlow is schemaCheck with [flow] model set to model.
func schemaCheckFlow(t *testing.T, f *fakeEnv, model string, out []byte, err error) Check {
	t.Helper()
	var s schemaFake
	s.install(t, f, out, err)
	env := f.env()
	env.Config.Flow.Model = model
	return run(t, env, true)["probe.schema"]
}

func expectCheck(t *testing.T, c Check, level Level, detail, hint string) {
	t.Helper()
	if c.Status != level || c.Detail != detail || c.Hint != hint {
		t.Errorf("got %s\nwant %s (%s | %s)", describe(c), level, detail, hint)
	}
}

func TestSchemaProbeArgs(t *testing.T) {
	want := []string{"-p", "--output-format", "json", "--json-schema",
		`{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"],"additionalProperties":false}`,
		"--no-session-persistence", "--strict-mcp-config", "--setting-sources", "user",
		"--model", "haiku", "--", "Return ok set to true."}
	if got := SchemaProbeArgs("haiku"); !reflect.DeepEqual(got, want) {
		t.Errorf("SchemaProbeArgs(haiku) = %q", got)
	}
	// No model: no --model, as the flow sends when [flow] model is empty
	// (claude's default, which a gateway may serve as e.g. glm-5.3).
	noModel := slices.Concat(want[:9], want[11:])
	if got := SchemaProbeArgs(""); !reflect.DeepEqual(got, noModel) || slices.Contains(got, "--model") {
		t.Errorf("SchemaProbeArgs(\"\") = %q, want %q", got, noModel)
	}
	got := SchemaProbeArgs("corp-sonnet")
	if i := slices.Index(got, "--model"); i < 0 || got[i+1] != "corp-sonnet" {
		t.Errorf("configured model not passed: %q", got)
	}
	if got[len(got)-2] != "--" {
		t.Errorf("prompt not after --: %q", got)
	}
	var schema map[string]any
	if err := json.Unmarshal([]byte(SchemaProbeSchema), &schema); err != nil {
		t.Errorf("schema is not JSON: %v", err)
	}

	// Through Run: [flow] model, else no --model; never the profile's
	// model.
	ok := schemaJSON(t, `{"ok":true}`, []string{"claude-haiku-4-5"}, ptr(0.0004))
	for _, c := range []struct{ flow, want string }{{"", ""}, {"sonnet", "sonnet"}, {"glm-5.3", "glm-5.3"}} {
		f := newFake(false)
		var s schemaFake
		s.install(t, f, ok, nil)
		env := f.env()
		env.Config.Flow.Model = c.flow
		prof := env.Config.Profiles["default"]
		prof.Model = "opus"
		env.Config.Profiles["default"] = prof
		run(t, env, true)
		calls := s.calls()
		if len(calls) != 1 || !reflect.DeepEqual(calls[0], SchemaProbeArgs(c.want)) {
			t.Errorf("[flow] model %q: calls %q, want %q", c.flow, calls, SchemaProbeArgs(c.want))
		}
	}
}

func TestSchemaProbePass(t *testing.T) {
	f := newFake(false)
	c := schemaCheck(t, f, schemaJSON(t, `{"ok":true}`, []string{"claude-haiku-4-5-20251001"}, ptr(0.0004)), nil)
	expectCheck(t, c, LevelOK, "structured output OK; requested claude's default, served claude-haiku-4-5-20251001; cost reported", "")
	// ok=false still proves the schema reached the model.
	c = schemaCheck(t, f, schemaJSON(t, `{"ok":false}`, []string{"claude-haiku-4-5"}, ptr(0.0004)), nil)
	if c.Status != LevelOK {
		t.Errorf("ok=false: %s", describe(c))
	}
	// stream-json-style output (one event per line) parses too.
	line := `{"type":"result","subtype":"success","is_error":false,"structured_output":{"ok":true},"modelUsage":{"claude-haiku-4-5":{}},"total_cost_usd":0.001}`
	c = schemaCheck(t, f, []byte(`{"type":"system","subtype":"init","tools":[]}`+"\n"+line+"\n"), nil)
	if c.Status != LevelOK {
		t.Errorf("stream output: %s", describe(c))
	}
	// The JSON array --output-format json prints under --verbose (the flow
	// planner's parser accepts it too).
	c = schemaCheck(t, f, []byte(`[{"type":"system","subtype":"init","tools":[]},`+line+`]`), nil)
	if c.Status != LevelOK {
		t.Errorf("array output: %s", describe(c))
	}
}

func TestSchemaProbeNoStructuredOutput(t *testing.T) {
	const detail = "no structured_output in the result (requested claude's default)"
	const hint = "the flow planner and reviewer call claude -p --json-schema; the gateway must pass the tool schema through (structured output), or flows cannot plan or review"
	cost := ptr(0.0004)
	for name, out := range map[string][]byte{
		"absent":     schemaJSON(t, "", []string{"claude-haiku-4-5"}, cost),
		"null":       schemaJSON(t, "null", []string{"claude-haiku-4-5"}, cost),
		"wrong type": schemaJSON(t, `{"ok":"yes"}`, []string{"claude-haiku-4-5"}, cost),
		"no ok":      schemaJSON(t, `{"done":true}`, []string{"claude-haiku-4-5"}, cost),
		"string":     schemaJSON(t, `"{\"ok\":true}"`, []string{"claude-haiku-4-5"}, cost),
		"array":      schemaJSON(t, `[true]`, []string{"claude-haiku-4-5"}, cost),
	} {
		c := schemaCheck(t, newFake(false), out, nil)
		if c.Status != LevelFail || c.Detail != detail || c.Hint != hint {
			t.Errorf("%s: %s", name, describe(c))
		}
	}
	// claude gave up on the schema: the same failure, with claude's reason.
	retries := `{"type":"result","subtype":"error_max_structured_output_retries","is_error":true,"errors":["Failed to provide valid structured output after 5 attempts"],"total_cost_usd":0.01}`
	c := schemaCheck(t, newFake(false), []byte(retries), &ExitError{Code: 1})
	expectCheck(t, c, LevelFail, detail+"; claude: error_max_structured_output_retries", hint)

	// A real planner result (another schema) parses: models and cost are
	// read, its structured_output has no boolean ok.
	res := schemaProbeWith(context.Background(), func(context.Context, string, ...string) ([]byte, error) {
		return fixture(t, "p-json-schema-result.json"), nil
	}, "claude", "", nil, nil, 0)
	if !res.OK || res.Structured || !reflect.DeepEqual(res.Models, []string{"claude-haiku-5-5"}) ||
		!res.CostReported || res.CostUSD != 0.0073834 || res.Requested != "" {
		t.Errorf("planner fixture: %+v", res)
	}
}

func TestSchemaProbeZeroCost(t *testing.T) {
	const detail = "structured output OK; requested claude's default, served claude-haiku-4-5"
	const hint = "gateway reports no cost: a flow's USD budget is not enforced (flow show says 'USD budget not enforced'); use --budget-tokens / [flow] budget_tokens"
	for name, cost := range map[string]*float64{"zero": ptr(0.0), "absent": nil} {
		c := schemaCheck(t, newFake(false), schemaJSON(t, `{"ok":true}`, []string{"claude-haiku-4-5"}, cost), nil)
		if c.Status != LevelWarn || c.Detail != detail || c.Hint != hint {
			t.Errorf("%s: %s", name, describe(c))
		}
	}
}

func TestSchemaProbeModelMismatch(t *testing.T) {
	f := newFake(false)
	c := schemaCheckFlow(t, f, "haiku", schemaJSON(t, `{"ok":true}`, []string{"gpt-4o"}, ptr(0.002)), nil)
	expectCheck(t, c, LevelWarn, "structured output OK; requested haiku, served gpt-4o",
		"the gateway serves gpt-4o for haiku; set [flow] model to a model id it serves if that is not intended")

	// Zero cost and a remapped model: both hints.
	c = schemaCheckFlow(t, f, "haiku", schemaJSON(t, `{"ok":true}`, []string{"gpt-4o"}, nil), nil)
	if c.Status != LevelWarn || !strings.Contains(c.Hint, "USD budget is not enforced") || !strings.Contains(c.Hint, "serves gpt-4o for haiku") {
		t.Errorf("zero cost and remapped: %s", describe(c))
	}

	// The alias appears in the served id (case-insensitive): no warning.
	c = schemaCheckFlow(t, f, "haiku", schemaJSON(t, `{"ok":true}`, []string{"us.anthropic.Claude-Haiku-4-5-v1:0"}, ptr(0.002)), nil)
	if c.Status != LevelOK {
		t.Errorf("alias in served id: %s", describe(c))
	}

	// No --model (claude's default): whatever the gateway serves is no
	// surprise.
	c = schemaCheck(t, f, schemaJSON(t, `{"ok":true}`, []string{"gpt-4o"}, ptr(0.002)), nil)
	expectCheck(t, c, LevelOK, "structured output OK; requested claude's default, served gpt-4o; cost reported", "")

	// A full model id in [flow] model is not an alias: nothing to compare.
	var s schemaFake
	s.install(t, f, schemaJSON(t, `{"ok":true}`, []string{"gpt-4o"}, ptr(0.002)), nil)
	env := f.env()
	env.Config.Flow.Model = "corp-model-7"
	c = run(t, env, true)["probe.schema"]
	expectCheck(t, c, LevelOK, "structured output OK; requested corp-model-7, served gpt-4o; cost reported", "")

	// A mapping the user configured (ANTHROPIC_DEFAULT_HAIKU_MODEL) is
	// shown with the variable's name (a model id is no secret) and is not a
	// surprise.
	f = newFake(false)
	f.files["/home/u/.claude/settings.json"] = `{"env":{"ANTHROPIC_BASE_URL":"https://gw.example","ANTHROPIC_DEFAULT_HAIKU_MODEL":"corp-fast-1"}}`
	c = schemaCheckFlow(t, f, "haiku", schemaJSON(t, `{"ok":true}`, []string{"corp-fast-1"}, ptr(0.002)), nil)
	expectCheck(t, c, LevelOK, "structured output OK; requested haiku, served corp-fast-1 ($ANTHROPIC_DEFAULT_HAIKU_MODEL); cost reported", "")

	// A gateway model such as glm-5.3 in ANTHROPIC_MODEL (environment) or
	// ANTHROPIC_DEFAULT_MODEL: shown as it is, never masked as "***".
	f = newFake(false)
	f.vars["ANTHROPIC_BASE_URL"] = "https://gw.example"
	f.vars["ANTHROPIC_AUTH_TOKEN"] = "gw-token-123456"
	f.vars["ANTHROPIC_MODEL"] = "glm-5.3"
	c = schemaCheck(t, f, schemaJSON(t, `{"ok":true}`, []string{"glm-5.3"}, ptr(0.002)), nil)
	expectCheck(t, c, LevelOK, "structured output OK; requested claude's default, served glm-5.3 ($ANTHROPIC_MODEL); cost reported", "")
	c = schemaCheckFlow(t, f, "glm-5.3", schemaJSON(t, `{"ok":true}`, []string{"glm-5.3"}, ptr(0.002)), nil)
	// --model set it: no variable is credited, even one holding the same id.
	expectCheck(t, c, LevelOK, "structured output OK; requested glm-5.3, served glm-5.3; cost reported", "")
	f = newFake(false)
	f.files["/home/u/.claude/settings.json"] = `{"env":{"ANTHROPIC_DEFAULT_MODEL":"glm-5.3","ANTHROPIC_DEFAULT_SONNET_MODEL":"glm-5.3"}}`
	c = schemaCheckFlow(t, f, "sonnet", schemaJSON(t, `{"ok":true}`, []string{"glm-5.3"}, ptr(0.002)), nil)
	expectCheck(t, c, LevelOK, "structured output OK; requested sonnet, served glm-5.3 ($ANTHROPIC_DEFAULT_SONNET_MODEL); cost reported", "")

	// Many served models are capped; names are sanitized.
	models := []string{"m-a", "m-b", "m-c", "m-d", "m-e", "z-\x1b[31mf"}
	c = schemaCheck(t, newFake(false), schemaJSON(t, `{"ok":true}`, models, ptr(0.002)), nil)
	if !strings.Contains(c.Detail, "served m-a, m-b, m-c, m-d (+2 more)") || strings.Contains(c.Detail+c.Hint, "\x1b") {
		t.Errorf("many models: %s", describe(c))
	}
}

func TestSchemaProbeErrorClasses(t *testing.T) {
	cases := []struct {
		name, stdout string
		class, hint  string
	}{
		{"401", `{"type":"result","is_error":true,"api_error_status":401,"result":"Invalid bearer token"}`, ProbeAuth, probeHints[ProbeAuth]},
		{"404", `{"type":"result","is_error":true,"api_error_status":404,"result":"model: haiku not found. Run --model to pick a different model."}`, ProbeModel,
			`claude's default model was rejected (with [flow] model empty, flows send no --model either): set [flow] model in the adhoc config.toml to a model id the API serves (e.g. "glm-5.3")`},
		{"429", `{"type":"result","is_error":true,"api_error_status":429,"result":"Rate limited"}`, ProbeRate, probeHints[ProbeRate]},
		{"beta", `{"type":"result","is_error":true,"api_error_status":400,"result":"API Error: 400 context_management: Extra inputs are not permitted"}`, ProbeBeta, probeHints[ProbeBeta]},
	}
	for _, c := range cases {
		got := schemaCheck(t, newFake(false), []byte(c.stdout), &ExitError{Code: 1})
		if got.Status != LevelFail || !strings.HasPrefix(got.Detail, c.class+": ") || got.Hint != c.hint {
			t.Errorf("%s: %s", c.name, describe(got))
		}
		if strings.Contains(got.Detail, "Run --model") {
			t.Errorf("%s: claude's flag advice kept: %s", c.name, describe(got))
		}
	}
	// A model from [flow] model behind a gateway: the hint names both fixes.
	f := newFake(false)
	f.vars["ANTHROPIC_BASE_URL"] = "https://gw.example"
	var s schemaFake
	s.install(t, f, []byte(cases[1].stdout), &ExitError{Code: 1})
	env := f.env()
	env.Config.Flow.Model = "corp-x"
	got := run(t, env, true)["probe.schema"]
	// corp-x is no alias: nothing to map, check the id instead.
	if !strings.Contains(got.Hint, `[flow] model "corp-x" is unknown`) || strings.Contains(got.Hint, "ANTHROPIC_DEFAULT_") ||
		!strings.Contains(got.Hint, "gateway's model list") {
		t.Errorf("flow model behind a gateway: %s", describe(got))
	}
	env.Config.Flow.Model = "Haiku"
	got = run(t, env, true)["probe.schema"]
	if !strings.Contains(got.Hint, "ANTHROPIC_DEFAULT_HAIKU_MODEL") || strings.Contains(got.Hint, "gateway's model list") {
		t.Errorf("alias flow model behind a gateway: %s", describe(got))
	}
	// Unknown errors point at the command to run by hand.
	got = schemaCheck(t, newFake(false), []byte("garbage"), &ExitError{Code: 1})
	if got.Status != LevelFail || !strings.HasPrefix(got.Detail, ProbeUnknown+": ") || !strings.Contains(got.Hint, "--json-schema '"+SchemaProbeSchema+"'") {
		t.Errorf("unknown: %s", describe(got))
	}
}

func TestSchemaProbeTimeout(t *testing.T) {
	hang := func(ctx context.Context, _ string, _ ...string) ([]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	res := schemaProbeWith(context.Background(), hang, "claude", "", nil, nil, 50*time.Millisecond)
	if res.OK || res.ErrorClass != ProbeNetwork || !strings.HasPrefix(res.Detail, "no answer within ") {
		t.Errorf("timeout: %+v", res)
	}
	c := schemaProbeCheck(res, false, false)
	if c.Status != LevelFail || !strings.HasPrefix(c.Detail, "network: no answer within ") || c.Hint != probeHints[ProbeNetwork] {
		t.Errorf("timeout check: %s", describe(c))
	}
	// An exec that ignores ctx is abandoned at the deadline too.
	block := make(chan struct{})
	defer close(block)
	stuck := func(context.Context, string, ...string) ([]byte, error) { <-block; return nil, nil }
	res = schemaProbeWith(context.Background(), stuck, "claude", "", nil, nil, 50*time.Millisecond)
	if res.ErrorClass != ProbeNetwork {
		t.Errorf("stuck exec: %+v", res)
	}
	// A missing binary says so.
	f := newFake(false)
	delete(f.cmds, "claude")
	res = schemaProbeWith(context.Background(), f.env().Exec, "claude", "", nil, nil, time.Second)
	if res.OK || !strings.Contains(res.Detail, "claude not found") {
		t.Errorf("missing: %+v", res)
	}
}

func TestSchemaProbeRedactsSecrets(t *testing.T) {
	const token = "sk-ant-SECRET-VALUE-123"
	const settingsKey = "gw-settings-key-4567"
	f := newFake(false)
	f.vars["ANTHROPIC_AUTH_TOKEN"] = token
	f.files["/home/u/.claude/settings.json"] = `{"env":{"ANTHROPIC_API_KEY":"` + settingsKey + `","ANTHROPIC_BASE_URL":"https://gw.example"}}`
	outputs := [][]byte{
		[]byte(`{"type":"result","is_error":true,"api_error_status":401,"result":"invalid token ` + token + `"}`),
		[]byte(`{"type":"result","is_error":true,"api_error_status":401,"result":"rejected key ` + settingsKey + `"}`),
		// A gateway echoing a credential as a "model" name.
		schemaJSON(t, `{"ok":true}`, []string{"model-" + token}, nil),
	}
	for _, out := range outputs {
		c := schemaCheck(t, f, out, &ExitError{Code: 1, Stderr: []byte("Authorization: Bearer abcdefghijklmnop")})
		text := c.Detail + " " + c.Hint
		for _, secret := range []string{token, settingsKey, "abcdefghijklmnop"} {
			if strings.Contains(text, secret) {
				t.Errorf("structured probe leaks %q: %s", secret, describe(c))
			}
		}
		if !strings.Contains(text, "***") {
			t.Errorf("nothing masked in %s", describe(c))
		}
	}
}

func TestSchemaProbeSkippedWithoutFlag(t *testing.T) {
	f := newFake(false)
	var s schemaFake
	s.install(t, f, nil, nil)
	got := run(t, f.env(), false)
	expect(t, got, "probe.schema", LevelSkip, "--probe")
	if calls := s.calls(); len(calls) != 0 {
		t.Errorf("structured probe ran without --probe: %q", calls)
	}
}

// TestDoctorProbeKeepsWorkflowCheck: the plain probe (Agent/Workflow) is
// unchanged next to the new structured-output probe.
func TestDoctorProbeKeepsWorkflowCheck(t *testing.T) {
	f := newFake(false)
	var s schemaFake
	s.install(t, f, schemaJSON(t, `{"ok":true}`, []string{"claude-haiku-5-5"}, ptr(0.0004)), nil)
	env := f.env()
	prof := env.Config.Profiles["default"]
	prof.Model = "haiku"
	env.Config.Profiles["default"] = prof
	got := run(t, env, true)
	expectCheck(t, got["probe"], LevelOK, "replied via claude-haiku-5-5; Agent yes, Workflow yes; served by Anthropic: no (gateway)", "")
	expectCheck(t, got["probe.schema"], LevelOK, "structured output OK; requested claude's default, served claude-haiku-5-5; cost reported", "")
	if got["probe.schema"].Title != "Structured output probe" {
		t.Errorf("title %q", got["probe.schema"].Title)
	}
}
