package main

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// headlessOpts are the flags of a `claude -p` call that the headless fake
// understands (the flow engine's planner and workers, plan v0.8).
type headlessOpts struct {
	outputFormat  string // "json" (planner) or "stream-json" (workers)
	sessionID     string
	resume        bool
	schema        string // --json-schema
	noPersistence bool   // --no-session-persistence
	permMode      string
	model         string
	allowed       []string
	prompt        string
}

// headlessValueFlags take one argument; --allowedTools and its aliases are
// variadic like in claude's CLI.
var headlessValueFlags = map[string]bool{
	"--output-format": true, "--session-id": true, "--resume": true, "-r": true, "--json-schema": true,
	"--permission-mode": true, "--permission-prompts": true, "--model": true, "--input-format": true,
	"--max-turns": true, "--max-budget-usd": true, "--append-system-prompt": true, "--system-prompt": true,
	"--fallback-model": true, "--settings": true, "--plugin-dir": true,
}

var headlessVariadic = map[string]bool{
	"--allowedTools": true, "--allowed-tools": true, "--disallowedTools": true, "--disallowed-tools": true,
	"--add-dir": true, "--mcp-config": true,
}

// isHeadless reports whether args ask for print mode (-p / --print) before
// a "--".
func isHeadless(args []string) bool {
	for _, a := range args {
		switch a {
		case "--":
			return false
		case "-p", "--print":
			return true
		}
	}
	return false
}

func parseHeadless(args []string) (headlessOpts, error) {
	var o headlessOpts
	var positional []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			positional = append(positional, a)
			continue
		}
		flag, val, hasVal := strings.Cut(a, "=")
		var vals []string
		switch {
		case headlessVariadic[flag]:
			if hasVal {
				vals = []string{val}
				break
			}
			for i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				vals = append(vals, args[i])
			}
		case !headlessValueFlags[flag]:
			if flag == "--no-session-persistence" {
				o.noPersistence = true
			}
			continue
		case hasVal:
			vals = []string{val}
		case i+1 < len(args):
			i++
			vals = []string{args[i]}
		default:
			return o, fmt.Errorf("error: option '%s' argument missing", flag)
		}
		switch flag {
		case "--output-format":
			o.outputFormat = vals[0]
		case "--session-id":
			o.sessionID = vals[0]
		case "--resume", "-r":
			o.sessionID, o.resume = vals[0], true
		case "--json-schema":
			o.schema = vals[0]
		case "--permission-mode":
			o.permMode = vals[0]
		case "--model":
			o.model = vals[0]
		case "--allowedTools", "--allowed-tools":
			o.allowed = append(o.allowed, vals...)
		}
	}
	o.prompt = strings.Join(positional, " ")
	if o.sessionID != "" {
		if _, err := uuid.Parse(o.sessionID); err != nil {
			return o, errors.New("Error: Invalid session ID. Must be a valid UUID.")
		}
	}
	return o, nil
}

// headlessCall is one line of the flow log ($FAKECLAUDE_FLOWLOG, default
// $FAKECLAUDE_LOG + ".flow").
type headlessCall struct {
	PID     int      `json:"pid"`
	Flow    string   `json:"flow"`
	Task    string   `json:"task"`
	Stage   string   `json:"stage"`
	Format  string   `json:"format"`
	Session string   `json:"session"`
	Resume  bool     `json:"resume"`
	Mode    string   `json:"mode"`
	Allowed []string `json:"allowed"`
	Cwd     string   `json:"cwd"`
	Exit    int      `json:"exit"`
	Start   int64    `json:"start"`
	End     int64    `json:"end"`
}

func flowLogPath() string {
	if p := os.Getenv("FAKECLAUDE_FLOWLOG"); p != "" {
		return p
	}
	if p := os.Getenv("FAKECLAUDE_LOG"); p != "" {
		return p + ".flow"
	}
	return ""
}

// runHeadless is `fakeclaude -p ...`: one non-interactive turn printed as
// claude's json or stream-json output (see the package comment, Headless).
func runHeadless(args []string, cwd string) (code int) {
	o, err := parseHeadless(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	home, err := fakeHome()
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakeclaude:", err)
		return 2
	}
	c := headlessCall{PID: os.Getpid(), Flow: os.Getenv("ADHOC_FLOW"), Task: os.Getenv("ADHOC_FLOW_TASK"),
		Stage: os.Getenv("ADHOC_FLOW_STAGE"), Format: o.outputFormat, Session: o.sessionID, Resume: o.resume,
		Mode: o.permMode, Allowed: o.allowed, Cwd: cwd, Start: time.Now().UnixNano()}
	if c.Allowed == nil {
		c.Allowed = []string{}
	}
	defer func() {
		if path := flowLogPath(); path != "" {
			c.Exit, c.End = code, time.Now().UnixNano()
			if line, err := json.Marshal(c); err == nil {
				_ = appendLine(path, line, 0o755)
			}
		}
	}()

	h := &headless{o: o, home: home, cwd: cwd, call: &c}
	return h.run()
}

type headless struct {
	o    headlessOpts
	home string
	cwd  string
	call *headlessCall
	s    *session // nil with --no-session-persistence
}

func (h *headless) run() int {
	prompt := h.o.prompt
	sid := h.o.sessionID
	if !h.o.noPersistence {
		h.s = &session{home: h.home, cwd: h.cwd, id: sid}
		switch {
		case h.o.resume:
			path, ok := h.s.findTranscript()
			if !ok {
				fmt.Fprintf(os.Stderr, "No conversation found with session ID: %s\n", sid)
				return 1
			}
			h.s.transcript = path
			// A resumed session knows its earlier prompts: their
			// directives apply again ("-once" ones only once).
			prompt = strings.Join(append(userPrompts(path), prompt), "\n")
		case sid != "":
			if fileExists(h.s.ownTranscriptPath()) {
				fmt.Fprintf(os.Stderr, "Error: Session ID %s is already in use.\n", sid)
				return 1
			}
		default:
			h.s.id = uuid.NewString()
		}
		sid = h.s.id
		h.s.appendUser(h.o.prompt)
	}
	if sid == "" {
		sid = uuid.NewString()
	}
	h.call.Session = sid
	if h.call.Stage == "plan" || h.call.Stage == "" && h.o.outputFormat == "json" {
		return h.planner(sid, prompt)
	}
	return h.worker(sid, prompt)
}

// userPrompts returns the user messages of a transcript, oldest first.
func userPrompts(path string) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 16<<20)
	for sc.Scan() {
		var rec struct {
			Type    string `json:"type"`
			Message struct {
				Content any `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(sc.Bytes(), &rec) != nil || rec.Type != "user" {
			continue
		}
		if s, ok := rec.Message.Content.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// directive is one "FAKE <stage> <op> [args]" line of the prompt.
type directive struct{ op, arg string }

// directives returns the prompt's directives for stage ("*" matches every
// stage).
func directives(prompt, stage string) []directive {
	var out []directive
	for _, line := range strings.Split(prompt, "\n") {
		f := strings.Fields(strings.TrimSpace(line))
		if len(f) < 3 || f[0] != "FAKE" || (f[1] != stage && f[1] != "*") {
			continue
		}
		out = append(out, directive{op: f[2], arg: strings.Join(f[3:], " ")})
	}
	return out
}

// once reports whether this is the first time name is asked for (a
// counter file under the fake home).
func (h *headless) once(name string) bool {
	dir := filepath.Join(h.home, "headless")
	_ = os.MkdirAll(dir, 0o700)
	p := filepath.Join(dir, "once-"+strings.NewReplacer("/", "_", " ", "_").Replace(name))
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return false
	}
	f.Close()
	return true
}

func (h *headless) onceKey(op string) string {
	return strings.Join([]string{h.call.Flow, h.call.Task, h.call.Stage, op}, "-")
}

func printLine(v any) {
	b, _ := json.Marshal(v)
	os.Stdout.Write(append(b, '\n'))
}

// planner prints the plan named by a "FAKE plan file <path>" or "FAKE plan
// json <json>" directive (or $FAKECLAUDE_PLAN, a file) as the
// structured_output of a json result.
func (h *headless) planner(sid, prompt string) int {
	var data []byte
	for _, d := range directives(prompt, "plan") {
		switch d.op {
		case "file":
			b, err := os.ReadFile(d.arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, "fakeclaude: plan:", err)
				return 2
			}
			data = b
		case "json":
			data = []byte(d.arg)
		case "error":
			status, _ := strconv.Atoi(d.arg)
			printLine(map[string]any{"type": "result", "subtype": "success", "is_error": true, "api_error_status": status,
				"terminal_reason": "api_error", "session_id": sid, "result": fmt.Sprintf("API Error: %d", status)})
			return 1
		case "sleep":
			ms, _ := strconv.Atoi(d.arg)
			time.Sleep(time.Duration(ms) * time.Millisecond)
		}
	}
	if data == nil {
		if p := os.Getenv("FAKECLAUDE_PLAN"); p != "" {
			b, err := os.ReadFile(p)
			if err != nil {
				fmt.Fprintln(os.Stderr, "fakeclaude: plan:", err)
				return 2
			}
			data = b
		}
	}
	if data == nil {
		fmt.Fprintln(os.Stderr, "fakeclaude: no plan (FAKE plan file|json directive or $FAKECLAUDE_PLAN)")
		return 2
	}
	data = bytes.TrimSpace(data)
	res := map[string]any{"type": "result", "subtype": "success", "is_error": false, "terminal_reason": "completed",
		"session_id": sid, "total_cost_usd": 0.002, "result": string(data)}
	if json.Valid(data) {
		res["structured_output"] = json.RawMessage(data)
	}
	printLine(res)
	return 0
}

// worker prints a stream-json turn and acts on the prompt's directives for
// $ADHOC_FLOW_STAGE.
func (h *headless) worker(sid, prompt string) int {
	stage := h.call.Stage
	stream := h.o.outputFormat == "stream-json"
	emit := func(v any) {
		if stream {
			printLine(v)
		}
	}
	emit(map[string]any{"type": "system", "subtype": "init", "session_id": sid, "cwd": h.cwd,
		"model": h.o.model, "permissionMode": h.o.permMode, "tools": []string{"Bash", "Read", "Edit", "Write"},
		"plugins": envPlugins()})
	text := "done: " + cmp.Or(h.call.Task, stage, "turn")
	var denials []map[string]any
	status := 0
	verdict := map[string]any{"verdict": "pass", "issues": []string{}}
	for _, d := range directives(prompt, stage) {
		switch d.op {
		case "sleep":
			ms, _ := strconv.Atoi(d.arg)
			time.Sleep(time.Duration(ms) * time.Millisecond)
		case "sleep-once":
			if h.once(h.onceKey("sleep")) {
				ms, _ := strconv.Atoi(d.arg)
				time.Sleep(time.Duration(ms) * time.Millisecond)
			}
		case "write":
			path, body, _ := strings.Cut(d.arg, " ")
			if path == "" || filepath.IsAbs(path) || strings.HasPrefix(filepath.Clean(path), "..") {
				fmt.Fprintln(os.Stderr, "fakeclaude: refusing path", path)
				return 2
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				fmt.Fprintln(os.Stderr, "fakeclaude:", err)
				return 2
			}
			if err := os.WriteFile(path, []byte(body+"\n"), 0o644); err != nil {
				fmt.Fprintln(os.Stderr, "fakeclaude:", err)
				return 2
			}
			emit(map[string]any{"type": "assistant", "session_id": sid, "message": map[string]any{
				"role": "assistant", "content": []map[string]any{{"type": "tool_use", "name": "Write",
					"id": "toolu_" + uuid.NewString()[:8], "input": map[string]any{"file_path": path}}}}})
		case "deny":
			denials = append(denials, map[string]any{"tool_name": "Bash", "tool_use_id": "toolu_d",
				"tool_input": map[string]any{"command": d.arg, "description": "fake"}})
		case "error":
			status, _ = strconv.Atoi(d.arg)
		case "crash":
			fmt.Fprintln(os.Stderr, "fakeclaude: crash")
			return 3
		case "crash-once":
			if h.once(h.onceKey("crash")) {
				fmt.Fprintln(os.Stderr, "fakeclaude: crash")
				return 3
			}
		case "say":
			text = d.arg
		case "fail":
			verdict = map[string]any{"verdict": "fail", "issues": []string{d.arg}}
		case "fail-once":
			if h.once(h.onceKey("fail")) {
				verdict = map[string]any{"verdict": "fail", "issues": []string{d.arg}}
			}
		}
	}
	switch stage {
	case "resolve":
		unionResolve(h.cwd)
	case "synthesize":
		_ = os.WriteFile(filepath.Join(h.cwd, "report.html"), []byte("<html><body>fake report</body></html>\n"), 0o644)
	}
	emit(map[string]any{"type": "assistant", "session_id": sid, "message": map[string]any{
		"role": "assistant", "content": []map[string]any{{"type": "text", "text": text}}}})
	if h.s != nil {
		h.s.appendAssistant(text)
	}
	if denials == nil {
		denials = []map[string]any{}
	}
	res := map[string]any{"type": "result", "subtype": "success", "session_id": sid, "total_cost_usd": 0.001,
		"num_turns": 1, "result": text, "permission_denials": denials}
	if status != 0 {
		res["is_error"], res["api_error_status"], res["terminal_reason"] = true, status, "api_error"
		res["result"] = fmt.Sprintf("API Error: %d", status)
		printLine(res)
		return 1
	}
	res["is_error"], res["terminal_reason"] = false, "completed"
	if h.o.schema != "" {
		res["structured_output"] = verdict
	}
	printLine(res)
	return 0
}

// unionResolve drops git conflict marker lines from every file under root
// (keeping both sides), like a resolver that merges both intents.
func unionResolve(root string) {
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil || !bytes.Contains(data, []byte("<<<<<<< ")) {
			return nil
		}
		var out []string
		for _, l := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(l, "<<<<<<< ") || strings.HasPrefix(l, ">>>>>>> ") || l == "=======" {
				continue
			}
			out = append(out, l)
		}
		return os.WriteFile(p, []byte(strings.Join(out, "\n")), 0o644)
	})
}

// envPlugins lists the plugins of the directories in
// $CLAUDE_CODE_PLUGIN_DIRS like claude's init event does ({name, path}),
// read from each directory's .claude-plugin/plugin.json.
func envPlugins() []map[string]any {
	out := []map[string]any{}
	for _, dir := range strings.Split(os.Getenv("CLAUDE_CODE_PLUGIN_DIRS"), ":") {
		if dir == "" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, ".claude-plugin", "plugin.json"))
		if err != nil {
			continue
		}
		var m struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(data, &m) == nil && m.Name != "" {
			out = append(out, map[string]any{"name": m.Name, "path": dir})
		}
	}
	return out
}
