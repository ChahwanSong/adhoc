package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
)

// app is the single-threaded event loop: input, turn steps, timers and
// signals. Hooks are emitted from the loop only.
type app struct {
	s     *session
	ui    *terminal
	sigs  chan os.Signal
	hooks *hookRunner

	model     string        // SessionStart "model"
	permMode  string        // "permission_mode" of turn events
	permDelay time.Duration // Notification(permission_prompt) delay; <= 0 = never

	queue     []string // lines typed while not idle
	auto      []string // <task-notification> prompts waiting for an automatic turn
	eof       bool
	hint      bool   // print the resume hint on exit (/exit, Ctrl-D)
	endReason string // SessionEnd reason of a requested exit ("" = none, e.g. a crash)
	started   bool   // SessionStart was emitted and SessionEnd is still due
	trust     *trustDialog

	// The current turn: steps run one by one, each after its delay. A
	// step that leaves the status "waiting" pauses the turn until the user
	// answers.
	steps    []step
	stepT    *time.Timer
	promptID string
	tool     toolCall // the tool call in progress (name "" = none)
	waitOn   string   // "perm" or "ask" while status is waiting
	notifyT  *time.Timer

	// Background subagents still running after their turn's Stop.
	bg  []subagent
	bgT *time.Timer
}

type step struct {
	after time.Duration
	do    func()
}

type toolCall struct {
	name     string
	id       string
	input    map[string]any
	started  time.Time
	decision permDecision // of the sync PreToolUse hooks
	agentID  string       // set when a subagent makes the call (/fake agentbash)
}

type subagent struct {
	id, typ, desc string
}

// trustDialog is the workspace trust dialog shown by --fake-trust-dialog.
type trustDialog struct {
	source string // SessionStart source once accepted
	sel    int    // 0 = "No, exit" (claude's default), 1 = "Yes, I trust this folder"
}

func (a *app) loop() int {
	events := a.ui.start()
	for {
		if a.trust == nil {
			if code, done := a.drain(); done {
				return a.exit(code)
			}
			if a.eof && a.s.status != "busy" {
				a.endReason = "other"
				return a.exit(0)
			}
		}
		a.ui.render(a.view())
		select {
		case ev, ok := <-events:
			if !ok {
				if a.ui.tty {
					return a.die(129) // the tty is gone: a hangup, whether or not SIGHUP won the race
				}
				if a.trust != nil {
					return a.exit(1)
				}
				a.eof = true
				continue
			}
			if code, done := a.input(ev); done {
				return a.exit(code)
			}
		case <-timerC(a.stepT):
			a.stepT = nil
			a.runStep()
		case <-timerC(a.notifyT):
			a.notifyT = nil
			if a.waitOn == "perm" {
				a.hook(evNotification, "permission_prompt", map[string]any{
					"message": "Claude needs your permission", "notification_type": "permission_prompt"})
			}
		case <-timerC(a.bgT):
			a.bgT = nil
			a.finishBackground()
		case sig := <-a.sigs:
			switch sig {
			case syscall.SIGWINCH:
			case syscall.SIGHUP:
				return a.die(129)
			case syscall.SIGTERM:
				return a.die(143)
			case syscall.SIGINT:
				return a.die(130)
			}
		}
	}
}

func timerC(t *time.Timer) <-chan time.Time {
	if t == nil {
		return nil
	}
	return t.C
}

// input handles one key or line. It returns (code, true) to exit.
func (a *app) input(ev inputEvent) (int, bool) {
	if a.trust != nil {
		return a.trustKey(ev)
	}
	if ev.name == "C-c" || ev.name == "C-d" {
		// Logged so harnesses can tell these keys reached claude (adhoc
		// v0.10.5 takes them only in its own panes).
		logKey("input", ev.name)
	}
	if ev.kind == evKey {
		if ev.name == "Escape" {
			a.escape()
		}
		return 0, false
	}
	if line, submitted := a.ui.handle(ev); submitted {
		a.submit(line)
	} else if ev.kind == evCtrlD && a.ui.empty() {
		a.hint, a.endReason = true, "prompt_input_exit"
		return 0, true
	}
	return 0, false
}

// submit handles a completed input line.
func (a *app) submit(line string) {
	line = strings.TrimSpace(line)
	if line == "" {
		return
	}
	a.ui.echo("❯ " + line)
	if a.s.status != "waiting" {
		a.queue = append(a.queue, line)
		return
	}
	switch a.waitOn {
	case "perm":
		switch strings.ToLower(line) {
		case "y", "yes", "1":
			a.ui.echo("  approved")
			a.answer()
		case "n", "no", "2", "3", "4":
			a.interrupt() // like Esc in claude: no hook fires
		default:
			a.ui.echo("  answer y or n")
		}
	case "ask":
		a.s.appendUser(line)
		a.answer()
	}
}

// escape is a lone Esc key: it denies a permission prompt, cancels a
// question or interrupts a busy turn, all without a hook (the "Esc-deny
// gap" adhoc covers with the sessions file and the screen).
func (a *app) escape() {
	if a.s.status == "waiting" || a.s.status == "busy" {
		a.interrupt()
	}
}

// interrupt ends the current turn without Stop, the way claude does after
// Esc or a denied permission: the sessions file goes idle and the screen
// shows "Interrupted · What should Claude do instead?".
func (a *app) interrupt() {
	if a.stepT != nil {
		a.stepT.Stop()
		a.stepT = nil
	}
	a.stopNotify()
	a.waitOn = ""
	a.ui.echo("  ⎿  Interrupted · What should Claude do instead?")
	a.endTurn()
}

// answer resumes a turn paused on a permission prompt or a question.
func (a *app) answer() {
	a.stopNotify()
	a.waitOn = ""
	a.s.setStatus("busy", "")
	a.next()
}

func (a *app) stopNotify() {
	if a.notifyT != nil {
		a.notifyT.Stop()
		a.notifyT = nil
	}
}

// drain runs automatic turns and queued lines while idle. It returns
// (code, true) when a line asks to exit.
func (a *app) drain() (int, bool) {
	for a.s.status == "idle" && (len(a.auto) > 0 || len(a.queue) > 0) {
		if len(a.auto) > 0 {
			a.autoTurn()
			continue
		}
		line := a.queue[0]
		a.queue = a.queue[1:]
		if code, exit := a.exec(line); exit {
			return code, true
		}
	}
	return 0, false
}

func (a *app) exec(line string) (int, bool) {
	fields := strings.Fields(line)
	switch {
	case line == "/exit":
		a.hint, a.endReason = true, "prompt_input_exit"
		return 0, true
	case line == "/clear":
		a.clear()
	case line == "/compact":
		a.compact(time.Second)
	case len(fields) > 0 && fields[0] == "/fake":
		return a.fake(fields[1:], line)
	case strings.HasPrefix(line, "/"):
		a.ui.echo("  unknown command: " + fields[0])
	default:
		a.startTurn(line, a.stopStep(time.Second, "fake reply: "+line))
	}
	return 0, false
}

// fake runs a "/fake ..." command; args are its words after "/fake", line
// the whole input line.
func (a *app) fake(args []string, line string) (int, bool) {
	arg := func(i int, def string) string {
		if len(args) > i {
			return args[i]
		}
		return def
	}
	num := func(i int, def float64) float64 {
		if v, err := strconv.ParseFloat(arg(i, ""), 64); err == nil && v >= 0 {
			return v
		}
		return def
	}
	secs := func(i int, def float64) time.Duration {
		return time.Duration(num(i, def) * float64(time.Second))
	}
	prompt := "/fake " + strings.Join(args, " ")
	const short = 100 * time.Millisecond
	switch cmd := arg(0, ""); cmd {
	case "busy":
		a.startTurn(prompt, a.stopStep(secs(1, 1), "fake busy done"))
	case "tool":
		name := arg(1, "Bash")
		a.startTurn(prompt, a.toolStart(short, name, nil), a.toolEnd(secs(2, 1), arg(3, "") == "fail", nil),
			a.stopStep(2*short, "fake tool done: "+name))
	case "bash":
		// The command is the rest of the line, verbatim.
		_, rest, _ := strings.Cut(line, "bash")
		command := strings.TrimSpace(rest)
		if command == "" {
			a.ui.echo("  usage: /fake bash <command>")
			break
		}
		input := map[string]any{"command": command, "description": "run " + clipRunes(command, 60)}
		a.startTurn(prompt, a.toolStart(short, "Bash", input),
			a.decisionStep(short/2, a.toolEnd(3*short, false, nil), a.stopStep(2*short, "fake bash done")))
	case "agentbash":
		// A Bash call made by a subagent: PreToolUse carries agent_id and
		// agent_type (fake:worker), through the same decision step.
		agentID := arg(1, "")
		_, rest, _ := strings.Cut(line, "agentbash")
		command := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(rest), agentID))
		if agentID == "" || command == "" {
			a.ui.echo("  usage: /fake agentbash <agent_id> <command>")
			break
		}
		input := map[string]any{"command": command, "description": "run " + clipRunes(command, 60)}
		a.startTurn(prompt, a.agentToolStart(short, agentID, "Bash", input),
			a.decisionStep(short/2, a.toolEnd(3*short, false, nil), a.stopStep(2*short, "fake agentbash done")))
	case "run":
		// Test only: really runs the rest of the line with /bin/sh, as a
		// child of this claude in its own session (no terminal), stdin
		// /dev/null, output appended to $FAKECLAUDE_LOG.run: a process a
		// session's claude started, for the maintenance window's peer
		// checks. No hooks, no turn.
		_, rest, _ := strings.Cut(line, "run")
		command := strings.TrimSpace(rest)
		if command == "" {
			a.ui.echo("  usage: /fake run <command>")
			break
		}
		a.ui.echo("  running: " + clipRunes(command, 60))
		go runDetached(command)
	case "write":
		// Write tool call creating an HTML (or any) file: PreToolUse,
		// the file, PostToolUse, with tool_input.file_path as given.
		path := arg(1, "")
		if path == "" {
			a.ui.echo("  usage: /fake write <path> [title]")
			break
		}
		title := strings.Join(args[min(2, len(args)):], " ")
		if title == "" {
			title = "fake report"
		}
		content := "<!doctype html>\n<html><head><meta charset=\"utf-8\"><title>" + title +
			"</title></head><body><h1>" + title + "</h1></body></html>\n"
		input := map[string]any{"file_path": path, "content": content, "description": "write " + clipRunes(path, 60)}
		a.startTurn(prompt, a.toolStart(short, "Write", input), a.writeStep(path, content),
			a.toolEnd(short, false, map[string]any{"type": "create", "filePath": path}), a.stopStep(2*short, "fake wrote "+path))
	case "perm":
		name := arg(1, "Bash")
		a.startTurn(prompt, a.toolStart(short, name, nil), a.permStep(short/2), a.toolEnd(secs(2, 1), false, nil),
			a.stopStep(2*short, "fake perm done"))
	case "ask":
		a.startTurn(prompt, a.toolStart(short, "AskUserQuestion", nil), a.askStep(short/2), a.toolEnd(0, false, nil),
			a.stopStep(time.Second, "fake reply to the answer"))
	case "subagents":
		var agents []subagent
		for i := range max(min(int(num(1, 2)), 20), 1) {
			agents = append(agents, subagent{typ: "fake:worker", desc: fmt.Sprintf("fake task %d", i+1)})
		}
		a.startTurn(prompt, a.subagentSteps(agents, secs(2, 2))...)
	case "orchestrate":
		// What an orchestrator does with adhoc's protocol: an implementer
		// and a reviewer launched in one message, as background agents.
		a.startTurn(prompt, a.subagentSteps([]subagent{
			{typ: "adhoc:implementer", desc: "implement the change"},
			{typ: "adhoc:reviewer", desc: "review the change"},
		}, secs(1, 3))...)
	case "fail":
		a.startTurn(prompt, a.failStep(3*short, arg(1, "api_error")))
	case "clear":
		a.clear()
	case "compact":
		a.compact(secs(1, 1))
	case "exit":
		code := int(num(1, 0))
		if code == 0 {
			a.endReason = "other" // a non-zero exit stands for a crash: no SessionEnd
		}
		return code, true
	default:
		a.ui.echo("  unknown fake command: " + strings.Join(args, " "))
	}
	return 0, false
}

// startTurn submits prompt (UserPromptSubmit, a sync hook in adhoc's
// plugin) and starts running steps.
func (a *app) startTurn(prompt string, steps ...step) {
	a.promptID = uuid.NewString()
	a.s.appendUser(prompt)
	a.s.setStatus("busy", "")
	a.hook(evUserPromptSubmit, "", map[string]any{"prompt": prompt})
	a.steps = steps
	a.next()
}

// autoTurn is the turn claude starts by itself when background tasks
// report back: one UserPromptSubmit per <task-notification>, then Stop and
// a SubagentStop of one of claude's internal agents (agent_type "").
func (a *app) autoTurn() {
	prompts := a.auto
	a.auto = nil
	a.promptID = uuid.NewString()
	a.s.setStatus("busy", "")
	for _, p := range prompts {
		a.hook(evUserPromptSubmit, "", map[string]any{"prompt": p})
	}
	a.steps = []step{
		a.stopStep(500*time.Millisecond, fmt.Sprintf("fake summary of %d background results", len(prompts))),
		{0, func() {
			a.hook(evSubagentStop, "", map[string]any{"agent_id": newAgentID(), "agent_type": "",
				"stop_hook_active": false, "last_assistant_message": "", "background_tasks": []any{}})
		}},
	}
	a.next()
}

// next schedules the next step, or ends the turn when none is left.
func (a *app) next() {
	if len(a.steps) == 0 {
		a.endTurn()
		return
	}
	a.stepT = time.NewTimer(a.steps[0].after)
}

func (a *app) runStep() {
	if len(a.steps) == 0 {
		return
	}
	st := a.steps[0]
	a.steps = a.steps[1:]
	st.do()
	if a.s.status == "waiting" {
		return // resumed by answer
	}
	a.next()
}

func (a *app) endTurn() {
	a.steps, a.tool = nil, toolCall{}
	a.s.setStatus("idle", "")
}

// stopStep ends the turn's reply: transcript, screen and the Stop hook,
// whose background_tasks lists the subagents still running.
func (a *app) stopStep(after time.Duration, reply string) step {
	return step{after, func() {
		a.s.appendAssistant(reply)
		a.ui.echo("● " + reply)
		a.hook(evStop, "", map[string]any{"stop_hook_active": false, "last_assistant_message": reply,
			"background_tasks": a.bgTasks(0), "session_crons": []any{}})
	}}
}

func (a *app) toolStart(after time.Duration, name string, input map[string]any) step {
	return step{after, func() {
		if input == nil {
			input = map[string]any{"description": "fake " + name}
			if name == "Bash" {
				input["command"] = "echo fake"
			}
		}
		a.tool = toolCall{name: name, id: newToolUseID(), input: input, started: time.Now()}
		a.ui.echo("● " + name + "(" + fmt.Sprint(input["description"]) + ")")
		a.tool.decision = a.hook(evPreToolUse, name, map[string]any{"tool_name": name, "tool_input": input, "tool_use_id": a.tool.id})
	}}
}

// agentToolStart is toolStart for a tool call of subagent agentID.
func (a *app) agentToolStart(after time.Duration, agentID, name string, input map[string]any) step {
	return step{after, func() {
		a.tool = toolCall{name: name, id: newToolUseID(), input: input, started: time.Now(), agentID: agentID}
		a.ui.echo("● " + name + "(" + fmt.Sprint(input["description"]) + ") [agent " + agentID + "]")
		a.tool.decision = a.hook(evPreToolUse, name, map[string]any{"tool_name": name, "tool_input": input,
			"tool_use_id": a.tool.id, "agent_id": agentID, "agent_type": "fake:worker"})
	}}
}

// decisionStep acts on the PreToolUse hooks' decision about the tool
// call toolStart began, the way claude does: "deny" skips the tool (no
// PostToolUse) and tells the model why, "ask" shows the permission prompt
// with the hook's reason, "allow" or no decision runs the tool. Every
// decision is logged (logDecision). rest are the steps that run the tool
// and end the turn.
func (a *app) decisionStep(after time.Duration, rest ...step) step {
	return step{after, func() {
		d := a.tool.decision
		cmd, _ := a.tool.input["command"].(string)
		logDecision(a.s.id, a.tool.name, cmd, d, a.logMode(), a.tool.agentID)
		switch d.Decision {
		case decisionDeny:
			a.ui.echo("  ⎿  Error: PreToolUse hook denied this tool call: " + clipRunes(d.Reason, 200))
			a.tool = toolCall{}
			a.steps = []step{a.stopStep(100*time.Millisecond, "fake: the tool call was denied")}
		case decisionAsk:
			a.ui.echo("  ⎿  PreToolUse hook asks: " + clipRunes(d.Reason, 200))
			a.steps = append([]step{a.permStep(0)}, rest...)
		default:
			a.steps = rest
		}
	}}
}

// toolEnd finishes the tool call toolStart began, with PostToolUse or,
// when fail is set, PostToolUseFailure.
func (a *app) toolEnd(after time.Duration, fail bool, response any) step {
	return step{after, func() {
		t := a.tool
		a.tool = toolCall{}
		fields := map[string]any{"tool_name": t.name, "tool_input": t.input, "tool_use_id": t.id,
			"duration_ms": time.Since(t.started).Milliseconds()}
		if fail {
			fields["error"] = "Exit code 1\nfake failure"
			fields["is_interrupt"] = false
			a.ui.echo("  ⎿  Error: Exit code 1")
			a.hook(evPostToolUseFailure, t.name, fields)
			return
		}
		if response == nil {
			response = map[string]any{"stdout": "fake", "stderr": "", "interrupted": false}
		}
		fields["tool_response"] = response
		a.hook(evPostToolUse, t.name, fields)
	}}
}

// writeStep writes content to path (relative to the session's cwd) the
// way the Write tool does, creating parent directories.
func (a *app) writeStep(path, content string) step {
	return step{0, func() {
		if !filepath.IsAbs(path) {
			path = filepath.Join(a.s.cwd, path)
		}
		err := os.MkdirAll(filepath.Dir(path), 0o755)
		if err == nil {
			err = os.WriteFile(path, []byte(content), 0o644)
		}
		if err != nil {
			a.ui.echo("  ⎿  Error: " + err.Error())
		}
	}}
}

// permStep shows a permission prompt for the tool in progress.
func (a *app) permStep(after time.Duration) step {
	return step{after, func() {
		a.hook(evPermissionRequest, a.tool.name, map[string]any{"tool_name": a.tool.name, "tool_input": a.tool.input,
			"permission_suggestions": []any{}})
		a.waitOn = "perm"
		a.s.setStatus("waiting", "permission prompt")
		if a.permDelay > 0 {
			a.notifyT = time.NewTimer(a.permDelay)
		}
	}}
}

func (a *app) askStep(after time.Duration) step {
	return step{after, func() {
		a.waitOn = "ask"
		a.s.setStatus("waiting", "input needed")
	}}
}

// subagentSteps launches agents (their type and description; ids are
// assigned here) as background subagents: PreToolUse(Agent), SubagentStart,
// PostToolUse(Agent) "async_launched" each, then a Stop with
// background_tasks listing them all; they report back after d
// (finishBackground).
func (a *app) subagentSteps(agents []subagent, d time.Duration) []step {
	var steps []step
	for _, ag := range agents {
		ag.id = newAgentID()
		input := map[string]any{"description": ag.desc, "prompt": "do " + ag.desc, "subagent_type": ag.typ}
		steps = append(steps,
			a.toolStart(50*time.Millisecond, "Agent", input),
			step{20 * time.Millisecond, func() {
				a.bg = append(a.bg, ag)
				a.hook(evSubagentStart, ag.typ, map[string]any{"agent_id": ag.id, "agent_type": ag.typ})
			}},
			a.toolEnd(20*time.Millisecond, false, map[string]any{"isAsync": true, "status": "async_launched",
				"agentId": ag.id, "description": ag.desc}),
		)
	}
	return append(steps,
		a.stopStep(100*time.Millisecond, fmt.Sprintf("launched %d background agents", len(agents))),
		step{0, func() {
			if a.bgT != nil {
				a.bgT.Stop()
			}
			a.bgT = time.NewTimer(d)
		}},
	)
}

// finishBackground ends every background subagent: one SubagentStop each
// (background_tasks still listing itself and the later ones, as observed),
// then an automatic turn once idle.
func (a *app) finishBackground() {
	for i, ag := range a.bg {
		a.hook(evSubagentStop, ag.typ, map[string]any{"agent_id": ag.id, "agent_type": ag.typ,
			"stop_hook_active": false,
			"agent_transcript_path": strings.TrimSuffix(a.s.transcriptPath(), ".jsonl") +
				"/subagents/agent-" + ag.id + ".jsonl",
			"last_assistant_message": "[" + ag.desc + "] fake result", "background_tasks": a.bgTasks(i)})
		a.auto = append(a.auto, fmt.Sprintf("<task-notification>\n<task-id>%s</task-id>\n<status>completed</status>\n"+
			"<summary>Agent %q finished</summary>\n<result>[%s] fake result</result>\n</task-notification>",
			ag.id, ag.desc, ag.desc))
	}
	a.bg = nil
}

func (a *app) bgTasks(from int) []any {
	out := []any{}
	for _, ag := range a.bg[min(from, len(a.bg)):] {
		out = append(out, map[string]any{"id": ag.id, "type": "subagent", "status": "running",
			"description": ag.desc, "agent_type": ag.typ})
	}
	return out
}

// failStep ends the turn with StopFailure (an API error) instead of Stop.
func (a *app) failStep(after time.Duration, errType string) step {
	return step{after, func() {
		msg := "API Error: " + errType
		a.ui.echo("  ⎿  " + msg)
		a.hook(evStopFailure, errType, map[string]any{"error": errType, "last_assistant_message": msg})
	}}
}

// clear is claude's /clear: SessionEnd(clear), a new session id in the
// same process, SessionStart(clear).
func (a *app) clear() {
	a.hook(evSessionEnd, "clear", map[string]any{"reason": "clear"})
	a.s.id = uuid.NewString()
	a.s.transcript, a.s.lastUUID = "", ""
	a.promptID = ""
	a.s.setStatus("idle", "")
	a.ui.clearLines()
	a.ui.echo("  ⎿  (no content)")
	a.hook(evSessionStart, "clear", map[string]any{"source": "clear"})
}

// compact is claude's /compact: PreCompact, then SessionStart(compact) and
// PostCompact after d.
func (a *app) compact(d time.Duration) {
	a.s.setStatus("busy", "")
	a.hook(evPreCompact, "manual", map[string]any{"trigger": "manual", "custom_instructions": nil})
	a.steps = []step{{d, func() {
		a.hook(evSessionStart, "compact", map[string]any{"source": "compact", "model": a.model})
		a.hook(evPostCompact, "manual", map[string]any{"trigger": "manual", "compact_summary": "fake compact summary"})
		a.ui.echo("✻ Conversation compacted")
	}}}
	a.next()
}

// logMode is the permission_mode the hooks were sent ("" when left out).
func (a *app) logMode() string {
	if os.Getenv("FAKECLAUDE_NO_PERMISSION_MODE") == "1" {
		return ""
	}
	return a.permMode
}

// turnEvents carry permission_mode like in claude's payloads.
var turnEvents = map[string]bool{
	evUserPromptSubmit: true, evPreToolUse: true, evPostToolUse: true, evPostToolUseFailure: true,
	evPermissionRequest: true, evStop: true, evSubagentStop: true,
}

// hook emits event with claude's common payload fields (session_id,
// transcript_path, cwd, hook_event_name, prompt_id, permission_mode) plus
// fields. target is what a hook matcher is tested against. It returns the
// permission decision of the sync PreToolUse hooks (zero otherwise).
func (a *app) hook(event, target string, fields map[string]any) permDecision {
	p := map[string]any{
		"session_id":      a.s.id,
		"transcript_path": a.s.transcriptPath(),
		"cwd":             a.s.cwd,
		"hook_event_name": event,
	}
	if a.promptID != "" && event != evSessionStart {
		p["prompt_id"] = a.promptID
	}
	if turnEvents[event] && os.Getenv("FAKECLAUDE_NO_PERMISSION_MODE") != "1" {
		// FAKECLAUDE_NO_PERMISSION_MODE=1: a claude whose payloads lack
		// the field (the guard then treats the mode as unknown).
		p["permission_mode"] = a.permMode
	}
	for k, v := range fields {
		p[k] = v
	}
	res, errs := a.hooks.emit(event, target, a.s.id, p)
	for _, err := range errs {
		a.ui.echo("  " + err.Error())
	}
	for _, c := range res.contexts {
		prompt, _ := fields["prompt"].(string)
		source, _ := fields["source"].(string)
		logContext(a.s.id, event, prompt, source, c)
		first, _, _ := strings.Cut(c, "\n")
		a.ui.echo(fmt.Sprintf("  ⎿  %s hook context (%d chars): %s", event, len([]rune(c)), clipRunes(first, 60)))
	}
	return res.decision
}

// clipRunes cuts s to at most n characters, marking a cut with "…".
func clipRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

func (a *app) startSession(source string) {
	a.started = true
	a.hook(evSessionStart, source, map[string]any{"source": source, "model": a.model})
}

// endSession emits SessionEnd and gives hooks claude's SessionEnd budget
// to finish. It does nothing before SessionStart or for reason "".
func (a *app) endSession(reason string) {
	if !a.started || reason == "" {
		return
	}
	a.started = false
	a.hook(evSessionEnd, reason, map[string]any{"reason": reason})
	a.hooks.wait(sessionEndBudget)
}

// trustKey handles a key while the trust dialog is up. Every key is
// logged (see logKey). Down/Up move the selection, Enter confirms it, Esc
// and Ctrl-C exit like "No, exit".
func (a *app) trustKey(ev inputEvent) (int, bool) {
	key := ev.name
	if ev.kind == evLine {
		key = lineKey(ev.line)
	}
	logKey("trust", key)
	switch key {
	case "Up":
		a.trust.sel = 0
	case "Down":
		a.trust.sel = 1
	case "Escape", "C-c":
		return 1, true
	case "Enter":
		if a.trust.sel == 0 {
			return 1, true
		}
		source := a.trust.source
		a.trust = nil
		if err := a.s.writeSessionFile(); err != nil {
			fmt.Fprintln(os.Stderr, "fakeclaude:", err)
			return 1, true
		}
		a.startSession(source)
	}
	return 0, false
}

// lineKey maps a line from a non-tty stdin to a key name, so tests can
// drive the trust dialog through a pipe ("Down", "Enter" or an empty line).
func lineKey(line string) string {
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "down":
		return "Down"
	case "up":
		return "Up"
	case "enter", "":
		return "Enter"
	case "esc", "escape":
		return "Escape"
	}
	return line
}

// exit is a normal exit: SessionEnd (if due), leave the alternate screen,
// then optionally print claude's resume hint so it stays visible in a
// remain-on-exit pane.
func (a *app) exit(code int) int {
	a.endSession(a.endReason)
	a.s.removeSessionFile()
	a.ui.close()
	if a.hint {
		fmt.Printf("Resume this session with:\nclaude --resume %s\n", a.s.id)
	}
	return code
}

// die handles a fatal signal; the terminal may already be gone.
func (a *app) die(code int) int {
	if code == 129 {
		// A hangup: $FAKECLAUDE_HUP_DELAY seconds stand for slow
		// SessionEnd hooks (the sessions file stays until the exit).
		if v, err := strconv.ParseFloat(os.Getenv("FAKECLAUDE_HUP_DELAY"), 64); err == nil && v > 0 {
			logExit("hup")
			time.Sleep(time.Duration(v * float64(time.Second)))
		}
	}
	a.endSession("other")
	a.s.removeSessionFile()
	a.ui.restore()
	logExit("exit")
	return code
}

// logExit appends {pid, adhocSid, what, ts} to $FAKECLAUDE_LOG.exits, so
// harnesses can tell when a session's claude went (what: "hup" when a
// delayed hangup begins, "exit" at the exit).
func logExit(what string) {
	path := os.Getenv("FAKECLAUDE_LOG")
	if path == "" {
		return
	}
	line, err := json.Marshal(map[string]any{"pid": os.Getpid(), "adhocSid": os.Getenv("ADHOC_SID"), "what": what,
		"ts": time.Now().UnixNano()})
	if err == nil {
		_ = appendLine(path+".exits", line, 0o755)
	}
}

func (a *app) view() view {
	if a.trust != nil {
		return view{dialog: trustLines(a.s.cwd, a.trust.sel)}
	}
	return view{header: header(a.s), status: a.statusLines()}
}

// statusLines borrow real claude's wording so screen-pattern code can be
// exercised against the fake.
func (a *app) statusLines() []string {
	switch {
	case a.s.status == "busy":
		lines := []string{"✻ Working… (esc to interrupt)"}
		if a.tool.name != "" {
			lines = append(lines, "  ⎿  Running "+a.tool.name+"…")
		}
		return lines
	case a.waitOn == "perm":
		lines := []string{
			" " + a.tool.name + " command",
			" " + fmt.Sprint(a.tool.input["description"]),
		}
		if r := a.tool.decision.Reason; a.tool.decision.Decision == decisionAsk && r != "" {
			// Real claude 2.1: "│ Hook PreToolUse:Bash requires
			// confirmation for this command:" then "│ <reason> [plugin:adhoc]".
			lines = append(lines,
				" │ Hook PreToolUse:"+a.tool.name+" requires confirmation for this command:",
				" │ "+clipRunes(r, 160))
		}
		return append(lines,
			" Do you want to proceed?",
			" ❯ 1. Yes",
			"   2. No  (y/n)",
			" Esc to cancel · Tab to amend",
		)
	case a.waitOn == "ask":
		return []string{
			" ☐ Fake",
			" Pick an option (type an answer)",
			" ❯ 1. Yes",
			"   2. No",
			" Enter to select · ↑/↓ to navigate · Esc to cancel",
		}
	case a.s.status == "idle" && len(a.bg) > 0:
		return []string{fmt.Sprintf("status: idle · ↯%d background tasks", len(a.bg))}
	default:
		return []string{"status: " + a.s.status}
	}
}

// trustLines is claude's workspace trust dialog
// (testdata/fixtures/identity/screen-trust-dialog.txt).
func trustLines(cwd string, sel int) []string {
	opt := func(i int, text string) string {
		if i == sel {
			return " ❯ " + text
		}
		return "   " + text
	}
	return []string{
		strings.Repeat("─", 60),
		" Accessing workspace:",
		"",
		" " + cwd,
		"",
		" Quick safety check: Is this a project you created or one you trust? (Like your own code, a well-known " +
			"open source project, or work from your team). If not, take a moment to review what's in this folder first.",
		"",
		" Claude Code'll be able to read, edit, and execute files here.",
		"",
		" Security guide",
		"",
		opt(0, "No, exit"),
		opt(1, "Yes, I trust this folder"),
		"",
		" Enter to confirm · Esc to cancel",
	}
}

func newToolUseID() string {
	return "toolu_fake" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
}

func newAgentID() string {
	return "a" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
}
