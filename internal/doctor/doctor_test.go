package doctor

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCheckIDs(t *testing.T) {
	want := []string{"os", "wsl.version", "wsl.idle", "wsl.systemd", "wsl.interop", "tmp", "tmux", "claude",
		"gateway.env", "locale", "terminal", "memory", "disk", "plugin",
		"ssh", "ssh.control", "hosts", "guard.inputs", "keys", "theme", "config", "trust", "leak", "probe", "probe.schema"}
	if !reflect.DeepEqual(CheckIDs, want) {
		t.Errorf("CheckIDs = %q", CheckIDs)
	}
}

func run(t *testing.T, env Env, probe bool) map[string]Check {
	t.Helper()
	checks := Run(context.Background(), env, probe)
	var ids []string
	for _, c := range checks {
		ids = append(ids, c.ID)
		if c.Title == "" || c.Status == "" {
			t.Errorf("incomplete check %+v", c)
		}
	}
	if !reflect.DeepEqual(ids, CheckIDs) {
		t.Errorf("ids %q, want %q", ids, CheckIDs)
	}
	return byID(checks)
}

func expect(t *testing.T, got map[string]Check, id string, level Level, substr string) {
	t.Helper()
	c := got[id]
	if c.Status != level || !strings.Contains(c.Detail+" "+c.Hint, substr) {
		t.Errorf("want %s=%s containing %q, got %s", id, level, substr, describe(c))
	}
}

func TestDoctorNonWSL(t *testing.T) {
	f := newFake(false)
	got := run(t, f.env(), false)
	for _, id := range []string{"wsl.version", "wsl.idle", "wsl.systemd", "wsl.interop"} {
		expect(t, got, id, LevelSkip, "not WSL")
	}
	expect(t, got, "os", LevelOK, "not WSL")
	expect(t, got, "probe", LevelSkip, "--probe")
	for _, c := range got {
		if c.Status == LevelWarn || c.Status == LevelFail {
			t.Errorf("healthy native machine: %s", describe(c))
		}
	}
	for _, call := range f.called() {
		if strings.HasPrefix(call, "wsl.exe") || strings.HasPrefix(call, "cmd.exe") || strings.HasPrefix(call, "wslpath") {
			t.Errorf("ran a Windows command off WSL: %q", call)
		}
	}
	if !slices.Contains(f.called(), "tmux -L adhoc-test-doctor -V") {
		t.Errorf("tmux not queried with -L: %q", f.called())
	}
}

func TestDoctorWSLHealthy(t *testing.T) {
	f := newFake(true)
	got := run(t, f.env(), false)
	expect(t, got, "os", LevelOK, "WSL2 · Ubuntu-24.04")
	expect(t, got, "wsl.version", LevelOK, "2.5.10.0")
	expect(t, got, "wsl.idle", LevelOK, "/mnt/c/Users/U/.wslconfig")
	expect(t, got, "wsl.systemd", LevelOK, "systemd")
	expect(t, got, "wsl.interop", LevelOK, "enabled")
	expect(t, got, "terminal", LevelOK, "Windows Terminal")
	for _, c := range got {
		if c.Status == LevelWarn || c.Status == LevelFail {
			t.Errorf("healthy WSL machine: %s", describe(c))
		}
	}
}

func TestDoctorWSLProblems(t *testing.T) {
	f := newFake(true)
	f.files["/mnt/c/Users/U/.wslconfig"] = "[general]\ninstanceIdleTimeout=15000\n"
	f.cmds["wsl.exe"] = func(context.Context, []string) ([]byte, error) { return utf16le("WSL version: 2.4.13.0\r\n"), nil }
	f.files["/proc/1/comm"] = "init\n"
	delete(f.vars, "WT_SESSION")
	got := run(t, f.env(), false)
	expect(t, got, "wsl.idle", LevelFail, "adhoc setup-wsl")
	expect(t, got, "wsl.idle", LevelFail, "15000")
	expect(t, got, "wsl.version", LevelWarn, "wsl --update")
	expect(t, got, "wsl.systemd", LevelWarn, "systemd=true")
	expect(t, got, "terminal", LevelWarn, "Windows Terminal")

	delete(f.files, "/mnt/c/Users/U/.wslconfig")
	got = run(t, f.env(), false)
	expect(t, got, "wsl.idle", LevelFail, "does not exist")

	// Interop off: no Windows command can run; checks degrade, never fail.
	delete(f.files, interopFile)
	f.files["/mnt/c/Users/U/.wslconfig"] = "[general]\ninstanceIdleTimeout=-1\n"
	got = run(t, f.env(), false)
	expect(t, got, "wsl.interop", LevelWarn, "interop is off")
	expect(t, got, "wsl.version", LevelSkip, "interop")
	expect(t, got, "wsl.idle", LevelOK, "/mnt/c/Users/U/.wslconfig") // found by the /mnt/c/Users scan
}

func TestDoctorCommandTimeout(t *testing.T) {
	f := newFake(true)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	// wsl.exe honours ctx; cmd.exe ignores it entirely.
	f.cmds["wsl.exe"] = func(ctx context.Context, _ []string) ([]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	f.cmds["cmd.exe"] = func(context.Context, []string) ([]byte, error) {
		<-release
		return nil, nil
	}
	start := time.Now()
	got := run(t, f.env(), false) // default 5 s timeout
	if took := time.Since(start); took > 6*time.Second {
		t.Errorf("doctor took %s with hung commands", took)
	}
	expect(t, got, "wsl.version", LevelWarn, "timed out")
	expect(t, got, "wsl.idle", LevelOK, "/mnt/c/Users/U/.wslconfig") // scan fallback after the cmd.exe timeout
}

func TestDoctorHungFileRead(t *testing.T) {
	f := newFake(false)
	env := f.env()
	env.Timeout = 100 * time.Millisecond
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	read := env.ReadFile
	env.ReadFile = func(name string) ([]byte, error) {
		if name == "/proc/meminfo" {
			<-release // e.g. a stuck filesystem: not cancellable
		}
		return read(name)
	}
	start := time.Now()
	got := run(t, env, false)
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("Run waited %s for a hung check", took)
	}
	expect(t, got, "memory", LevelWarn, "did not finish")
	expect(t, got, "tmux", LevelOK, "3.4")
}

func TestDoctorGatewayEnvNamesOnly(t *testing.T) {
	const token, url, key = "sk-secret-token-123", "https://gw.secret.example", "sk-settings-key-456"
	f := newFake(true)
	f.vars["ANTHROPIC_AUTH_TOKEN"] = token
	f.vars["ANTHROPIC_BASE_URL"] = url
	f.vars["CLAUDE_CODE_OAUTH_TOKEN"] = token
	f.files["/home/u/.claude/settings.json"] = `{"env":{"ANTHROPIC_BASE_URL":"` + url + `","ANTHROPIC_API_KEY":"` + key + `","ANTHROPIC_DEFAULT_HAIKU_MODEL":"corp-haiku"}}`
	f.cmds["claude"] = func(_ context.Context, args []string) ([]byte, error) {
		if args[0] == "--version" {
			return []byte("2.1.332 (Claude Code)\n"), nil
		}
		return fixture(t, "p-json-error-gateway-401.json"), &ExitError{Code: 1}
	}
	checks := Run(context.Background(), f.env(), true)
	b, _ := json.Marshal(checks)
	for _, secret := range []string{token, url, key, "gw.secret"} { // model ids such as corp-haiku may be shown
		if strings.Contains(string(b), secret) {
			t.Errorf("doctor output contains the value %q:\n%s", secret, b)
		}
	}
	got := byID(checks)
	expect(t, got, "gateway.env", LevelWarn, "shell only: ANTHROPIC_AUTH_TOKEN")
	expect(t, got, "gateway.env", LevelWarn, "ANTHROPIC_API_KEY, ANTHROPIC_BASE_URL, ANTHROPIC_DEFAULT_HAIKU_MODEL")
	expect(t, got, "probe", LevelFail, "auth")
	expect(t, got, "leak", LevelWarn, "CLAUDE_CODE_OAUTH_TOKEN")
}

func TestDoctorGatewayCases(t *testing.T) {
	f := newFake(false)
	expect(t, run(t, f.env(), false), "gateway.env", LevelOK, "no ANTHROPIC_")

	f.files["/home/u/.claude/settings.json"] = `{"env":{"ANTHROPIC_BASE_URL":"x","ANTHROPIC_AUTH_TOKEN":"y"}}`
	expect(t, run(t, f.env(), false), "gateway.env", LevelOK, "~/.claude/settings.json env: ANTHROPIC_AUTH_TOKEN, ANTHROPIC_BASE_URL")

	f.files["/home/u/.claude/settings.json"] = `{"env":{"ANTHROPIC_BASE_URL":"x"}}`
	expect(t, run(t, f.env(), false), "gateway.env", LevelWarn, "without ANTHROPIC_AUTH_TOKEN")

	f.files["/home/u/.claude/settings.json"] = `{"env":{"ANTHROPIC_BASE_URL":"x"},"apiKeyHelper":"/bin/key"}`
	expect(t, run(t, f.env(), false), "gateway.env", LevelOK, "ANTHROPIC_BASE_URL")

	f.files["/home/u/.claude/settings.json"] = `{not json`
	expect(t, run(t, f.env(), false), "gateway.env", LevelOK, "not valid JSON")
}

func TestDoctorLeak(t *testing.T) {
	f := newFake(false)
	f.vars["CLAUDE_CODE_PLUGIN_DIRS"] = "/h/data/plugin" // set by adhoc in its panes
	expect(t, run(t, f.env(), false), "leak", LevelOK, "no Claude Code")

	f.vars["CLAUDECODE"] = "1"
	f.vars["CLAUDE_CODE_ENTRYPOINT"] = "cli"
	expect(t, run(t, f.env(), false), "leak", LevelWarn, "CLAUDECODE, CLAUDE_CODE_ENTRYPOINT")

	delete(f.vars, "CLAUDECODE")
	delete(f.vars, "CLAUDE_CODE_ENTRYPOINT")
	// Gateway and model settings pass on their own (envx.ClaudeConfigNames).
	f.vars["CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS"] = "1"
	f.vars["CLAUDE_CODE_SUBAGENT_MODEL"] = "glm-5.3"
	f.vars["CLAUDE_CODE_MAX_CONTEXT_TOKENS"] = "128000"
	expect(t, run(t, f.env(), false), "leak", LevelOK, "no Claude Code")
	// Cloud keys in the shell for other tools (S3 and the like): no concern
	// while Bedrock is off.
	f.vars["AWS_ACCESS_KEY_ID"] = "AKIAEXAMPLE"
	f.vars["AWS_SECRET_ACCESS_KEY"] = "s3cr3t-value"
	f.vars["GOOGLE_APPLICATION_CREDENTIALS"] = "/h/gcp.json"
	expect(t, run(t, f.env(), false), "leak", LevelOK, "no Claude Code")
	f.vars["CLAUDE_CODE_USE_BEDROCK"] = "0"
	expect(t, run(t, f.env(), false), "leak", LevelOK, "no Claude Code")
	f.vars["CLAUDE_CODE_CORP_FEATURE"] = "1"
	c := run(t, f.env(), false)["leak"]
	expectCheck(t, c, LevelWarn, "not passed to sessions: CLAUDE_CODE_CORP_FEATURE",
		"put them in the \"env\" block of ~/.claude/settings.json, or list them in [env] passthrough of the adhoc config")
	// Bedrock on (environment): its AWS credentials are needed.
	f.vars["CLAUDE_CODE_USE_BEDROCK"] = "1"
	c = run(t, f.env(), false)["leak"]
	if c.Status != LevelWarn || c.Detail != "not passed to sessions: AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY, CLAUDE_CODE_CORP_FEATURE" ||
		!strings.Contains(c.Hint, "Bedrock/Vertex is switched on") {
		t.Errorf("bedrock on: %s", describe(c))
	}
	env := f.env()
	env.Config.Env.Passthrough = []string{"CLAUDE_CODE_CORP_FEATURE", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"}
	expect(t, run(t, env, false), "leak", LevelOK, "no Claude Code")
	// Vertex on in the settings env block: its credential is needed.
	delete(f.vars, "CLAUDE_CODE_USE_BEDROCK")
	delete(f.vars, "CLAUDE_CODE_CORP_FEATURE")
	f.files["/home/u/.claude/settings.json"] = `{"env":{"CLAUDE_CODE_USE_VERTEX":"1"}}`
	expect(t, run(t, f.env(), false), "leak", LevelWarn, "not passed to sessions: GOOGLE_APPLICATION_CREDENTIALS")
}

func TestDoctorToolVersions(t *testing.T) {
	f := newFake(false)
	f.cmds["tmux"] = func(context.Context, []string) ([]byte, error) { return []byte("tmux 3.2a\n"), nil }
	f.cmds["claude"] = func(context.Context, []string) ([]byte, error) { return []byte("2.0.1 (Claude Code)\n"), nil }
	got := run(t, f.env(), false)
	expect(t, got, "tmux", LevelFail, "too old")
	expect(t, got, "claude", LevelWarn, "older than 2.1.332")

	delete(f.cmds, "tmux")
	delete(f.cmds, "claude")
	got = run(t, f.env(), false)
	expect(t, got, "tmux", LevelFail, "apt-get install -y tmux")
	expect(t, got, "claude", LevelFail, "not found")

	f.cmds["tmux"] = func(context.Context, []string) ([]byte, error) { return []byte("tmux 3.5a\n"), nil }
	f.cmds["claude"] = func(context.Context, []string) ([]byte, error) {
		return nil, &ExitError{Code: 3, Stderr: []byte("boom")}
	}
	got = run(t, f.env(), false)
	expect(t, got, "tmux", LevelOK, "tested with 3.4")
	expect(t, got, "claude", LevelWarn, "boom")
}

func TestDoctorPluginTmpLocaleDisk(t *testing.T) {
	f := newFake(false)
	f.files["/h/data/plugin/.claude-plugin/plugin.json"] = `{"name":"adhoc","version":"v0.2.0"}`
	f.vars["LANG"] = "C"
	f.free = 100 << 20
	got := run(t, f.env(), false)
	expect(t, got, "plugin", LevelWarn, "installed v0.2.0, this binary is v0.3.0")
	expect(t, got, "locale", LevelWarn, "LANG is not a UTF-8 locale")
	expect(t, got, "disk", LevelWarn, "0.1 GB free")

	delete(f.files, "/h/data/plugin/bin/adhoc")
	expect(t, run(t, f.env(), false), "plugin", LevelWarn, "broken")
	delete(f.files, "/h/data/plugin/.claude-plugin/plugin.json")
	expect(t, run(t, f.env(), false), "plugin", LevelWarn, "not installed")

	env := f.env()
	env.Paths.StateDir = "/tmp/adhoc/state"
	expect(t, run(t, env, false), "tmp", LevelWarn, "lost at boot")
	f.vars["LC_ALL"] = "ko_KR.UTF-8"
	expect(t, run(t, f.env(), false), "locale", LevelOK, "UTF-8 locale (from LC_ALL)")
}

func TestDoctorTrustAndMemory(t *testing.T) {
	root := t.TempDir()
	trusted, untrusted := filepath.Join(root, "a"), filepath.Join(root, "b")
	for _, d := range []string{trusted, untrusted} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	claudeJSON := filepath.Join(root, ".claude.json")
	if err := os.WriteFile(claudeJSON, []byte(`{"projects":{"`+trusted+`":{"hasTrustDialogAccepted":true}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFake(false)
	f.dirs[trusted], f.dirs[untrusted] = true, true
	f.sess = []Session{
		{Name: "api", Cwd: trusted, Running: true},
		{Name: "web", Cwd: untrusted},
		{Name: "gone", Cwd: filepath.Join(root, "missing")},
	}
	f.files["/proc/meminfo"] = "MemTotal: 4000000 kB\nMemAvailable: 600000 kB\n"
	env := f.env()
	env.Paths.ClaudeJSON = claudeJSON
	got := run(t, env, false)
	expect(t, got, "trust", LevelWarn, "untrusted: web ("+untrusted+")")
	expect(t, got, "trust", LevelWarn, "missing: gone")
	if strings.Contains(got["trust"].Detail, "api") {
		t.Errorf("trusted session reported: %s", describe(got["trust"]))
	}
	expect(t, got, "memory", LevelWarn, "1 running, 2 stopped/suspended")

	f.sess = f.sess[:1]
	f.files["/proc/meminfo"] = meminfoText
	got = run(t, env, false)
	expect(t, got, "trust", LevelOK, "the session folder is trusted")
	expect(t, got, "memory", LevelOK, "room for ~28 more")

	env.Sessions = nil
	got = run(t, env, false)
	expect(t, got, "trust", LevelSkip, "unavailable")
	expect(t, got, "memory", LevelOK, "11.4 GB available")
}

func TestSummarize(t *testing.T) {
	s := Summarize([]Check{{Status: LevelOK}, {Status: LevelWarn}, {Status: LevelFail}, {Status: LevelSkip}, {Status: LevelOK}})
	if s != (Summary{OK: 2, Warn: 1, Fail: 1, Skip: 1}) {
		t.Errorf("%+v", s)
	}
}
