package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/doctor"
	"github.com/ChahwanSong/adhoc/internal/envx"
	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/remote"
	"github.com/ChahwanSong/adhoc/internal/reports"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/tmux"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

const (
	daemonWait    = 5 * time.Second
	defaultWidth  = 200
	defaultHeight = 50
)

// passthroughOverrides are the ADHOC_* variables copied into the tmux
// server environment when set, so the daemon, sidebar, popups and hooks
// resolve the same paths and socket as the launcher.
var passthroughOverrides = []string{"ADHOC_HOME", "ADHOC_CLAUDE", "ADHOC_CLAUDE_HOME", "ADHOC_CONFIG", reports.EnvOpener,
	remote.EnvSSHConfig, remote.EnvHosts}

// launch implements `adhoc [--no-attach]` (spec §5.1).
func (a *app) launch(args []string) error {
	fs := flag.NewFlagSet("adhoc", flag.ContinueOnError)
	noAttach := fs.Bool("no-attach", false, "start the server and daemon but do not attach")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return usagef("unknown command %q", pos[0])
	}
	p, err := a.paths()
	if err != nil {
		return err
	}
	cfg := a.loadConfig(p)
	tm := tmux.New(p.Socket)
	ctx := context.Background()
	if _, err := tm.CheckVersion(ctx); err != nil {
		return err
	}
	// Fail now rather than after waiting for a daemon that cannot bind.
	if err := rpc.CheckSocketPath(p.CtlSocket); err != nil {
		return err
	}
	if err := p.Ensure(); err != nil {
		return err
	}
	exe, err := selfPath()
	if err != nil {
		return err
	}
	// A running server keeps the bindings of its last conf until they are
	// unbound: the new conf unbinds the keys that one recorded.
	running := tm.HasServer(ctx)
	var prevKeys []string
	if running {
		if out, err := tm.Run(ctx, "show-options", "-gqv", tmux.OptKeys); err == nil {
			prevKeys = strings.Fields(out)
		}
	}
	keyErrs, err := writeConf(p, cfg, exe, prevKeys)
	if err != nil {
		return err
	}
	for _, w := range configWarnings(cfg, keyErrs) {
		fmt.Fprintf(a.stderr, "adhoc: warning: %s\n", w)
	}

	tm.ConfigFile = p.TmuxConf
	tm.Env = serverEnv(a.environ(), cfg.Env.Passthrough, a.getenv, p.Socket)
	if err := exportPluginDirs(ctx, tm, a.installPlugin(p, exe, cfg.Env.Passthrough)); err != nil {
		fmt.Fprintf(a.stderr, "adhoc: warning: %s\n", cleanErrorText(err.Error()))
	}

	if tm.HasServer(ctx) && a.insideServer(ctx, tm) {
		// Running inside one of our own panes: nesting would be confusing.
		if *noAttach {
			fmt.Fprintln(a.stdout, p.Socket)
			return nil
		}
		return callAt(p, rpc.MethodUIFocus, rpc.FocusParams{Target: rpc.FocusSidebar}, nil)
	}
	// Several launchers can start at once (Windows Terminal reopening its
	// tabs after a reboot): one at a time checks and starts the server, so
	// the others find it with its daemon window.
	unlock := lockLaunch(filepath.Join(p.StateDir, "launch.lock"), launchLockWait)
	err = a.ensureServer(ctx, tm, exe)
	unlock()
	if err != nil {
		return err
	}
	if err := waitDaemon(p, daemonWait); err != nil {
		if *noAttach {
			return err
		}
		fmt.Fprintf(a.stderr, "adhoc: warning: %s; see %s\n", cleanErrorText(err.Error()), filepath.Join(p.LogDir, "daemon.log"))
	} else if running {
		// The re-sourced conf may carry a new ui.theme or [keys]: the
		// daemon re-reads them so its snapshots (the UIs' theme and key
		// hints) agree with tmux. An older daemon lacks the method.
		_ = callAt(p, rpc.MethodDaemonReload, nil, nil)
	}
	if msg := wslWarning(doctor.Env{Getenv: a.getenv}); msg != "" {
		fmt.Fprintln(a.stderr, msg)
	}
	if *noAttach {
		fmt.Fprintln(a.stdout, p.Socket)
		return nil
	}
	if a.getenv("TMUX") != "" {
		fmt.Fprintln(a.stderr, "adhoc: note: attaching inside another tmux session (TMUX unset for the adhoc client)")
	}
	return attach(p.Socket, a.environ())
}

// selfPath is the absolute path of the running binary, used for every
// command tmux runs (pane commands, bindings, hooks).
func selfPath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate adhoc binary: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return filepath.Abs(exe)
}

// writeConf renders tmux.conf into DataDir (atomically, a running server
// may source it), with the key bindings from cfg.Keys; prevKeys are the
// keys the running server's last conf bound (tmux.OptKeys), which it
// unbinds first. It returns the [keys] problems (skipped or shadowing
// entries) for the caller to report.
func writeConf(p paths.Paths, cfg config.Config, exe string, prevKeys []string) ([]error, error) {
	bindings, keyErrs := tmux.Bindings(cfg.Keys, exe)
	conf, err := tmux.RenderConf(tmux.ConfData{
		AdhocBin:     exe,
		SidebarWidth: cfg.UI.SidebarWidth,
		// A theme picked at runtime (palette) outlives relaunches, so
		// re-sourcing this conf on a running server keeps it.
		Colors:   theme.ByName(storedTheme(p, cfg)).TmuxColors(),
		Bindings: bindings,
		PrevKeys: prevKeys,
	})
	if err != nil {
		return keyErrs, err
	}
	tmp := p.TmuxConf + ".tmp"
	if err := os.WriteFile(tmp, []byte(conf), 0o644); err != nil {
		return keyErrs, err
	}
	return keyErrs, os.Rename(tmp, p.TmuxConf)
}

// configWarnings lists config problems that were skipped rather than
// fatal: entries Load ignored, [keys] problems and an unknown ui.theme
// (doctor.ConfigProblems; the daemon logs the same list).
func configWarnings(cfg config.Config, keyErrs []error) []string {
	return doctor.ConfigProblems(cfg, keyErrs)
}

// serverEnv is the complete environment of the tmux server: the spec §6.1
// allowlist plus the ADHOC_* overrides and ADHOC_SOCKET.
func serverEnv(parent, passthrough []string, getenv func(string) string, socket string) []string {
	env := envx.Build(parent, passthrough)
	set := func(k, v string) {
		for i, kv := range env {
			if strings.HasPrefix(kv, k+"=") {
				env[i] = k + "=" + v
				return
			}
		}
		env = append(env, k+"="+v)
	}
	for _, k := range passthroughOverrides {
		if v := getenv(k); v != "" {
			set(k, v)
		}
	}
	set("ADHOC_SOCKET", socket)
	return env
}

// insideServer reports whether $TMUX points at our server's socket.
func (a *app) insideServer(ctx context.Context, tm *tmux.Client) bool {
	cur := a.getenv("TMUX")
	if cur == "" {
		return false
	}
	sock, _, _ := strings.Cut(cur, ",")
	ours, err := tm.Run(ctx, "display-message", "-p", "#{socket_path}")
	if err != nil {
		return false
	}
	return filepath.Clean(sock) == filepath.Clean(ours)
}

// ensureServer starts the server (sidebar as the first pane) or, if it
// already runs, re-sources the conf and repairs the session and daemon
// window.
func (a *app) ensureServer(ctx context.Context, tm *tmux.Client, exe string) error {
	cwd, err := os.Getwd()
	if err != nil {
		cwd = a.getenv("HOME")
	}
	sidebarCmd := claude.ShellQuote([]string{exe, "sidebar"})
	if !tm.HasServer(ctx) {
		w, h := terminalSize()
		err := tm.StartServer(ctx, tmux.ServerOpts{
			Session: tmux.DefaultSession, Window: tmux.MainWindowName, Cwd: cwd,
			Command: sidebarCmd, Width: w, Height: h,
		})
		if err == nil {
			if err := tagSidebar(ctx, tm); err != nil {
				return err
			}
			return newDaemonWindow(ctx, tm, exe)
		}
		if !tm.HasServer(ctx) {
			return err
		}
		// Another launcher started the server first ("duplicate session"):
		// use it like any running server.
	}

	if _, err := tm.Run(ctx, "source-file", tm.ConfigFile); err != nil {
		fmt.Fprintf(a.stderr, "adhoc: warning: reload tmux.conf: %s\n", cleanErrorText(err.Error()))
	}
	if _, err := tm.Run(ctx, "has-session", "-t", "="+tmux.DefaultSession); err != nil {
		// The server survived without our session (exit-empty off).
		w, h := terminalSize()
		if _, err := tm.Run(ctx, "new-session", "-d", "-s", tmux.DefaultSession, "-n", tmux.MainWindowName,
			"-c", tmux.ArgLiteral(cwd), "-x", fmt.Sprint(w), "-y", fmt.Sprint(h), sidebarCmd); err != nil {
			return err
		}
		if err := tagSidebar(ctx, tm); err != nil {
			return err
		}
	}
	panes, err := tm.ListPanes(ctx)
	if err != nil {
		return err
	}
	for _, pn := range panes {
		if pn.Role == tmux.RoleDaemon || (pn.Role == "" && pn.SID == "" && pn.WindowName == tmux.DaemonWindowName) {
			if !pn.Dead {
				return nil
			}
			// Normally the pane-died hook respawns it; tmux 3.4 can miss
			// the SIGCHLD, so repair it here too.
			_, err := tm.Run(ctx, "respawn-pane", "-k", "-t", pn.ID, claude.ShellQuote([]string{exe, "daemon"}))
			return err
		}
	}
	return newDaemonWindow(ctx, tm, exe)
}

// launchLockWait is how long a launcher waits for another one to finish
// starting the server before it goes ahead anyway.
const launchLockWait = 20 * time.Second

// lockLaunch takes an exclusive flock on path, waiting at most wait, and
// returns its release. It is best effort: when the lock cannot be taken
// (an unwritable state dir, or a launcher stuck for longer than wait) the
// launcher proceeds unlocked, and ensureServer still copes with a server
// another launcher started meanwhile.
func lockLaunch(path string, wait time.Duration) (unlock func()) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return func() {}
	}
	deadline := time.Now().Add(wait)
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				f.Close()
			}
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) || time.Now().After(deadline) {
			f.Close()
			return func() {}
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// tagSidebar marks the first pane of the main window as the sidebar.
func tagSidebar(ctx context.Context, tm *tmux.Client) error {
	panes, err := tm.ListPanes(ctx)
	if err != nil {
		return err
	}
	for _, pn := range panes {
		if pn.WindowName == tmux.MainWindowName && pn.Role == "" && pn.SID == "" {
			return tm.SetPaneOption(ctx, pn.ID, tmux.OptRole, tmux.RoleSidebar)
		}
	}
	return errors.New("main window has no pane to use as the sidebar")
}

func newDaemonWindow(ctx context.Context, tm *tmux.Client, exe string) error {
	pane, _, err := tm.NewWindow(ctx, tmux.WindowOpts{
		Session: tmux.DefaultSession, Name: tmux.DaemonWindowName,
		Command: claude.ShellQuote([]string{exe, "daemon"}), Detached: true,
	})
	if err != nil {
		return fmt.Errorf("start daemon window: %w", err)
	}
	return tm.SetPaneOption(ctx, pane, tmux.OptRole, tmux.RoleDaemon)
}

func terminalSize() (int, int) {
	w, h, err := term.GetSize(int(os.Stdout.Fd()))
	if err != nil || w <= 0 || h <= 0 {
		return defaultWidth, defaultHeight
	}
	return w, h
}

// waitDaemon polls daemon.ping until it answers or timeout passes.
func waitDaemon(p paths.Paths, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for {
		c, err := rpc.Dial(p.CtlSocket, 500*time.Millisecond)
		if err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			err = c.Call(ctx, rpc.MethodPing, nil, nil)
			cancel()
			c.Close()
			if err == nil {
				return nil
			}
		}
		lastErr = err
		if time.Now().After(deadline) {
			return fmt.Errorf("daemon did not answer within %s: %w", timeout, lastErr)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// attach replaces the process with `tmux -L socket attach`. TMUX and
// TMUX_PANE are dropped so tmux agrees to nest inside another tmux.
func attach(socket string, environ []string) error {
	bin, err := exec.LookPath("tmux")
	if err != nil {
		return err
	}
	env := make([]string, 0, len(environ))
	for _, kv := range environ {
		if !strings.HasPrefix(kv, "TMUX=") && !strings.HasPrefix(kv, "TMUX_PANE=") {
			env = append(env, kv)
		}
	}
	argv := []string{"tmux", "-L", socket, "attach-session", "-t", "=" + tmux.DefaultSession}
	return syscall.Exec(bin, argv, env)
}

// wslWarning returns a one-line warning when running under WSL and no
// Windows-side .wslconfig sets [general] instanceIdleTimeout=-1 (WSL would
// otherwise shut the VM down, killing every session, ~15 s after the
// terminal closes). It is the quick check (doctor.QuickWSL, no Windows
// command); `adhoc doctor` does the full one.
func wslWarning(env doctor.Env) string {
	if isWSL, idleOff := doctor.QuickWSL(env); !isWSL || idleOff {
		return ""
	}
	return "adhoc: warning: WSL stops ~15 s after the last terminal closes, killing every session; run 'adhoc setup-wsl' (details: 'adhoc doctor')"
}
