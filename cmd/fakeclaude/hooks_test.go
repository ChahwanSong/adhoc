package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// recorderEnv makes the test binary act as a hook command (see TestMain):
// it appends one hookRecord line to the file the variable names.
const recorderEnv = "FAKECLAUDE_TEST_HOOK_OUT"

// hookRecord is what the recorder saw of one hook invocation.
type hookRecord struct {
	Args  []string          `json:"args"`
	PPID  int               `json:"ppid"`
	TS    int64             `json:"ts"` // Unix nanos at recorder start
	Cwd   string            `json:"cwd"`
	Env   map[string]string `json:"env"`
	Stdin json.RawMessage   `json:"stdin"`
}

var recordedEnv = []string{"CLAUDE_PLUGIN_ROOT", "CLAUDE_PROJECT_DIR", "CLAUDE_PID", "CLAUDE_CODE_SESSION_ID",
	"CLAUDECODE", "ADHOC_SID"}

// recordHook is the recorder's main. An argument "--sleep=D" makes it sleep
// for D after recording, to tell sync from async hooks; "--stdout=TEXT"
// prints TEXT and "--exit=N" exits with status N.
func recordHook(out string) int {
	rec := hookRecord{Args: os.Args[1:], PPID: os.Getppid(), TS: time.Now().UnixNano(), Env: map[string]string{}}
	rec.Cwd, _ = os.Getwd()
	for _, k := range recordedEnv {
		if v, ok := os.LookupEnv(k); ok {
			rec.Env[k] = v
		}
	}
	data, _ := io.ReadAll(os.Stdin)
	if json.Valid(data) {
		rec.Stdin = data
	} else {
		rec.Stdin, _ = json.Marshal(string(data))
	}
	line, _ := json.Marshal(rec)
	f, err := os.OpenFile(out, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return 1
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
	_, _ = f.Write(append(line, '\n'))
	_ = f.Close()
	code := 0
	for _, a := range os.Args[1:] {
		if v, ok := strings.CutPrefix(a, "--sleep="); ok {
			d, _ := time.ParseDuration(v)
			time.Sleep(d)
		}
		if v, ok := strings.CutPrefix(a, "--stdout="); ok {
			fmt.Print(v)
		}
		if v, ok := strings.CutPrefix(a, "--exit="); ok {
			code, _ = strconv.Atoi(v)
		}
	}
	return code
}

func (r hookRecord) event() string { return r.Args[0] }

func (r hookRecord) payload(t *testing.T) map[string]any {
	t.Helper()
	var p map[string]any
	if err := json.Unmarshal(r.Stdin, &p); err != nil {
		t.Fatalf("payload of %v: %v (%s)", r.Args, err, r.Stdin)
	}
	return p
}

func (r hookRecord) str(t *testing.T, key string) string {
	t.Helper()
	s, _ := r.payload(t)[key].(string)
	return s
}

// testPlugin is a plugin directory whose hooks run the recorder.
type testPlugin struct {
	dir string // contains a space, to prove exec form needs no quoting
	out string // records file
}

// adhocHooks builds a hooks.json shaped like adhoc's plugin: exec form
// "${CLAUDE_PLUGIN_ROOT}/bin/rec" ["<Event>", extra...], async except
// SessionStart and UserPromptSubmit.
func adhocHooks(extra map[string][]string) map[string]any {
	events := []string{evSessionStart, evUserPromptSubmit, evPreToolUse, evPermissionRequest, evPostToolUse,
		evPostToolUseFailure, evNotification, evSubagentStart, evSubagentStop, evStop, evStopFailure,
		evPreCompact, evPostCompact, evSessionEnd}
	hooks := map[string]any{}
	for _, ev := range events {
		h := map[string]any{"type": "command", "command": "${CLAUDE_PLUGIN_ROOT}/bin/rec",
			"args": append([]string{ev}, extra[ev]...), "timeout": 10}
		if ev != evSessionStart && ev != evUserPromptSubmit {
			h["async"] = true
		}
		hooks[ev] = []any{map[string]any{"hooks": []any{h}}}
	}
	return hooks
}

func newTestPlugin(t *testing.T, hooks map[string]any) testPlugin {
	t.Helper()
	root := t.TempDir()
	p := testPlugin{dir: filepath.Join(root, "plug in"), out: filepath.Join(root, "hooks.jsonl")}
	if err := os.MkdirAll(filepath.Join(p.dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(p.dir, "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(self, filepath.Join(p.dir, "bin", "rec")); err != nil {
		t.Fatal(err)
	}
	data, err := json.MarshalIndent(map[string]any{"description": "test", "hooks": hooks}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.dir, "hooks", "hooks.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// env loads the plugin through CLAUDE_CODE_PLUGIN_DIRS, among entries
// claude ignores (relative, missing).
func (p testPlugin) env(extra ...string) []string {
	return append([]string{envPluginDirs + "=relative/dir:" + p.dir + ":/nonexistent/plugin", recorderEnv + "=" + p.out},
		extra...)
}

// records returns the hook invocations so far, ordered by start time.
func (p testPlugin) records(t *testing.T) []hookRecord {
	t.Helper()
	f, err := os.Open(p.out)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []hookRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		var r hookRecord
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatalf("record %q: %v", sc.Text(), err)
		}
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].TS < out[j].TS })
	return out
}

func eventNames(recs []hookRecord) []string {
	names := make([]string, len(recs))
	for i, r := range recs {
		names[i] = r.event()
	}
	return names
}

func count(recs []hookRecord, event string) int {
	n := 0
	for _, r := range recs {
		if r.event() == event {
			n++
		}
	}
	return n
}

// waitRecords waits until cond holds for the records and returns them.
func (p testPlugin) waitRecords(t *testing.T, d time.Duration, what string, cond func([]hookRecord) bool) []hookRecord {
	t.Helper()
	var recs []hookRecord
	waitFor(t, d, func() (bool, string) {
		recs = p.records(t)
		return cond(recs), fmt.Sprintf("%s; records %v", what, eventNames(recs))
	})
	return recs
}

func (p testPlugin) waitCount(t *testing.T, event string, n int) []hookRecord {
	t.Helper()
	return p.waitRecords(t, 5*time.Second, fmt.Sprintf("%d× %s", n, event), func(r []hookRecord) bool {
		return count(r, event) >= n
	})
}

func last(recs []hookRecord, event string) hookRecord {
	for i := len(recs) - 1; i >= 0; i-- {
		if recs[i].event() == event {
			return recs[i]
		}
	}
	return hookRecord{}
}

func TestHookLifecycle(t *testing.T) {
	e := newEnv(t)
	hooks := adhocHooks(nil)
	// A shell-form hook next to the exec-form one: sh expands the variable.
	hooks[evSessionEnd] = append(hooks[evSessionEnd].([]any), map[string]any{"hooks": []any{map[string]any{
		"type": "command", "command": `"$CLAUDE_PLUGIN_ROOT/bin/rec" SessionEnd shell-form`}}})
	pl := newTestPlugin(t, hooks)
	p := start(t, e, pl.env(), "--session-id", testUUID)
	p.waitStatus("idle", 5*time.Second)
	pl.waitCount(t, evSessionStart, 1)
	p.send("hello")
	pl.waitCount(t, evStop, 1)
	p.waitStatus("idle", 3*time.Second)
	p.send("/exit")
	if code := p.wait(5 * time.Second); code != 0 {
		t.Fatalf("exit code %d; stderr=%q", code, p.stderr.String())
	}

	recs := pl.records(t)
	if got, want := eventNames(recs), []string{evSessionStart, evUserPromptSubmit, evStop, evSessionEnd, evSessionEnd}; !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
	pid := p.cmd.Process.Pid
	for _, r := range recs {
		pay := r.payload(t)
		if pay["hook_event_name"] != r.event() || pay["session_id"] != testUUID || pay["cwd"] != e.cwd ||
			pay["transcript_path"] != e.transcriptPath(testUUID) {
			t.Errorf("%s common fields: %v", r.event(), pay)
		}
		wantEnv := map[string]string{"CLAUDE_PLUGIN_ROOT": pl.dir, "CLAUDE_PROJECT_DIR": e.cwd,
			"CLAUDE_PID": strconv.Itoa(pid), "CLAUDE_CODE_SESSION_ID": testUUID, "CLAUDECODE": "1", "ADHOC_SID": "sid-1"}
		if !reflect.DeepEqual(r.Env, wantEnv) {
			t.Errorf("%s env = %v, want %v", r.event(), r.Env, wantEnv)
		}
		shellForm := slices.Contains(r.Args, "shell-form") // its parent is sh, not fakeclaude
		if (!shellForm && r.PPID != pid) || r.Cwd != e.cwd {
			t.Errorf("%s ppid %d cwd %q, want %d %q", r.event(), r.PPID, r.Cwd, pid, e.cwd)
		}
	}
	if ss := recs[0].payload(t); ss["source"] != "startup" || ss["model"] != "claude-fake" || ss["prompt_id"] != nil {
		t.Errorf("SessionStart = %v", ss)
	}
	ups, stop := recs[1].payload(t), recs[2].payload(t)
	if ups["prompt"] != "hello" || ups["permission_mode"] != "default" || ups["prompt_id"] == "" {
		t.Errorf("UserPromptSubmit = %v", ups)
	}
	if stop["last_assistant_message"] != "fake reply: hello" || stop["prompt_id"] != ups["prompt_id"] ||
		stop["stop_hook_active"] != false {
		t.Errorf("Stop = %v", stop)
	}
	if bg, ok := stop["background_tasks"].([]any); !ok || len(bg) != 0 {
		t.Errorf("Stop background_tasks = %#v, want []", stop["background_tasks"])
	}
	var forms []string
	for _, r := range recs[3:] {
		if reason := r.str(t, "reason"); reason != "prompt_input_exit" {
			t.Errorf("SessionEnd reason = %q", reason)
		}
		forms = append(forms, strings.Join(r.Args, " "))
	}
	slices.Sort(forms)
	if want := []string{"SessionEnd", "SessionEnd shell-form"}; !reflect.DeepEqual(forms, want) {
		t.Errorf("SessionEnd hooks = %q, want %q", forms, want)
	}
	if l := readLog(t, e.log); len(l) != 1 || l[0].HasClaudeEnv {
		t.Errorf("CLAUDE_CODE_PLUGIN_DIRS reported as leaked: %+v", l)
	}
}

func TestResumeEmitsSessionStartResume(t *testing.T) {
	e := newEnv(t)
	first := start(t, e, nil, "--session-id", testUUID)
	first.send("hi")
	waitFor(t, 5*time.Second, func() (bool, string) { return fileExists(e.transcriptPath(testUUID)), "transcript" })
	first.send("/exit")
	first.wait(5 * time.Second)

	pl := newTestPlugin(t, adhocHooks(nil))
	p := start(t, e, pl.env(), "--resume", testUUID)
	recs := pl.waitCount(t, evSessionStart, 1)
	if r := recs[0]; r.str(t, "source") != "resume" || r.str(t, "session_id") != testUUID {
		t.Errorf("SessionStart = %s", r.Stdin)
	}
	p.stdin.Close() // EOF: SessionEnd reason other
	if code := p.wait(5 * time.Second); code != 0 {
		t.Errorf("exit code %d", code)
	}
	if r := last(pl.records(t), evSessionEnd); r.Args == nil || r.str(t, "reason") != "other" {
		t.Errorf("SessionEnd after EOF = %+v", r)
	}
}

func TestSyncHooksAwaitedAsyncNot(t *testing.T) {
	e := newEnv(t)
	pl := newTestPlugin(t, adhocHooks(map[string][]string{
		evUserPromptSubmit: {"--sleep=800ms"}, // sync: delays the turn
		evStop:             {"--sleep=4s"},    // async: must not delay anything
	}))
	p := start(t, e, pl.env(), "--session-id", testUUID)
	pl.waitCount(t, evSessionStart, 1)
	p.send("/fake busy 0.2")
	recs := pl.waitCount(t, evStop, 1)
	stopSeen := time.Now()
	p.waitStatus("idle", 2*time.Second)
	if d := time.Since(stopSeen); d > time.Second {
		t.Errorf("idle came %v after the async Stop hook started", d)
	}
	ups, stop := last(recs, evUserPromptSubmit), last(recs, evStop)
	if gap := time.Duration(stop.TS - ups.TS); gap < time.Second {
		t.Errorf("UserPromptSubmit→Stop = %v, want ≥ 800ms sync hook + 200ms turn", gap)
	}
	// Exit waits at most the SessionEnd budget for the still-sleeping Stop hook.
	t0 := time.Now()
	p.send("/exit")
	p.wait(5 * time.Second)
	if d := time.Since(t0); d > 3*time.Second {
		t.Errorf("exit took %v", d)
	}
	if count(pl.records(t), evSessionEnd) != 1 {
		t.Errorf("SessionEnd not delivered: %v", eventNames(pl.records(t)))
	}
}

func TestFakeToolHooks(t *testing.T) {
	e := newEnv(t)
	hooks := adhocHooks(nil)
	// A matcher restricts this second PreToolUse hook to Bash.
	hooks[evPreToolUse] = append(hooks[evPreToolUse].([]any), map[string]any{"matcher": "Bash|Write",
		"hooks": []any{map[string]any{"type": "command", "command": "${CLAUDE_PLUGIN_ROOT}/bin/rec",
			"args": []string{evPreToolUse, "bash-only"}, "async": true}}})
	pl := newTestPlugin(t, hooks)
	p := start(t, e, pl.env(), "--session-id", testUUID)
	p.send("/fake tool Read 0.4")
	p.waitStatus("busy", 2*time.Second)
	recs := pl.waitCount(t, evStop, 1)
	p.waitStatus("idle", 2*time.Second)

	pre, post := last(recs, evPreToolUse), last(recs, evPostToolUse)
	if pre.str(t, "tool_name") != "Read" || post.str(t, "tool_name") != "Read" ||
		pre.str(t, "tool_use_id") == "" || pre.str(t, "tool_use_id") != post.str(t, "tool_use_id") {
		t.Errorf("Pre %s\nPost %s", pre.Stdin, post.Stdin)
	}
	if post.payload(t)["tool_response"] == nil || post.payload(t)["duration_ms"] == nil {
		t.Errorf("PostToolUse without tool_response/duration_ms: %s", post.Stdin)
	}
	if gap := time.Duration(post.TS - pre.TS); gap < 350*time.Millisecond {
		t.Errorf("PreToolUse→PostToolUse = %v, want ≈ 400ms", gap)
	}
	if got := eventNames(recs); !reflect.DeepEqual(got, []string{evSessionStart, evUserPromptSubmit, evPreToolUse, evPostToolUse, evStop}) {
		t.Errorf("events = %v (matcher must skip Read)", got)
	}
	if !strings.Contains(p.stdout.String(), "Running Read…") {
		t.Errorf("tool not shown while busy:\n%s", p.stdout.String())
	}

	p.send("/fake tool Bash 0.1 fail")
	recs = pl.waitCount(t, evStop, 2)
	fail := last(recs, evPostToolUseFailure)
	if fail.str(t, "tool_name") != "Bash" || fail.str(t, "error") == "" {
		t.Errorf("PostToolUseFailure = %s", fail.Stdin)
	}
	if n := count(recs, evPreToolUse); n != 3 {
		t.Errorf("PreToolUse hooks = %d, want 3 (Read, Bash, Bash bash-only)", n)
	}
}

func TestFakePermApprove(t *testing.T) {
	e := newEnv(t)
	pl := newTestPlugin(t, adhocHooks(nil))
	p := start(t, e, pl.env("FAKECLAUDE_PERM_NOTIFY_SECS=0.3"), "--session-id", testUUID)
	p.send("/fake perm Bash 0.3")
	if ps := p.waitStatus("waiting", 3*time.Second); ps.WaitingFor != "permission prompt" {
		t.Errorf("WaitingFor = %q", ps.WaitingFor)
	}
	recs := pl.waitCount(t, evNotification, 1)
	if pr := last(recs, evPermissionRequest); pr.str(t, "tool_name") != "Bash" || pr.payload(t)["tool_input"] == nil {
		t.Errorf("PermissionRequest = %s", pr.Stdin)
	}
	if n := last(recs, evNotification); n.str(t, "notification_type") != "permission_prompt" || n.str(t, "message") == "" {
		t.Errorf("Notification = %s", n.Stdin)
	}
	if !strings.Contains(p.stdout.String(), "Do you want to proceed?") {
		t.Errorf("permission dialog not shown:\n%s", p.stdout.String())
	}
	p.send("y")
	p.waitStatus("busy", 2*time.Second)
	recs = pl.waitCount(t, evStop, 1)
	p.waitStatus("idle", 2*time.Second)
	want := []string{evSessionStart, evUserPromptSubmit, evPreToolUse, evPermissionRequest, evNotification, evPostToolUse, evStop}
	if got := eventNames(recs); !reflect.DeepEqual(got, want) {
		t.Errorf("events = %v, want %v", got, want)
	}
}

// TestFakePermDenyFiresNoHook covers the Esc-deny gap: after "n" claude
// fires no hook at all, only the sessions file and the screen change.
func TestFakePermDenyFiresNoHook(t *testing.T) {
	e := newEnv(t)
	pl := newTestPlugin(t, adhocHooks(nil))
	p := start(t, e, pl.env("FAKECLAUDE_PERM_NOTIFY_SECS=0"), "--session-id", testUUID)
	p.send("/fake perm Write 0.1")
	p.waitStatus("waiting", 3*time.Second)
	before := pl.waitCount(t, evPermissionRequest, 1)
	p.send("n")
	if ps := p.waitStatus("idle", 2*time.Second); ps.WaitingFor != "" {
		t.Errorf("WaitingFor after deny = %q", ps.WaitingFor)
	}
	waitFor(t, 2*time.Second, func() (bool, string) {
		return strings.Contains(p.stdout.String(), "Interrupted · What should Claude do instead?"), p.stdout.String()
	})
	time.Sleep(500 * time.Millisecond) // longer than the approved path would take to fire PostToolUse
	if after := pl.records(t); len(after) != len(before) {
		t.Errorf("hooks after deny: %v", eventNames(after[len(before):]))
	}
	// The session goes on normally.
	p.send("next")
	pl.waitCount(t, evStop, 1)
}

func TestFakeSubagentsHooks(t *testing.T) {
	e := newEnv(t)
	pl := newTestPlugin(t, adhocHooks(nil))
	p := start(t, e, pl.env(), "--session-id", testUUID)
	p.send("/fake subagents 3 0.5")
	waitFor(t, 5*time.Second, func() (bool, string) {
		return strings.Contains(p.stdout.String(), "↯3 background tasks"), p.stdout.String()
	})
	recs := pl.waitRecords(t, 8*time.Second, "final Stop and internal SubagentStop", func(r []hookRecord) bool {
		return count(r, evStop) == 2 && count(r, evSubagentStop) == 4
	})
	p.waitStatus("idle", 3*time.Second)
	if len(recs) != 20 {
		t.Fatalf("records %d: %v", len(recs), eventNames(recs))
	}

	// Turn 1: launch, then Stop with three background tasks.
	want := []string{evSessionStart, evUserPromptSubmit}
	for range 3 {
		want = append(want, evPreToolUse, evSubagentStart, evPostToolUse)
	}
	want = append(want, evStop)
	if got := eventNames(recs[:12]); !reflect.DeepEqual(got, want) {
		t.Fatalf("turn 1 = %v, want %v", got, want)
	}
	var started []string
	for _, r := range recs[:11] {
		if r.event() == evSubagentStart {
			if r.str(t, "agent_type") != "fake:worker" {
				t.Errorf("SubagentStart = %s", r.Stdin)
			}
			started = append(started, r.str(t, "agent_id"))
		}
		if r.event() == evPostToolUse {
			if resp, _ := r.payload(t)["tool_response"].(map[string]any); resp["status"] != "async_launched" {
				t.Errorf("PostToolUse(Agent) = %s", r.Stdin)
			}
		}
	}
	bgIDs := func(r hookRecord) []string {
		var ids []string
		tasks, _ := r.payload(t)["background_tasks"].([]any)
		for _, task := range tasks {
			m, _ := task.(map[string]any)
			ids = append(ids, fmt.Sprint(m["id"]))
		}
		return ids
	}
	if got := bgIDs(recs[11]); !reflect.DeepEqual(got, started) {
		t.Errorf("Stop background_tasks = %v, want %v", got, started)
	}

	// Background end: three SubagentStops and three automatic prompts
	// (their relative order is up to process scheduling), then the final
	// Stop and claude's internal SubagentStop.
	var stopped []string
	var bgCounts []int
	var prompts []string
	for _, r := range recs[12:18] {
		switch r.event() {
		case evSubagentStop:
			stopped = append(stopped, r.str(t, "agent_id"))
			bgCounts = append(bgCounts, len(bgIDs(r)))
		case evUserPromptSubmit:
			prompts = append(prompts, r.str(t, "prompt"))
		default:
			t.Errorf("unexpected %s among background results", r.event())
		}
	}
	slices.Sort(stopped)
	slices.Sort(started)
	slices.Sort(bgCounts)
	if !reflect.DeepEqual(stopped, started) || !reflect.DeepEqual(bgCounts, []int{1, 2, 3}) {
		t.Errorf("SubagentStop ids %v (want %v), background counts %v", stopped, started, bgCounts)
	}
	if len(prompts) != 3 {
		t.Errorf("task notifications = %d", len(prompts))
	}
	for _, pr := range prompts {
		if !strings.HasPrefix(pr, "<task-notification>") {
			t.Errorf("automatic prompt %q", pr)
		}
	}
	var final, internal hookRecord
	for _, r := range recs[18:] {
		switch r.event() {
		case evStop:
			final = r
		case evSubagentStop:
			internal = r
		}
	}
	if final.Args == nil || len(bgIDs(final)) != 0 {
		t.Errorf("final Stop = %+v", final)
	}
	if internal.Args == nil || internal.str(t, "agent_type") != "" {
		t.Errorf("internal SubagentStop = %+v", internal)
	}
	if a, ok := internal.payload(t)["agent_type"]; !ok || a != "" {
		t.Errorf("internal SubagentStop must carry agent_type \"\": %s", internal.Stdin)
	}
}

func TestFakeFailHooks(t *testing.T) {
	e := newEnv(t)
	pl := newTestPlugin(t, adhocHooks(nil))
	p := start(t, e, pl.env(), "--session-id", testUUID)
	p.send("/fake fail model_not_found")
	recs := pl.waitCount(t, evStopFailure, 1)
	p.waitStatus("idle", 2*time.Second)
	if f := last(recs, evStopFailure); f.str(t, "error") != "model_not_found" || f.str(t, "last_assistant_message") == "" {
		t.Errorf("StopFailure = %s", f.Stdin)
	}
	p.send("/exit")
	p.wait(5 * time.Second)
	if n := count(pl.records(t), evStop); n != 0 {
		t.Errorf("Stop fired %d times after a failed turn", n)
	}
}

func TestFakeClearAndCompactHooks(t *testing.T) {
	e := newEnv(t)
	pl := newTestPlugin(t, adhocHooks(nil))
	p := start(t, e, pl.env(), "--session-id", testUUID, "-n", "clr")
	p.send("first")
	pl.waitCount(t, evStop, 1)
	p.waitStatus("idle", 2*time.Second)
	p.send("/fake clear")
	// SessionEnd is async: its record may land after the next SessionStart's.
	recs := pl.waitRecords(t, 5*time.Second, "SessionEnd and a 2nd SessionStart", func(r []hookRecord) bool {
		return count(r, evSessionEnd) >= 1 && count(r, evSessionStart) >= 2
	})
	end, ss := last(recs, evSessionEnd), last(recs, evSessionStart)
	newID := ss.str(t, "session_id")
	if end.str(t, "reason") != "clear" || end.str(t, "session_id") != testUUID {
		t.Errorf("SessionEnd = %s", end.Stdin)
	}
	if ss.str(t, "source") != "clear" || newID == "" || newID == testUUID || ss.Env["CLAUDE_CODE_SESSION_ID"] != newID {
		t.Errorf("SessionStart = %s env %v", ss.Stdin, ss.Env)
	}
	waitFor(t, 2*time.Second, func() (bool, string) {
		ps, _ := p.status()
		return ps.SessionID == newID, "sessions file id " + ps.SessionID
	})
	p.send("second")
	recs = pl.waitCount(t, evStop, 2)
	if got := last(recs, evStop).str(t, "transcript_path"); got != e.transcriptPath(newID) {
		t.Errorf("transcript_path after clear = %q", got)
	}
	p.waitStatus("idle", 2*time.Second)
	if data, _ := os.ReadFile(e.transcriptPath(newID)); !strings.Contains(string(data), `"content":"second"`) ||
		!strings.Contains(string(data), `"customTitle":"clr"`) {
		t.Errorf("new transcript:\n%s", data)
	}

	p.send("/fake compact 0.2")
	// PreCompact and PostCompact are async, so either may be recorded last.
	recs = pl.waitRecords(t, 5*time.Second, "PreCompact, PostCompact and a 3rd SessionStart", func(r []hookRecord) bool {
		return count(r, evPreCompact) >= 1 && count(r, evPostCompact) >= 1 && count(r, evSessionStart) >= 3
	})
	if pc := last(recs, evPreCompact); pc.str(t, "trigger") != "manual" {
		t.Errorf("PreCompact = %s", pc.Stdin)
	}
	if ss := last(recs, evSessionStart); ss.str(t, "source") != "compact" {
		t.Errorf("SessionStart after compact = %s", ss.Stdin)
	}
	p.waitStatus("idle", 2*time.Second)
}

func TestCrashExitSkipsSessionEnd(t *testing.T) {
	e := newEnv(t)
	pl := newTestPlugin(t, adhocHooks(nil))
	p := start(t, e, pl.env(), "--session-id", testUUID)
	pl.waitCount(t, evSessionStart, 1)
	p.send("/fake exit 3")
	if code := p.wait(5 * time.Second); code != 3 {
		t.Errorf("exit code %d", code)
	}
	if n := count(pl.records(t), evSessionEnd); n != 0 {
		t.Errorf("SessionEnd after a crash exit: %d", n)
	}
}

type keyLine struct {
	PID      int    `json:"pid"`
	AdhocSid string `json:"adhocSid"`
	Mode     string `json:"mode"`
	Key      string `json:"key"`
}

func readKeys(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var k keyLine
		if err := json.Unmarshal([]byte(l), &k); err != nil || k.Mode != "trust" || k.AdhocSid != "sid-1" || k.PID == 0 {
			t.Fatalf("bad key line %q: %v", l, err)
		}
		keys = append(keys, k.Key)
	}
	return keys
}

func TestTrustDialogAccept(t *testing.T) {
	e := newEnv(t)
	pl := newTestPlugin(t, adhocHooks(nil))
	p := start(t, e, pl.env(), "--session-id", testUUID, "--fake-trust-dialog", "-n", "tr", "queued prompt")
	waitFor(t, 5*time.Second, func() (bool, string) {
		out := p.stdout.String()
		return strings.Contains(out, "Quick safety check") && strings.Contains(out, " ❯ No, exit") &&
			strings.Contains(out, "Yes, I trust this folder"), out
	})
	if _, err := os.Stat(p.sessionFile()); !os.IsNotExist(err) {
		t.Errorf("sessions file exists during the trust dialog: %v", err)
	}
	p.send("Up")
	p.send("Down")
	waitFor(t, 3*time.Second, func() (bool, string) {
		return strings.Contains(p.stdout.String(), " ❯ Yes, I trust this folder"), p.stdout.String()
	})
	if n := len(pl.records(t)); n != 0 {
		t.Errorf("hooks fired during the trust dialog: %v", eventNames(pl.records(t)))
	}
	p.send("")
	p.waitStatus("idle", 5*time.Second)
	recs := pl.waitCount(t, evStop, 1) // the positional prompt runs after the dialog
	if got := eventNames(recs)[:3]; !reflect.DeepEqual(got, []string{evSessionStart, evUserPromptSubmit, evStop}) {
		t.Errorf("events after trust = %v", got)
	}
	if got := readKeys(t, e.log+".keys"); !reflect.DeepEqual(got, []string{"Up", "Down", "Enter"}) {
		t.Errorf("keys = %q", got)
	}
	if !strings.Contains(p.stdout.String(), "fakeclaude tr 0d6e8a5c") {
		t.Errorf("header missing after trust:\n%s", p.stdout.String())
	}
	if l := readLog(t, e.log); len(l) != 1 {
		t.Errorf("key lines leaked into FAKECLAUDE_LOG: %+v", l)
	}
}

func TestTrustDialogDecline(t *testing.T) {
	e := newEnv(t)
	pl := newTestPlugin(t, adhocHooks(nil))
	keylog := filepath.Join(t.TempDir(), "keys.jsonl")
	p := start(t, e, pl.env("FAKECLAUDE_KEYLOG="+keylog), "--session-id", testUUID, "--fake-trust-dialog")
	waitFor(t, 5*time.Second, func() (bool, string) {
		return strings.Contains(p.stdout.String(), "Enter to confirm · Esc to cancel"), p.stdout.String()
	})
	p.send("Enter") // "No, exit" is selected by default
	if code := p.wait(5 * time.Second); code != 1 {
		t.Errorf("exit code %d, want 1", code)
	}
	if got := readKeys(t, keylog); !reflect.DeepEqual(got, []string{"Enter"}) {
		t.Errorf("keys = %q", got)
	}
	if recs := pl.records(t); len(recs) != 0 {
		t.Errorf("hooks fired for a declined trust dialog: %v", eventNames(recs))
	}
	if _, err := os.Stat(p.sessionFile()); !os.IsNotExist(err) {
		t.Errorf("sessions file left behind: %v", err)
	}
}

// TestTrustAndEscInTmuxPane drives the trust dialog and Esc through a real
// pty, the way the daemon does: send-keys Down, Enter, Escape.
func TestTrustAndEscInTmuxPane(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	e := newEnv(t)
	socket := fmt.Sprintf("adhoc-test-fakeclaude-%d", rand.Uint32())
	env := e.vars("TERM=xterm-256color")
	t.Cleanup(func() {
		path, _ := tmuxRun(t, socket, env, "display", "-p", "#{socket_path}")
		_, _ = tmuxRun(t, socket, env, "kill-server")
		if strings.HasSuffix(path, "/"+socket) {
			_ = os.Remove(path)
		}
	})
	command := shellJoin(binPath, "--session-id", testUUID, "-n", "esc", "--fake-trust-dialog")
	if out, err := tmuxRun(t, socket, env, "-f", "/dev/null", "new-session", "-d", "-s", "t", "-x", "120", "-y", "40",
		"-c", e.cwd, command); err != nil {
		t.Fatalf("new-session: %v %s", err, out)
	}
	paneID, err := tmuxRun(t, socket, env, "display", "-p", "-t", "t", "#{pane_id}")
	if err != nil {
		t.Fatal(err)
	}
	capture := func() string {
		out, _ := tmuxRun(t, socket, env, "capture-pane", "-p", "-t", paneID)
		return out
	}
	keys := func(args ...string) {
		t.Helper()
		if out, err := tmuxRun(t, socket, env, append([]string{"send-keys", "-t", paneID}, args...)...); err != nil {
			t.Fatalf("send-keys %v: %v %s", args, err, out)
		}
	}
	screenHas := func(want ...string) {
		t.Helper()
		waitFor(t, 5*time.Second, func() (bool, string) {
			s := capture()
			for _, w := range want {
				if !strings.Contains(s, w) {
					return false, fmt.Sprintf("want %q on screen:\n%s", w, s)
				}
			}
			return true, ""
		})
	}

	screenHas("Quick safety check", "❯ No, exit", "Yes, I trust this folder")
	keys("Down")
	screenHas("❯ Yes, I trust this folder")
	keys("Enter")
	screenHas("fakeclaude esc 0d6e8a5c", "status: idle")
	if got := readKeys(t, e.log+".keys"); !reflect.DeepEqual(got, []string{"Down", "Enter"}) {
		t.Errorf("keys = %q", got)
	}

	keys("-l", "/fake perm")
	keys("Enter")
	screenHas("Do you want to proceed?")
	keys("Escape")
	screenHas("Interrupted · What should Claude do instead?", "status: idle")

	keys("-l", "/fake busy 30")
	keys("Enter")
	screenHas("esc to interrupt")
	keys("Escape")
	waitFor(t, 5*time.Second, func() (bool, string) {
		s := capture()
		return strings.Count(s, "Interrupted · What should Claude do instead?") == 2 && strings.Contains(s, "status: idle"), s
	})
	if got := readKeys(t, e.log+".keys"); len(got) != 2 {
		t.Errorf("keys after the dialog were logged: %q", got)
	}
}

func TestReadKey(t *testing.T) {
	tests := []struct {
		in   string
		want []string
	}{
		{"\x1b[B", []string{"Down"}},
		{"\x1bOA", []string{"Up"}},
		{"\x1b[1;5C\x1b[D", []string{"Right", "Left"}},
		{"\x1b", []string{"Escape"}},
		{"\x1b\x1b[A", []string{"Escape", "Up"}},
		{"\x1b[3~", []string{"Unknown"}},
		{"\x1bx", []string{"M-x"}},
		{"a한\r", []string{"a", "한", "Enter"}},
		{"\x7f\x03\x15\x04", []string{"BSpace", "C-c", "C-u", "C-d"}},
	}
	for _, tt := range tests {
		rd := bufio.NewReader(strings.NewReader(tt.in))
		var got []string
		for {
			ev, err := readKey(rd)
			if err != nil {
				break
			}
			if ev.name != "" {
				got = append(got, ev.name)
			}
		}
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("readKey(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestPluginDirs(t *testing.T) {
	got := pluginDirs([]string{"rel", "/abs/a", ""}, "/abs/b::relative:/abs/a/:/abs/c", "/cwd")
	want := []string{"/cwd/rel", "/abs/a", "/abs/b", "/abs/c"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("pluginDirs = %q, want %q", got, want)
	}
}

func TestLoadHooks(t *testing.T) {
	root := t.TempDir()
	write := func(dir, content string) string {
		d := filepath.Join(root, dir)
		if err := os.MkdirAll(filepath.Join(d, "hooks"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "hooks", "hooks.json"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return d
	}
	good := write("good", `{"hooks":{
		"Stop":[{"hooks":[{"type":"command","command":"${CLAUDE_PLUGIN_ROOT}/bin/x","args":["Stop"],"async":true,"timeout":2.5}]}],
		"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"echo hi"},{"type":"prompt","prompt":"no"}]}]}}`)
	bad := write("bad", `{"hooks":`)
	noHooks := filepath.Join(root, "empty")
	if err := os.MkdirAll(noHooks, 0o755); err != nil {
		t.Fatal(err)
	}
	hooks, errs := loadHooks([]string{good, bad, noHooks})
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "bad") {
		t.Errorf("errs = %v", errs)
	}
	stop := hooks[evStop]
	if len(stop) != 1 || !stop[0].async || stop[0].timeout != 2500*time.Millisecond || stop[0].root != good ||
		!reflect.DeepEqual(stop[0].args, []string{"Stop"}) {
		t.Errorf("Stop hooks = %+v", stop)
	}
	if got := stop[0].expand(stop[0].command, "/proj"); got != good+"/bin/x" {
		t.Errorf("expand = %q", got)
	}
	pre := hooks[evPreToolUse]
	if len(pre) != 1 || pre[0].args != nil || pre[0].async || pre[0].timeout != defaultHookTimeout || pre[0].matcher != "Bash" {
		t.Errorf("PreToolUse hooks = %+v (prompt hooks must be skipped)", pre)
	}
}

// TestLoadsAdhocPlugin checks that the fake understands adhoc's own
// embedded plugin: every event runs ${CLAUDE_PLUGIN_ROOT}/bin/adhoc hook
// <Event>, sync only for SessionStart and UserPromptSubmit; PreToolUse
// adds the synchronous Bash guard (`hook PreToolUse guard`, v0.7).
func TestLoadsAdhocPlugin(t *testing.T) {
	dir, err := filepath.Abs(filepath.Join("..", "..", "internal", "plugin", "files"))
	if err != nil {
		t.Fatal(err)
	}
	if !fileExists(filepath.Join(dir, "hooks", "hooks.json")) {
		t.Skip("internal/plugin/files/hooks/hooks.json not present")
	}
	hooks, errs := loadHooks([]string{dir})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	if len(hooks) != 14 {
		t.Errorf("events = %d, want 14", len(hooks))
	}
	for ev, defs := range hooks {
		want := 1
		if ev == evPreToolUse {
			want = 3 // status, the Bash guard, the file-tool guard (v0.10)
		}
		if len(defs) != want {
			t.Errorf("%s: %d hooks, want %d", ev, len(defs), want)
			continue
		}
		if ev == evPreToolUse {
			g := defs[1]
			if g.async || g.matcher != "Bash" || !reflect.DeepEqual(g.args, []string{"hook", ev, "guard"}) {
				t.Errorf("%s guard: %+v", ev, g)
			}
			g = defs[2]
			if g.async || g.matcher != "Edit|Write|MultiEdit|NotebookEdit" || !reflect.DeepEqual(g.args, []string{"hook", ev, "guard"}) {
				t.Errorf("%s file guard: %+v", ev, g)
			}
		}
		d := defs[0]
		sync := ev == evSessionStart || ev == evUserPromptSubmit
		if d.async == sync || d.expand(d.command, "/p") != dir+"/bin/adhoc" || !reflect.DeepEqual(d.args, []string{"hook", ev}) {
			t.Errorf("%s: %+v", ev, d)
		}
	}
}

func TestHookMatcher(t *testing.T) {
	tests := []struct {
		matcher, target string
		want            bool
	}{
		{"", "anything", true},
		{"*", "Bash", true},
		{"Bash", "Bash", true},
		{"Bash", "BashOutput", false},
		{"Edit|Write", "Write", true},
		{"Edit|Write", "Read", false},
		{"^fake:.*$", "fake:worker", true},
		{"^fake:.*$", "", false},
		{"mcp__.*", "mcp__x__y", true},
		{"(", "(", false}, // invalid regexp matches nothing
	}
	for _, tt := range tests {
		if got := (hookDef{matcher: tt.matcher}).matches(tt.target); got != tt.want {
			t.Errorf("matcher %q on %q = %v, want %v", tt.matcher, tt.target, got, tt.want)
		}
	}
}

func TestHookEnvOverridesInherited(t *testing.T) {
	r := newHookRunner(nil, "/proj", []string{"PATH=/bin", "CLAUDE_PLUGIN_ROOT=/stale", "CLAUDECODE=0"})
	env := r.env(hookDef{root: "/plug"}, "sid")
	got := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		if _, dup := got[k]; dup {
			t.Errorf("duplicate %s", k)
		}
		got[k] = v
	}
	want := map[string]string{"PATH": "/bin", "CLAUDE_PLUGIN_ROOT": "/plug", "CLAUDE_PROJECT_DIR": "/proj", "CLAUDECODE": "1",
		"CLAUDE_CODE_ENTRYPOINT": "cli", "CLAUDE_CODE_SESSION_ID": "sid", "CLAUDE_PID": strconv.Itoa(os.Getpid())}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("env = %v, want %v", got, want)
	}
}
