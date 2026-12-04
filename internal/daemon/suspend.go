package daemon

// This file holds the idle-session suspend (v0.10, D5): a session that is
// idle (or done) and not on screen can have its claude process stopped to
// free memory (every claude takes several hundred MB). It reuses the
// Suspended state of the restore reconciler (restore.go): a session with no
// process on purpose, started again when shown, with --resume and no
// resume prompt (a suspend is not an interruption).
//
// session.suspend (the sidebar's z, the palette, `adhoc suspend`) suspends
// chosen sessions or every eligible one; [limits] suspend_idle_after has
// the status loop do it for sessions idle that long (autoSuspend, at most
// once per suspendCheckInterval).
//
// A suspend never looks like a crash: the session is marked suspending
// first, so the death of its process (pane-died, a dead pane, a late
// SessionEnd hook) is not applied, notified or recorded as an
// interruption. The KV marker kvSuspendedPrefix is written before the
// signal, so a daemon that dies mid-suspend, a daemon restart and a reboot
// all keep the session Suspended (planRestore) instead of relaunching it.
// Only the claude pid the session's sessions json names is signalled, and
// only while its /proc start time still matches; the wait for it to exit
// runs without d.mu, then the pane is killed.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/store"
)

const (
	// kvSuspendedPrefix + session id = the RFC 3339 time a suspend began.
	// Written before the process is signalled and deleted when the
	// session is launched again; while it exists neither a daemon restart
	// nor a reboot launches the session.
	kvSuspendedPrefix = "suspended/"

	// detailSuspended marks a session the user (or suspend_idle_after)
	// suspended, as opposed to one a restore left suspended (no detail).
	detailSuspended = status.DetailSuspended
	// detailSuspending marks a session whose process is being stopped.
	detailSuspending = "suspending"

	// suspendWait bounds the wait for the signalled claude to exit before
	// its pane is killed (SIGHUP to whatever is left).
	suspendWait = 5 * time.Second
	// suspendPoll is how often that wait checks the process.
	suspendPoll = 100 * time.Millisecond
	// suspendCheckInterval spaces the suspend_idle_after checks.
	suspendCheckInterval = time.Minute

	// eventKindSuspend records suspends in the event log.
	eventKindSuspend = "suspend"
	// sourceSuspend is the commit source of suspend's status changes; the
	// suspend event says what happened, so commit records no status event.
	sourceSuspend = "suspend"

	// suspendByUser is the event-log reason of a manual suspend.
	suspendByUser = "by the user"
)

// procRunning reports whether pid is the process started at procStart
// (claude.ProcStartMatches: the pid was not reused) and has not exited: a
// zombie waiting to be reaped counts as gone. It is Daemon.procAlive's
// default.
func procRunning(pid int, procStart string) bool {
	if !claude.ProcStartMatches(pid, procStart) {
		return false
	}
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return false
	}
	f := strings.Fields(string(b[i+1:]))
	return len(f) > 0 && f[0] != "Z" && f[0] != "X"
}

// suspendRPC handles session.suspend. Callers hold d.mu (locked).
func (d *Daemon) suspendRPC(ctx context.Context, p rpc.SuspendParams) (rpc.SuspendResult, error) {
	var res rpc.SuspendResult
	switch {
	case p.Idle && len(p.IDs) > 0:
		return res, errors.New("give session names or idle, not both")
	case !p.Idle && len(p.IDs) == 0:
		return res, errors.New("no session to suspend")
	}
	now := d.now()
	refuse := func(s *session, id, reason, short string) {
		r := rpc.SuspendRefusal{ID: id, Reason: reason, Short: short}
		if s != nil {
			r.ID, r.Name = s.rec.ID, s.rec.Name
		}
		res.Refused = append(res.Refused, r)
	}
	try := func(s *session) {
		if err := d.suspend(ctx, s, suspendByUser); err != nil {
			refuse(s, "", err.Error(), "")
			return
		}
		res.Suspended = append(res.Suspended, s.rec.Name)
	}
	if p.Idle {
		for _, s := range slices.Clone(d.sessions) {
			if ok, _ := d.suspendable(s, now, 0); ok {
				try(s)
			}
		}
		return res, nil
	}
	seen := map[*session]bool{}
	for _, id := range p.IDs {
		s, err := d.resolve(id)
		if err != nil {
			refuse(nil, id, err.Error(), "")
			continue
		}
		if seen[s] {
			continue
		}
		seen[s] = true
		if s.suspending || s.info.State == status.Suspended {
			res.Already = append(res.Already, s.rec.Name)
			continue
		}
		if why, short := d.suspendCheck(s, now, 0); why != "" {
			refuse(s, "", why, short)
			continue
		}
		try(s)
	}
	return res, nil
}

// suspendable reports whether s can be suspended at now, and why not: it
// must run (a live pane), be idle or done for at least idleFor (0 for a
// manual suspend), be off screen (neither shown nor tiled in the grid),
// have no running subagent and not be attached to a Claude background
// session. Background work (Working, detail background), a permission or
// question prompt (NeedsInput), a launch (Starting, Restoring) and an
// exited session are refused. Callers hold d.mu.
func (d *Daemon) suspendable(s *session, now time.Time, idleFor time.Duration) (bool, string) {
	why, _ := d.suspendCheck(s, now, idleFor)
	return why == "", why
}

// suspendCheck is suspendable's reason ("" when s can be suspended) and
// its short form without the session's name, which fits the sidebar's
// footer.
func (d *Daemon) suspendCheck(s *session, now time.Time, idleFor time.Duration) (why, short string) {
	name := s.rec.Name
	switch {
	case s.suspending || s.info.State == status.Suspended:
		return fmt.Sprintf("session %q is already suspended", name), "already suspended"
	case s.rec.Kind == store.KindBG:
		return fmt.Sprintf("session %q is attached to a Claude background session; kill it instead", name), "background session: kill it"
	case s.missing || s.dead:
		return fmt.Sprintf("session %q is not running", name), "not running"
	case d.isShown(s):
		return fmt.Sprintf("session %q is shown; show another session first", name), "shown: switch away first"
	case d.onScreen(s):
		return fmt.Sprintf("session %q is in the grid; leave the grid first", name), "in the grid: leave it first"
	case s.info.State != status.Idle && s.info.State != status.Done:
		verb := "is " + stateWord(s.info.State)
		if s.info.State == status.NeedsInput {
			verb = "needs input" // not "is needs input"
		}
		return fmt.Sprintf("session %q %s; only an idle or done session can be suspended", name, verb),
			stateWord(s.info.State) + ": idle/done only"
	case len(s.info.Subagents) > 0:
		return fmt.Sprintf("session %q has running subagents", name), "has running subagents"
	case idleFor > 0 && now.Sub(d.idleSince(s)) < idleFor:
		return fmt.Sprintf("session %q has been idle off screen for less than %s", name, idleText(idleFor)),
			"idle under " + idleText(idleFor)
	}
	return "", ""
}

// idleSince is when s became idle off screen: its last state change, or
// when it left the slot or the grid if that was later (reading a session
// for an hour does not make it idle for an hour once the user looks
// away). It is never before the daemon started (d.runSince): the last
// time on screen lives only in memory, so right after a restart-daemon, a
// respawn or a self-update a session the user was reading seconds earlier
// would otherwise count as idle off screen since its last state change.
func (d *Daemon) idleSince(s *session) time.Time {
	t := s.info.Since
	if s.lastOnScreen.After(t) {
		t = s.lastOnScreen
	}
	if d.runSince.After(t) {
		t = d.runSince
	}
	return t
}

// noteOnScreen records now as the last time each session on screen was
// seen there (session.lastOnScreen). Callers hold d.mu (tick).
func (d *Daemon) noteOnScreen(now time.Time) {
	for _, s := range d.sessions {
		if d.onScreen(s) {
			s.lastOnScreen = now
		}
	}
}

// stateWord is a state as the sidebar and palette say it ("needs input").
func stateWord(st status.State) string {
	if st == "" {
		return "unknown"
	}
	return strings.ReplaceAll(string(st), "_", " ")
}

// idleText renders an idle duration in whole minutes ("45m", "2h5m").
func idleText(d time.Duration) string {
	m := int(d / time.Minute)
	if m < 60 {
		return fmt.Sprintf("%dm", m)
	}
	if m%60 == 0 {
		return fmt.Sprintf("%dh", m/60)
	}
	return fmt.Sprintf("%dh%dm", m/60, m%60)
}

// suspend stops s's claude: it records the suspend (kvSuspendedPrefix),
// marks s suspending (so the process's death is no exit), sends SIGTERM to
// the tracked claude pid when its start time still matches, and leaves the
// wait (at most suspendWait) and the kill of the pane to a goroutine that
// runs without d.mu. why is the event-log reason ("by the user", "idle
// 45m"). The caller checked suspendable. Callers hold d.mu.
func (d *Daemon) suspend(ctx context.Context, s *session, why string) error {
	if err := d.st.SetKV(ctx, kvSuspendedPrefix+s.rec.ID, d.now().UTC().Format(time.RFC3339)); err != nil {
		return fmt.Errorf("record the suspend of session %q: %w", s.rec.Name, err)
	}
	d.closeWindow(ctx, s, whySuspended)
	before := snapshotOf(s)
	s.suspending = true
	s.queued, s.pendingPrompt = false, ""
	s.info.Detail = detailSuspending
	// A suspended session resumes without the resume prompt.
	d.deleteKV(ctx, kvInterruptedPrefix+s.rec.ID)
	d.commit(ctx, s, before, sourceSuspend)

	pid, start := 0, ""
	if s.proc != nil && d.procAlive(s.proc.PID, s.proc.ProcStart) {
		pid, start = s.proc.PID, s.proc.ProcStart
		if err := d.signal(pid, syscall.SIGTERM); err != nil {
			d.log.Printf("suspend %s: signal claude pid %d: %v", short(s.rec.ID), pid, err)
			pid = 0 // nothing to wait for: the pane is killed at once
		}
	}
	d.log.Printf("session %s %q suspending (%s, claude pid %d)", short(s.rec.ID), s.rec.Name, why, pid)
	runCtx := d.runCtx
	if runCtx == nil {
		runCtx = context.Background()
	}
	launch := s.rec.LaunchCount
	d.suspendWG.Go(func() {
		d.awaitExit(runCtx, pid, start)
		d.finishSuspend(runCtx, s, launch, why)
	})
	return nil
}

// awaitExit waits until the process pid (started at start) is gone, at
// most suspendWait, polling every suspendPoll. It runs without d.mu.
func (d *Daemon) awaitExit(ctx context.Context, pid int, start string) {
	if pid <= 0 {
		return
	}
	deadline := d.after(suspendWait)
	for d.procAlive(pid, start) {
		select {
		case <-ctx.Done():
			return
		case <-deadline:
			return
		case <-d.after(suspendPoll):
		}
	}
}

// finishSuspend kills s's pane (its home window closes with it: an off
// screen session's pane is alone there) and stores s Suspended. A session
// killed, relaunched or no longer suspending meanwhile is left alone, and
// so is everything when the daemon is stopping: the next daemon finishes
// the suspend from the KV marker (planRestore).
func (d *Daemon) finishSuspend(ctx context.Context, s *session, launch int, why string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || !d.ready || ctx.Err() != nil || !slices.Contains(d.sessions, s) || !s.suspending || s.rec.LaunchCount != launch {
		return
	}
	if err := d.refresh(ctx); err != nil {
		d.logOnce("suspend refresh: %v", err)
	}
	d.killSessionPanes(ctx, s)
	d.settleSuspended(ctx, s, why)
	d.publishLocked(ctx)
}

// killSessionPanes kills every pane carrying s's @adhoc_sid (one, unless a
// daemon died mid-launch) and re-lists the panes. Callers hold d.mu.
func (d *Daemon) killSessionPanes(ctx context.Context, s *session) {
	var cmds [][]string
	for _, p := range d.panes {
		if p.SID == s.rec.ID {
			cmds = append(cmds, []string{"kill-pane", "-t", p.ID})
		}
	}
	if len(cmds) == 0 {
		return
	}
	if _, err := d.tm.Batch(ctx, cmds...); err != nil {
		d.log.Printf("suspend %s: kill pane: %v", short(s.rec.ID), err)
	}
	if panes, err := d.queryPanes(ctx); err != nil {
		d.logOnce("list panes: %v", err)
	} else {
		d.panes = panes
	}
}

// settleSuspended stores s Suspended (detailSuspended) without a pane;
// Unread, Since and the last message are kept. why, when set, goes to the
// event log. Callers hold d.mu.
func (d *Daemon) settleSuspended(ctx context.Context, s *session, why string) {
	before := snapshotOf(s)
	s.suspending = false
	s.missing, s.dead, s.proc = true, true, nil
	s.queued, s.pendingPrompt = false, ""
	s.rec.PaneID, s.rec.WindowID, s.rec.ClaudePID = "", "", 0
	s.info = status.Info{State: status.Suspended, Detail: detailSuspended, Unread: s.info.Unread,
		Since: s.info.Since, LastMessage: s.info.LastMessage}
	d.commit(ctx, s, before, sourceSuspend)
	if why != "" {
		d.addEvent(ctx, s, d.now(), eventKindSuspend, "suspended ("+why+")")
		d.log.Printf("session %s %q suspended (%s)", short(s.rec.ID), s.rec.Name, why)
	}
}

// suspendMarked reports whether s carries the suspend marker. Only a
// session stored Suspended or suspending can (the marker is deleted when
// it launches), so others cost no store read. Callers hold d.mu.
func (d *Daemon) suspendMarked(ctx context.Context, s *session) bool {
	if s.info.State != status.Suspended && s.info.Detail != detailSuspending {
		return false
	}
	_, err := d.st.GetKV(ctx, kvSuspendedPrefix+s.rec.ID)
	return err == nil
}

// keepSuspended is planRestore's case for a suspended session: it is never
// launched, under every restore policy, also as the last shown session. A
// pane still carrying it (a daemon that died during the suspend's wait) is
// killed. Callers hold d.mu.
func (d *Daemon) keepSuspended(ctx context.Context, s *session, hasPane bool) {
	d.deleteKV(ctx, kvRestorePrefix+s.rec.ID)
	why := ""
	if hasPane {
		d.killSessionPanes(ctx, s)
		why = "finished after a daemon restart"
	}
	d.settleSuspended(ctx, s, why)
}

// autoSuspend suspends every session idle off screen for at least
// [limits] suspend_idle_after (0 = off), at most once per
// suspendCheckInterval of d.now. Every call (each tick) first records
// which sessions are on screen. Callers hold d.mu (tick).
func (d *Daemon) autoSuspend(ctx context.Context) {
	now := d.now()
	d.noteOnScreen(now)
	after := d.cfg.Limits.SuspendIdleAfter
	if after <= 0 {
		return
	}
	if !d.lastIdleCheck.IsZero() && now.Sub(d.lastIdleCheck) < suspendCheckInterval {
		return
	}
	d.lastIdleCheck = now
	for _, s := range slices.Clone(d.sessions) {
		if ok, _ := d.suspendable(s, now, after); !ok {
			continue
		}
		if err := d.suspend(ctx, s, "idle "+idleText(now.Sub(d.idleSince(s)))); err != nil {
			d.logOnce("auto-suspend: %v", err)
		}
	}
}
