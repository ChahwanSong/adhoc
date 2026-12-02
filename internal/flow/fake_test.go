package flow

// This file holds the engine tests' fake claude and helpers. The fake is
// the test binary itself: TestMain runs fakeMain when FLOWFAKE_MODE=1,
// which the wrapper script named "claude" (put first on PATH and also
// passed as Engine.Claude, so a real claude can never run) sets.
//
// The fake logs every call to $FLOWFAKE_DIR/calls.jsonl and acts on
// directive lines in its prompt, "FAKE <stage> <op> [args]", for the
// stage in $ADHOC_FLOW_STAGE ("*" = any stage):
//
//	sleep <ms>             wait
//	write <path> <text>    write text+"\n" to path (relative to the cwd)
//	remove <path>          delete path (relative to the cwd), as a Bash rm
//	commit <message>       `git add -A` and `git commit` in the cwd (a
//	                       worker that commits by itself)
//	deny <command>         report a Bash permission denial
//	error <status>         fail with api_error_status (exit 1)
//	error-once <status>    the same, only on the first call for task+stage
//	crash                  exit 3 without a result
//	crash-once             the same, only on the first call for task+stage
//	say <text>             the result text
//	fail <issue>           (verify) verdict fail
//	fail-once <issue>      (verify) verdict fail on the first review only
//	spawn-sleep            start `sleep 60` in the group, write pids, hang
//	                       (nothing while $FLOWFAKE_DIR/no-hang exists)
//	hang                   write pid-<task>-<stage>.pid and sleep 60 s
//	                       (nothing while $FLOWFAKE_DIR/no-hang exists)
//	hang-silent            print nothing more and sleep 60 s (a stall)
//	hang-silent-once       the same, only on the first call for task+stage
//	tick <ms>              print a status line every ms for 60 s (busy, never
//	                       stalled)
//	cost <usd>             this call's cost (default 0.001); like claude, the
//	                       result reports the session's total so far
//	tokens <n>             this call's usage: n input tokens (default: 10
//	                       input, 5 output, 85 cache read)
//	assistant-tokens <n>   print an assistant message whose usage is n
//	                       input tokens
//	linger <ms>            after printing the result, wait ms before exiting
//	hang-before-init <n>   on the n-th call for task+stage, print nothing
//	                       (not even init) and sleep 60 s
//	seen <path>            append {task, stage, cwd, markers} to
//	                       $FLOWFAKE_DIR/seen.jsonl: whether path (relative
//	                       to the cwd) holds conflict markers right now
//	status-loop <ms>       run `git status` in the cwd over and over for ms
//	                       (it takes the index lock to refresh the index)
//	spawn-setsid-hang      start `sleep 60` in a session of its own (as
//	                       claude's Bash tool does), write its pid to
//	                       setsid-<task>.pid, then print nothing for 60 s
//
// --max-budget-usd X is honored like claude: a call whose cost is above X
// ends with an error_max_budget_usd result costing X plus 1%.
//
// Every call also appends {task, stage, session, resume} to
// $FLOWFAKE_DIR/starts.jsonl as it starts (a call stopped by a signal never
// reaches calls.jsonl).
//
// With $FLOWFAKE_DIR/strict-resume present, --resume of a session no
// earlier --session-id call created fails like claude ("No conversation
// found with session ID"). With $FLOWFAKE_DIR/resume-replays present, a
// --resume also acts on the directives of the session's first prompt. The init event lists the plugins named in
// $FLOWFAKE_PLUGINS (comma-separated); with $FLOWFAKE_DIR/no-init present
// no init event is printed.
//
// The planner (--output-format json) prints $FLOWFAKE_DIR/plan-<n>.json
// (n = 1, 2, ... per call) or plan.json as structured_output; a file
// starting with "ERROR <status>" makes it fail with that status, one
// starting with "ERRTEXT <text>" with an error result of no status. With
// $FLOWFAKE_DIR/planner-deny present its result also reports a Read
// permission denial (and a plan file "NOPLAN" then gives no plan). The
// resolver stage removes conflict marker lines (keeping both sides)
// unless $FLOWFAKE_DIR/resolve-give-up exists, after sleeping the
// milliseconds in $FLOWFAKE_DIR/resolve-sleep-ms if present; the synthesize stage
// writes report.html.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ChahwanSong/adhoc/internal/store"
)

func TestMain(m *testing.M) {
	if os.Getenv("FLOWFAKE_MODE") == "1" {
		os.Exit(fakeMain())
	}
	if os.Getenv("FLOWRUNNER_MODE") == "1" {
		os.Exit(runnerMain())
	}
	if ms, err := strconv.Atoi(os.Getenv("FLOWSLEEP_MS")); err == nil {
		// A stand-in for a long git command (TestRunWaitsForOrphanGit).
		time.Sleep(time.Duration(ms) * time.Millisecond)
		os.Exit(0)
	}
	os.Exit(runTests(m))
}

// runTests isolates git from the user's configuration, like gitx's tests.
func runTests(m *testing.M) int {
	dir, err := os.MkdirTemp("", "adhoc-flow-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(dir)
	cfg := filepath.Join(dir, "gitconfig")
	if err := os.WriteFile(cfg, []byte("[user]\n\tname = Adhoc Test\n\temail = adhoc@test.invalid\n[init]\n\tdefaultBranch = main\n[commit]\n\tgpgsign = false\n"), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	os.Setenv("GIT_CONFIG_GLOBAL", cfg)
	os.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, k := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL",
		"GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT",
		"ADHOC_FLOW", "ADHOC_FLOW_TASK", "ADHOC_FLOW_STAGE"} {
		os.Unsetenv(k)
	}
	return m.Run()
}

// call is one logged fake claude invocation.
type call struct {
	Argv      []string `json:"argv"`
	Cwd       string   `json:"cwd"`
	Flow      string   `json:"flow"`
	Task      string   `json:"task"`
	Stage     string   `json:"stage"`
	BG        string   `json:"bg"`
	StdinNull bool     `json:"stdinNull"`
	Prompt    string   `json:"prompt"`
	Session   string   `json:"session"`
	Resume    bool     `json:"resume"`
	Start     int64    `json:"start"`
	End       int64    `json:"end"`
	NoSession bool     `json:"noSession,omitempty"` // a --resume refused (strict-resume)
	MaxBudget float64  `json:"maxBudget,omitempty"` // --max-budget-usd
}

// seenEntry is one line of $FLOWFAKE_DIR/seen.jsonl (the seen directive).
type seenEntry struct {
	Task    string `json:"task"`
	Stage   string `json:"stage"`
	Cwd     string `json:"cwd"`
	Markers bool   `json:"markers"`
	At      int64  `json:"at"`
}

func fakeMain() int {
	dir := os.Getenv("FLOWFAKE_DIR")
	args := os.Args[1:]
	c := call{Argv: args, Flow: os.Getenv("ADHOC_FLOW"), Task: os.Getenv("ADHOC_FLOW_TASK"),
		Stage: os.Getenv("ADHOC_FLOW_STAGE"), BG: os.Getenv("CLAUDE_CODE_DISABLE_BACKGROUND_TASKS"),
		StdinNull: stdinIsDevNull(), Start: time.Now().UnixNano()}
	c.Cwd, _ = os.Getwd()
	var outFmt, schema string
	for i := 0; i < len(args); i++ {
		next := func() string {
			if i+1 < len(args) {
				i++
				return args[i]
			}
			return ""
		}
		switch args[i] {
		case "--output-format":
			outFmt = next()
		case "--session-id":
			c.Session = next()
		case "--resume":
			c.Session, c.Resume = next(), true
		case "--json-schema":
			schema = next()
		case "--max-budget-usd":
			c.MaxBudget, _ = strconv.ParseFloat(next(), 64)
		case "--":
			c.Prompt = strings.Join(args[i+1:], " ")
			i = len(args)
		}
	}
	appendJSON(filepath.Join(dir, "starts.jsonl"), call{Task: c.Task, Stage: c.Stage, Session: c.Session, Resume: c.Resume, Start: c.Start})
	defer func() {
		c.End = time.Now().UnixNano()
		appendJSON(filepath.Join(dir, "calls.jsonl"), c)
	}()
	if outFmt == "json" {
		if b, err := os.ReadFile(filepath.Join(dir, "planner-sleep-ms")); err == nil {
			ms, _ := strconv.Atoi(strings.TrimSpace(string(b)))
			time.Sleep(time.Duration(ms) * time.Millisecond)
		}
		return fakePlanner(dir)
	}
	return fakeWorker(dir, &c, schema)
}

// appendJSON appends v as one line to the file at path.
func appendJSON(path string, v any) {
	b, _ := json.Marshal(v)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err == nil {
		f.Write(append(b, '\n'))
		f.Close()
	}
}

func stdinIsDevNull() bool {
	var a, b syscall.Stat_t
	if syscall.Fstat(0, &a) != nil || syscall.Stat(os.DevNull, &b) != nil {
		return false
	}
	return a.Rdev == b.Rdev && a.Mode&syscall.S_IFMT == syscall.S_IFCHR
}

// counter increments and returns the named counter in dir.
func counter(dir, name string) int {
	p := filepath.Join(dir, "count-"+name)
	b, _ := os.ReadFile(p)
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	n++
	os.WriteFile(p, []byte(strconv.Itoa(n)), 0o600)
	return n
}

func fakePlanner(dir string) int {
	n := counter(dir, "planner")
	data, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("plan-%d.json", n)))
	if err != nil {
		data, err = os.ReadFile(filepath.Join(dir, "plan.json"))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake planner: no plan file")
		return 2
	}
	sid := uuid.NewString()
	if s, ok := strings.CutPrefix(string(data), "ERRTEXT "); ok {
		printJSON(map[string]any{"type": "result", "subtype": "error_max_structured_output_retries", "is_error": true,
			"session_id": sid, "errors": []string{strings.TrimSpace(s)}})
		return 1
	}
	if s, ok := strings.CutPrefix(string(data), "ERROR "); ok {
		status, _ := strconv.Atoi(strings.TrimSpace(s))
		printJSON(map[string]any{"type": "result", "subtype": "success", "is_error": true, "api_error_status": status,
			"terminal_reason": "api_error", "session_id": sid, "result": fmt.Sprintf("API Error: %d", status)})
		return 1
	}
	res := map[string]any{"type": "result", "subtype": "success", "is_error": false, "terminal_reason": "completed",
		"session_id": sid, "total_cost_usd": 0.002, "result": string(data), "usage": map[string]any{"input_tokens": 50}}
	if json.Valid(data) {
		res["structured_output"] = json.RawMessage(data)
	}
	if _, err := os.Stat(filepath.Join(dir, "planner-deny")); err == nil {
		res["permission_denials"] = []map[string]any{{"tool_name": "Read", "tool_use_id": "toolu_p",
			"tool_input": map[string]any{"file_path": "/etc/hosts"}}}
		if strings.TrimSpace(string(data)) == "NOPLAN" {
			res["result"] = "I could not read what I needed."
			delete(res, "structured_output")
		}
	}
	printJSON(res)
	return 0
}

func printJSON(v any) {
	b, _ := json.Marshal(v)
	os.Stdout.Write(append(b, '\n'))
}

func fakeWorker(dir string, c *call, schema string) int {
	sid := c.Session
	sessions := filepath.Join(dir, "sessions")
	if _, err := os.Stat(filepath.Join(dir, "strict-resume")); err == nil && c.Resume {
		if _, err := os.Stat(filepath.Join(sessions, sid)); err != nil {
			c.NoSession = true
			printJSON(map[string]any{"type": "result", "subtype": "error_during_execution", "is_error": true, "session_id": uuid.NewString(),
				"errors": []string{"No conversation found with session ID: " + sid}})
			return 1
		}
	}
	os.MkdirAll(sessions, 0o700)
	// A session remembers its first prompt: with resume-replays present,
	// a --resume acts on that prompt's directives again (a real claude
	// would carry on with the task it was given).
	session := filepath.Join(sessions, sid)
	if prev, err := os.ReadFile(session); err == nil && c.Resume {
		if _, err := os.Stat(filepath.Join(dir, "resume-replays")); err == nil {
			c.Prompt = string(prev) + "\n" + c.Prompt
		}
	} else {
		os.WriteFile(session, []byte(c.Prompt), 0o600)
	}
	printJSON(map[string]any{"type": "system", "subtype": "hook_started", "hook_event": "SessionStart"})
	nth := counter(dir, "calls-"+c.Task+"-"+c.Stage)
	for _, line := range strings.Split(c.Prompt, "\n") {
		f := strings.Fields(strings.TrimSpace(line))
		if len(f) == 4 && f[0] == "FAKE" && (f[1] == c.Stage || f[1] == "*") && f[2] == "hang-before-init" && f[3] == strconv.Itoa(nth) {
			time.Sleep(60 * time.Second)
		}
	}
	var plugins []map[string]any
	for _, name := range strings.Split(os.Getenv("FLOWFAKE_PLUGINS"), ",") {
		if name != "" {
			plugins = append(plugins, map[string]any{"name": name, "path": "/fake/" + name})
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "no-init")); err != nil {
		printJSON(map[string]any{"type": "system", "subtype": "init", "session_id": sid, "model": "fake", "tools": []string{"Bash", "Read", "Edit", "Write"},
			"plugins": plugins})
	}
	text := "done: " + c.Task
	var denials []map[string]any
	status := 0
	verdict := map[string]any{"verdict": "pass", "issues": []string{}}
	cost := 0.001
	var linger time.Duration
	usage := map[string]any{"input_tokens": 10, "output_tokens": 5, "cache_read_input_tokens": 85}
	for _, line := range strings.Split(c.Prompt, "\n") {
		f := strings.Fields(strings.TrimSpace(line))
		if len(f) < 3 || f[0] != "FAKE" || (f[1] != c.Stage && f[1] != "*") {
			continue
		}
		op, rest := f[2], strings.Join(f[3:], " ")
		switch op {
		case "sleep":
			ms, _ := strconv.Atoi(rest)
			time.Sleep(time.Duration(ms) * time.Millisecond)
		case "write":
			path, body, _ := strings.Cut(rest, " ")
			if filepath.IsAbs(path) || strings.HasPrefix(filepath.Clean(path), "..") {
				fmt.Fprintln(os.Stderr, "fake: refusing path", path)
				return 2
			}
			os.MkdirAll(filepath.Dir(path), 0o755)
			if err := os.WriteFile(path, []byte(body+"\n"), 0o644); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 2
			}
			printJSON(map[string]any{"type": "assistant", "session_id": sid, "message": map[string]any{
				"content": []map[string]any{{"type": "tool_use", "name": "Write", "id": "toolu_w", "input": map[string]any{"file_path": path}}}}})
		case "remove":
			if filepath.IsAbs(rest) || strings.HasPrefix(filepath.Clean(rest), "..") {
				fmt.Fprintln(os.Stderr, "fake: refusing path", rest)
				return 2
			}
			if err := os.Remove(rest); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 2
			}
		case "commit":
			for _, args := range [][]string{{"add", "-A"}, {"commit", "-q", "-m", rest}} {
				if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
					fmt.Fprintf(os.Stderr, "fake: git %s: %v\n%s", args[0], err, out)
					return 2
				}
			}
		case "deny":
			denials = append(denials, map[string]any{"tool_name": "Bash", "tool_use_id": "toolu_d",
				"tool_input": map[string]any{"command": rest, "description": "fake"}})
		case "error":
			status, _ = strconv.Atoi(rest)
		case "error-once":
			if counter(dir, "erronce-"+c.Task+"-"+c.Stage) == 1 {
				status, _ = strconv.Atoi(rest)
			}
		case "crash":
			fmt.Fprintln(os.Stderr, "fake: crash")
			return 3
		case "crash-once":
			if counter(dir, "crashonce-"+c.Task+"-"+c.Stage) == 1 {
				fmt.Fprintln(os.Stderr, "fake: crash")
				return 3
			}
		case "say":
			text = rest
		case "linger":
			ms, _ := strconv.Atoi(rest)
			linger = time.Duration(ms) * time.Millisecond
		case "seen":
			data, err := os.ReadFile(rest)
			appendJSON(filepath.Join(dir, "seen.jsonl"), seenEntry{Task: c.Task, Stage: c.Stage, Cwd: c.Cwd,
				Markers: err == nil && hasMarkers(data), At: time.Now().UnixNano()})
		case "status-loop":
			ms, _ := strconv.Atoi(rest)
			for end := time.Now().Add(time.Duration(ms) * time.Millisecond); time.Now().Before(end); {
				if out, err := exec.Command("git", "status").CombinedOutput(); err != nil {
					appendJSON(filepath.Join(dir, "status-errors.jsonl"), map[string]string{"task": c.Task, "err": err.Error(), "out": string(out)})
				}
			}
		case "spawn-setsid-hang":
			child := exec.Command("sleep", "60")
			child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			if err := child.Start(); err != nil {
				return 2
			}
			os.WriteFile(filepath.Join(dir, "setsid-"+c.Task+".pid"), []byte(strconv.Itoa(child.Process.Pid)), 0o600)
			time.Sleep(60 * time.Second)
		case "cost":
			cost, _ = strconv.ParseFloat(rest, 64)
		case "tokens":
			n, _ := strconv.Atoi(rest)
			usage = map[string]any{"input_tokens": n}
		case "assistant-tokens":
			n, _ := strconv.Atoi(rest)
			printJSON(map[string]any{"type": "assistant", "session_id": sid, "message": map[string]any{
				"id": "msg_" + uuid.NewString(), "content": []map[string]any{{"type": "text", "text": "working"}},
				"usage": map[string]any{"input_tokens": n}}})
		case "hang-silent", "hang-silent-once":
			if _, err := os.Stat(filepath.Join(dir, "no-hang")); err == nil {
				continue
			}
			if op == "hang-silent-once" && counter(dir, "hangonce-"+c.Task+"-"+c.Stage) > 1 {
				continue
			}
			time.Sleep(60 * time.Second)
		case "tick":
			ms, _ := strconv.Atoi(rest)
			for end := time.Now().Add(60 * time.Second); time.Now().Before(end); {
				printJSON(map[string]any{"type": "system", "subtype": "status", "status": "requesting"})
				time.Sleep(time.Duration(max(ms, 1)) * time.Millisecond)
			}
		case "fail":
			verdict = map[string]any{"verdict": "fail", "issues": []string{rest}}
		case "fail-once":
			if counter(dir, "failonce-"+c.Task) == 1 {
				verdict = map[string]any{"verdict": "fail", "issues": []string{rest}}
			}
		case "hang":
			if _, err := os.Stat(filepath.Join(dir, "no-hang")); err == nil {
				continue
			}
			os.WriteFile(filepath.Join(dir, "pid-"+c.Task+"-"+c.Stage+".pid"), []byte(strconv.Itoa(os.Getpid())), 0o600)
			time.Sleep(60 * time.Second)
		case "spawn-sleep":
			if _, err := os.Stat(filepath.Join(dir, "no-hang")); err == nil {
				continue
			}
			child := exec.Command("sleep", "60")
			if err := child.Start(); err != nil {
				return 2
			}
			os.WriteFile(filepath.Join(dir, "child-"+c.Task+".pid"), []byte(strconv.Itoa(child.Process.Pid)), 0o600)
			os.WriteFile(filepath.Join(dir, "pid-"+c.Task+".pid"), []byte(strconv.Itoa(os.Getpid())), 0o600)
			time.Sleep(60 * time.Second)
		}
	}
	switch c.Stage {
	case StageResolve:
		if b, err := os.ReadFile(filepath.Join(dir, "resolve-sleep-ms")); err == nil {
			ms, _ := strconv.Atoi(strings.TrimSpace(string(b)))
			time.Sleep(time.Duration(ms) * time.Millisecond)
		}
		if _, err := os.Stat(filepath.Join(dir, "resolve-give-up")); err != nil {
			unionResolve(".")
		}
	case StageSynthesize:
		os.WriteFile(ReportFile, []byte("<html><body>report</body></html>\n"), 0o644)
	}
	overBudget := c.MaxBudget > 0 && cost > c.MaxBudget
	if overBudget {
		cost = c.MaxBudget * 1.01
	}
	// Like claude, total_cost_usd is the session's: a --resume adds to it.
	total := cost
	if b, err := os.ReadFile(session + ".cost"); err == nil && c.Resume {
		prev, _ := strconv.ParseFloat(strings.TrimSpace(string(b)), 64)
		total += prev
	}
	os.WriteFile(session+".cost", []byte(strconv.FormatFloat(total, 'f', -1, 64)), 0o600)
	res := map[string]any{"type": "result", "subtype": "success", "session_id": sid, "total_cost_usd": total,
		"result": text, "permission_denials": denials, "usage": usage}
	if status != 0 {
		res["is_error"], res["api_error_status"], res["terminal_reason"] = true, status, "api_error"
		res["result"] = fmt.Sprintf("API Error: %d", status)
		printJSON(res)
		return 1
	}
	if overBudget {
		res["is_error"], res["subtype"] = true, "error_max_budget_usd"
		res["errors"] = []string{"Reached maximum budget"}
		delete(res, "result")
		printJSON(res)
		return 1
	}
	res["is_error"], res["terminal_reason"] = false, "completed"
	if schema != "" {
		res["structured_output"] = verdict
	}
	printJSON(res)
	time.Sleep(linger)
	return 0
}

// unionResolve drops conflict marker lines from every file under root.
func unionResolve(root string) {
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if d.IsDir() {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil || !hasMarkers(data) {
			return nil
		}
		var out []string
		for _, l := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(l, "<<<<<<< ") || strings.HasPrefix(l, ">>>>>>> ") || l == "=======" {
				continue
			}
			out = append(out, l)
		}
		os.WriteFile(p, []byte(strings.Join(out, "\n")), 0o644)
		return nil
	})
}

// ---- test helpers ----

type fake struct {
	dir    string // FLOWFAKE_DIR
	claude string // wrapper script
}

func newFake(t *testing.T) *fake {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	f := &fake{dir: filepath.Join(root, "state"), claude: filepath.Join(root, "bin", "claude")}
	for _, d := range []string{f.dir, filepath.Dir(f.claude)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// GORACE: under -race, the fake would linger 1 s after its call is
	// logged (the race runtime's exit delay), a window in which a stopped
	// runner loses a result the log already shows.
	script := fmt.Sprintf("#!/bin/sh\nGORACE=atexit_sleep_ms=0 FLOWFAKE_MODE=1 FLOWFAKE_DIR=%s exec %s \"$@\"\n", shq(f.dir), shq(exe))
	if err := os.WriteFile(f.claude, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(f.claude)+string(os.PathListSeparator)+os.Getenv("PATH"))
	return f
}

func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// setPlan makes the planner return p (n = 0: every call; else call n).
func (f *fake) setPlan(t *testing.T, n int, p any) {
	t.Helper()
	var data []byte
	switch v := p.(type) {
	case string:
		data = []byte(v)
	default:
		var err error
		if data, err = json.Marshal(v); err != nil {
			t.Fatal(err)
		}
	}
	name := "plan.json"
	if n > 0 {
		name = fmt.Sprintf("plan-%d.json", n)
	}
	if err := os.WriteFile(filepath.Join(f.dir, name), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func (f *fake) calls(t *testing.T) []call {
	t.Helper()
	fh, err := os.Open(filepath.Join(f.dir, "calls.jsonl"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	var out []call
	sc := bufio.NewScanner(fh)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		var c call
		if err := json.Unmarshal(sc.Bytes(), &c); err != nil {
			t.Fatalf("calls.jsonl: %v", err)
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start < out[j].Start })
	return out
}

// stageCalls filters calls by stage and (if not "") task.
func stageCalls(cs []call, stage, task string) []call {
	var out []call
	for _, c := range cs {
		if c.Stage == stage && (task == "" || c.Task == task) {
			out = append(out, c)
		}
	}
	return out
}

// maxOverlap is the most calls running at the same time.
func maxOverlap(cs []call) int {
	type ev struct {
		t int64
		d int
	}
	var evs []ev
	for _, c := range cs {
		evs = append(evs, ev{c.Start, 1}, ev{c.End, -1})
	}
	sort.Slice(evs, func(i, j int) bool {
		if evs[i].t != evs[j].t {
			return evs[i].t < evs[j].t
		}
		return evs[i].d < evs[j].d
	})
	cur, best := 0, 0
	for _, e := range evs {
		cur += e.d
		best = max(best, cur)
	}
	return best
}

type harness struct {
	t       *testing.T
	fake    *fake
	store   *store.Store
	engine  *Engine
	repo    string
	backoff []int
	dbPath  string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{t: t, fake: newFake(t)}
	h.dbPath = filepath.Join(t.TempDir(), "adhoc.db")
	st, err := store.Open(h.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	h.store = st
	h.repo = newGitRepo(t)
	h.engine = &Engine{
		Store: st, Claude: h.fake.claude, MaxWorkers: 4, GlobalSlots: 64,
		Dir: t.TempDir(), KillGrace: 300 * time.Millisecond,
		Backoff: func(n int) time.Duration {
			h.backoff = append(h.backoff, n)
			return 5 * time.Millisecond
		},
	}
	return h
}

// newGitRepo is a repository on main with one commit (README.md).
func newGitRepo(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "init")
	return realpath(t, dir)
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := gitErr(dir, args...)
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

func gitErr(dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "LC_ALL=C", "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func realpath(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// newFlow creates a flow on the harness repo.
func (h *harness) newFlow(id string, o Options) *store.Flow {
	h.t.Helper()
	f := &store.Flow{ID: id, Goal: "demo goal", Cwd: h.repo, State: FlowPending, OptionsJSON: o.JSON()}
	if err := h.store.CreateFlow(context.Background(), f); err != nil {
		h.t.Fatal(err)
	}
	return f
}

// run runs the flow and returns Run's error and the updates sent.
func (h *harness) run(ctx context.Context, id string) (error, []Update) {
	h.t.Helper()
	ch := make(chan Update, 16)
	var ups []Update
	done := make(chan struct{})
	go func() {
		for u := range ch {
			ups = append(ups, u)
		}
		close(done)
	}()
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	err := h.engine.Run(ctx, id, ch)
	close(ch)
	<-done
	return err, ups
}

func (h *harness) flow(id string) *store.Flow {
	h.t.Helper()
	f, err := h.store.GetFlow(context.Background(), id)
	if err != nil {
		h.t.Fatal(err)
	}
	return f
}

func (h *harness) tasks(id string) map[string]*store.FlowTask {
	h.t.Helper()
	ts, err := h.store.ListFlowTasks(context.Background(), id)
	if err != nil {
		h.t.Fatal(err)
	}
	m := map[string]*store.FlowTask{}
	for _, t := range ts {
		m[t.ID] = t
	}
	return m
}

func (h *harness) wantFlowState(id, want string) *store.Flow {
	h.t.Helper()
	f := h.flow(id)
	if f.State != want {
		var lines []string
		for _, t := range h.tasks(id) {
			lines = append(lines, fmt.Sprintf("%s=%s %s", t.ID, t.State, t.ResultJSON))
		}
		sort.Strings(lines)
		h.t.Fatalf("flow state = %s (error %q), want %s\ntasks:\n%s\nsummary:\n%s", f.State, f.Error, want, strings.Join(lines, "\n"), f.Summary)
	}
	return f
}

// task builds a plan task.
func ptask(id, role, kind, brief string, deps []string, files ...string) Task {
	if deps == nil {
		deps = []string{}
	}
	if files == nil {
		files = []string{}
	}
	return Task{ID: id, Title: "Task " + id, Role: role, Kind: kind, Deps: deps, Brief: brief, Acceptance: "it is done", Files: files}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
