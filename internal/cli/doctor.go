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
	"strings"
	"time"

	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/doctor"
	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/store"
)

// doctorReport is the `adhoc doctor --json` document.
type doctorReport struct {
	Version string         `json:"version"`
	Checks  []doctor.Check `json:"checks"`
	Summary doctor.Summary `json:"summary"`
}

// cmdDoctor implements `adhoc doctor [--json] [--probe]`. It exits 1 when
// any check fails, 0 otherwise (warnings included).
func (a *app) cmdDoctor(args []string) error {
	flags := flag.NewFlagSet("doctor", flag.ContinueOnError)
	asJSON := flags.Bool("json", false, "print the checks as JSON")
	probe := flags.Bool("probe", false, "also send two tiny claude -p requests (plain and structured output)")
	pos, err := parseFlags(flags, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return usagef("doctor: unexpected argument %q", pos[0])
	}
	p, err := a.paths()
	if err != nil {
		return err
	}
	cfg := a.loadConfig(p)
	if *probe && !*asJSON {
		fmt.Fprintln(a.stderr, "adhoc: running the claude -p probes (two tiny requests, up to 90 s)…")
	}
	checks := doctor.Run(context.Background(), a.doctorEnv(p, cfg), *probe)
	sum := doctor.Summarize(checks)
	if *asJSON {
		enc := json.NewEncoder(a.stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(doctorReport{Version: a.version, Checks: checks, Summary: sum}); err != nil {
			return err
		}
	} else {
		// The guard.inputs rules print below the table, ready to paste.
		shown, snippet := doctor.TakeGuardDenySnippet(checks)
		writeDoctor(a.stdout, a.version, shown, a.useColor(), cfg.UI.Icons == "ascii")
		if snippet != "" {
			fmt.Fprintf(a.stdout, "\n%s\n", snippet)
		}
	}
	if sum.Fail > 0 {
		return exitError(1)
	}
	return nil
}

// doctorEnv wires the checks to this process.
func (a *app) doctorEnv(p paths.Paths, cfg config.Config) doctor.Env {
	return doctor.Env{
		Getenv:   a.getenv,
		Environ:  a.environ,
		Exec:     a.doctorExec, // nil = doctor.OSExec
		Sessions: listSessionsForDoctor(p),
		Paths:    p,
		Config:   cfg,
		Version:  a.version,
		Theme:    storedTheme(p, cfg),
	}.Fill()
}

// listSessionsForDoctor asks the daemon for the live session list and, when
// no daemon answers, reads the database (no session is running then).
func listSessionsForDoctor(p paths.Paths) func(ctx context.Context) ([]doctor.Session, error) {
	return func(ctx context.Context) ([]doctor.Session, error) {
		if c, err := rpc.Dial(p.CtlSocket, time.Second); err == nil {
			defer c.Close()
			var snap rpc.Snapshot
			if err := c.Call(ctx, rpc.MethodStateGet, nil, &snap); err == nil {
				out := make([]doctor.Session, len(snap.Sessions))
				for i, v := range snap.Sessions {
					out[i] = doctor.Session{Name: v.Name, Cwd: v.Cwd,
						Running: !v.Dead && v.State != string(status.Exited), PID: v.PanePID}
				}
				return out, nil
			}
		}
		if _, err := os.Stat(p.DBFile); errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		// Read-only: doctor never migrates the database (a newer binary
		// run before the daemon restarted) nor takes its write lock.
		st, err := store.OpenReadOnly(p.DBFile)
		if errors.Is(err, store.ErrSchemaMismatch) {
			return nil, fmt.Errorf("%w: %v", doctor.ErrSessionsUnavailable, err)
		}
		if err != nil {
			return nil, err
		}
		defer st.Close()
		list, err := st.ListSessions(ctx, false)
		if err != nil {
			return nil, err
		}
		out := make([]doctor.Session, len(list))
		for i, s := range list {
			out[i] = doctor.Session{Name: s.Name, Cwd: s.Cwd}
		}
		return out, nil
	}
}

func (a *app) useColor() bool {
	if a.color != nil {
		return *a.color
	}
	return isTerminal(a.stdout) && a.getenv("NO_COLOR") == "" && a.getenv("TERM") != "dumb"
}

// SGR colours of the status marks.
const (
	sgrGreen  = "32"
	sgrYellow = "33"
	sgrRed    = "31"
	sgrDim    = "2"
)

func paint(on bool, sgr, s string) string {
	if !on || s == "" {
		return s
	}
	return "\x1b[" + sgr + "m" + s + "\x1b[0m"
}

// doctorMarks are the status marks (unicode, ascii) and colours per level.
var doctorMarks = map[doctor.Level]struct{ unicode, ascii, sgr string }{
	doctor.LevelOK:   {"✓", "+", sgrGreen},
	doctor.LevelWarn: {"⚠", "!", sgrYellow},
	doctor.LevelFail: {"✗", "x", sgrRed},
	doctor.LevelSkip: {"–", "-", sgrDim},
}

// writeDoctor prints the checks as an aligned table: mark, title, detail,
// and the hint on its own line under the detail.
func writeDoctor(w io.Writer, version string, checks []doctor.Check, color, ascii bool) {
	fmt.Fprintf(w, "adhoc doctor %s\n\n", version)
	titleW := 0
	for _, c := range checks {
		titleW = max(titleW, lipgloss.Width(c.Title))
	}
	arrow := "→"
	if ascii {
		arrow = "->"
	}
	indent := strings.Repeat(" ", 2+1+2+titleW+2)
	for _, c := range checks {
		m := doctorMarks[c.Status]
		mark := m.unicode
		if ascii {
			mark = m.ascii
		}
		title := c.Title + strings.Repeat(" ", titleW-lipgloss.Width(c.Title))
		detail := c.Detail
		if c.Status == doctor.LevelSkip {
			title, detail = paint(color, sgrDim, title), paint(color, sgrDim, detail)
		}
		fmt.Fprintf(w, "  %s  %s  %s\n", paint(color, m.sgr, mark), title, detail)
		// A hint may hold several lines: each gets its own arrow, and a
		// line indented by two spaces (a command to copy) continues the
		// one before it.
		for _, line := range strings.Split(c.Hint, "\n") {
			switch {
			case line == "":
			case strings.HasPrefix(line, "  "):
				fmt.Fprintf(w, "%s%s\n", indent, line)
			default:
				fmt.Fprintf(w, "%s%s %s\n", indent, paint(color, m.sgr, arrow), line)
			}
		}
	}
	s := doctor.Summarize(checks)
	fmt.Fprintf(w, "\n%d ok · %s · %s · %d skipped\n", s.OK,
		paint(color && s.Warn > 0, sgrYellow, plural(s.Warn, "warning")),
		paint(color && s.Fail > 0, sgrRed, plural(s.Fail, "failure")), s.Skip)
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// cmdSetupWSL implements `adhoc setup-wsl [--dry-run] [--yes]`: it adds
// [general] instanceIdleTimeout=-1 to Windows' %UserProfile%\.wslconfig
// after showing the diff and asking, keeping a timestamped backup.
func (a *app) cmdSetupWSL(args []string) error {
	flags := flag.NewFlagSet("setup-wsl", flag.ContinueOnError)
	dryRun := flags.Bool("dry-run", false, "print the change without writing it")
	yes := flags.Bool("yes", false, "do not ask for confirmation")
	flags.BoolVar(yes, "y", false, "do not ask for confirmation")
	force := flags.Bool("force", false, "also replace a read-only .wslconfig")
	pos, err := parseFlags(flags, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return usagef("setup-wsl: unexpected argument %q", pos[0])
	}
	env := doctor.Env{Getenv: a.getenv, Exec: a.doctorExec}.Fill()
	if a.getenv(doctor.EnvWSLConfig) == "" && !doctor.IsWSL(env) {
		return errors.New("setup-wsl: not running under WSL; it configures Windows' %UserProfile%\\.wslconfig and only applies inside WSL2")
	}
	path, err := doctor.WSLConfigPath(env)
	if err != nil {
		return fmt.Errorf("setup-wsl: %w (set %s=/mnt/c/Users/<you>/.wslconfig to point at it)", err, doctor.EnvWSLConfig)
	}
	// The file lives on the Windows drive (DrvFs/9P), which can hang: every
	// access is bounded.
	type readResult struct {
		data []byte
		mode fs.FileMode
	}
	rr, err := boundedIO(path, func() (readResult, error) {
		b, err := os.ReadFile(path)
		if err != nil {
			return readResult{}, err
		}
		fi, err := os.Stat(path)
		if err != nil {
			return readResult{}, err
		}
		return readResult{b, fi.Mode()}, nil
	})
	orig := rr.data
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("setup-wsl: %w", err)
	}
	if err := doctor.ValidateWSLConfig(orig); err != nil {
		return fmt.Errorf("setup-wsl: %s not changed: %w", path, err)
	}
	patched, changed := doctor.PatchWSLConfig(orig)
	color := a.useColor()
	if !changed {
		fmt.Fprintf(a.stdout, "%s already has [general] instanceIdleTimeout=-1; nothing to change.\n", path)
		fmt.Fprintln(a.stdout, "(If you set it just now, run 'wsl --shutdown' once in Windows PowerShell.)")
		fmt.Fprint(a.stdout, "\n"+terminalSnippet)
		return nil
	}
	newName := path + " (patched)"
	if orig == nil {
		newName = path + " (new file)"
	}
	diff := doctor.UnifiedDiff(path, newName, doctor.DecodeWSLOutput(orig), doctor.DecodeWSLOutput(patched))
	writeDiff(a.stdout, diff, color)
	if *dryRun {
		fmt.Fprintln(a.stdout, "\ndry run: nothing written.")
		return nil
	}
	if orig != nil && rr.mode.Perm()&0o200 == 0 && !*force {
		return fmt.Errorf("setup-wsl: %s is read-only; make it writable or pass --force", path)
	}
	if !*yes {
		if !a.interactive {
			return usagef("setup-wsl: refusing to write without --yes (stdin is not a terminal); preview with --dry-run")
		}
		fmt.Fprintf(a.stdout, "\nWrite this change to %s? A backup is kept next to it. [y/N] ", path)
		line, _ := bufio.NewReader(a.stdin).ReadString('\n')
		if ans := strings.ToLower(strings.TrimSpace(line)); ans != "y" && ans != "yes" {
			fmt.Fprintln(a.stdout, "Nothing written.")
			return exitError(1)
		}
	}
	backup, err := boundedIO(path, func() (string, error) {
		return doctor.WriteWSLConfig(path, orig, patched, time.Now())
	})
	if err != nil {
		return fmt.Errorf("setup-wsl: %w", err)
	}
	fmt.Fprintln(a.stdout)
	if backup != "" {
		fmt.Fprintf(a.stdout, "Updated %s (backup: %s)\n", path, backup)
	} else {
		fmt.Fprintf(a.stdout, "Created %s\n", path)
	}
	fmt.Fprint(a.stdout, "\n"+followUp+"\n"+terminalSnippet)
	return nil
}

// wslFileTimeout bounds each setup-wsl access to the .wslconfig file.
var wslFileTimeout = 10 * time.Second

// boundedIO runs fn and gives up after wslFileTimeout: a hung DrvFs or 9P
// mount blocks in the kernel, and setup-wsl must say so rather than hang.
// fn keeps running in the background when it times out.
func boundedIO[T any](path string, fn func() (T, error)) (T, error) {
	type result struct {
		v   T
		err error
	}
	ch := make(chan result, 1)
	go func() {
		v, err := fn()
		ch <- result{v, err}
	}()
	timer := time.NewTimer(wslFileTimeout)
	defer timer.Stop()
	select {
	case r := <-ch:
		return r.v, r.err
	case <-timer.C:
		var zero T
		return zero, fmt.Errorf("%s: the Windows drive is not responding (gave up after %s)", path, wslFileTimeout)
	}
}

func writeDiff(w io.Writer, diff string, color bool) {
	for _, line := range strings.SplitAfter(diff, "\n") {
		switch {
		case line == "":
		case strings.HasPrefix(line, "+++"), strings.HasPrefix(line, "---"):
			fmt.Fprint(w, paint(color, "1", strings.TrimSuffix(line, "\n"))+"\n")
		case strings.HasPrefix(line, "+"):
			fmt.Fprint(w, paint(color, sgrGreen, strings.TrimSuffix(line, "\n"))+"\n")
		case strings.HasPrefix(line, "-"):
			fmt.Fprint(w, paint(color, sgrRed, strings.TrimSuffix(line, "\n"))+"\n")
		case strings.HasPrefix(line, "@@"):
			fmt.Fprint(w, paint(color, "36", strings.TrimSuffix(line, "\n"))+"\n")
		default:
			fmt.Fprint(w, line)
		}
	}
}

const followUp = `Next step (once): restart WSL so the setting takes effect. In Windows PowerShell run
    wsl --shutdown
This stops every WSL distro, including this terminal and its sessions; reopen the
terminal and run 'adhoc' to get them back. From then on, closing the terminal no
longer stops WSL.
`

const terminalSnippet = `Optional, Windows Terminal: make Shift+Enter insert a newline in Claude Code by adding
this to "actions" in settings.json (Ctrl+Shift+, opens it):
    { "command": { "action": "sendInput", "input": "\u001b\r" }, "keys": "shift+enter" }
`
