package daemon

// This file holds daemon.quit (v0.10.5): Ctrl+D in the sidebar or the
// placeholder (after a confirmation), `adhoc quit` and the palette stop
// adhoc entirely. The sessions are stopped the way a reboot stops them,
// not the way kill does: the daemon stops recording first (ready is
// cleared, so the status loop, hook ingestion and RPC handlers leave the
// store alone and the hook events of the dying claudes go to the spool),
// answers, and then kills the tmux server with every claude in it. The
// store still wants each session running, so the next `adhoc` restores
// them with the restore policy (restore.go: interrupted turns resume with
// the resume prompt, the others start when shown) and their conversations
// are kept.

import (
	"context"
	"time"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/status"
)

const (
	// quitDelay lets the daemon.quit answer reach the caller before the
	// tmux server (and with it this daemon's pane) goes.
	quitDelay = 150 * time.Millisecond
	// quitTimeout bounds the kill-server call.
	quitTimeout = 5 * time.Second
	// quitTermWait is how long a claude that outlived the quit's SIGHUP
	// by suspendWait gets after SIGTERM before a launch is refused.
	quitTermWait = 2 * time.Second
)

// running reports whether s has a claude process the quit stops.
func running(s *session) bool {
	return !s.dead && !s.missing && s.info.State != status.Suspended
}

// quit is daemon.quit. Callers hold d.mu (locked).
func (d *Daemon) quit(ctx context.Context) (rpc.QuitResult, error) {
	n := 0
	var procs []rpc.ProcRef
	for _, s := range d.sessions {
		if !running(s) {
			continue
		}
		n++
		// kill-server only sends SIGHUP: claude may take a while to exit
		// (its SessionEnd hooks). The processes are recorded (kvDying) so
		// the next daemon's restore waits for them before opening the
		// same conversation, and returned so `adhoc quit` can wait.
		d.rememberDying(s)
		for _, r := range d.dying[s.rec.ClaudeSessionID] {
			procs = append(procs, rpc.ProcRef{PID: r.pid, Start: r.start, Exe: r.exe})
		}
	}
	d.persistDying(ctx)
	d.closeAllWindows(ctx, whyQuit, true)
	d.quitting.Store(true)
	// From here on nothing is recorded: locked() and the status loop
	// check ready, ingestLoop spools what arrives.
	d.ready = false
	d.flushEvents(ctx)
	d.log.Printf("quit requested: stopping the tmux server and %d running sessions (restored by the next adhoc)", n)
	stop := d.stop
	go func() {
		time.Sleep(quitDelay)
		kctx, cancel := context.WithTimeout(context.Background(), quitTimeout)
		defer cancel()
		if _, err := d.tm.Run(kctx, "kill-server"); err != nil && d.tm.HasServer(kctx) {
			d.log.Printf("quit: kill-server: %v", err)
		}
		if stop != nil {
			stop(nil)
		}
	}()
	return rpc.QuitResult{Running: n, Procs: procs}, nil
}
