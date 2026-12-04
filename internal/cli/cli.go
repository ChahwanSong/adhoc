// Package cli routes adhoc subcommands and implements the launcher (spec
// §5.1): with no subcommand it ensures the private tmux server (allowlisted
// environment, generated tmux.conf, sidebar + hidden daemon window), waits
// for the daemon and execs `tmux -L <socket> attach`.
//
// Subcommands: daemon, sidebar, placeholder, form new|rename <id>|confirm
// <title>, palette, nav next|prev|jump <n>|attention, theme [<name>], grid
// toggle [<id|name>...], new --name N --cwd D
// [--profile P] [--trust] [--worktree [--base R]], show <id|name>, kill
// <id|name> [--yes] [--worktree keep|remove|force], worktree remove
// [--force] <path>,
// resume [<id|name>] (no argument = shown session), suspend <id|name>... |
// --idle, rename <id|name> <new>,
// focus sidebar|slot|toggle|hosts|sessions|flows|reports, list [--json], events
// <id|name> [--limit N]
// [--plain], git [status|diff|log|commit|push] [<id|name>], notify test,
// doctor [--json] [--probe], setup-wsl [--dry-run] [--yes] [--force],
// exec [-g group] [-H host,...] [-t tag] [flags] -- <command>,
// ssh <host>, ssh-loop [--auto-reconnect D] <host>, exec-popup [-g group]
// [-H host,...] [-t tag],
// hook-tmux died <pane> <status> <signal>, hook <Event>, flow
// new|list|show|logs|resume|cancel|approve|promote|run, report
// list|open|serve, usage [--json] [--since D], bg list|attach <id>,
// self-update [--check] [--version V], restart-daemon, quit [--yes], version,
// help [--popup]; launcher flag --no-attach.
//
// Files: cli.go (router and shared helpers), launch.go (launcher),
// commands.go (RPC subcommands, forms, UI processes), hook.go (tmux and
// claude hooks, plugin install), events.go (events, notify test),
// doctor.go (doctor, setup-wsl), git.go (git view and git commands),
// exec.go (remote exec), sshloop.go (SSH windows, quick-exec popup),
// flow.go (the flow engine's commands and runner), polish.go (report,
// usage, bg, self-update), restart.go (restart-daemon), quit.go (quit).
package cli

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/remote"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/selfupdate"
	"github.com/ChahwanSong/adhoc/internal/ui/gitview"
)

const (
	dialTimeout = 2 * time.Second
	callTimeout = 15 * time.Second // session.new waits for tmux; keep generous
)

// app carries the process environment so commands can be tested with
// injected streams and variables.
type app struct {
	version string
	stdin   io.Reader
	stdout  io.Writer
	stderr  io.Writer
	getenv  func(string) string
	environ func() []string
	// interactive reports whether stdin is a terminal (kill confirmation).
	interactive bool
	// doctorExec runs doctor's external commands; nil = doctor.OSExec.
	doctorExec func(ctx context.Context, name string, args ...string) ([]byte, error)
	// in buffers stdin for line reads (see readLine), so consecutive
	// questions do not lose input read ahead.
	in    *bufio.Reader
	inSrc io.Reader // the stdin in wraps
	// color, when set, overrides useColor (the quick-exec popup tees
	// stdout into its log but still draws on a terminal).
	color *bool
	// updateOptions, when set, adjusts self-update's options (tests point
	// it at a local release server).
	updateOptions func(*selfupdate.Options)
}

// readLine reads one line of stdin (without the newline).
func (a *app) readLine() string {
	if a.in == nil || a.inSrc != a.stdin {
		a.in, a.inSrc = bufio.NewReader(a.stdin), a.stdin
	}
	line, _ := a.in.ReadString('\n')
	return strings.TrimRight(line, "\r\n")
}

// usageError is a command-line mistake; Main exits 2 for it.
type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

func usagef(format string, args ...any) error { return usageError{fmt.Sprintf(format, args...)} }

// helpShown is -h/--help on a subcommand: its usage, printed on stdout
// with exit status 0.
type helpShown struct{ text string }

func (e helpShown) Error() string { return "help" }

// subcommandHelp is the usage of the subcommand whose flag set is fs: the
// lines of the help text that show it, then its flags.
func subcommandHelp(fs *flag.FlagSet) string {
	var b strings.Builder
	prefix := "  adhoc " + fs.Name()
	for _, l := range strings.Split(helpText, "\n") {
		if l == prefix || strings.HasPrefix(l, prefix+" ") {
			b.WriteString(strings.TrimPrefix(l, "  ") + "\n")
		}
	}
	if b.Len() == 0 {
		b.WriteString("adhoc " + fs.Name() + "\n")
	}
	var flags strings.Builder
	fs.SetOutput(&flags)
	fs.PrintDefaults()
	fs.SetOutput(io.Discard)
	if flags.Len() > 0 {
		b.WriteString("\nflags:\n" + flags.String())
	}
	return b.String()
}

// exitError carries a specific exit code without a message (form confirm
// answering "no").
type exitError int

func (e exitError) Error() string { return fmt.Sprintf("exit %d", int(e)) }

// Main runs adhoc with args (args[0] is the program name) and returns the
// process exit code.
func Main(args []string, version string) int {
	a := &app{
		version:     version,
		stdin:       os.Stdin,
		stdout:      os.Stdout,
		stderr:      os.Stderr,
		getenv:      os.Getenv,
		environ:     os.Environ,
		interactive: term.IsTerminal(int(os.Stdin.Fd())),
	}
	var rest []string
	if len(args) > 1 {
		rest = args[1:]
	}
	err := a.run(rest)
	return a.exitCode(rest, err)
}

func (a *app) exitCode(args []string, err error) int {
	if err == nil {
		return 0
	}
	var ee exitError
	if errors.As(err, &ee) {
		return int(ee)
	}
	var hs helpShown
	if errors.As(err, &hs) {
		fmt.Fprint(a.stdout, hs.text)
		return 0
	}
	// Errors often carry text from git (remote "remote:" lines, hook output,
	// file names) or claude; strip control characters so it cannot drive the
	// user's terminal (escape-sequence injection).
	fmt.Fprintf(a.stderr, "adhoc: %s\n", cleanErrorText(err.Error()))
	// Key bindings and hooks discard output (run-shell -b … >/dev/null), so
	// failures of non-interactive invocations are also logged to a file.
	if !isTerminal(a.stderr) {
		a.logError(args, err)
	}
	var ue usageError
	if errors.As(err, &ue) {
		fmt.Fprintln(a.stderr, "run 'adhoc help' for usage")
		return 2
	}
	return 1
}

func (a *app) run(args []string) error {
	if len(args) == 0 || (strings.HasPrefix(args[0], "-") && !isHelpFlag(args[0])) {
		return a.launch(args)
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "help", "-h", "--help":
		if len(rest) > 0 {
			return a.cmdHelp(rest)
		}
		fmt.Fprint(a.stdout, helpText)
		return nil
	case "version":
		fmt.Fprintf(a.stdout, "adhoc %s\n", a.version)
		return nil
	case "daemon":
		return a.cmdDaemon(rest)
	case "sidebar":
		return a.cmdSidebar(rest)
	case "placeholder":
		return a.cmdPlaceholder(rest)
	case "form":
		return a.cmdForm(rest)
	case "palette":
		return a.cmdPalette(rest)
	case "nav":
		return a.cmdNav(rest)
	case "grid":
		return a.cmdGrid(rest)
	case "theme":
		return a.cmdTheme(rest)
	case "new":
		return a.cmdNew(rest)
	case "show":
		return a.cmdIDMethod(cmd, rpc.MethodSessionShow, rest)
	case "kill":
		return a.cmdKill(rest)
	case "restore":
		return a.cmdRestore(rest)
	case "resume":
		return a.cmdResume(rest)
	case "suspend":
		return a.cmdSuspend(rest)
	case "rename":
		return a.cmdRename(rest)
	case "orchestrate":
		return a.cmdOrchestrate(rest)
	case "focus":
		return a.cmdFocus(rest)
	case "list", "ls":
		return a.cmdList(rest)
	case "hook-tmux":
		return a.cmdHookTmux(rest)
	case "hook": // claude plugin hooks: no config, no SQLite, always exit 0
		return a.cmdHook(rest)
	case "events":
		return a.cmdEvents(rest)
	case "git":
		return a.cmdGit(rest)
	case "worktree":
		return a.cmdWorktree(rest)
	case "notify":
		return a.cmdNotify(rest)
	case "doctor":
		return a.cmdDoctor(rest)
	case "setup-wsl":
		return a.cmdSetupWSL(rest)
	case "exec":
		return a.cmdExec(rest)
	case "ssh":
		return a.cmdSSH(rest)
	case "ssh-loop":
		return a.cmdSSHLoop(rest)
	case "exec-popup":
		return a.cmdExecPopup(rest)
	case "flow":
		return a.cmdFlow(rest)
	case "report", "reports":
		return a.cmdReport(rest)
	case "usage":
		return a.cmdUsage(rest)
	case "bg":
		return a.cmdBG(rest)
	case "self-update":
		return a.cmdSelfUpdate(rest)
	case "restart-daemon":
		return a.cmdRestartDaemon(rest)
	case "quit":
		return a.cmdQuit(rest)
	case "guard":
		// The maintenance window's status and close (v0.11); not in
		// helpText.
		return a.cmdGuard(rest)
	default:
		return usagef("unknown command %q", cmd)
	}
}

func isHelpFlag(s string) bool { return s == "-h" || s == "--help" }

const helpText = `adhoc - manage many interactive Claude Code sessions in tmux

Usage:
  adhoc [--no-attach]                 start or attach to the adhoc tmux server
  adhoc new --name N [--cwd D] [--profile P] [--trust] [--worktree [--base REF]]
                                      create a session and show it; --worktree
                                      runs it in a new git worktree
                                      ([worktree] root; default
                                      ~/.local/share/adhoc/worktrees/
                                      <repo>-<hash>/<name>, or
                                      <repo>/.adhoc/worktrees/<name> with
                                      root = "repo"; branch adhoc/<name>)
  adhoc list [--json]                 list sessions
  adhoc show <id|name>                show a session in the slot
  adhoc nav next|prev|jump <n>|attention
                                      switch sessions (key bindings)
  adhoc resume [<id|name>]            start an exited or suspended session (default: shown)
  adhoc suspend <id|name>... | --idle stop idle sessions' claude to free
                                      memory; showing one resumes it
                                      (claude --resume, no prompt); --idle:
                                      every idle session off screen
  adhoc rename <id|name> <new name>   rename a session
  adhoc kill <id|name> [--yes] [--worktree keep|remove|force] [--confirm delete]
                                      stop a session and remove it from the
                                      list; the conversation is kept: adhoc
                                      restore brings it back; a worktree
                                      session's worktree is kept, or removed
                                      if nothing would be lost (remove), or
                                      deleted after typing "delete" (force);
                                      its branch is kept
  adhoc kill --exited [--yes]         remove every ended session (claude not
                                      running, not suspended); worktrees and
                                      conversations are kept
  adhoc restore [<id|name>] [--json]  list killed sessions (newest first; the
                                      newest 200 are kept), or bring one back
                                      with its conversation (claude --resume,
                                      no prompt)
  adhoc worktree remove [--force] <path>
                                      remove a kept worktree: refuses when
                                      anything would be lost, or while a
                                      session or process works in it;
                                      --force deletes it after typing
                                      "delete" (--confirm delete without a
                                      terminal); its branch is kept
  adhoc orchestrate [on|off|toggle|status] [<id|name>]
                                      in-session orchestration: claude splits
                                      work across role subagents (default:
                                      toggle the shown session; applies from
                                      the next prompt; a session named
                                      on/off/toggle: orchestrate toggle <name>)
  adhoc focus sidebar|slot|toggle|hosts|sessions|flows|reports
                                      move keyboard focus (hosts, sessions,
                                      flows, reports: the sidebar on that
                                      tab)
  adhoc theme [<name>]                list the colour themes, or switch the
                                      running adhoc to one (kept across
                                      restarts until config.toml changes)
  adhoc grid toggle [<id|name>...]    show up to 4 sessions side by side (none
                                      = the shown and attention sessions), or
                                      leave the grid
  adhoc events <id|name> [--limit N] [--plain]
                                      recent session events (q quits the view)
  adhoc git [status|diff|log|commit|push] [<id|name>] [--plain]
                                      the session's git work tree (default:
                                      shown session). On a terminal: the git
                                      view (q quits); else, or with --plain:
                                      status, staged and unstaged diffs, log
                                      [-n N], commit -m MSG [--all] [--yes]
                                      (asks first), push [--remote R] (never
                                      forced, never prompts)
  adhoc exec [-g GROUP]... [-H HOST,...] [-t TAG] [--timeout 30s]
             [--parallel 16] [--json] [--max-output 64k]
             [--connect-timeout 5s] [--yes] -- COMMAND
                                      run COMMAND on remote hosts over ssh
                                      (ssh never prompts; reuses the
                                      connection of an open adhoc SSH
                                      window; on a terminal a command the
                                      guard questions asks y/N unless
                                      --yes); exits 1 if any host failed
  adhoc ssh [--close] <host>          open (or show) the host's SSH window in
                                      the slot, or close it; q at its
                                      reconnect prompt closes it too
  adhoc flow new "<goal>" [--cwd D] [--max-workers N] [--in-place]
                 [--allow-remote] [--yolo] [--model M] [--report]
                 [--verify CMD] [--budget-usd X] [--budget-tokens N]
                 [--budget-hard] [--allow-claude-config]
                                      run a multi-agent flow: plan, parallel
                                      headless workers (write tasks in their
                                      own worktrees), integrate on branch
                                      adhoc/flow-<id>, review, summary; it
                                      runs in a hidden window and survives
                                      the terminal and reboots; once its
                                      budget is spent no new worker starts
                                      (--budget-hard also stops running ones);
                                      a task that changes .claude/ or
                                      .mcp.json files is not committed unless
                                      --allow-claude-config
  adhoc flow list [--json]            list flows (* = runner active)
  adhoc flow show <id> [--json] [--follow] [--task T]
                                      a flow's tasks and summary; --follow on
                                      a terminal is the live view (tasks and
                                      the selected task's log; j/k, q)
  adhoc flow logs <id> [task] [--raw] the workers' logs
  adhoc flow resume <id> [--budget-usd X] [--budget-tokens N] [--allow-claude-config]
                                      run a stopped flow again: done tasks
                                      are kept, interrupted ones continue
                                      their sessions, failed ones start over;
                                      a budget flag replaces that ceiling
                                      (0 = none), needed after
                                      budget_exhausted
  adhoc flow cancel <id> [--grace 5s] stop a flow and its workers
  adhoc flow approve <id> <task> [--rule RULE]...
                                      allow a task's denied tool calls for
                                      this flow and re-run only that task
  adhoc flow promote <id> <task> [--trust]
                                      continue a task's worker conversation
                                      in an interactive session
  adhoc report list [--json]          HTML reports (~/reports, each session's
                                      reports/, and those sessions wrote)
  adhoc report open <n|path|title>    open a report in the browser (WSL:
                                      wslview or explorer.exe; else xdg-open)
                                      and print its URL
  adhoc report serve [--stop]         start (or stop) the local report server
                                      on 127.0.0.1 and print its URL
  adhoc usage [--json] [--since 24h]  token usage per session: all of it and
                                      since --since (default today; 7d,
                                      2026-11-29 and RFC 3339 work too;
                                      whole hours, at most the last 8 days;
                                      killed sessions still count in it)
  adhoc bg list [--json] [--refresh]  Claude Code's background sessions
                                      (claude agents --json, read-only)
  adhoc bg attach <id>                attach one in the slot (an adhoc session
                                      running claude attach <id>; killing it
                                      only detaches)
  adhoc self-update [--check] [--version vX.Y.Z]
                                      install the latest (or given) release
                                      over the running binary (checksum
                                      verified); --check only reports
  adhoc restart-daemon                restart the daemon (rereads [notify],
                                      [reports] …; runs a self-updated
                                      binary); sessions keep running
  adhoc quit [--yes]                  quit adhoc: stop every session and the
                                      tmux server, like a reboot; the
                                      conversations are kept and the next
                                      adhoc restores the sessions
  adhoc notify test                   send a test notification ([notify] config)
  adhoc doctor [--json] [--probe]     check the environment (WSL, tmux, claude,
                                      gateway env, ...); --probe sends two tiny
                                      claude -p requests (plain and structured
                                      output)
  adhoc setup-wsl [--dry-run] [--yes] [--force]
                                      keep WSL running after the terminal
                                      closes (.wslconfig, with backup; --force
                                      also replaces a read-only file)
  adhoc help [--popup]                this text; --popup opens the key overlay
  adhoc version                       print the version

Internal (run by tmux and claude): daemon, sidebar, placeholder [--tile], palette,
form new|rename|kill|restore|confirm|flow-new|flow <verb>, hook-tmux died <pane> <status> <signal>,
hook <Event> (claude plugin hooks), ssh-loop <host> (SSH windows),
exec-popup [-g GROUP] [-H HOST,...] [-t TAG] (quick exec), flow run <id>
(a flow's runner).

Global keys (no prefix; Hangul 2-beolsik jamo work too; [keys] in
config.toml rebinds them):
  M-j/M-k next/prev   M-1..M-9 jump   M-u attention   M-s focus toggle
  M-n new   M-x palette   M-/ or M-? help   M-w grid   M-r resume
  M-a orchestration on/off   M-g git   M-h hosts   M-e reports   M-z zoom
  M-q detach
`

// parseFlags parses fs over args allowing flags and positionals to be
// interleaved (`kill foo --yes`), returning the positionals.
func parseFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	fs.SetOutput(io.Discard)
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, helpShown{subcommandHelp(fs)}
			}
			return nil, usagef("%s: %v", fs.Name(), err)
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		// flag stops at the first positional (or after "--").
		pos = append(pos, args[0])
		args = args[1:]
	}
}

func (a *app) paths() (paths.Paths, error) { return paths.Resolve(a.getenv) }

// loadConfig loads the config file, warning (not failing) on errors: Load
// returns usable defaults alongside a parse error.
func (a *app) loadConfig(p paths.Paths) config.Config {
	cfg, err := config.Load(p.ConfigFile)
	if err != nil {
		fmt.Fprintf(a.stderr, "adhoc: warning: %v (using defaults)\n", err)
	}
	remote.ConfigureVendors(cfg.Remote.Vendors)
	return cfg
}

// loadFlowConfig loads the config for creating a flow. Like loadConfig it
// falls back to the defaults when the file does not load, but not when the
// file sets (or may set) a flow budget: the flow would get no ceiling, and
// its budget is fixed at creation. explicit says the caller has both
// budgets from flags, so the file's do not matter.
func (a *app) loadFlowConfig(p paths.Paths, explicit bool) (config.Config, error) {
	cfg, err := config.Load(p.ConfigFile)
	remote.ConfigureVendors(cfg.Remote.Vendors)
	if err == nil {
		return cfg, nil
	}
	if !explicit && config.SetsFlowBudget(p.ConfigFile) {
		return cfg, fmt.Errorf("%v; no flow is created: the file sets a flow budget that could not be read; "+
			"fix the file, or give both --budget-usd and --budget-tokens", err)
	}
	fmt.Fprintf(a.stderr, "adhoc: warning: %v (using defaults)\n", err)
	return cfg, nil
}

// dial connects to the daemon RPC socket.
func dial(p paths.Paths) (*rpc.Client, error) {
	c, err := rpc.Dial(p.CtlSocket, dialTimeout)
	if err != nil {
		return nil, fmt.Errorf("daemon not reachable at %s (is adhoc running?): %w", p.CtlSocket, err)
	}
	return c, nil
}

// call performs one RPC on a fresh connection.
func (a *app) call(method string, params, result any) error {
	p, err := a.paths()
	if err != nil {
		return err
	}
	return callAt(p, method, params, result)
}

func callAt(p paths.Paths, method string, params, result any) error {
	return callAtTimeout(p, method, params, result, callTimeout)
}

func callAtTimeout(p paths.Paths, method string, params, result any, timeout time.Duration) error {
	c, err := dial(p)
	if err != nil {
		return err
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return c.Call(ctx, method, params, result)
}

// logError appends a failed invocation to <LogDir>/cli.log (best effort).
func (a *app) logError(args []string, err error) {
	p, perr := a.paths()
	if perr != nil || p.LogDir == "" {
		return
	}
	if os.MkdirAll(p.LogDir, 0o700) != nil {
		return
	}
	f, ferr := os.OpenFile(filepath.Join(p.LogDir, "cli.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if ferr != nil {
		return
	}
	defer f.Close()
	log.New(f, "", log.LstdFlags).Printf("adhoc %s: %s", cleanErrorText(strings.Join(args, " ")), cleanErrorText(err.Error()))
}

// cleanErrorText makes untrusted multi-line text (git/claude output wrapped in
// errors) safe to print: each line loses control characters, ANSI/OSC escape
// sequences and bidi overrides (gitview.Clean), while line breaks are kept.
func cleanErrorText(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for i, l := range lines {
		lines[i] = gitview.Clean(l)
	}
	return strings.Join(lines, "\n")
}

func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}
