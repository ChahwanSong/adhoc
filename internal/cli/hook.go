package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/hook"
	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/plugin"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/tmux"
)

// daemonRespawnGap throttles respawning a daemon that keeps dying right
// after start (e.g. a broken database), so the hook cannot spin.
const daemonRespawnGap = 5 * time.Second

// cmdHookTmux handles `hook-tmux died <pane> <status> <signal>` from the
// pane-died hook. The daemon handles session and sidebar/placeholder
// panes; when the dead pane is the daemon itself nobody answers, so the
// hook respawns it here.
func (a *app) cmdHookTmux(args []string) error {
	if len(args) != 4 || args[0] != "died" {
		return usagef("hook-tmux: want died <pane> <status> <signal>")
	}
	pane := args[1]
	if !strings.HasPrefix(pane, "%") {
		return usagef("hook-tmux: %q is not a pane id", pane)
	}
	st, sig := atoiOr0(args[2]), atoiOr0(args[3])
	p, err := a.paths()
	if err != nil {
		return err
	}
	ev := rpc.TmuxEventParams{Kind: "died", Pane: pane, Status: st, Signal: sig}
	callErr := callAt(p, rpc.MethodTmuxEvent, ev, nil)
	if callErr == nil {
		return nil
	}
	respawned, err := respawnDaemonPane(p, pane)
	if err != nil {
		return errors.Join(callErr, err)
	}
	if !respawned {
		return callErr
	}
	return nil
}

// atoiOr0 parses a hook number; tmux leaves status or signal empty
// depending on how the pane died.
func atoiOr0(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0
	}
	return n
}

// respawnDaemonPane restarts pane with `<adhoc> daemon` if it is a dead
// daemon-role pane. It reports whether it respawned.
func respawnDaemonPane(p paths.Paths, pane string) (bool, error) {
	tm := tmux.New(p.Socket)
	ctx, cancel := context.WithTimeout(context.Background(), 2*daemonRespawnGap)
	defer cancel()
	out, err := tm.Run(ctx, "display-message", "-p", "-t", pane, "#{@adhoc_role}|#{pane_dead}|#{window_name}")
	if err != nil {
		return false, err
	}
	f := strings.Split(out, "|")
	if len(f) != 3 || f[1] != "1" {
		return false, nil
	}
	if f[0] != tmux.RoleDaemon && !(f[0] == "" && f[2] == tmux.DaemonWindowName) {
		return false, nil
	}
	stamp := filepath.Join(p.RuntimeDir, "daemon-respawn")
	if fi, err := os.Stat(stamp); err == nil {
		if wait := daemonRespawnGap - time.Since(fi.ModTime()); wait > 0 {
			time.Sleep(wait)
		}
	}
	if err := os.WriteFile(stamp, nil, 0o600); err == nil {
		now := time.Now()
		_ = os.Chtimes(stamp, now, now)
	}
	exe, err := selfPath()
	if err != nil {
		return false, err
	}
	if _, err := tm.Run(ctx, "respawn-pane", "-k", "-t", pane, claude.ShellQuote([]string{exe, "daemon"})); err != nil {
		return false, fmt.Errorf("respawn daemon pane %s: %w", pane, err)
	}
	return true, nil
}

// cmdHook handles `hook <Event>`, run by claude for every hook the
// embedded plugin registers. It must stay cheap: no SQLite, no config
// (the remote guard reads its hosts cache), and it never fails (hook.Run always returns 0). A terminal stdin (someone
// typing the command by hand) is treated as an empty payload instead of
// blocking.
func (a *app) cmdHook(args []string) error {
	stdin := a.stdin
	if a.interactive {
		stdin = strings.NewReader("")
	}
	if code := hook.Run(args, stdin, a.stdout, a.getenv); code != 0 {
		return exitError(code)
	}
	return nil
}

// installPlugin installs the embedded claude plugin for exe and returns the
// value for CLAUDE_CODE_PLUGIN_DIRS: the plugin directory, followed by any
// directories the user passed through themselves. It returns "" (with a
// warning) when the install fails; sessions then run without hooks and
// status falls back to the sessions json and screen sources.
func (a *app) installPlugin(p paths.Paths, exe string, passthrough []string) string {
	dir, err := plugin.Install(p.DataDir, exe, a.version)
	if err != nil {
		fmt.Fprintf(a.stderr, "adhoc: warning: install claude plugin: %v (status hooks disabled)\n", err)
		return ""
	}
	if strings.Contains(dir, ":") {
		fmt.Fprintf(a.stderr, "adhoc: warning: plugin dir %q contains ':' and cannot be listed in %s (status hooks disabled)\n", dir, plugin.EnvPluginDirs)
		return ""
	}
	dirs := []string{dir}
	if slices.Contains(passthrough, plugin.EnvPluginDirs) {
		for _, d := range strings.Split(a.getenv(plugin.EnvPluginDirs), ":") {
			if d != "" && d != dir {
				dirs = append(dirs, d)
			}
		}
	}
	return strings.Join(dirs, ":")
}

// exportPluginDirs puts CLAUDE_CODE_PLUGIN_DIRS=dirs into the environment
// a new server starts with and, when the server already runs, into its
// global environment, so every session spawned from now on loads the
// plugin. set-environment does not format-expand its value.
func exportPluginDirs(ctx context.Context, tm *tmux.Client, dirs string) error {
	if dirs == "" {
		return nil
	}
	kv := plugin.EnvPluginDirs + "=" + dirs
	replaced := false
	for i, e := range tm.Env {
		if strings.HasPrefix(e, plugin.EnvPluginDirs+"=") {
			tm.Env[i], replaced = kv, true
		}
	}
	if !replaced {
		tm.Env = append(tm.Env, kv)
	}
	if !tm.HasServer(ctx) {
		return nil
	}
	if _, err := tm.Run(ctx, "set-environment", "-g", plugin.EnvPluginDirs, dirs); err != nil {
		return fmt.Errorf("export %s: %w", plugin.EnvPluginDirs, err)
	}
	return nil
}
