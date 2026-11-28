package cli

import (
	"bufio"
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
	"github.com/ChahwanSong/adhoc/internal/envx"
	"github.com/ChahwanSong/adhoc/internal/paths"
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
var passthroughOverrides = []string{"ADHOC_HOME", "ADHOC_CLAUDE", "ADHOC_CLAUDE_HOME", "ADHOC_CONFIG"}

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
	if err := writeConf(p, cfg, exe); err != nil {
		return err
	}

	tm.ConfigFile = p.TmuxConf
	tm.Env = serverEnv(a.environ(), cfg.Env.Passthrough, a.getenv, p.Socket)
	if err := exportPluginDirs(ctx, tm, a.installPlugin(p, exe, cfg.Env.Passthrough)); err != nil {
		fmt.Fprintf(a.stderr, "adhoc: warning: %v\n", err)
	}

	if tm.HasServer(ctx) && a.insideServer(ctx, tm) {
		// Running inside one of our own panes: nesting would be confusing.
		if *noAttach {
			fmt.Fprintln(a.stdout, p.Socket)
			return nil
		}
		return callAt(p, rpc.MethodUIFocus, rpc.FocusParams{Target: rpc.FocusSidebar}, nil)
	}
	if err := a.ensureServer(ctx, tm, exe); err != nil {
		return err
	}
	if err := waitDaemon(p, daemonWait); err != nil {
		if *noAttach {
			return err
		}
		fmt.Fprintf(a.stderr, "adhoc: warning: %v; see %s\n", err, filepath.Join(p.LogDir, "daemon.log"))
	}
	if msg := wslWarning(a.getenv); msg != "" {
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
// may source it).
func writeConf(p paths.Paths, cfg config.Config, exe string) error {
	conf, err := tmux.RenderConf(tmux.ConfData{
		AdhocBin:     exe,
		SidebarWidth: cfg.UI.SidebarWidth,
		Colors:       theme.ByName(cfg.UI.Theme).TmuxColors(),
		Bindings:     tmux.DefaultBindings(exe),
	})
	if err != nil {
		return err
	}
	tmp := p.TmuxConf + ".tmp"
	if err := os.WriteFile(tmp, []byte(conf), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p.TmuxConf)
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
		if err := tm.StartServer(ctx, tmux.ServerOpts{
			Session: tmux.DefaultSession, Window: tmux.MainWindowName, Cwd: cwd,
			Command: sidebarCmd, Width: w, Height: h,
		}); err != nil {
			return err
		}
		if err := tagSidebar(ctx, tm); err != nil {
			return err
		}
		return newDaemonWindow(ctx, tm, exe)
	}

	if _, err := tm.Run(ctx, "source-file", tm.ConfigFile); err != nil {
		fmt.Fprintf(a.stderr, "adhoc: warning: reload tmux.conf: %v\n", err)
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
// Windows-side .wslconfig sets instanceIdleTimeout=-1 (WSL would otherwise
// shut the VM down, killing every session, once the terminal closes).
// It is best effort; `adhoc doctor` (v0.3) does the full check.
func wslWarning(getenv func(string) string) string {
	if getenv("WSL_DISTRO_NAME") == "" {
		return ""
	}
	files, _ := filepath.Glob("/mnt/c/Users/*/.wslconfig")
	for _, f := range files {
		if hasIdleTimeoutOff(f) {
			return ""
		}
	}
	return "adhoc: warning: WSL may stop when the terminal closes; add '[general] instanceIdleTimeout=-1' to %UserProfile%\\.wslconfig and run 'wsl --shutdown' once"
}

func hasIdleTimeoutOff(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line, _, _ := strings.Cut(sc.Text(), "#")
		k, v, ok := strings.Cut(line, "=")
		if ok && strings.EqualFold(strings.TrimSpace(k), "instanceIdleTimeout") && strings.TrimSpace(v) == "-1" {
			return true
		}
	}
	return false
}
