package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/remote"
)

// Bounds on `adhoc exec` flags.
const (
	execMaxTimeout = 24 * time.Hour
	execMaxConnect = 5 * time.Minute
)

// listFlag is a repeatable flag whose values may also be comma-separated
// (-H a,b -H c).
type listFlag []string

func (l *listFlag) String() string { return strings.Join(*l, ",") }

func (l *listFlag) Set(s string) error {
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			*l = append(*l, v)
		}
	}
	return nil
}

// execReport is the `adhoc exec --json` document.
type execReport struct {
	Command string              `json:"command"`
	Total   int                 `json:"total"`
	OK      int                 `json:"ok"`
	Failed  int                 `json:"failed"`
	Results []remote.ExecResult `json:"results"`
}

// cmdExec implements `adhoc exec [-g group]... [-H host,...] [-t tag]
// [--timeout 30s] [--parallel 16] [--json] [--max-output 64k]
// [--connect-timeout 5s] -- <command>`: the command runs on every
// selected host through ssh (BatchMode, shared ControlMaster connections
// under RuntimeDir). It exits 0 when every host ran it successfully, 1
// otherwise, 2 on usage errors.
func (a *app) cmdExec(args []string) error {
	flagArgs, cmdArgs, found := splitDashDash(args)
	flags := flag.NewFlagSet("exec", flag.ContinueOnError)
	var groups, hosts, tags listFlag
	flags.Var(&groups, "g", "host group (repeatable, comma-separated)")
	flags.Var(&groups, "group", "same as -g")
	flags.Var(&hosts, "H", "host name (repeatable, comma-separated)")
	flags.Var(&hosts, "host", "same as -H")
	flags.Var(&tags, "t", "host tag (repeatable, comma-separated)")
	flags.Var(&tags, "tag", "same as -t")
	timeout := flags.Duration("timeout", remote.DefaultExecTimeout, "per-host time limit")
	parallel := flags.Int("parallel", remote.DefaultExecParallel, "hosts run at once")
	asJSON := flags.Bool("json", false, "print the results as JSON")
	maxOutput := flags.String("max-output", "64k", "bytes kept per host and stream (k/m suffixes)")
	connect := flags.Duration("connect-timeout", remote.DefaultConnectTimeout, "ssh ConnectTimeout")
	yes := flags.Bool("yes", false, "do not ask before a dangerous or critical-host command (terminal runs)")
	popup := flags.Bool("popup", false, "internal: run for the quick-exec popup (it asked already)")
	pos, err := parseFlags(flags, flagArgs)
	if err != nil {
		return err
	}
	command := strings.TrimSpace(strings.Join(cmdArgs, " "))
	if len(pos) == 1 && found && command != "" {
		// `adhoc exec gpu1,stor1 -- uptime`: the word is the host list
		// (field demo remote I4: the hint took it for the command).
		return usagef("exec: name the hosts with -H (or a group with -g, tags with -t): adhoc exec -H %s -- %s", pos[0], command)
	}
	if len(pos) > 0 {
		return usagef("exec: put the command after --: adhoc exec -g <group> -- %s", strings.Join(pos, " "))
	}
	if !found || command == "" {
		return usagef("exec: missing command (adhoc exec -g <group> -- <command>)")
	}
	switch {
	case *timeout <= 0 || *timeout > execMaxTimeout:
		return usagef("exec: --timeout must be between 1ns and %s", execMaxTimeout)
	case *parallel < 1 || *parallel > remote.MaxExecParallel:
		return usagef("exec: --parallel must be between 1 and %d", remote.MaxExecParallel)
	case *connect < time.Second || *connect > execMaxConnect:
		return usagef("exec: --connect-timeout must be between 1s and %s", execMaxConnect)
	}
	limit, err := parseSize(*maxOutput)
	if err != nil || limit < 1 || limit > remote.MaxOutputLimit {
		return usagef("exec: --max-output %q: want a size from 1 to 64m (e.g. 64k)", *maxOutput)
	}

	p, err := a.paths()
	if err != nil {
		return err
	}
	cfg := a.loadConfig(p) // also installs [remote.vendors]
	sshCfg, hostsTOML, err := remote.InventoryPaths(p, a.getenv)
	if err != nil {
		return err
	}
	inv, err := remote.LoadInventory(sshCfg, hostsTOML)
	if err != nil {
		return fmt.Errorf("%w (adhoc exec refuses to run until it is fixed; the Hosts tab and the guard keep the last inventory that loaded)", err)
	}
	selected, err := remote.Select(inv, remote.Selector{Groups: groups, Hosts: hosts, Tags: tags})
	if err != nil {
		return usagef("exec: %v", err)
	}
	for _, h := range selected {
		if h.Source == remote.SourceCommandLine && !*asJSON {
			fmt.Fprintf(a.stderr, "adhoc: note: %s is not in the inventory; ssh resolves it from its own config\n", h.Name)
		}
	}
	if !*popup {
		for _, w := range remoteConfigWarnings(cfg) {
			fmt.Fprintf(a.stderr, "adhoc: warning: %s\n", w)
		}
	}
	if !*yes && !*popup {
		if ok, err := a.confirmExec(selected, inv, command, cfg); err != nil || !ok {
			if err == nil {
				fmt.Fprintln(a.stderr, "adhoc: not run")
				return exitError(1)
			}
			return err
		}
	}

	opts := remote.ExecOpts{
		Timeout:        *timeout,
		Parallel:       *parallel,
		MaxOutput:      limit,
		ConnectTimeout: *connect,
		ControlPersist: cfg.Remote.ControlPersist,
		SSHConfig:      a.execSSHConfig(sshCfg),
		Env:            a.environ(),
	}
	if *popup {
		opts.TimeoutHint = fmt.Sprintf("check on the host before running it again (quick exec stops waiting after %s; adhoc exec --timeout allows more)", *timeout)
	}
	if err := remote.ControlDirUsable(p.RuntimeDir); err != nil {
		if !*asJSON {
			fmt.Fprintf(a.stderr, "adhoc: warning: connection sharing off (%v)\n", err)
		}
	} else {
		opts.ControlDir = p.RuntimeDir
	}
	color := a.useColor()
	ascii := cfg.UI.Icons == "ascii"
	if !*asJSON {
		canceled := false
		opts.OnResult = func(r remote.ExecResult) {
			if r.ErrClass == remote.ExecCanceled && !canceled {
				canceled = true
				fmt.Fprintln(a.stdout) // after the terminal's ^C echo
			}
			writeExecResult(a.stdout, r, color, ascii)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	results := remote.Exec(ctx, selected, command, opts)

	rep := execReport{Command: command, Total: len(results), Results: results}
	for _, r := range results {
		if r.OK() {
			rep.OK++
		}
	}
	rep.Failed = rep.Total - rep.OK
	if *asJSON {
		enc := json.NewEncoder(a.stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			return err
		}
	} else {
		writeExecSummary(a.stdout, rep, color)
	}
	if rep.Failed > 0 {
		return exitError(1)
	}
	return nil
}

// remoteConfigWarnings are the config problems that weaken or change the
// guard and exec ([guard], [remote], [remote.vendors]): exec prints them,
// since only doctor shows the others.
func remoteConfigWarnings(cfg config.Config) []string {
	var out []string
	for _, w := range append(slices.Clone(cfg.Warnings), remote.VendorConfigWarnings(cfg.Remote.Vendors)...) {
		if strings.HasPrefix(w, "[guard") || strings.HasPrefix(w, "[remote") {
			out = append(out, w)
		}
	}
	return out
}

// confirmExec asks on a terminal before running a command the guard
// would question (a dangerous pattern, or a non-read-only command on a
// critical host), like the quick-exec popup does, also with --json and
// when the output goes to a pipe (adhoc exec ... | tee log): the question
// goes to stderr and the answer comes from stdin. It reports true without
// asking when stdin or stderr is not a terminal (scripts, Claude's Bash
// tool, which the PreToolUse guard covers; a warning line names the
// guard's objection) or the guard has no objection.
func (a *app) confirmExec(selected, inv []remote.Host, command string, cfg config.Config) (bool, error) {
	names := make([]string, len(selected))
	for i, h := range selected {
		names[i] = h.Name
	}
	line := claude.ShellQuote([]string{"adhoc", "exec", "-H", strings.Join(names, ","), "--", command})
	in, ok := a.stdin.(*os.File)
	errOut, ok2 := a.stderr.(*os.File)
	if !ok || !ok2 || !term.IsTerminal(int(in.Fd())) || !term.IsTerminal(int(errOut.Fd())) {
		// Nobody to ask: run, but say so on stderr (field demo remote I1:
		// a script ran zpool destroy with no word at all). --yes silences it.
		if d := remote.Check(line, inv, false, cfg.Guard); d.Action != remote.ActionAllow {
			fmt.Fprintf(a.stderr, "adhoc: warning: no terminal to confirm on, running anyway (--yes hides this): %s\n", cleanErrorText(d.Reason))
		}
		return true, nil
	}
	d := remote.Check(line, inv, false, cfg.Guard)
	if d.Action == remote.ActionAllow {
		return true, nil
	}
	fmt.Fprintf(a.stderr, "%s\n%sRun anyway? [y/N] ", cleanErrorText(d.Reason), findingsText(d, command))
	answer, _ := bufio.NewReader(in).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes", "ㅛ":
		return true, nil
	}
	return false, nil
}

// findingsText lists every guard finding and the command, one per line,
// for a human confirmation (the reason names two at most).
func findingsText(d remote.Decision, command string) string {
	var b strings.Builder
	if len(d.Findings) > 1 {
		b.WriteString("All findings:\n")
		for _, f := range d.Findings {
			b.WriteString("  - " + cleanErrorText(f) + "\n")
		}
	}
	b.WriteString("Command: " + oneLineText(command, 400) + "\n")
	return b.String()
}

// execSSHConfig is the `ssh -F` argument matching the inventory adhoc
// read: none for the user's default ~/.ssh/config (so ssh also applies
// /etc/ssh/ssh_config, as a plain `ssh host` would); the override or the
// isolated config otherwise, or /dev/null when that file is absent or
// disabled, so a test or isolated run never falls back to ~/.ssh/config.
func (a *app) execSSHConfig(sshCfg string) string {
	if a.getenv(remote.EnvSSHConfig) == "" && a.getenv("ADHOC_HOME") == "" {
		return ""
	}
	if sshCfg == "" {
		return os.DevNull
	}
	if _, err := os.Stat(sshCfg); errors.Is(err, fs.ErrNotExist) {
		return os.DevNull
	}
	return filepath.Clean(sshCfg)
}

// splitDashDash splits args at the first "--".
func splitDashDash(args []string) (before, after []string, found bool) {
	for i, s := range args {
		if s == "--" {
			return args[:i], args[i+1:], true
		}
	}
	return args, nil, false
}

// parseSize parses a byte count with an optional k/m suffix (binary
// units; "64k", "64KiB", "1m", "65536").
func parseSize(s string) (int, error) {
	t := strings.ToLower(strings.TrimSpace(s))
	t = strings.TrimSuffix(strings.TrimSuffix(t, "ib"), "b")
	mult := 1
	switch {
	case strings.HasSuffix(t, "k"):
		mult, t = 1<<10, strings.TrimSuffix(t, "k")
	case strings.HasSuffix(t, "m"):
		mult, t = 1<<20, strings.TrimSuffix(t, "m")
	}
	n, err := strconv.Atoi(t)
	if err != nil || n < 0 || n > remote.MaxOutputLimit/mult {
		return 0, fmt.Errorf("invalid size %q", s)
	}
	return n * mult, nil
}

// execMarks are the per-host status marks (unicode, ascii).
var execMarks = map[bool][2]string{true: {"✓", "+"}, false: {"✗", "x"}}

// execStatus is a result's status word: the class, with the exit status
// for "exit".
func execStatus(r remote.ExecResult) string {
	if r.ErrClass == remote.ExecExit {
		return fmt.Sprintf("exit %d", r.ExitCode)
	}
	return r.ErrClass
}

// writeExecResult prints one host's block: a header with the coloured
// status and duration, then its output indented (stderr lines marked
// "│"). For ssh-level failures it prints ssh's error and a hint instead
// of the raw stderr (a changed host key alone is a 20-line banner). All
// remote text was sanitized by remote.Exec.
func writeExecResult(w io.Writer, r remote.ExecResult, color, ascii bool) {
	m := execMarks[r.OK()]
	mark, sgr := m[0], sgrGreen
	if ascii {
		mark = m[1]
	}
	if !r.OK() {
		sgr = sgrRed
	}
	fmt.Fprintf(w, "%s %s  %s  %s\n", paint(color, sgr, mark), r.Host,
		paint(color, sgr, execStatus(r)), paint(color, sgrDim, fmtExecDuration(r.Duration)))
	sshFailure := r.ErrClass != remote.ExecOK && r.ErrClass != remote.ExecExit
	writeIndented(w, r.Stdout, "    ")
	if sshFailure {
		if r.Error != "" {
			writeIndented(w, r.Error, "    ")
		}
	} else {
		writeIndented(w, r.Stderr, "  "+paint(color, sgrDim, "│")+" ")
	}
	if r.Hint != "" {
		arrow := "→"
		if ascii {
			arrow = "->"
		}
		fmt.Fprintf(w, "    %s %s\n", paint(color, sgrYellow, arrow), r.Hint)
	}
}

func writeIndented(w io.Writer, text, prefix string) {
	text = strings.TrimRight(text, "\n")
	if text == "" {
		return
	}
	for _, l := range strings.Split(text, "\n") {
		fmt.Fprintln(w, strings.TrimRight(prefix+l, " "))
	}
}

// writeExecSummary prints the final table, in selection order.
func writeExecSummary(w io.Writer, rep execReport, color bool) {
	fmt.Fprintln(w)
	rows := [][]string{{"HOST", "STATUS", "EXIT", "TIME", "NOTE"}}
	for _, r := range rep.Results {
		exit := "-"
		if r.ExitCode >= 0 {
			exit = strconv.Itoa(r.ExitCode)
		}
		note := r.Note
		if r.Truncated {
			note = "output truncated"
		}
		if r.ErrClass != remote.ExecOK && r.ErrClass != remote.ExecExit {
			note = r.Error
		}
		rows = append(rows, []string{r.Host, r.ErrClass, exit, fmtExecDuration(r.Duration), oneLineNote(note)})
	}
	writeColumns(w, rows, 2)
	fmt.Fprintf(w, "%s · %s · %s\n", plural(rep.Total, "host"),
		paint(color && rep.OK > 0, sgrGreen, fmt.Sprintf("%d ok", rep.OK)),
		paint(color && rep.Failed > 0, sgrRed, fmt.Sprintf("%d failed", rep.Failed)))
}

// oneLineNote keeps a table note on one short line.
func oneLineNote(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 60 {
		return string(r[:59]) + "…"
	}
	return s
}

func fmtExecDuration(d time.Duration) string {
	switch {
	case d < 10*time.Second:
		return fmt.Sprintf("%.2fs", d.Seconds())
	case d < time.Minute:
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	return d.Round(time.Second).String()
}
