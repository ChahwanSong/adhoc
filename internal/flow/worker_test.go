package flow

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/store"
)

func touch(t *testing.T, p string) { t.Helper(); writeTestFile(t, p, "") }

func writeTestFile(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestWorkerArgs(t *testing.T) {
	s := workerSpec{SessionID: "u1", Brief: "--help me"}
	got := workerArgs(s, "acceptEdits", []string{"Bash(go test *)", "Read"}, []string{"Bash"}, []string{"--strict-mcp-config"}, "haiku")
	want := []string{"-p", "--output-format", "stream-json", "--verbose", "--include-hook-events",
		"--session-id", "u1", "--permission-mode", "acceptEdits", "--permission-prompts", "none",
		"--setting-sources", "user", "--strict-mcp-config",
		"--allowedTools", "Bash(go test *)", "Read", "--disallowedTools", "Bash", "--model", "haiku", "--", "--help me"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("workerArgs =\n%q\nwant\n%q", got, want)
	}
	s.Resume, s.Schema = true, `{"x":1}`
	got = workerArgs(s, "default", nil, nil, nil, "")
	want = []string{"-p", "--output-format", "stream-json", "--verbose", "--include-hook-events",
		"--resume", "u1", "--permission-mode", "default", "--permission-prompts", "none",
		"--setting-sources", "user", "--json-schema", `{"x":1}`, "--", "--help me"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("resume workerArgs =\n%q\nwant\n%q", got, want)
	}
	p := plannerArgs("default", []string{"Read"}, []string{"Edit", "Bash"}, []string{"--strict-mcp-config"}, "", "goal")
	if p[len(p)-2] != "--" || p[len(p)-1] != "goal" || slices.Contains(p, "--model") || !slices.Contains(p, "--no-session-persistence") ||
		!slices.Contains(p, "--strict-mcp-config") || !strings.Contains(strings.Join(p, " "), "--setting-sources user") || !strings.Contains(strings.Join(p, " "), "--allowedTools Read --disallowedTools Edit Bash --") {
		t.Errorf("plannerArgs = %q", p)
	}
}

func TestMCPArgs(t *testing.T) {
	for mcp, want := range map[string][]string{
		"":              {"--strict-mcp-config"},
		"none":          {"--strict-mcp-config"},
		"inherit":       nil,
		"/etc/mcp.json": {"--mcp-config", "/etc/mcp.json", "--strict-mcp-config"},
	} {
		if got := (&Engine{MCP: mcp}).mcpArgs(); !reflect.DeepEqual(got, want) {
			t.Errorf("mcp %q: %q, want %q", mcp, got, want)
		}
	}
}

func TestEngineRole(t *testing.T) {
	e := &Engine{Roles: map[string]config.Role{"implementer": {Mode: "default", Allow: []string{"Bash(make *)", " "}}}}
	if m, a, _ := e.role("adhoc:implementer", Options{Allow: []string{"Bash(make *)", "Read"}}); m != "default" || !reflect.DeepEqual(a, []string{"Bash(make *)", "Read"}) {
		t.Errorf("implementer = %s %q (configured, deduplicated)", m, a)
	}
	// The read-only roles do not use plan mode (it neither blocks Bash
	// nor keeps --model in -p): mode default, no editing tools, no shell.
	if m, a, d := e.role("reviewer", Options{}); m != "default" || !reflect.DeepEqual(a, []string{"Read", "Grep", "Glob"}) ||
		!reflect.DeepEqual(d, []string{"Edit", "Write", "NotebookEdit", "Bash"}) {
		t.Errorf("reviewer = %s %q %q (default profile)", m, a, d)
	}
	if m, _, d := e.role("tester", Options{}); m != "acceptEdits" || d != nil {
		t.Errorf("tester = %s %q (default profile)", m, d)
	}
	if m, _, _ := e.role("unknown", Options{}); m != "default" {
		t.Errorf("unknown role = %s, want default", m)
	}
	// --yolo changes the mode, never the deny rules.
	if m, _, d := e.role("reviewer", Options{Yolo: true}); m != "bypassPermissions" || !slices.Contains(d, "Bash") {
		t.Errorf("yolo = %s %q", m, d)
	}
	// Approved rules apply to their role only.
	o := Options{RoleAllow: map[string][]string{"tester": {"Bash(bats x)"}}}
	if _, a, _ := e.role("tester", o); !slices.Contains(a, "Bash(bats x)") {
		t.Errorf("tester lacks its approved rule: %q", a)
	}
	if _, a, _ := e.role("adhoc:implementer", o); slices.Contains(a, "Bash(bats x)") {
		t.Errorf("implementer got the tester's approved rule: %q", a)
	}
}

// TestProfileReadTask: a read task runs read-only whatever its role.
func TestProfileReadTask(t *testing.T) {
	e := &Engine{}
	m, a, d := e.profile("implementer", KindRead, Options{})
	if m != "default" || !slices.Contains(a, "Bash(go test *)") {
		t.Errorf("read implementer = %s %q", m, a)
	}
	for _, tool := range []string{"Edit", "Write", "NotebookEdit"} {
		if !slices.Contains(d, tool) {
			t.Errorf("read implementer may use %s: deny %q", tool, d)
		}
	}
	// --yolo does not reach read tasks: they run in the user's checkout,
	// where a shell under bypassPermissions could destroy uncommitted work.
	if m, _, d := e.profile("implementer", KindRead, Options{Yolo: true}); m != "default" || !slices.Contains(d, "Write") {
		t.Errorf("yolo read implementer = %s %q", m, d)
	}
	if m, _, d := e.profile("implementer", KindWrite, Options{Yolo: true}); m != "bypassPermissions" || !slices.Equal(d, configDeny) {
		t.Errorf("yolo write implementer = %s %q", m, d)
	}
	// No worker may edit claude's own configuration in its directory.
	if m, _, d := e.profile("implementer", KindWrite, Options{}); m != "acceptEdits" || !slices.Equal(d, configDeny) {
		t.Errorf("write implementer = %s %q", m, d)
	}
	if _, _, d := e.profile("explorer", KindRead, Options{}); !slices.Contains(d, "Write(.claude/**)") || !slices.Contains(d, "Bash") {
		t.Errorf("read explorer deny = %q", d)
	}
}

func TestWorkerEnv(t *testing.T) {
	t.Setenv("CLAUDECODE", "1")
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "cli")
	t.Setenv("ADHOC_FLOW_TASK", "stale")
	t.Setenv("CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS", "1")
	// The runner lives in a pane of adhoc's tmux server: its workers must
	// not reach it.
	t.Setenv("TMUX", "/tmp/tmux-1000/adhoc,1,0")
	t.Setenv("TMUX_PANE", "%3")
	t.Setenv("ADHOC_SID", "s1")
	r := &run{e: &Engine{Env: []string{"EXTRA=1"}}, flow: &store.Flow{ID: "f9"}}
	env := r.workerEnv("t1", StageWork)
	get := func(k string) (string, int) {
		v, n := "", 0
		for _, kv := range env {
			if key, val, _ := strings.Cut(kv, "="); key == k {
				v, n = val, n+1
			}
		}
		return v, n
	}
	for k, want := range map[string]string{
		"ADHOC_FLOW": "f9", "ADHOC_FLOW_TASK": "t1", "ADHOC_FLOW_STAGE": "work",
		"CLAUDE_CODE_DISABLE_BACKGROUND_TASKS": "1", "EXTRA": "1",
		"CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS": "1", // gateway settings pass through
	} {
		if v, n := get(k); v != want || n != 1 {
			t.Errorf("%s = %q (x%d), want %q once", k, v, n, want)
		}
	}
	for _, k := range []string{"CLAUDECODE", "CLAUDE_CODE_ENTRYPOINT", "TMUX", "TMUX_PANE", "ADHOC_SID"} {
		if _, n := get(k); n != 0 {
			t.Errorf("%s leaked into the worker", k)
		}
	}
}

func TestExecClaudeStartFailure(t *testing.T) {
	r := &run{e: &Engine{Claude: filepath.Join(t.TempDir(), "no-such-claude")}, flow: &store.Flow{ID: "x"}}
	if _, _, err := r.execClaude(context.Background(), t.TempDir(), nil, nil, &capBuffer{max: 10}); err == nil {
		t.Error("starting a missing binary succeeded")
	}
}

func TestCrashedWorkerFails(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{ptask("boom", "explorer", KindRead, "FAKE work crash", nil)}})
	h.newFlow("cr", Options{})
	if err, _ := h.run(context.Background(), "cr"); err != nil {
		t.Fatal(err)
	}
	h.wantFlowState("cr", FlowFailed)
	tk := h.tasks("cr")["boom"]
	o, _ := DecodeOutcome(tk.ResultJSON)
	if tk.State != TaskFailed || o.Result.Class != ClassCrash || o.Result.ExitCode != 3 || !strings.Contains(o.Result.Text, "fake: crash") {
		t.Errorf("task = %s outcome %+v", tk.State, o.Result)
	}
}

func TestHelpers(t *testing.T) {
	if got := stripFences("```json\n{\"a\":1}\n```"); got != `{"a":1}` {
		t.Errorf("stripFences = %q", got)
	}
	if got := stripFences(" {} "); got != "{}" {
		t.Errorf("stripFences = %q", got)
	}
	if got := clipBytes("한글한글", 4); got != "한\n[truncated]" {
		t.Errorf("clipBytes = %q", got)
	}
	if got := firstLine("  a\nb"); got != "a" {
		t.Errorf("firstLine = %q", got)
	}
	if got := firstLine(strings.Repeat("é", 300)); len([]rune(got)) != 201 {
		t.Errorf("firstLine long = %d runes", len([]rune(got)))
	}
	c := &capBuffer{max: 3}
	if n, _ := c.Write([]byte("abcdef")); n != 6 || c.String() != "abc" {
		t.Errorf("capBuffer = %d %q", n, c.String())
	}
	if openLog("") != nil {
		t.Error("openLog(\"\") returned a file")
	}
}

// TestPlannerPromptPermissions: the planner learns what each role's
// workers may do, so its briefs do not depend on denied tool calls.
func TestPlannerPromptPermissions(t *testing.T) {
	r := &run{e: &Engine{}, opts: Options{}}
	perms := r.workerPermissions()
	p := plannerPrompt("add a function", r.opts, perms)
	for _, want := range []string{
		"explorer, reviewer, researcher: read and search files only (Read, Grep, Glob): no edits, no shell commands",
		"implementer, tester, reporter, git-steward: read and edit files in their working directory; shell commands only when they match Bash(go test *)",
		"Worker permissions.",
		"checked by reading the files",
		"keep that step in the brief", // a required step goes through approval (field demo flow I3)
		"in notes: the user reads them",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("planner prompt lacks %q:\n%s", want, p)
		}
	}
	if strings.Contains(perms, "remote-ops") || strings.Contains(perms, "planner") {
		t.Errorf("permissions list remote-ops without --allow-remote or the planner:\n%s", perms)
	}
	if perms := (&run{e: &Engine{}, opts: Options{AllowRemote: true}}).workerPermissions(); !strings.Contains(perms, "remote-ops") {
		t.Errorf("--allow-remote permissions lack remote-ops:\n%s", perms)
	}
	// --yolo: the editing roles may use any tool, the read-only roles
	// stay read-only.
	yolo := (&run{e: &Engine{}, opts: Options{Yolo: true}}).workerPermissions()
	if strings.Count(yolo, "\n") != 2 || !strings.Contains(yolo, "implementer, tester, reporter, git-steward: any tool (adhoc's guard denies destructive local commands") ||
		!strings.Contains(yolo, "explorer, reviewer, researcher: read and search files only") {
		t.Errorf("yolo permissions:\n%s", yolo)
	}
	custom := &run{e: &Engine{Roles: map[string]config.Role{"tester": {Mode: "default", Allow: []string{"Read", "Bash(bats *)"}}}}}
	if perms := custom.workerPermissions(); !strings.Contains(perms, "- tester: read files; edits need approval; shell commands only when they match Bash(bats *) (these run the repository's own code)") {
		t.Errorf("custom role permissions:\n%s", perms)
	}
	if strings.Contains(plannerPrompt("g", Options{}, ""), "Worker permissions") {
		t.Error("no permissions section without permissions")
	}
}
