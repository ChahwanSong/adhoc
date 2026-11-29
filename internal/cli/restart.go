package cli

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/tmux"
)

// restartWait bounds how long `adhoc restart-daemon` waits for the new
// daemon to answer (tests shorten it).
var restartWait = 15 * time.Second

// restartExe is the binary the daemon window restarts with (tests
// replace it).
var restartExe = selfPath

// cmdRestartDaemon implements `adhoc restart-daemon`: it restarts the
// daemon in its hidden tmux window (respawn-pane -k, with this binary),
// so it reads the configuration ([notify], [reports], …) and, after
// self-update, runs the new version. Sessions keep running: they live in
// their own panes, and the new daemon maps them again.
func (a *app) cmdRestartDaemon(args []string) error {
	if err := noArgs("restart-daemon", args); err != nil {
		return err
	}
	p, err := a.paths()
	if err != nil {
		return err
	}
	exe, err := restartExe()
	if err != nil {
		return err
	}
	tm := tmux.New(p.Socket)
	ctx := context.Background()
	if !tm.HasServer(ctx) {
		return errors.New("adhoc is not running (start it with 'adhoc')")
	}
	panes, err := tm.ListPanes(ctx)
	if err != nil {
		return err
	}
	target := ""
	for _, pn := range panes {
		if pn.Role == tmux.RoleDaemon || (pn.Role == "" && pn.SID == "" && pn.WindowName == tmux.DaemonWindowName) {
			target = pn.ID
			break
		}
	}
	if target == "" {
		return errors.New("no daemon window in the adhoc tmux server; run 'adhoc' to repair it")
	}
	// The old daemon may still answer for a moment after respawn-pane
	// (it closes its listener only once it handled the signal), so
	// success is a ping from a different process.
	oldPID := 0
	var old rpc.PingResult
	if err := callAtTimeout(p, rpc.MethodPing, nil, &old, 2*time.Second); err == nil {
		oldPID = old.PID
	}
	if _, err := tm.Run(ctx, "respawn-pane", "-k", "-t", target, claude.ShellQuote([]string{exe, "daemon"})); err != nil {
		return fmt.Errorf("restart the daemon: %w", err)
	}
	deadline := time.Now().Add(restartWait)
	for {
		var ping rpc.PingResult
		if err := callAt(p, rpc.MethodPing, nil, &ping); err == nil && (oldPID == 0 || ping.PID != oldPID) {
			fmt.Fprintln(a.stdout, "daemon restarted; sessions keep running")
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the daemon was restarted but the new one does not answer after %s (see 'adhoc doctor')", restartWait)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
