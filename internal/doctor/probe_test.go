package doctor

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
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

func TestProbeClassifiesFixtures(t *testing.T) {
	exit1 := &ExitError{Code: 1}
	cases := []struct {
		file          string
		err           error
		ok            bool
		class         string
		agent, wf     bool
		served        *bool
		status        int
		detailContain string
	}{
		{file: "p-json-error-bad-model.json", err: exit1, class: ProbeModel, status: 404, detailContain: "claude-nonexistent-9"},
		{file: "p-json-error-gateway-401.json", err: exit1, class: ProbeAuth, status: 401, detailContain: "Invalid bearer token"},
		{file: "p-json-error-max-budget.json", err: exit1, class: ProbeBudget, detailContain: "Reached maximum budget"},
		{file: "p-stream-json-sayhi.jsonl", ok: true, agent: true, wf: true, served: ptr(true)},
		// Background workflow: two result events; the last one decides.
		{file: "p-gw-workflow.jsonl", ok: true, agent: true, wf: true, served: ptr(false)},
		{file: "p-gw-subagent.jsonl", ok: true, agent: true, wf: true, served: ptr(false)},
		// --bare: no Agent tool, and the stream ends in a 401.
		{file: "p-stream-bare-init-tools.jsonl", err: exit1, class: ProbeAuth, status: 401, served: ptr(false)},
		// A denied tool does not fail a -p run.
		{file: "p-stream-permission-denied.jsonl", ok: true, agent: true, wf: true, served: ptr(true)},
	}
	for _, c := range cases {
		res := parseProbe(fixture(t, c.file), nil, c.err)
		if res.OK != c.ok || res.ErrorClass != c.class || res.APIStatus != c.status {
			t.Errorf("%s: ok=%v class=%q status=%d (detail %q)", c.file, res.OK, res.ErrorClass, res.APIStatus, res.Detail)
		}
		if c.ok && (res.HasAgent != c.agent || res.HasWorkflow != c.wf || res.Model != "claude-haiku-5-5") {
			t.Errorf("%s: agent=%v workflow=%v model=%q", c.file, res.HasAgent, res.HasWorkflow, res.Model)
		}
		if c.served != nil && (res.ServedByAnthropic == nil || *res.ServedByAnthropic != *c.served) {
			t.Errorf("%s: servedByAnthropic=%v", c.file, res.ServedByAnthropic)
		}
		if c.detailContain != "" && !strings.Contains(res.Detail, c.detailContain) {
			t.Errorf("%s: detail %q", c.file, res.Detail)
		}
	}
}

func TestProbeClassifiesStderrAndStatus(t *testing.T) {
	cases := []struct {
		stdout, stderr string
		class          string
	}{
		{"", "Error: connect ECONNREFUSED 127.0.0.1:8443\n", ProbeNetwork},
		{"", "API Error: unable to get local issuer certificate", ProbeNetwork},
		{"", "Error: Session ID 3e1bb18f is already in use.\n", ProbeUnknown},
		{`{"type":"result","is_error":true,"api_error_status":529,"result":"Overloaded"}`, "", ProbeRate},
		{`{"type":"result","is_error":true,"api_error_status":429,"result":"Rate limited"}`, "", ProbeRate},
		{`{"type":"result","is_error":true,"api_error_status":400,"result":"API Error: 400 context_management: Extra inputs are not permitted"}`, "", ProbeBeta},
		{`{"type":"result","is_error":true,"terminal_reason":"api_error","result":"API Error: Connection error."}`, "", ProbeNetwork},
		{`{"type":"result","is_error":true,"api_error_status":500,"result":"Internal"}`, "", ProbeUnknown},
		{"not json at all", "", ProbeUnknown},
	}
	for _, c := range cases {
		res := parseProbe([]byte(c.stdout), []byte(c.stderr), &ExitError{Code: 1, Stderr: []byte(c.stderr)})
		if res.OK || res.ErrorClass != c.class || res.Detail == "" {
			t.Errorf("%q/%q: ok=%v class=%q detail=%q, want %q", c.stdout, c.stderr, res.OK, res.ErrorClass, res.Detail, c.class)
		}
	}
	// A successful result with a non-zero exit is not OK.
	res := parseProbe([]byte(`{"type":"result","is_error":false,"result":"OK"}`), nil, &ExitError{Code: 2})
	if res.OK || res.ErrorClass != ProbeUnknown {
		t.Errorf("exit 2 accepted: %+v", res)
	}
}

func TestProbeArgs(t *testing.T) {
	// --setting-sources user: no project settings (or their hooks) load
	// from wherever doctor runs.
	want := []string{"-p", "--output-format", "stream-json", "--verbose", "--no-session-persistence",
		"--strict-mcp-config", "--setting-sources", "user", "--model", "haiku", "--", "Reply with OK"}
	if got := ProbeArgs("haiku"); !reflect.DeepEqual(got, want) {
		t.Errorf("got %q", got)
	}
	if got := ProbeArgs(""); slices.Contains(got, "--model") {
		t.Errorf("empty model passed: %q", got)
	}
}

func TestProbeTimeoutAndMissingBinary(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	hang := func(ctx context.Context, _ string, _ ...string) ([]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	res := probeWith(ctx, hang, "claude", "", nil)
	if res.OK || res.ErrorClass != ProbeNetwork || !strings.Contains(res.Detail, "no answer") {
		t.Errorf("timeout: %+v", res)
	}
	f := newFake(false)
	delete(f.cmds, "claude")
	res = probeWith(context.Background(), f.env().Exec, "claude", "", nil)
	if res.OK || !strings.Contains(res.Detail, "not found") {
		t.Errorf("missing: %+v", res)
	}
}

func TestProbeCheckThroughRun(t *testing.T) {
	f := newFake(false)
	var gotArgs []string
	f.cmds["claude"] = func(_ context.Context, args []string) ([]byte, error) {
		if args[0] == "--version" {
			return []byte("2.1.332 (Claude Code)\n"), nil
		}
		if slices.Contains(args, "--json-schema") {
			// The structured-output probe runs concurrently; it has its
			// own tests (schemaprobe_test.go).
			return nil, &ExitError{Code: 1}
		}
		gotArgs = args
		return fixture(t, "p-gw-workflow.jsonl"), nil
	}
	env := f.env()
	prof := env.Config.Profiles["default"]
	prof.Model = "haiku"
	env.Config.Profiles["default"] = prof
	got := run(t, env, true)
	expect(t, got, "probe", LevelOK, "replied via claude-haiku-5-5; Agent yes, Workflow yes; served by Anthropic: no (gateway)")
	if !reflect.DeepEqual(gotArgs, ProbeArgs("haiku")) {
		t.Errorf("probe args %q", gotArgs)
	}

	f.cmds["claude"] = func(_ context.Context, args []string) ([]byte, error) {
		if args[0] == "--version" {
			return []byte("2.1.332 (Claude Code)\n"), nil
		}
		return fixture(t, "p-json-error-bad-model.json"), &ExitError{Code: 1}
	}
	// Without a gateway the hint names the profile and its model, and
	// claude's own "Run --model" advice is dropped.
	env = f.env()
	env.Config.Profiles["default"] = prof
	got = run(t, env, true)
	expect(t, got, "probe", LevelFail, "claude-nonexistent-9")
	if c := got["probe"]; !strings.Contains(c.Hint, `profile "default" sets model "haiku"`) || strings.Contains(c.Hint, "ANTHROPIC_DEFAULT_") ||
		strings.Contains(c.Detail, "Run --model") {
		t.Errorf("model error without a gateway: %s", describe(c))
	}
	// With a gateway it also points at the gateway's model names.
	f.vars["ANTHROPIC_BASE_URL"] = "https://gw.example"
	env = f.env()
	env.Config.Profiles["default"] = prof
	got = run(t, env, true)
	if c := got["probe"]; !strings.Contains(c.Hint, "[profiles.default] model") || !strings.Contains(c.Hint, "ANTHROPIC_DEFAULT_") {
		t.Errorf("model error behind a gateway: %s", describe(c))
	}
}

// TestProbeDetailRedactsSecrets: claude's or the gateway's error text never
// reaches doctor's output with a credential in it.
func TestProbeDetailRedactsSecrets(t *testing.T) {
	const token = "sk-ant-SECRET-VALUE-123"
	const settingsKey = "gw-settings-key-4567"
	f := newFake(false)
	f.vars["ANTHROPIC_AUTH_TOKEN"] = token
	f.files["/h/claude/settings.json"] = `{"env":{"ANTHROPIC_API_KEY":"` + settingsKey + `","ANTHROPIC_BASE_URL":"https://gw.example"}}`
	outputs := []struct {
		stdout, stderr string
	}{
		{stdout: `{"type":"result","is_error":true,"api_error_status":401,"result":"API Error: 401 {\"error\":\"invalid token ` + token + `\"}"}`},
		{stdout: `{"type":"result","is_error":true,"api_error_status":401,"result":"rejected key ` + settingsKey + `"}`},
		{stderr: "connect ECONNREFUSED https://user:hunter2pass@proxy.corp:8080"},
		{stderr: "401 Authorization: Bearer abcdefghijklmnop rejected"},
		{stderr: `gateway said {"api_key": "zzzzzzzzzzzz"}`},
	}
	for _, o := range outputs {
		f.cmds["claude"] = func(_ context.Context, args []string) ([]byte, error) {
			if args[0] == "--version" {
				return []byte("2.1.332 (Claude Code)\n"), nil
			}
			return []byte(o.stdout), &ExitError{Code: 1, Stderr: []byte(o.stderr)}
		}
		env := f.env()
		env.Paths.ClaudeHome = "/h/claude"
		c := run(t, env, true)["probe"]
		text := c.Detail + " " + c.Hint
		for _, secret := range []string{token, settingsKey, "hunter2pass", "abcdefghijklmnop", "zzzzzzzzzzzz"} {
			if strings.Contains(text, secret) {
				t.Errorf("probe output leaks %q: %s", secret, describe(c))
			}
		}
		if !strings.Contains(c.Detail, "***") {
			t.Errorf("nothing masked in %s", describe(c))
		}
	}
}

func TestRedact(t *testing.T) {
	secrets := SecretValues([]string{"ANTHROPIC_AUTH_TOKEN=tok-123456", "MY_API_KEY=k", "HOME=/home/u", "HTTPS_PROXY=http://u:p@px:1"},
		map[string]string{"GW_SECRET": "settings-secret"})
	for _, s := range secrets {
		if s == "/home/u" || s == "k" {
			t.Errorf("SecretValues kept %q", s)
		}
	}
	for in, want := range map[string]string{
		"bad tok-123456 here":              "bad *** here",
		"via http://u:p@px:1 failed":       "via *** failed",
		"https://bob:pw@h/x":               "https://***@h/x",
		"x settings-secret y":              "x *** y",
		"Bearer abcdefgh1234":              "Bearer ***",
		"sk-ant-api03-abcdef":              "sk-***",
		"token=abcd1234&x=1":               "token=***&x=1",
		"plain /home/u/work message":       "plain /home/u/work message",
		`{"password": "p4ssw0rd!"} denied`: `{"password": "***"} denied`,
	} {
		if got := Redact(in, secrets); got != want {
			t.Errorf("Redact(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestProbeExecUsesSessionEnv(t *testing.T) {
	env := Env{Environ: func() []string {
		return []string{"PATH=" + os.Getenv("PATH"), "CLAUDECODE=1", "CLAUDE_CODE_SESSION_ID=parent", "ANTHROPIC_BASE_URL=http://gw", "FOO=bar"}
	}}.Fill()
	out, err := env.ProbeExec(context.Background(), "env")
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Fields(string(out))
	for _, want := range []string{"ANTHROPIC_BASE_URL=http://gw", "PATH=" + os.Getenv("PATH")} {
		if !slices.Contains(got, want) {
			t.Errorf("probe env lacks %q: %q", want, got)
		}
	}
	for _, kv := range got {
		if strings.HasPrefix(kv, "CLAUDECODE=") || strings.HasPrefix(kv, "CLAUDE_CODE_") || strings.HasPrefix(kv, "FOO=") {
			t.Errorf("probe env leaks %q", kv)
		}
	}
	// The probe runs in adhoc's state dir, never the caller's folder (whose
	// project settings and hooks must not load).
	state := t.TempDir()
	env = Env{Environ: func() []string { return []string{"PATH=" + os.Getenv("PATH")} }}
	env.Paths.StateDir = state
	env = env.Fill()
	out, err = env.ProbeExec(context.Background(), "pwd")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(out)); got != state {
		t.Errorf("probe ran in %q, want the state dir %q", got, state)
	}
	// An injected Exec (tests) is used for the probe too.
	called := false
	env = Env{Exec: func(context.Context, string, ...string) ([]byte, error) { called = true; return nil, nil }}.Fill()
	env.ProbeExec(context.Background(), "x")
	if !called {
		t.Error("ProbeExec did not default to the injected Exec")
	}
}

func ptr[T any](v T) *T { return &v }

// TestExitErrorDecodesWindowsStderr: wsl.exe and other Windows tools write
// UTF-16LE; their errors read as text, without NUL or control bytes.
func TestExitErrorDecodesWindowsStderr(t *testing.T) {
	e := &ExitError{Code: 1, Stderr: utf16le("WSL error: no distro\r\nmore\r\n")}
	if got := e.Error(); got != "exit status 1: WSL error: no distro" {
		t.Errorf("Error() = %q", got)
	}
	e = &ExitError{Code: 2, Stderr: []byte("bad\x1b[31m thing\x00")}
	if got := e.Error(); strings.ContainsAny(got, "\x00\x1b") {
		t.Errorf("Error() keeps control bytes: %q", got)
	}
}
