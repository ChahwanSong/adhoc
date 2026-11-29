package reports

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// OpenTimeout bounds every helper the opener runs (wslpath, and the opener
// itself): WSL interop can hang when the Windows side is unresponsive.
const OpenTimeout = 5 * time.Second

// ErrNoOpener is returned when no way to open a browser is installed.
var ErrNoOpener = errors.New("reports: no browser opener found (install wslu for wslview, or xdg-utils for xdg-open)")

// Opener chooses and runs the command that opens a report in the user's
// browser. Fields left nil use the real system; tests replace them.
type Opener struct {
	// WSL selects the Windows openers; see DetectWSL.
	WSL bool
	// LookPath finds an executable on PATH (default exec.LookPath).
	LookPath func(string) (string, error)
	// Output runs argv (no shell) and returns its stdout (default
	// exec.CommandContext(...).Output()).
	Output func(ctx context.Context, argv []string) ([]byte, error)
	// Run runs the opener argv (no shell) with stdio on /dev/null and
	// waits for it (default exec.CommandContext(...).Run()).
	Run func(ctx context.Context, argv []string) error
	// Timeout overrides OpenTimeout.
	Timeout time.Duration
	// Override, when set, is an absolute path of a program run as
	// <Override> <target> instead of the detected opener (EnvOpener: a
	// custom browser launcher, or a recorder in tests).
	Override string
}

// EnvOpener names an opener program that replaces the detected one (an
// absolute path; anything else is ignored).
const EnvOpener = "ADHOC_OPENER"

// NewOpener returns an Opener for this machine.
func NewOpener() Opener { return NewOpenerEnv(os.Getenv) }

// NewOpenerEnv is NewOpener with the environment read through getenv
// (EnvOpener, the WSL variables).
func NewOpenerEnv(getenv func(string) string) Opener {
	o := Opener{WSL: DetectWSL(getenv, os.ReadFile)}
	if p := getenv(EnvOpener); filepath.IsAbs(p) && !strings.ContainsAny(p, "\x00\r\n") {
		o.Override = filepath.Clean(p)
	}
	return o
}

// DetectWSL reports WSL 1/2: the interop variables WSL sets for every
// process, or a Microsoft kernel.
func DetectWSL(getenv func(string) string, readFile func(string) ([]byte, error)) bool {
	if getenv("WSL_DISTRO_NAME") != "" || getenv("WSL_INTEROP") != "" {
		return true
	}
	for _, f := range []string{"/proc/sys/kernel/osrelease", "/proc/version"} {
		if b, err := readFile(f); err == nil && strings.Contains(strings.ToLower(string(b)), "microsoft") {
			return true
		}
	}
	return false
}

func (o Opener) lookPath(name string) (string, error) {
	if o.LookPath != nil {
		return o.LookPath(name)
	}
	return exec.LookPath(name)
}

func (o Opener) output(ctx context.Context, argv []string) ([]byte, error) {
	if o.Output != nil {
		return o.Output(ctx, argv)
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.WaitDelay = time.Second
	return cmd.Output()
}

func (o Opener) run(ctx context.Context, argv []string) error {
	if o.Run != nil {
		return o.Run(ctx, argv)
	}
	// No pipes: a browser the opener starts may inherit them and outlive
	// it, which would make Wait block until the timeout.
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.WaitDelay = time.Second
	return cmd.Run()
}

func (o Opener) timeout() time.Duration {
	if o.Timeout > 0 {
		return o.Timeout
	}
	return OpenTimeout
}

// winPathRE matches what wslpath -w prints: a drive path (C:\...) or a
// UNC path (\\wsl.localhost\Distro\...).
var winPathRE = regexp.MustCompile(`^(?:[A-Za-z]:\\|\\\\[^\\\s]+\\)[^\x00-\x1f\x7f]*$`)

// Command returns the argv (never a shell line) that opens target, an
// absolute file path or an http://127.0.0.1 / localhost URL:
//   - WSL: wslview <target> when wslview is installed; otherwise
//     explorer.exe <windows path>, the path coming from wslpath -w (run
//     with the timeout; a URL is passed to explorer.exe as is);
//   - otherwise: xdg-open <target>.
//
// It returns ErrNoOpener when none of these is installed.
func (o Opener) Command(ctx context.Context, target string) ([]string, error) {
	isURL, err := checkTarget(target)
	if err != nil {
		return nil, err
	}
	if o.Override != "" {
		return []string{o.Override, target}, nil
	}
	if !o.WSL {
		p, err := o.lookPath("xdg-open")
		if err != nil {
			return nil, ErrNoOpener
		}
		return []string{p, target}, nil
	}
	if p, err := o.lookPath("wslview"); err == nil {
		return []string{p, target}, nil
	}
	explorer, err := o.lookPath("explorer.exe")
	if err != nil {
		return nil, ErrNoOpener
	}
	if isURL {
		return []string{explorer, target}, nil
	}
	wslpath, err := o.lookPath("wslpath")
	if err != nil {
		return nil, fmt.Errorf("reports: wslpath not found: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, o.timeout())
	defer cancel()
	out, err := o.output(ctx, []string{wslpath, "-w", target})
	if err != nil {
		return nil, fmt.Errorf("reports: wslpath -w: %w", err)
	}
	win := strings.TrimRight(string(out), "\r\n")
	if !winPathRE.MatchString(win) {
		return nil, fmt.Errorf("reports: wslpath -w printed an unexpected path %q", Clean(win))
	}
	return []string{explorer, win}, nil
}

// checkTarget accepts an absolute, NUL-free file path or a loopback http
// URL (so no target can be read as an option or reach another host).
func checkTarget(target string) (isURL bool, err error) {
	if strings.ContainsAny(target, "\x00\r\n") {
		return false, fmt.Errorf("reports: invalid open target %q", Clean(target))
	}
	if strings.HasPrefix(target, "http://") {
		u, err := url.Parse(target)
		if err != nil || u.User != nil || (u.Hostname() != listenHost && !strings.EqualFold(u.Hostname(), "localhost")) {
			return false, fmt.Errorf("reports: only http://%s URLs can be opened: %q", listenHost, Clean(target))
		}
		return true, nil
	}
	if !filepath.IsAbs(target) {
		return false, fmt.Errorf("reports: open target must be an absolute path: %q", Clean(target))
	}
	return false, nil
}

// Open runs the Command for target, bounded by the timeout. explorer.exe
// exits 1 even on success, so its exit status is ignored.
func (o Opener) Open(ctx context.Context, target string) error {
	_, err := o.OpenArgv(ctx, target)
	return err
}

// OpenArgv is Open that also returns the argv it ran (nil when no command
// could be chosen).
func (o Opener) OpenArgv(ctx context.Context, target string) ([]string, error) {
	argv, err := o.Command(ctx, target)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, o.timeout())
	defer cancel()
	err = o.run(ctx, argv)
	if ctx.Err() != nil {
		return argv, fmt.Errorf("reports: %s timed out after %s", filepath.Base(argv[0]), o.timeout())
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && filepath.Base(argv[0]) == "explorer.exe" {
		return argv, nil
	}
	if err != nil {
		return argv, fmt.Errorf("reports: %s: %w", filepath.Base(argv[0]), err)
	}
	return argv, nil
}
