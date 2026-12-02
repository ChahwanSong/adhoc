package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"
	"syscall"
	"time"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/tmux"
	"github.com/ChahwanSong/adhoc/internal/ui/form"
)

// quitWait bounds how long `adhoc quit` waits for the tmux server to go
// (tests shorten it).
var quitWait = 10 * time.Second

// oldDaemonWait bounds how long `adhoc quit` waits for a daemon without
// daemon.quit to stop after daemon.shutdown (tests shorten it).
var oldDaemonWait = 5 * time.Second

// quitProcWait bounds how long `adhoc quit` waits for the stopped claudes
// to exit before it sends them SIGTERM; quitTermWait how long after
// (tests shorten them).
var (
	quitProcWait = 10 * time.Second
	quitTermWait = 2 * time.Second
)

// quitCallTimeout bounds daemon.quit: a daemon that does not answer in
// time (busy, or wedged) is stopped like an old one.
var quitCallTimeout = 8 * time.Second

// cmdQuit implements `adhoc quit [--yes]` (v0.10.5): it stops adhoc
// entirely, every session included, the way a reboot does (daemon.quit),
// so the next `adhoc` restores the sessions with their conversations. It
// asks first on a terminal and refuses without --yes otherwise. Ctrl+D in
// the sidebar or the placeholder and the palette run `adhoc quit --yes`
// after their own confirmation (with --hold in a popup: on a failure it
// waits for Enter so the error stays readable). Run there, inside the
// tmux server it stops, it dies with the server before waitClaudes: the
// next daemon's startup restore waits for those claudes instead
// (awaitQuitExits in package daemon).
func (a *app) cmdQuit(args []string) error {
	fs := flag.NewFlagSet("quit", flag.ContinueOnError)
	yes := fs.Bool("yes", false, "do not ask for confirmation")
	fs.BoolVar(yes, "y", false, "do not ask for confirmation")
	hold := fs.Bool("hold", false, "on a failure, wait for Enter (in a popup)")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return usagef("quit takes no arguments")
	}
	if !*yes && !a.interactive {
		return usagef("quit: refusing without --yes (stdin is not a terminal)")
	}
	err = a.quit(*yes)
	if err != nil && *hold {
		var ee exitError
		if !errors.As(err, &ee) {
			fmt.Fprintf(a.stdout, "adhoc quit: %s\nPress Enter to close.", oneLine(err.Error()))
			a.readLine()
		}
	}
	return err
}

// quit is cmdQuit after the flags.
func (a *app) quit(yes bool) error {
	p, err := a.paths()
	if err != nil {
		return err
	}
	tm := tmux.New(p.Socket)
	ctx := context.Background()
	if !tm.HasServer(ctx) {
		return errors.New("adhoc is not running")
	}
	var snap rpc.Snapshot
	snapErr := callAt(p, rpc.MethodStateGet, nil, &snap)
	n, listed := form.QuitUnknown, -1
	if snapErr == nil {
		n, listed = form.RunningSessions(snap), len(snap.Sessions)
	}
	if !yes {
		if snapErr != nil {
			fmt.Fprintf(a.stdout, "The daemon does not answer (%s).\n", oneLine(snapErr.Error()))
		}
		fmt.Fprintf(a.stdout, "%s\n%s [y/N] ", form.QuitQuestion(n), form.QuitDetails(n))
		if ans := strings.ToLower(strings.TrimSpace(a.readLine())); ans != "y" && ans != "yes" {
			return exitError(1)
		}
	}
	var res rpc.QuitResult
	if err := callAtTimeout(p, rpc.MethodDaemonQuit, nil, &res, quitCallTimeout); err != nil && tm.HasServer(ctx) {
		// No daemon answers in time, it is older than daemon.quit, or
		// it could not stop (a server already gone means it did, and
		// the answer was lost): the user confirmed, so stop it first (it
		// must not record the sessions as exited) and kill the server
		// here. A daemon.quit still queued in a busy daemon finds it
		// stopped and does nothing.
		if !strings.Contains(err.Error(), fmt.Sprintf("unknown method %q", rpc.MethodDaemonQuit)) {
			fmt.Fprintf(a.stderr, "adhoc quit: the daemon did not stop adhoc (%s); stopping it here\n", oneLine(err.Error()))
		}
		if err := stopOldDaemon(ctx, p, tm); err != nil {
			return err
		}
	}
	if !waitServerGone(ctx, tm, quitWait) {
		// The daemon could not kill it (or is wedged): do it here.
		if _, err := tm.Run(ctx, "kill-server"); err != nil && tm.HasServer(ctx) {
			return fmt.Errorf("stop the tmux server: %w", err)
		}
		if !waitServerGone(ctx, tm, quitWait) {
			return errors.New("the adhoc tmux server is still running")
		}
	}
	if left := waitClaudes(res.Procs); len(left) > 0 {
		// The next adhoc waits for them too before it resumes their
		// conversations (the daemon recorded them).
		fmt.Fprintf(a.stderr, "adhoc quit: claude pid %v still shutting down after SIGTERM\n", left)
	}
	fmt.Fprintln(a.stdout, form.QuitDone(listed))
	return nil
}

// waitClaudes waits for the claude processes daemon.quit stopped to exit:
// kill-server only sent SIGHUP, and claude may take a while (its
// SessionEnd hooks). Those alive after quitProcWait get SIGTERM and
// quitTermWait more, but only while they still run the executable the
// daemon recorded (claude.SameProgram). It returns the pids still alive.
func waitClaudes(procs []rpc.ProcRef) []int {
	alive := func() []rpc.ProcRef {
		var out []rpc.ProcRef
		for _, p := range procs {
			if claude.ProcRunning(p.PID, p.Start) {
				out = append(out, p)
			}
		}
		return out
	}
	wait := func(d time.Duration) []rpc.ProcRef {
		deadline := time.Now().Add(d)
		for {
			left := alive()
			if len(left) == 0 || time.Now().After(deadline) {
				return left
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	left := wait(quitProcWait)
	if len(left) == 0 {
		return nil
	}
	for _, p := range left {
		if claude.SameProgram(p.PID, p.Start, p.Exe) {
			_ = syscall.Kill(p.PID, syscall.SIGTERM)
		}
	}
	var pids []int
	for _, p := range wait(quitTermWait) {
		pids = append(pids, p.PID)
	}
	return pids
}

// stopOldDaemon stops a daemon that has no daemon.quit (or does not
// answer) before the server is killed: without the pane-died hook nothing
// respawns it, and once it is gone it records nothing.
func stopOldDaemon(ctx context.Context, p paths.Paths, tm *tmux.Client) error {
	if _, err := tm.Run(ctx, "set-hook", "-gu", "pane-died"); err != nil {
		return fmt.Errorf("quit: %w", err)
	}
	if err := callAtTimeout(p, rpc.MethodDaemonShutdown, nil, nil, 2*time.Second); err != nil {
		return nil // nothing answers: nothing records either
	}
	deadline := time.Now().Add(oldDaemonWait)
	for time.Now().Before(deadline) {
		if err := callAtTimeout(p, rpc.MethodPing, nil, nil, 500*time.Millisecond); err != nil {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil
}

// waitServerGone waits up to d for the tmux server to exit.
func waitServerGone(ctx context.Context, tm *tmux.Client, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for {
		if !tm.HasServer(ctx) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
}
