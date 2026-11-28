// Command fakeclaude is a test double for the claude CLI used by daemon and
// e2e tests (plan Task 9).
//
// It accepts claude's launch flags (--session-id, --resume/-r, -n/--name,
// --model, --permission-mode, --strict-mcp-config, --mcp-config, a
// positional prompt, "--"); unknown flags are ignored. Files live under
// $ADHOC_CLAUDE_HOME (default $HOME/.claude-fake, never ~/.claude):
//
//   - sessions/<pid>.json in claude's format (status idle|busy|waiting,
//     waitingFor, procStart = /proc/self/stat field 22), removed on exit;
//   - projects/<slug>/<uuid>.jsonl, created on the first prompt, with
//     claude's slug rule for the directory name.
//
// Every start appends one JSON line to $FAKECLAUDE_LOG (if set):
//
//	{"argv":[args without program name],"pid":N,"cwd":"...","hasClaudeEnv":bool,
//	 "claudeEnv":[leaked var names],"adhocSid":"$ADHOC_SID"}
//
// hasClaudeEnv reports CLAUDECODE, CLAUDE_CODE_* or another var adhoc must
// scrub (CLAUDE_PID, CLAUDE_JOB_DIR, CLAUDE_EFFORT, AI_AGENT).
//
// Startup errors mirror claude: an existing transcript for --session-id in
// this directory prints "Error: Session ID U is already in use." and a
// missing one for --resume prints "No conversation found with session ID:
// U", both with exit 1.
//
// The UI uses the alternate screen with a header "fakeclaude <name>
// <uuid8>", a status line and a "❯ " prompt. Input comes from the tty in raw
// mode, or line by line when stdin is not a terminal. Input commands:
//
//	/fake busy N   busy for N seconds (fractions allowed)
//	/fake perm     waiting for "permission prompt" until "y" (or "n")
//	/fake ask      waiting for "input needed" until any line
//	/fake exit N   exit with status N
//	/exit          exit 0 and print the resume hint
//	other text     a prompt: busy 1s, then idle
//
// Lines typed while busy are queued. The positional prompt is the first
// input. SIGHUP exits 129 (SIGTERM 143, SIGINT 130) after removing the
// sessions file; stdin EOF exits 0 once idle.
package main

import (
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
		}
	}
	for _, a := range args {
		if a == "--strict-mcp-config" {
			o.strictMCP = true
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

func run(args []string) int {
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakeclaude:", err)
		return 1
	}
	logStart(args, cwd)

	opts, err := parseArgs(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	home, err := fakeHome()
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakeclaude:", err)
		return 2
	}

	s := &session{home: home, cwd: cwd, name: opts.name, id: opts.sessionID, started: time.Now()}
	switch {
	case opts.resume:
		path, ok := s.findTranscript()
		if !ok {
			fmt.Fprintf(os.Stderr, "No conversation found with session ID: %s\n", s.id)
			return 1
		}
		s.transcript = path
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
	if err := s.writeSessionFile(); err != nil {
		fmt.Fprintln(os.Stderr, "fakeclaude:", err)
		return 1
	}

	ui, err := newTerminal()
	if err != nil {
		s.removeSessionFile()
		fmt.Fprintln(os.Stderr, "fakeclaude:", err)
		return 1
	}
	a := &app{s: s, ui: ui, sigs: sigs}
	if strings.TrimSpace(opts.prompt) != "" {
		a.queue = append(a.queue, opts.prompt)
	}
	return a.loop()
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

// app is the single-threaded event loop: input, busy timer and signals.
type app struct {
	s      *session
	ui     *terminal
	sigs   chan os.Signal
	queue  []string
	busy   *time.Timer
	reply  string // assistant text written when the busy turn ends
	eof    bool
	hint   bool   // print the resume hint on exit (/exit, Ctrl-D)
	waitOn string // "perm" or "ask" while status is waiting
}

func (a *app) loop() int {
	events := a.ui.start()
	for {
		if code, done := a.drain(); done {
			return a.exit(code, a.hint)
		}
		if a.eof && a.s.status != "busy" {
			return a.exit(0, false)
		}
		a.ui.render(a.s)
		var timerC <-chan time.Time
		if a.busy != nil {
			timerC = a.busy.C
		}
		select {
		case ev, ok := <-events:
			if !ok {
				if a.ui.tty {
					return a.die(129) // the tty is gone: a hangup, whether or not SIGHUP won the race
				}
				a.eof = true
				continue
			}
			if line, submitted := a.ui.handle(ev); submitted {
				a.submit(line)
			} else if ev.kind == evCtrlD && a.ui.empty() {
				return a.exit(0, true)
			}
		case <-timerC:
			a.busy = nil
			a.finishTurn()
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
		case "n", "no", "3":
			a.ui.echo("  denied")
		default:
			a.ui.echo("  answer y or n")
			return
		}
		a.waitOn = ""
		a.s.setStatus("idle", "")
	case "ask":
		a.waitOn = ""
		a.s.appendUser(line)
		a.startBusy(time.Second, "fake reply to the answer")
	}
}

// drain runs queued lines while idle. It returns (code, true) when a line
// asks to exit.
func (a *app) drain() (int, bool) {
	for len(a.queue) > 0 && a.s.status == "idle" {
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
		a.hint = true
		return 0, true
	case len(fields) > 0 && fields[0] == "/fake":
		return a.fake(fields[1:])
	case strings.HasPrefix(line, "/"):
		a.ui.echo("  unknown command: " + fields[0])
	default:
		a.s.appendUser(line)
		a.startBusy(time.Second, "fake reply: "+line)
	}
	return 0, false
}

func (a *app) fake(args []string) (int, bool) {
	cmd := ""
	if len(args) > 0 {
		cmd = args[0]
	}
	num := func(def float64) float64 {
		if len(args) > 1 {
			if v, err := strconv.ParseFloat(args[1], 64); err == nil && v >= 0 {
				return v
			}
		}
		return def
	}
	switch cmd {
	case "busy":
		a.s.appendUser("/fake " + strings.Join(args, " "))
		a.startBusy(time.Duration(num(1)*float64(time.Second)), "fake busy done")
	case "perm":
		a.s.appendUser("/fake perm")
		a.waitOn = "perm"
		a.s.setStatus("waiting", "permission prompt")
	case "ask":
		a.s.appendUser("/fake ask")
		a.waitOn = "ask"
		a.s.setStatus("waiting", "input needed")
	case "exit":
		return int(num(0)), true
	default:
		a.ui.echo("  unknown fake command: " + strings.Join(args, " "))
	}
	return 0, false
}

func (a *app) startBusy(d time.Duration, reply string) {
	a.reply = reply
	a.s.setStatus("busy", "")
	a.busy = time.NewTimer(d)
}

func (a *app) finishTurn() {
	a.s.appendAssistant(a.reply)
	a.ui.echo("● " + a.reply)
	a.s.setStatus("idle", "")
}

// exit is a normal exit: leave the alternate screen, then optionally print
// claude's resume hint so it stays visible in a remain-on-exit pane.
func (a *app) exit(code int, hint bool) int {
	a.s.removeSessionFile()
	a.ui.close()
	if hint {
		fmt.Printf("Resume this session with:\nclaude --resume %s\n", a.s.id)
	}
	return code
}

// die handles a fatal signal; the terminal may already be gone.
func (a *app) die(code int) int {
	a.s.removeSessionFile()
	a.ui.restore()
	return code
}
