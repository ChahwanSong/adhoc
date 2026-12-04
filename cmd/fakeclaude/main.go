// Command fakeclaude is a test double for the claude CLI used by daemon and
// e2e tests (plan v0.1 Task 9, v0.2 Task 6).
//
// It accepts claude's launch flags (--session-id, --resume/-r, -n/--name,
// --model, --permission-mode, --strict-mcp-config, --mcp-config,
// --plugin-dir, a positional prompt, "--"); unknown flags are ignored.
// Files live under $ADHOC_CLAUDE_HOME (default $HOME/.claude-fake, never
// ~/.claude):
//
//   - sessions/<pid>.json in claude's format (status idle|busy|waiting,
//     waitingFor, procStart = /proc/self/stat field 22), removed on exit;
//   - projects/<slug>/<uuid>.jsonl, created on the first prompt, with
//     claude's slug rule for the directory name.
//
// "fakeclaude --version" (or -v) prints Version like "claude --version" and
// exits 0 without logging a start (doctor's claude check runs it).
// "fakeclaude agents --json" prints $FAKECLAUDE_AGENTS (see runAgents),
// also without a start. "fakeclaude attach <id>" runs an interactive
// session named "attach <id>" (a stand-in for a background session).
// Assistant transcript records carry message.id, model and usage
// ($FAKECLAUDE_USAGE, see fakeUsage).
//
// Every start appends one JSON line to $FAKECLAUDE_LOG (if set):
//
//	{"argv":[args without program name],"pid":N,"cwd":"...","hasClaudeEnv":bool,
//	 "claudeEnv":[leaked var names],"adhocSid":"$ADHOC_SID",
//	 "maxSubagents":"$CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS" (omitted when unset),"ts":unix nanos}
//
// hasClaudeEnv reports CLAUDECODE, CLAUDE_CODE_* (except
// CLAUDE_CODE_PLUGIN_DIRS and CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS, which
// adhoc sets on purpose) or another var adhoc must scrub (CLAUDE_PID,
// CLAUDE_JOB_DIR, CLAUDE_EFFORT, AI_AGENT).
//
// Startup errors mirror claude: an existing transcript for --session-id in
// this directory prints "Error: Session ID U is already in use." and a
// missing one for --resume prints "No conversation found with session ID:
// U", both with exit 1.
//
// # Hooks
//
// Plugins come from --plugin-dir and $CLAUDE_CODE_PLUGIN_DIRS
// (colon-separated absolute paths). Each plugin's hooks/hooks.json command
// hooks run like in claude: exec form (command + args, no shell) or shell
// form (command only, via /bin/sh -c), ${CLAUDE_PLUGIN_ROOT} and
// ${CLAUDE_PROJECT_DIR} expanded, matchers applied, the payload as JSON on
// stdin (shaped like testdata/fixtures/plugin/hook-stdin.redacted.jsonl:
// session_id, transcript_path, cwd, hook_event_name, prompt_id,
// permission_mode plus the event's fields; permission_mode is left out
// when $FAKECLAUDE_NO_PERMISSION_MODE=1), env CLAUDE_PLUGIN_ROOT,
// CLAUDE_PROJECT_DIR, CLAUDE_PID, CLAUDE_CODE_SESSION_ID and CLAUDECODE=1
// on top of fakeclaude's own, stdout/stderr discarded. The hook's parent is
// fakeclaude, so its ppid is the claude pid. Sync hooks are awaited (up to
// their timeout, default 10 s); "async": true hooks are not. SessionStart
// (startup|resume) fires once the session is up and SessionEnd on exit:
// prompt_input_exit for /exit and Ctrl-D, other for stdin EOF, "/fake exit
// 0" and fatal signals, none for "/fake exit N" with N != 0 (a crash). Exit
// waits up to 1.5 s for running hooks.
//
// A sync SessionStart or UserPromptSubmit hook that exits 0 may add context
// for the model by printing {"hookSpecificOutput": {"hookEventName":
// "<event>", "additionalContext": "..."}} (claude's documented format;
// other output is ignored). The fake has no model, so it shows a line
// "⎿  <event> hook context (N chars): <first line>" and appends
// {"pid":N,"adhocSid":"...","sessionId":"...","event":"UserPromptSubmit",
// "prompt":"...","source":"...","orchestration":bool,"context":"...","ts":N}
// to $FAKECLAUDE_CONTEXTLOG (default $FAKECLAUDE_LOG + ".context");
// orchestration reports whether the context contains adhoc's protocol
// marker "[adhoc] Orchestration mode is ON".
//
// A sync PreToolUse hook that exits 0 may decide on the tool call by
// printing {"hookSpecificOutput": {"hookEventName": "PreToolUse",
// "permissionDecision": "allow"|"ask"|"deny", "permissionDecisionReason":
// "..."}}; with several, deny wins over ask over allow. "/fake bash" acts
// on it (below); other tool commands ignore it.
//
// # Screen and input
//
// The UI uses the alternate screen with a header "fakeclaude <name>
// <uuid8>", status lines and a "❯ " prompt. Input comes from the tty in raw
// mode, or line by line when stdin is not a terminal. Every turn fires
// UserPromptSubmit and ends with Stop (last_assistant_message,
// background_tasks). Input commands:
//
//	/fake busy N              busy for N seconds (fractions allowed)
//	/fake tool [Name] [N] [fail]
//	                          PreToolUse(Name, default Bash), N s (default 1),
//	                          PostToolUse (or PostToolUseFailure with "fail")
//	/fake bash <command>      PreToolUse(Bash) with tool_input.command = the
//	                          rest of the line, acting on the permission
//	                          decision of the sync PreToolUse hooks like
//	                          claude: "deny" skips the tool (no PostToolUse)
//	                          and shows the reason, "ask" shows the
//	                          permission dialog (as "/fake perm") with the
//	                          reason, "allow" or none runs it. Each decision
//	                          is appended to $FAKECLAUDE_DECISIONLOG
//	                          (default $FAKECLAUDE_LOG + ".decisions") as
//	                          {"pid":N,"adhocSid":"...","sessionId":"...",
//	                          "tool":"Bash","command":"...","decision":
//	                          "allow"|"ask"|"deny"|"","reason":"...","ts":N}
//	/fake perm [Name] [N]     PreToolUse + PermissionRequest, sessions file
//	                          waiting "permission prompt", the permission
//	                          dialog on screen, Notification(permission_prompt)
//	                          after 6 s ($FAKECLAUDE_PERM_NOTIFY_SECS, <= 0 off).
//	                          "y" approves: busy, PostToolUse after N s
//	                          (default 1), Stop. "n" or Esc denies like
//	                          claude's Esc: NO hook, sessions file idle, screen
//	                          "Interrupted · What should Claude do instead?"
//	/fake ask                 PreToolUse(AskUserQuestion), waiting "input needed"
//	                          until any line (then PostToolUse, a reply, Stop)
//	/fake subagents [n] [N]   n (default 2) background agents: PreToolUse(Agent),
//	                          SubagentStart, PostToolUse(Agent) each, Stop with
//	                          background_tasks=n; after N s (default 2)
//	                          SubagentStop each, then an automatic turn: one
//	                          "<task-notification>" UserPromptSubmit per agent,
//	                          Stop, SubagentStop with agent_type ""
//	/fake orchestrate [N]     like "/fake subagents" with two agents of types
//	                          adhoc:implementer and adhoc:reviewer, which
//	                          report back after N s (default 3)
//	/fake write <path> [title]
//	                          a Write tool call (tool_input.file_path = path)
//	                          that creates an HTML file titled title
//	                          (relative paths: in the cwd), PostToolUse, Stop
//	/fake fail [error]        a turn ending in StopFailure (default api_error)
//	/fake clear, /clear       SessionEnd(clear), new session id, SessionStart(clear)
//	/fake compact [N], /compact
//	                          PreCompact, N s busy, SessionStart(compact), PostCompact
//	/fake exit N              exit with status N
//	/exit                     exit 0 and print the resume hint
//	other text                a prompt: busy 1s, then idle
//
// Esc also interrupts a busy turn (no Stop). Lines typed while busy are
// queued. The positional prompt is the first input. SIGHUP exits 129
// (SIGTERM 143, SIGINT 130) after removing the sessions file; stdin EOF
// exits 0 once idle. $FAKECLAUDE_HUP_DELAY (seconds) delays the exit on a
// hangup, like slow SessionEnd hooks; exits are logged to
// $FAKECLAUDE_LOG.exits.
//
// # Headless
//
// With -p (or --print) before "--", fakeclaude acts like `claude -p` for the
// flow engine (plan v0.8): no UI, no sessions file, no hooks; stdin is not
// read. The prompt is everything after "--" (else the positional words).
// It prints one turn as --output-format json (a single result object) or
// stream-json (system init, assistant messages, result), with session_id,
// total_cost_usd, permission_denials, terminal_reason and, with
// --json-schema, structured_output. --session-id U refuses an existing
// transcript and --resume U a missing one, as above; the turn's prompt and
// reply are appended to the transcript unless --no-session-persistence. A
// resumed call also sees the user prompts of the transcript, so the
// directives of the original brief apply again.
//
// The planner is the call with $ADHOC_FLOW_STAGE "plan" (or no stage and
// --output-format json): its structured_output is the plan from a prompt
// line "FAKE plan file <path>" or "FAKE plan json <one-line json>", else
// the file $FAKECLAUDE_PLAN; "FAKE plan error <status>" fails it with that
// API status. Other calls act on prompt lines "FAKE <stage> <op> [args]"
// for their stage ("*" = any):
//
//	sleep <ms>            wait
//	sleep-once <ms>       wait, only on the first call for flow+task+stage
//	write <path> <text>   write text+"\n" to path (relative, inside the cwd)
//	deny <command>        report a Bash permission denial
//	error <status>        fail with api_error_status (exit 1)
//	crash, crash-once     exit 3 without a result (once: first call only)
//	say <text>            the result text
//	fail <issue>          verdict fail (structured_output, --json-schema)
//	fail-once <issue>     the same, only on the first call
//
// The resolve stage drops conflict marker lines (keeping both sides) and
// the synthesize stage writes report.html in its cwd. Every headless call
// appends {"pid","flow","task","stage","format","session","resume","mode",
// "allowed","cwd","exit","start","end"} (unix nanos) to $FAKECLAUDE_FLOWLOG
// (default $FAKECLAUDE_LOG + ".flow"); the "once" state lives in
// <fake home>/headless.
//
// # Trust dialog
//
// --fake-trust-dialog shows claude's workspace trust dialog ("Quick safety
// check", "❯ No, exit" / "Yes, I trust this folder") before anything else,
// with no sessions file and no hooks. Down/Up move the selection, Enter
// confirms: "Yes" starts the session normally; "No" (the default), Esc or
// Ctrl-C exit 1. Every key received meanwhile is appended to
// $FAKECLAUDE_KEYLOG (default $FAKECLAUDE_LOG + ".keys") as
// {"pid":N,"adhocSid":"...","mode":"trust","key":"Down"}, with tmux key
// names. Through a pipe, the lines "Down", "Up", "Enter" (or empty) and
// "Esc" stand for those keys.
package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
)

type options struct {
	sessionID string
	resume    bool
	name      string
	model     string
	permMode  string
	mcpConfig []string
	strictMCP bool
	prompt    string
	// pluginDirs are --plugin-dir values; hooks also come from
	// $CLAUDE_CODE_PLUGIN_DIRS.
	pluginDirs []string
	// trustDialog (--fake-trust-dialog) shows the workspace trust dialog
	// before the session starts.
	trustDialog bool
}

// valueFlags take one argument; --mcp-config and --add-dir are variadic
// like in claude's CLI.
var valueFlags = map[string]bool{
	"--session-id": true, "--resume": true, "-r": true, "-n": true, "--name": true,
	"--model": true, "--permission-mode": true, "--plugin-dir": true, "--settings": true,
	"--append-system-prompt": true, "--system-prompt": true, "--fallback-model": true,
	"--mcp-config": true, "--add-dir": true,
}

var variadicFlags = map[string]bool{"--mcp-config": true, "--add-dir": true}

func parseArgs(args []string) (options, error) {
	var o options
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
		case !valueFlags[flag]:
			continue // unknown or boolean flag
		case hasVal:
			vals = []string{val}
		case variadicFlags[flag]:
			for i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				vals = append(vals, args[i])
			}
			if len(vals) == 0 {
				return o, fmt.Errorf("error: option '%s' argument missing", flag)
			}
		case i+1 < len(args):
			i++
			vals = []string{args[i]}
		default:
			return o, fmt.Errorf("error: option '%s' argument missing", flag)
		}
		switch flag {
		case "--session-id":
			o.sessionID = vals[0]
		case "--resume", "-r":
			o.sessionID, o.resume = vals[0], true
		case "-n", "--name":
			o.name = vals[0]
		case "--model":
			o.model = vals[0]
		case "--permission-mode":
			o.permMode = vals[0]
		case "--mcp-config":
			o.mcpConfig = append(o.mcpConfig, vals...)
		case "--plugin-dir":
			o.pluginDirs = append(o.pluginDirs, vals[0])
		}
	}
	for _, a := range args {
		switch a {
		case "--strict-mcp-config":
			o.strictMCP = true
		case "--fake-trust-dialog":
			o.trustDialog = true
		}
		if a == "--" {
			break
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

func main() {
	os.Exit(run(os.Args[1:]))
}

// Version is what --version prints, shaped like claude's output.
const Version = "2.1.999 (fakeclaude)"

func run(args []string) int {
	if len(args) == 1 && (args[0] == "--version" || args[0] == "-v") {
		fmt.Println(Version)
		return 0
	}
	if sub, _ := subcommand(args); sub == "agents" {
		return runAgents(args)
	}
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakeclaude:", err)
		return 1
	}
	logStart(args, cwd)
	if isHeadless(args) {
		return runHeadless(args, cwd)
	}

	opts, err := parseArgs(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if sub, rest := subcommand(args); sub == "attach" {
		// `claude attach <id>`: an interactive session standing for the
		// background session, without a prompt.
		if len(rest) == 0 {
			fmt.Fprintln(os.Stderr, "error: missing required argument 'id'")
			return 1
		}
		opts.prompt, opts.name = "", "attach "+rest[0]
	}
	home, err := fakeHome()
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakeclaude:", err)
		return 2
	}

	s := &session{home: home, cwd: cwd, name: opts.name, id: opts.sessionID, started: time.Now(), model: opts.model}
	source := "startup"
	switch {
	case opts.resume:
		path, ok := s.findTranscript()
		if !ok {
			fmt.Fprintf(os.Stderr, "No conversation found with session ID: %s\n", s.id)
			return 1
		}
		s.transcript = path
		source = "resume"
		if s.name == "" {
			s.name = lastCustomTitle(path)
		}
	case s.id != "":
		if _, err := os.Stat(s.ownTranscriptPath()); err == nil {
			fmt.Fprintf(os.Stderr, "Error: Session ID %s is already in use.\n", s.id)
			return 1
		}
	default:
		s.id = uuid.NewString()
	}

	// Catch signals before the sessions file exists so it is always removed.
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGINT, syscall.SIGWINCH)
	s.procStart = selfProcStart()
	s.status = "idle"
	// Like claude, there is no sessions file while the trust dialog is up.
	if !opts.trustDialog {
		if err := s.writeSessionFile(); err != nil {
			fmt.Fprintln(os.Stderr, "fakeclaude:", err)
			return 1
		}
	}

	ui, err := newTerminal()
	if err != nil {
		s.removeSessionFile()
		fmt.Fprintln(os.Stderr, "fakeclaude:", err)
		return 1
	}
	hooks, hookErrs := loadHooks(pluginDirs(opts.pluginDirs, os.Getenv(envPluginDirs), cwd))
	a := &app{
		s: s, ui: ui, sigs: sigs,
		hooks:     newHookRunner(hooks, cwd, os.Environ()),
		model:     cmp.Or(opts.model, "claude-fake"),
		permMode:  cmp.Or(opts.permMode, "default"),
		permDelay: permNotifyDelay(),
	}
	for _, err := range hookErrs {
		ui.echo("  hook config error: " + err.Error())
	}
	if strings.TrimSpace(opts.prompt) != "" {
		a.queue = append(a.queue, opts.prompt)
	}
	if opts.trustDialog {
		a.trust = &trustDialog{source: source}
	} else {
		a.startSession(source)
	}
	return a.loop()
}

// subcommand returns the first positional argument (flags such as
// --fake-trust-dialog a wrapper adds are skipped) and the arguments after
// it; "" when there is none or "--" comes first.
func subcommand(args []string) (string, []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			return "", nil
		case strings.HasPrefix(a, "-"):
			if valueFlags[a] {
				i++ // its value (--model x)
			}
		default:
			return a, args[i+1:]
		}
	}
	return "", nil
}

// runAgents is `claude agents --json`: it prints the file
// $FAKECLAUDE_AGENTS (an empty list when unset), exits with
// $FAKECLAUDE_AGENTS_EXIT when set (stderr "unknown command 'agents'"
// for 1, like a claude without the command), sleeps
// $FAKECLAUDE_AGENTS_SLEEP seconds first, and appends one line per call
// to $FAKECLAUDE_LOG + ".agents". It logs no start (it is not a session).
func runAgents(args []string) int {
	if log := os.Getenv("FAKECLAUDE_LOG"); log != "" {
		line, _ := json.Marshal(map[string]any{"argv": args, "pid": os.Getpid(), "ts": time.Now().UnixNano()})
		if f, err := os.OpenFile(log+".agents", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
			_, _ = f.Write(append(line, '\n'))
			_ = f.Close()
		}
	}
	if v, err := strconv.ParseFloat(os.Getenv("FAKECLAUDE_AGENTS_SLEEP"), 64); err == nil && v > 0 {
		time.Sleep(time.Duration(v * float64(time.Second)))
	}
	if code, err := strconv.Atoi(os.Getenv("FAKECLAUDE_AGENTS_EXIT")); err == nil && code != 0 {
		fmt.Fprintln(os.Stderr, "error: unknown command 'agents'")
		return code
	}
	data := []byte("[]\n")
	if p := os.Getenv("FAKECLAUDE_AGENTS"); p != "" {
		b, err := os.ReadFile(p)
		if err != nil {
			fmt.Fprintln(os.Stderr, "fakeclaude:", err)
			return 1
		}
		data = b
	}
	_, _ = os.Stdout.Write(data)
	return 0
}

// permNotifyDelay is how long a permission prompt waits before the
// Notification(permission_prompt) hook (6 s in claude). The environment
// variable FAKECLAUDE_PERM_NOTIFY_SECS overrides it; 0 or less disables it.
func permNotifyDelay() time.Duration {
	if v, err := strconv.ParseFloat(os.Getenv("FAKECLAUDE_PERM_NOTIFY_SECS"), 64); err == nil {
		return time.Duration(v * float64(time.Second))
	}
	return 6 * time.Second
}

// fakeHome resolves $ADHOC_CLAUDE_HOME or $HOME/.claude-fake and refuses
// the real ~/.claude so a misconfigured test can never write there.
func fakeHome() (string, error) {
	userHome := os.Getenv("HOME")
	home := os.Getenv("ADHOC_CLAUDE_HOME")
	if home == "" {
		if userHome == "" {
			return "", errors.New("neither ADHOC_CLAUDE_HOME nor HOME is set")
		}
		home = filepath.Join(userHome, ".claude-fake")
	}
	home, err := filepath.Abs(home)
	if err != nil {
		return "", err
	}
	if userHome != "" && home == filepath.Join(userHome, ".claude") {
		return "", fmt.Errorf("refusing to use the real claude home %s", home)
	}
	return home, nil
}
