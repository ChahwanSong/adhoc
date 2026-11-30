// Package doctor implements `adhoc doctor` and `adhoc setup-wsl` (spec
// §6.14): a set of independent environment checks that each produce
// ok/warn/fail/skip with a hint, a `claude -p` probe with error
// classification (docs/research/spikes/headless.md), and a safe patcher for
// Windows' %UserProfile%\.wslconfig (instanceIdleTimeout=-1 keeps the WSL VM,
// and with it every session, alive after the last terminal closes).
//
// Every external command runs through Env.Exec under a per-check deadline
// (Env.Timeout, default 5 s) and Run stops waiting for a check shortly after
// its deadline, so a hung wsl.exe, cmd.exe or /mnt/c never hangs doctor.
// Doctor only reads: ~/.claude/settings.json and ~/.claude.json are opened
// read-only and environment variables are reported by NAME, never value.
// The remote checks (remote.go) parse the ssh config and hosts.toml but
// never contact a host.
//
// Files: doctor.go (types, Run), checks.go (the checks), wsl.go (WSL
// detection, .wslconfig location and patching, wsl.exe output), probe.go
// (claude -p probe), schemaprobe.go (structured-output probe: the flow
// planner's --json-schema call, served models, reported cost), diff.go
// (unified diff for setup-wsl).
package doctor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/envx"
	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/remote"
)

// accessWrite is access(2)'s W_OK.
const accessWrite = 0x2

// Level is a check outcome.
type Level string

// Check outcomes. Only LevelFail makes `adhoc doctor` exit non-zero.
const (
	LevelOK   Level = "ok"
	LevelWarn Level = "warn"
	LevelFail Level = "fail"
	LevelSkip Level = "skip"
)

// Check is one doctor result. Detail and Hint never contain the value of an
// environment variable.
type Check struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status Level  `json:"status"`
	Detail string `json:"detail,omitempty"`
	Hint   string `json:"hint,omitempty"`
}

// Session is what the memory and trust checks need to know about one adhoc
// session.
type Session struct {
	Name    string
	Cwd     string
	Running bool // a live claude process (pane alive) right now
	// PID is the session pane's process while Running (0 = unknown): the
	// memory check sums the RSS of its process tree.
	PID int
}

// Default timeouts.
const (
	DefaultTimeout      = 5 * time.Second
	DefaultProbeTimeout = 90 * time.Second
	// grace is how long Run waits past a check's deadline before reporting
	// it as timed out (a check may do non-cancellable file I/O).
	grace = time.Second
)

// Env is everything the checks touch, injectable for tests. Fill sets every
// nil function to its OS implementation.
type Env struct {
	Getenv   func(string) string
	Environ  func() []string // KEY=VALUE entries; only the keys are reported
	ReadFile func(string) ([]byte, error)
	// Exec runs a command with stdin /dev/null and returns its stdout. A
	// command that ran and failed returns *ExitError; a missing binary
	// returns an error wrapping exec.ErrNotFound.
	Exec func(ctx context.Context, name string, args ...string) ([]byte, error)
	// ProbeExec runs the claude -p probe. Fill defaults it to Exec when Exec
	// is set, else to OS execution with the session environment
	// (envx.Build of Environ and the config passthrough), so the probe sees
	// what sessions see and never inherits a parent Claude Code identity.
	ProbeExec func(ctx context.Context, name string, args ...string) ([]byte, error)
	Glob      func(pattern string) ([]string, error)
	Stat      func(string) (fs.FileInfo, error)
	DiskFree  func(path string) (uint64, error) // bytes available to the user
	// Access reports whether the user may access path in mode (accessWrite;
	// access(2), which writes nothing).
	Access func(path string, mode uint32) error
	// LoadInventory reads the remote host inventory (remote.Load).
	LoadInventory func(sshConfig, hostsTOML string) (remote.Inventory, error)
	// Sessions lists adhoc's sessions; nil skips the trust check and the
	// session part of the memory check.
	Sessions func(ctx context.Context) ([]Session, error)

	Paths   paths.Paths
	Config  config.Config
	Version string // adhoc binary version (plugin check)
	// Theme is the theme in effect (a runtime switch, daemon.ActiveTheme)
	// when known; "" = the configured ui.theme.
	Theme string

	Timeout      time.Duration // per check; 0 = DefaultTimeout
	ProbeTimeout time.Duration // probe check; 0 = DefaultProbeTimeout
}

// Fill returns env with nil functions replaced by their OS implementations
// and zero timeouts by the defaults.
func (env Env) Fill() Env {
	if env.Getenv == nil {
		env.Getenv = os.Getenv
	}
	if env.Environ == nil {
		env.Environ = os.Environ
	}
	if env.ReadFile == nil {
		env.ReadFile = os.ReadFile
	}
	if env.ProbeExec == nil {
		if env.Exec != nil {
			env.ProbeExec = env.Exec
		} else {
			env.ProbeExec = ExecIn(envx.Build(env.Environ(), env.Config.Env.Passthrough), probeDir(env.Paths))
		}
	}
	if env.Exec == nil {
		env.Exec = OSExec
	}
	if env.Glob == nil {
		env.Glob = filepath.Glob
	}
	if env.Stat == nil {
		env.Stat = os.Stat
	}
	if env.DiskFree == nil {
		env.DiskFree = diskFree
	}
	if env.Access == nil {
		env.Access = syscall.Access
	}
	if env.LoadInventory == nil {
		env.LoadInventory = remote.Load
	}
	if env.Timeout <= 0 {
		env.Timeout = DefaultTimeout
	}
	if env.ProbeTimeout <= 0 {
		env.ProbeTimeout = DefaultProbeTimeout
	}
	return env
}

// ExitError is returned by Exec for a command that ran and exited non-zero.
type ExitError struct {
	Code   int
	Stderr []byte
}

func (e *ExitError) Error() string {
	msg := firstLine(stripControl(DecodeWSLOutput(e.Stderr)))
	if msg == "" {
		return fmt.Sprintf("exit status %d", e.Code)
	}
	return fmt.Sprintf("exit status %d: %s", e.Code, msg)
}

// stripControl drops control characters other than newline and tab (NULs
// of undecoded UTF-16, escape sequences) from text shown to the user.
func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || !unicode.IsControl(r) {
			return r
		}
		return -1
	}, s)
}

// errTimeout marks a command or check that did not finish in time.
var errTimeout = errors.New("timed out")

// OSExec is the real Env.Exec: stdin is /dev/null, stdout is returned and
// stderr is kept in *ExitError. The process is killed when ctx ends.
func OSExec(ctx context.Context, name string, args ...string) ([]byte, error) {
	return osExec(ctx, nil, "", name, args...)
}

// ExecWithEnv is OSExec with exactly environ as the command's environment.
func ExecWithEnv(environ []string) func(ctx context.Context, name string, args ...string) ([]byte, error) {
	return ExecIn(environ, "")
}

// ExecIn is ExecWithEnv run in directory dir ("" = the caller's).
func ExecIn(environ []string, dir string) func(ctx context.Context, name string, args ...string) ([]byte, error) {
	environ = append([]string{}, environ...) // never nil: nil would inherit ours
	return func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return osExec(ctx, environ, dir, name, args...)
	}
}

func osExec(ctx context.Context, environ []string, dir, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = environ
	cmd.Dir = dir
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return out, fmt.Errorf("%s: %w", name, errTimeout)
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		// Windows tools (wsl.exe) write UTF-16LE; decode so the message
		// reads as text and carries no NUL bytes.
		return out, &ExitError{Code: ee.ExitCode(), Stderr: []byte(DecodeWSLOutput(ee.Stderr))}
	}
	return out, err
}

// probeDir is the probe's working directory: adhoc's state dir (never a
// project folder, so no project settings, hooks or CLAUDE.md load, and claude
// records at most this one folder), or the system temp dir.
func probeDir(p paths.Paths) string {
	if p.StateDir != "" {
		if fi, err := os.Stat(p.StateDir); err == nil && fi.IsDir() {
			return p.StateDir
		}
	}
	return os.TempDir()
}

func diskFree(path string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	return st.Bavail * uint64(st.Bsize), nil
}

// CheckIDs lists every check ID in the order Run reports them.
var CheckIDs = func() []string {
	ids := make([]string, len(checks))
	for i, c := range checks {
		ids[i] = c.id
	}
	return ids
}()

// checkDef is one entry of the check table.
type checkDef struct {
	id, title string
	run       func(ctx context.Context, r *runner) Check
	probe     bool // uses ProbeTimeout instead of Timeout
}

// runner carries state shared by the checks of one Run.
type runner struct {
	env   Env
	wsl   wslInfo
	probe bool

	sessOnce sync.Once
	sess     []Session
	sessErr  error
}

// Run executes every check concurrently and returns them in CheckIDs order.
// The probe checks (probe, probe.schema) each send one tiny request through
// claude and only run when probe is true (otherwise they are reported as
// skipped). Run never takes much
// longer than env.Timeout (env.ProbeTimeout with probe).
func Run(ctx context.Context, env Env, probe bool) []Check {
	env = env.Fill()
	r := &runner{env: env, probe: probe}
	r.wsl = detectWSL(env)

	out := make([]Check, len(checks))
	done := make(chan int, len(checks))
	deadlines := make([]time.Time, len(checks))
	for i, def := range checks {
		limit := env.Timeout
		if def.probe {
			limit = env.ProbeTimeout
		}
		deadlines[i] = time.Now().Add(limit + grace)
		go func() {
			cctx, cancel := context.WithTimeout(ctx, limit)
			defer cancel()
			c := def.run(cctx, r)
			c.ID, c.Title = def.id, def.title
			out[i] = c // each goroutine writes only its own slot
			done <- i
		}()
	}
	finished := make([]bool, len(checks))
	for range checks {
		idx, ok := waitAny(done, deadlines, finished)
		if !ok {
			break
		}
		finished[idx] = true
	}
	res := make([]Check, len(checks))
	for i, def := range checks {
		if finished[i] {
			res[i] = out[i]
			continue
		}
		res[i] = Check{ID: def.id, Title: def.title, Status: LevelWarn,
			Detail: "check did not finish in time", Hint: "a Windows command or /mnt/c may be hanging; rerun 'adhoc doctor'"}
	}
	return res
}

// waitAny waits for the next finished check until the latest deadline of
// the unfinished ones has passed. It reports false on timeout.
func waitAny(done <-chan int, deadlines []time.Time, finished []bool) (int, bool) {
	var last time.Time
	for i, d := range deadlines {
		if !finished[i] && d.After(last) {
			last = d
		}
	}
	timer := time.NewTimer(time.Until(last))
	defer timer.Stop()
	select {
	case i := <-done:
		return i, true
	case <-timer.C:
		return 0, false
	}
}

// exec runs a command under ctx and gives up when ctx ends even if Exec
// itself does not return (a fake, or a process stuck in the kernel).
func (r *runner) exec(ctx context.Context, name string, args ...string) ([]byte, error) {
	return execCtx(ctx, r.env.Exec, name, args...)
}

func execCtx(ctx context.Context, run func(context.Context, string, ...string) ([]byte, error), name string, args ...string) ([]byte, error) {
	type result struct {
		out []byte
		err error
	}
	ch := make(chan result, 1)
	go func() {
		out, err := run(ctx, name, args...)
		ch <- result{out, err}
	}()
	select {
	case res := <-ch:
		return res.out, res.err
	case <-ctx.Done():
		return nil, fmt.Errorf("%s: %w", name, errTimeout)
	}
}

// sessions returns the session list, fetched once per Run.
func (r *runner) sessions(ctx context.Context) ([]Session, error) {
	r.sessOnce.Do(func() {
		if r.env.Sessions == nil {
			r.sessErr = ErrSessionsUnavailable
			return
		}
		r.sess, r.sessErr = r.env.Sessions(ctx)
	})
	return r.sess, r.sessErr
}

// ErrSessionsUnavailable is returned (possibly wrapped) by Env.Sessions when
// the session list cannot be known without writing anything (no daemon and
// a database of another schema version): the session checks skip.
var ErrSessionsUnavailable = errors.New("session list unavailable")

// Summary counts checks per level.
type Summary struct {
	OK   int `json:"ok"`
	Warn int `json:"warn"`
	Fail int `json:"fail"`
	Skip int `json:"skip"`
}

// Summarize counts checks per level.
func Summarize(checks []Check) Summary {
	var s Summary
	for _, c := range checks {
		switch c.Status {
		case LevelOK:
			s.OK++
		case LevelWarn:
			s.Warn++
		case LevelFail:
			s.Fail++
		default:
			s.Skip++
		}
	}
	return s
}
