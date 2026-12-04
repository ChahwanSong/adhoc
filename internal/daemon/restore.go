package daemon

// This file holds the restore reconciler (spec §6.7, plan v0.3 Task 2):
// after a reboot, a WSL shutdown or a tmux server death, every session the
// store still wants running has lost its process. At startup, after the
// layout is ensured and before the panes are observed, planRestore
// classifies each such session (claude.ClassifyReason) and applies the
// restore policy (claude.restore):
//
//   - active (default): interrupted sessions are relaunched with --resume
//     and the resume prompt; a never-prompted session whose last status was
//     working is relaunched with --session-id; the rest become Suspended
//     and start when first shown (show, M-j/M-k, M-1..9, Enter, M-r,
//     `adhoc resume`).
//   - all: every session is relaunched (interrupted ones with the prompt).
//   - none: every session becomes Suspended.
//
// A session the user (or limits.suspend_idle_after) suspended (v0.10,
// suspend.go: the kvSuspendedPrefix marker) stays Suspended under every
// policy, also as the last shown session, and on a live server too.
//
// Launches run in order (the last shown session first, then interrupted
// ones, then the rest in sidebar order), claude.stagger_restore_seconds
// apart, from restore, which Run starts once startup is done. A session
// whose cwd is gone becomes Exited "cwd missing"; the others go on.
//
// Restore never touches a session whose pane exists, and only runs on a
// tmux server no daemon has reconciled yet (tmux.OptRestored): a daemon
// respawned while the server lives launches nothing, not even for sessions
// whose window the user closed meanwhile (they stay Exited "not running").
// The status classified is the stored one, updated by hook events spooled
// while no daemon ran (foldSpool). It is
// idempotent across daemon crashes: a planned launch is recorded in the
// store (kvRestorePrefix, holding the restore kind) before the launch and
// cleared once the pane exists, so a daemon restarted mid-restore reuses the
// recorded kind instead of reclassifying a session whose stored status
// already says "restoring", and a window created by a daemon that died
// before tagging it with @adhoc_sid is adopted instead of launching claude
// a second time (adoptOrphan).

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/hook"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/screen"
	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/store"
	"github.com/ChahwanSong/adhoc/internal/tmux"
)

const (
	// kvLastShown holds the id of the session last put in the slot, which
	// a restore shows again.
	kvLastShown = "last_shown"
	// kvRestorePrefix + session id = the claude.RestoreKind of a planned
	// restore launch whose pane does not exist yet.
	kvRestorePrefix = "restoring/"
	// kvInterruptedPrefix + session id = "state\tdetail", the live status
	// (working or needs_input) a session had when its pane vanished or was
	// killed by a signal, which the stored Exited status overwrote. Restore
	// classifies with it; any launch clears it.
	kvInterruptedPrefix = "interrupted/"

	// detailCwdMissing marks a session whose working directory is gone.
	detailCwdMissing = "cwd missing"
	// detailQueued marks a session waiting for its restore launch.
	detailQueued = "queued"
	// detailRestoreFailed marks a session whose restore launch failed (the
	// error is in the event log and daemon.log).
	detailRestoreFailed = "restore failed"

	// eventKindRestore records restore decisions in the event log.
	eventKindRestore = "restore"
	// eventKindLaunch records every claude start after the first (restore,
	// first view of a suspended session, resume).
	eventKindLaunch = "launch"
)

// RestoreReport counts what one restore did: sessions relaunched with the
// resume prompt (Interrupted), with --resume and no prompt (Resumed), with
// --session-id (Fresh), left Suspended, and Failed (cwd missing, launch
// error; one line each in Errors).
type RestoreReport struct {
	Interrupted, Resumed, Suspended, Fresh, Failed int
	Errors                                         []string
}

func (r RestoreReport) String() string {
	return fmt.Sprintf("%d interrupted, %d resumed, %d fresh, %d suspended, %d failed",
		r.Interrupted, r.Resumed, r.Fresh, r.Suspended, r.Failed)
}

// restoreItem is one planned launch.
type restoreItem struct {
	s      *session
	kind   claude.RestoreKind
	prompt string
}

// launchMode is how ensureRunning started claude.
type launchMode int

const (
	notLaunched  launchMode = iota
	launchFresh             // --session-id
	launchResume            // --resume
	launchPrompt            // --resume with a positional prompt
	launchAttach            // claude attach <id> (a bg session, v0.9)
)

func (m launchMode) String() string {
	switch m {
	case launchAttach:
		return "attach"
	case launchFresh:
		return "--session-id"
	case launchResume:
		return "--resume"
	case launchPrompt:
		return "--resume with the resume prompt"
	}
	return "not launched"
}

// restoreState is the reconciler's state, guarded by d.mu.
type restoreState struct {
	planned bool
	plan    []restoreItem
	report  RestoreReport
	show    string // session to show once launched (the last shown one)
	running bool
	done    int
	total   int
}

// status returns the progress for daemon.restoreStatus.
func (r *restoreState) status() rpc.RestoreStatus {
	return rpc.RestoreStatus{Running: r.running, Done: r.done, Total: r.total}
}

// awaitingLaunch reports whether s has no process on purpose: Suspended, or
// queued for a restore launch. Such a session starts when shown.
func awaitingLaunch(s *session) bool {
	return s.info.State == status.Suspended || (s.queued && s.info.State == status.Restoring)
}

// planRestore classifies every session that should run but has no pane and
// applies the restore policy: Suspended, Exited "cwd missing", or queued
// for restore (State Restoring, Detail "queued"). It runs once, at startup
// before observe, so the stored status it classifies by has not been
// overwritten yet. Callers hold d.mu with d.panes fresh.
//
// The full reconcile only runs on a tmux server no daemon has reconciled
// yet (tmux.OptRestored unset: a reboot, a WSL shutdown, a server death).
// A daemon respawned on a live server only finishes the launches a
// previous daemon recorded (kvRestorePrefix); every other session without
// a pane had its window closed while the server lived and is left to
// observe, which marks it Exited "not running".
func (d *Daemon) planRestore(ctx context.Context) {
	if d.rs.planned {
		return
	}
	d.rs.planned = true
	live := map[string]bool{}
	for _, p := range d.panes {
		if p.SID != "" {
			live[p.SID] = true
		}
	}
	newServer := !d.serverReconciled(ctx)
	policy := d.cfg.Claude.Restore
	lastShown := d.lastShown
	var todo []*session
	keptSuspended := 0
	for _, s := range d.sessions {
		if s.rec.DesiredState != store.DesiredRunning {
			continue
		}
		if d.suspendMarked(ctx, s) {
			// Suspended on purpose (suspend.go): never launched by a
			// restore, whatever the policy; a pane a daemon left during
			// the suspend's wait goes.
			d.keepSuspended(ctx, s, live[s.rec.ID])
			keptSuspended++
			if newServer {
				// Counted and recorded like the other restore outcomes
				// (field demo recovery N3: it had no restore event).
				d.addEvent(ctx, s, time.Now(), eventKindRestore, "restore kept it suspended (z or suspend_idle_after); show it to resume")
			}
			continue
		}
		if live[s.rec.ID] || d.adoptOrphan(ctx, s) {
			// A pane exists (a daemon respawn, or a launch the previous
			// daemon made): never relaunch.
			d.deleteKV(ctx, kvRestorePrefix+s.rec.ID)
			continue
		}
		if !newServer && !d.restoreMarked(ctx, s) {
			continue
		}
		todo = append(todo, s)
	}
	var spooled []hook.Event
	var cwds []string
	if len(todo) > 0 {
		spooled = d.readSpool()
		for _, s := range todo {
			cwds = append(cwds, s.rec.Cwd)
		}
	}
	// One bounded, parallel stat of every cwd: a hung mount must not hang
	// the daemon (which holds d.mu) or the launcher waiting for it.
	dirs := statDirs(cwds, cwdStatTimeout)
	var first, interrupted, others []restoreItem
	for _, s := range todo {
		st, detail := d.restoreStatus(ctx, s, spooled)
		kind, reason, marked := d.classify(ctx, s, st, detail)
		cwd := dirs[s.rec.Cwd]
		before := snapshotOf(s)
		var item *restoreItem
		switch {
		case cwd == dirMissing:
			s.info = status.Info{State: status.Exited, Detail: detailCwdMissing, Unread: s.info.Unread,
				Since: time.Now(), LastMessage: s.info.LastMessage}
			d.rs.report.Failed++
			d.rs.report.Errors = append(d.rs.report.Errors,
				fmt.Sprintf("%s %q: directory %s no longer exists", short(s.rec.ID), s.rec.Name, s.rec.Cwd))
			d.deleteKV(ctx, kvRestorePrefix+s.rec.ID)
		case cwd == dirUnavailable:
			// Suspended below: it starts when shown, once the mount answers.
			d.log.Printf("restore: directory %s of session %s is not responding; leaving it suspended", s.rec.Cwd, short(s.rec.ID))
			if reason != "" {
				reason += "; "
			}
			reason += "directory not responding"
		case policy == config.RestoreNone:
		case s.rec.Kind == store.KindBG:
			// Attached to a Claude Code background session, which claude
			// itself keeps (or lost); it reattaches when shown.
		case kind == claude.RestoreInterrupted:
			item = &restoreItem{s: s, kind: kind, prompt: d.cfg.Claude.ResumePrompt}
		case marked, policy == config.RestoreAll, s.rec.ID == lastShown,
			kind == claude.RestoreFresh && st == status.Working:
			item = &restoreItem{s: s, kind: kind}
		}
		switch {
		case item != nil:
			// Recorded before anything is launched: a daemon restarted from
			// here on reuses the kind (see classify).
			if err := d.st.SetKV(ctx, kvRestorePrefix+s.rec.ID, string(kind)); err != nil {
				d.log.Printf("record restore of %s: %v", short(s.rec.ID), err)
			}
			if item.prompt != "" {
				// Kept until claude reports in (noteInterrupted): a failed or
				// cut-short launch keeps the resume prompt for the next
				// launch or restore.
				d.markResumePending(ctx, s)
			}
			s.info = status.Info{State: status.Restoring, Detail: detailQueued, Unread: s.info.Unread,
				Since: time.Now(), LastMessage: s.info.LastMessage}
			s.queued, s.pendingPrompt = true, item.prompt
			switch {
			case s.rec.ID == lastShown:
				first = append(first, *item)
			case kind == claude.RestoreInterrupted:
				interrupted = append(interrupted, *item)
			default:
				others = append(others, *item)
			}
		case cwd != dirMissing:
			// Suspended keeps Since: the sidebar keeps showing when the
			// session was last active.
			s.info = status.Info{State: status.Suspended, Unread: s.info.Unread,
				Since: s.info.Since, LastMessage: s.info.LastMessage}
			d.rs.report.Suspended++
			d.deleteKV(ctx, kvRestorePrefix+s.rec.ID)
		}
		s.missing, s.dead, s.proc = true, true, nil
		d.commit(ctx, s, before, sourceRestore)
		d.addEvent(ctx, s, time.Now(), eventKindRestore, restoreDetail(s, kind, reason))
	}
	d.rs.plan = append(append(first, interrupted...), others...)
	d.rs.total = len(d.rs.plan)
	d.rs.running = d.rs.total > 0
	if len(first) > 0 && policy != config.RestoreNone {
		d.rs.show = lastShown
	}
	if n := d.rs.total + d.rs.report.Suspended + d.rs.report.Failed + keptSuspended; n > 0 {
		d.log.Printf("restore (policy %s): %d to launch, %d suspended, %d kept suspended by the user, %d failed", policy,
			d.rs.total, d.rs.report.Suspended, keptSuspended, d.rs.report.Failed)
	}
	if newServer {
		// After the plan is committed: a daemon that died before this
		// line plans again, which is safe (launches are recorded).
		if err := d.tm.SetGlobalOption(ctx, tmux.OptRestored, time.Now().UTC().Format(time.RFC3339)); err != nil {
			d.log.Printf("mark the tmux server reconciled: %v", err)
		}
	}
}

// serverReconciled reports whether a daemon already planned the restore on
// this tmux server (tmux.OptRestored is set). When tmux cannot answer, the
// server is treated as new: the plan then behaves as before the marker
// existed, and launches stay recorded and idempotent. Callers hold d.mu.
func (d *Daemon) serverReconciled(ctx context.Context) bool {
	out, err := d.tm.Run(ctx, "show-options", "-gqv", tmux.OptRestored)
	if err != nil {
		d.log.Printf("read %s: %v", tmux.OptRestored, err)
		return false
	}
	return strings.TrimSpace(out) != ""
}

// restoreMarked reports whether a previous daemon recorded a restore launch
// of s that has not happened yet (kvRestorePrefix). Callers hold d.mu.
func (d *Daemon) restoreMarked(ctx context.Context, s *session) bool {
	_, err := d.st.GetKV(ctx, kvRestorePrefix+s.rec.ID)
	return err == nil
}

// restoreDetail is the event-log line of a restore decision.
func restoreDetail(s *session, kind claude.RestoreKind, reason string) string {
	what := string(s.info.State)
	switch {
	case s.info.State == status.Exited:
		what = s.info.Detail
	case s.queued && s.pendingPrompt != "":
		what = "relaunch with resume prompt"
	case s.queued:
		what = "relaunch"
	}
	why := string(kind)
	if reason != "" {
		why += ": " + reason
	}
	return what + " (" + why + ")"
}

// classify decides how s is restored, given the status restoreStatus
// derived for it. A launch recorded by a previous daemon (kvRestorePrefix;
// marked = true) wins: that daemon already decided to launch s, and the
// stored status now says "restoring" and no longer tells why. Otherwise
// claude.ClassifyReason judges the stored row with that status. Callers
// hold d.mu.
func (d *Daemon) classify(ctx context.Context, s *session, st status.State, detail string) (kind claude.RestoreKind, reason string, marked bool) {
	if v, err := d.st.GetKV(ctx, kvRestorePrefix+s.rec.ID); err == nil {
		switch k := claude.RestoreKind(v); k {
		case claude.RestoreInterrupted, claude.RestoreResumable, claude.RestoreFresh:
			return k, "restore resumed after a daemon restart", true
		}
	}
	rec := *s.rec
	rec.Status, rec.StatusDetail = string(st), detail
	kind, reason = claude.ClassifyReason(rec, d.p.ClaudeHome)
	return kind, reason, false
}

// restoreStatus is the status the restore classifies s by: its stored
// status, updated by the hook events spooled for it while no daemon ran
// (foldSpool), or else the live status kvInterruptedPrefix kept for it
// (effectiveStatus). Callers hold d.mu.
func (d *Daemon) restoreStatus(ctx context.Context, s *session, spooled []hook.Event) (status.State, string) {
	if info, ok := foldSpool(s, spooled); ok {
		return info.State, info.Detail
	}
	return d.effectiveStatus(ctx, s), d.effectiveDetail(ctx, s)
}

// readSpool returns the hook events `adhoc hook` spooled while no daemon
// answered, without draining them (drainSpool replays them after observe).
func (d *Daemon) readSpool() []hook.Event {
	if d.p.SpoolFile == "" {
		return nil
	}
	evs, err := hook.ReadSpool(d.p.SpoolFile)
	if err != nil {
		d.logOnce("read hook spool: %v", err)
		return nil
	}
	return evs
}

// foldSpool applies to s's stored status the spooled hook events of its own
// conversation (session_id = its claude session id) that are newer than its
// stored row, in TS order, and reports whether that changed the status. A
// turn that finished (Stop) or started (UserPromptSubmit) while no daemon
// ran is then classified by what really happened last. A SessionEnd with
// reason "other" (claude hung up by a reboot or kill-server) or "clear" is
// skipped: it says the process was cut off, which the stored status before
// it tells better.
func foldSpool(s *session, evs []hook.Event) (status.Info, bool) {
	if len(evs) == 0 || s.rec.ClaudeSessionID == "" {
		return status.Info{}, false
	}
	var mine []hook.Event
	for _, ev := range evs {
		if ev.SessionID != s.rec.ClaudeSessionID || !ev.Time().After(s.rec.UpdatedAt) {
			continue
		}
		if ev.Event == hook.SessionEnd && (ev.Reason == hook.ReasonOther || ev.Reason == hook.SourceClear) {
			continue
		}
		mine = append(mine, ev)
	}
	if len(mine) == 0 {
		return status.Info{}, false
	}
	info := status.ReplayHooks(s.info, mine, false)
	if info.State == s.info.State && info.Detail == s.info.Detail {
		return status.Info{}, false
	}
	return info, true
}

// effectiveStatus is s's stored status or, when that is not a status claude
// reported (Exited, or Restoring/Starting/Suspended: launched or planned
// but never heard from) and the session was working or waiting when it was
// cut off, that live status (kvInterruptedPrefix). Callers hold d.mu.
func (d *Daemon) effectiveStatus(ctx context.Context, s *session) status.State {
	st := status.State(s.rec.Status)
	if !unreported(st) {
		return st
	}
	if m, ok := d.interruptedMark(ctx, s); ok {
		return m.state
	}
	return st
}

func (d *Daemon) effectiveDetail(ctx context.Context, s *session) string {
	if !unreported(status.State(s.rec.Status)) {
		return s.rec.StatusDetail
	}
	if m, ok := d.interruptedMark(ctx, s); ok {
		return m.detail
	}
	return s.rec.StatusDetail
}

// unreported reports whether st is a status adhoc set itself rather than one
// claude reported: the session's process is gone, or was started (or is to
// be) and has not reported in.
func unreported(st status.State) bool {
	switch st {
	case status.Exited, status.Restoring, status.Starting, status.Suspended:
		return true
	}
	return false
}

// interruptedValue is a parsed kvInterruptedPrefix value:
// "state\tdetail[\tresume]". resume is set when a restore planned a launch
// with the resume prompt that claude has not acknowledged yet.
type interruptedValue struct {
	state  status.State
	detail string
	resume bool
}

const resumeFlag = "resume"

func (v interruptedValue) String() string {
	out := string(v.state) + "\t" + v.detail
	if v.resume {
		out += "\t" + resumeFlag
	}
	return out
}

// interruptedMark reads s's kvInterruptedPrefix entry. Callers hold d.mu.
func (d *Daemon) interruptedMark(ctx context.Context, s *session) (interruptedValue, bool) {
	v, err := d.st.GetKV(ctx, kvInterruptedPrefix+s.rec.ID)
	if err != nil {
		return interruptedValue{}, false
	}
	parts := strings.Split(v, "\t")
	m := interruptedValue{state: status.State(parts[0])}
	if len(parts) > 1 {
		m.detail = parts[1]
	}
	m.resume = len(parts) > 2 && parts[2] == resumeFlag
	return m, true
}

// markResumePending records that s is to be launched with the resume
// prompt (kvInterruptedPrefix, state working, resume flag). Until claude
// reports in after a launch, a restore classifies s as interrupted again and
// a manual launch (resume, M-r, show) passes the resume prompt. Callers hold
// d.mu.
func (d *Daemon) markResumePending(ctx context.Context, s *session) {
	m := interruptedValue{state: status.Working, resume: true}
	if err := d.st.SetKV(ctx, kvInterruptedPrefix+s.rec.ID, m.String()); err != nil {
		d.logOnce("record pending resume prompt: %v", err)
	}
}

// resumePending reports whether s still owes claude the resume prompt (see
// markResumePending). Callers hold d.mu.
func (d *Daemon) resumePending(ctx context.Context, s *session) bool {
	m, ok := d.interruptedMark(ctx, s)
	return ok && m.resume
}

// noteInterrupted keeps kvInterruptedPrefix up to date on a status change:
// it remembers the live status a session had when a signal killed it or
// claude ended on a signal (see interruptedExit), and forgets it once claude
// reports in after a launch (the interrupted turn is being continued, or
// the user has the session in front of them). Callers hold d.mu.
func (d *Daemon) noteInterrupted(ctx context.Context, s *session, prev, next status.Info) {
	if (prev.State == status.Starting || prev.State == status.Restoring) && reportedIn(next) {
		d.deleteKV(ctx, kvInterruptedPrefix+s.rec.ID)
		return
	}
	if prev.State != status.Working && prev.State != status.NeedsInput {
		return
	}
	if next.State != status.Exited || !interruptedExit(next.Detail) {
		return
	}
	m := interruptedValue{state: prev.State, detail: prev.Detail}
	if err := d.st.SetKV(ctx, kvInterruptedPrefix+s.rec.ID, m.String()); err != nil {
		d.logOnce("record interrupted status: %v", err)
	}
}

// reportedIn reports whether a session that was starting has heard from
// claude: any status claude itself produces. The trust dialog does not
// count; it shows before claude has started anything and may end it.
func reportedIn(next status.Info) bool {
	switch next.State {
	case status.Idle, status.Working, status.Done, status.Error:
		return true
	case status.NeedsInput:
		return next.Detail != screen.KindTrust
	}
	return false
}

// interruptedExit reports whether an Exited detail means claude was cut
// off rather than told to stop: a signal killed it, or its SessionEnd hook
// says it ended on a signal (reason "other": tmux kill-server and a reboot
// hang claude up, and that hook can reach the daemon before the pane is
// seen gone). /exit and logout are deliberate, and so is a window the user
// closed while the server lived (detail "not running"): a reboot after that
// does not auto-prompt the session.
func interruptedExit(detail string) bool {
	return strings.HasPrefix(detail, "signal ") || detail == hook.ReasonOther
}

// adoptOrphan tags an untagged pane in s's home window (named "s-<short
// id>"), left by a daemon that died between creating the window and setting
// @adhoc_sid, so restore does not launch a second claude for s. Callers
// hold d.mu.
func (d *Daemon) adoptOrphan(ctx context.Context, s *session) bool {
	for i, p := range d.panes {
		if p.WindowName != "s-"+short(s.rec.ID) || p.WindowID == d.lay.mainW || p.SID != "" || p.Role != "" {
			continue
		}
		if err := d.tm.SetPaneOption(ctx, p.ID, tmux.OptSID, s.rec.ID); err != nil {
			d.log.Printf("adopt pane %s of session %s: %v", p.ID, short(s.rec.ID), err)
			return false
		}
		d.panes[i].SID = s.rec.ID
		d.log.Printf("session %s: adopted untagged pane %s of an interrupted launch", short(s.rec.ID), p.ID)
		if _, err := d.st.GetKV(ctx, kvRestorePrefix+s.rec.ID); err == nil && !p.Dead {
			before := snapshotOf(s)
			s.info = status.Info{State: status.Restoring, Unread: s.info.Unread, Since: time.Now(),
				LastMessage: s.info.LastMessage}
			s.missing, s.dead = false, false
			d.commit(ctx, s, before, sourceRestore)
		}
		return true
	}
	return false
}

// restore launches the sessions planRestore queued at startup, stagger
// apart, and shows the last shown session once its pane exists (unless the
// user has shown another meanwhile). Sessions the user showed (and so
// launched) before their turn, killed, or whose pane appeared are skipped.
// It returns what the whole restore did; the error is ctx's when it was
// cut short.
func (d *Daemon) restore(ctx context.Context) (RestoreReport, error) {
	d.mu.Lock()
	plan := d.rs.plan
	d.rs.plan = nil
	d.mu.Unlock()

	// The claudes a quit stopped may still be shutting down (adhoc quit
	// and an immediate adhoc): wait for them all at once, SIGTERM those
	// that linger, before the first launch.
	d.awaitQuitExits(ctx)
	if ctx.Err() != nil {
		return d.restoreReport(), ctx.Err()
	}

	stagger := time.Duration(d.cfg.Claude.StaggerRestoreSeconds * float64(time.Second))
	var last time.Time // previous launch
	for _, it := range plan {
		if !last.IsZero() && stagger > 0 {
			select {
			case <-ctx.Done():
				return d.restoreReport(), ctx.Err()
			case <-time.After(time.Until(last.Add(stagger))):
			}
		}
		d.mu.Lock()
		if !d.ready || d.closed || ctx.Err() != nil {
			d.mu.Unlock()
			return d.restoreReport(), ctx.Err()
		}
		if d.restoreOne(ctx, it) {
			last = time.Now()
		}
		d.rs.done++
		d.rs.running = d.rs.done < d.rs.total
		d.publishLocked(ctx)
		d.mu.Unlock()
	}
	rep := d.restoreReport()
	if len(plan) > 0 {
		d.log.Printf("restore done: %s", rep)
		for _, e := range rep.Errors {
			d.log.Printf("restore: %s", e)
		}
	}
	return rep, nil
}

func (d *Daemon) restoreReport() RestoreReport {
	d.mu.Lock()
	defer d.mu.Unlock()
	r := d.rs.report
	r.Errors = append([]string(nil), r.Errors...)
	return r
}

// restoreOne launches one queued session and reports whether claude was
// started. Callers hold d.mu.
func (d *Daemon) restoreOne(ctx context.Context, it restoreItem) bool {
	s := it.s
	if !slices.Contains(d.sessions, s) || !s.queued {
		return false // killed, or already started by a show
	}
	if err := d.refresh(ctx); err != nil {
		d.logOnce("restore refresh: %v", err)
	}
	for _, p := range d.panes {
		if p.SID == s.rec.ID {
			// A pane appeared (adopted by hand, or a second daemon): the
			// live-pane rule wins over the plan.
			s.queued, s.pendingPrompt = false, ""
			d.deleteKV(ctx, kvRestorePrefix+s.rec.ID)
			return false
		}
	}
	mode, err := d.ensureRunning(ctx, s, it.prompt)
	var busy *busyError
	switch {
	case errors.As(err, &busy):
		// Left suspended: it starts when shown, once that claude is gone.
		// An interrupted turn keeps its resume prompt (markResumePending).
		before := snapshotOf(s)
		s.queued, s.pendingPrompt = false, ""
		s.info = status.Info{State: status.Suspended, Unread: s.info.Unread, Since: s.info.Since, LastMessage: s.info.LastMessage}
		d.commit(ctx, s, before, sourceRestore)
		d.rs.report.Suspended++
		d.addEvent(ctx, s, time.Now(), eventKindRestore, "left suspended: "+err.Error())
		d.log.Printf("restore: session %s left suspended: %v", short(s.rec.ID), err)
		d.deleteKV(ctx, kvRestorePrefix+s.rec.ID)
		return false
	case err != nil:
		d.rs.report.Failed++
		d.rs.report.Errors = append(d.rs.report.Errors, fmt.Sprintf("%s %q: %v", short(s.rec.ID), s.rec.Name, err))
		if s.info.State == status.Restoring {
			before := snapshotOf(s)
			s.queued, s.pendingPrompt = false, ""
			s.info = status.Info{State: status.Exited, Detail: detailRestoreFailed, Unread: s.info.Unread,
				Since: time.Now(), LastMessage: s.info.LastMessage}
			d.commit(ctx, s, before, sourceRestore)
		}
		d.addEvent(ctx, s, time.Now(), eventKindRestore, "launch failed: "+err.Error())
		d.deleteKV(ctx, kvRestorePrefix+s.rec.ID)
		return false
	case mode == notLaunched:
		return false
	}
	switch mode {
	case launchPrompt:
		d.rs.report.Interrupted++
	case launchResume:
		d.rs.report.Resumed++
	default:
		d.rs.report.Fresh++
	}
	if d.rs.show == s.rec.ID {
		d.rs.show = ""
		if d.lay.slot == d.lay.placeholder && !d.gridActive() {
			if err := d.show(ctx, s); err != nil {
				d.log.Printf("show restored session %s: %v", short(s.rec.ID), err)
			}
		}
	}
	return true
}

// ensureRunning starts claude for s when it has no live process: in a new
// home window when its pane is gone (a suspended or queued session, or one
// whose window was closed), in place (respawn-pane -k, keeping the pane id
// and @adhoc_sid) when the pane is dead. prompt is passed as claude's
// positional prompt when the conversation is resumed; "" uses the resume
// prompt a queued restore planned, or the configured resume prompt when a
// restore planned one that claude never acknowledged (the restore launch
// failed, or claude exited before reporting in; see markResumePending). It
// reports how claude was started (notLaunched for a running session, which
// is left alone). A session whose cwd is gone becomes Exited "cwd missing";
// one whose cwd does not answer (a hung mount) is left as it is. Callers
// hold d.mu.
func (d *Daemon) ensureRunning(ctx context.Context, s *session, prompt string) (launchMode, error) {
	if !s.missing && !s.dead {
		return notLaunched, nil
	}
	if err := d.checkClaude(); err != nil {
		return notLaunched, err
	}
	switch statDir(s.rec.Cwd) {
	case dirMissing:
		before := snapshotOf(s)
		s.queued, s.pendingPrompt = false, ""
		s.info = status.Info{State: status.Exited, Detail: detailCwdMissing, Unread: s.info.Unread,
			Since: time.Now(), LastMessage: s.info.LastMessage}
		d.commit(ctx, s, before, sourceRestore)
		return notLaunched, fmt.Errorf("directory %s of session %q no longer exists", s.rec.Cwd, s.rec.Name)
	case dirUnavailable:
		return notLaunched, fmt.Errorf("directory %s of session %q is not responding (a hung mount?); try again later", s.rec.Cwd, s.rec.Name)
	}
	if s.rec.Kind != store.KindBG {
		// Another claude still running on the conversation (one adhoc
		// stopped that is still shutting down, or one started by hand)
		// refuses the launch: two claudes must never write one
		// conversation. A bg session attaches to the background claude
		// that holds it on purpose.
		procs := d.claudeHolders(s.rec.ClaudeSessionID)
		d.persistDying(ctx)
		if len(procs) > 0 {
			return notLaunched, &busyError{pid: procs[0].pid, uuid: s.rec.ClaudeSessionID}
		}
	}
	if prompt == "" {
		prompt = s.pendingPrompt
	}
	if prompt == "" && d.resumePending(ctx, s) {
		prompt = d.cfg.Claude.ResumePrompt
	}
	restoring := awaitingLaunch(s)
	before := snapshotOf(s)
	argv, mode, err := d.launchArgv(s, prompt)
	if err != nil {
		return notLaunched, err
	}
	if s.missing {
		if err := d.launchWindow(ctx, s, argv); err != nil {
			return notLaunched, err
		}
	} else {
		args := []string{"respawn-pane", "-k", "-t", s.rec.PaneID, "-c", tmux.ArgLiteral(s.rec.Cwd)}
		args = append(args, envArgs(d.launchEnv(s))...)
		args = append(args, claude.ShellQuote(argv))
		if _, err := d.tm.Run(ctx, args...); err != nil {
			return notLaunched, fmt.Errorf("respawn session: %w", err)
		}
		s.dead = false
		delete(d.nudged, s.rec.PaneID)
	}
	// The pane exists: a restarted daemon finds it and launches nothing.
	// kvInterruptedPrefix stays until claude reports in (noteInterrupted).
	d.deleteKV(ctx, kvRestorePrefix+s.rec.ID)
	if before.info.State == status.Suspended && before.info.Detail == detailSuspended {
		// Resumed from a suspend (suspend.go): no longer kept suspended.
		d.deleteKV(ctx, kvSuspendedPrefix+s.rec.ID)
	}
	d.closeWindow(ctx, s, whyRelaunched)
	s.rec.LaunchCount++
	s.rec.DesiredState = store.DesiredRunning
	s.rec.ClaudePID = 0
	s.proc = nil
	s.queued, s.pendingPrompt = false, ""
	// A restored session stays Restoring until claude reports in (a hook
	// or its sessions json).
	state := status.Starting
	if restoring {
		state = status.Restoring
	}
	s.info = status.Info{State: state, Since: time.Now(), Unread: s.info.Unread, LastMessage: s.info.LastMessage}
	if snapshotOf(s).storedEqual(before) {
		d.save(ctx, s) // commit would not: LaunchCount and DesiredState are not in the snapshot
	}
	d.commit(ctx, s, before, sourceRestore)
	d.log.Printf("session %s launched (launch %d, %s)", short(s.rec.ID), s.rec.LaunchCount, mode)
	d.addEvent(ctx, s, time.Now(), eventKindLaunch, fmt.Sprintf("launch %d (%s)", s.rec.LaunchCount, mode))
	return mode, nil
}

// recordShown remembers s as the last shown session (kvLastShown) for a
// later restore. Callers hold d.mu.
func (d *Daemon) recordShown(ctx context.Context, s *session) {
	if d.lastShown == s.rec.ID {
		return
	}
	if err := d.st.SetKV(ctx, kvLastShown, s.rec.ID); err != nil {
		d.logOnce("record last shown session: %v", err)
		return
	}
	d.lastShown = s.rec.ID
}

// loadLastShown reads kvLastShown. Callers hold d.mu.
func (d *Daemon) loadLastShown(ctx context.Context) {
	v, err := d.st.GetKV(ctx, kvLastShown)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		d.log.Printf("load last shown session: %v", err)
	}
	d.lastShown = v
}

func (d *Daemon) deleteKV(ctx context.Context, k string) {
	if err := d.st.DeleteKV(ctx, k); err != nil {
		d.logOnce("delete %s: %v", k, err)
	}
}

// cwdStatTimeout bounds a stat of a session's working directory: one on a
// hung network or drvfs mount blocks in the kernel, and the daemon must not
// hang with d.mu held.
const cwdStatTimeout = 2 * time.Second

// dirState is the outcome of a bounded directory stat.
type dirState int

const (
	dirOK dirState = iota
	dirMissing
	dirUnavailable // the stat did not answer within the timeout
)

// statFn is os.Stat; tests replace it to simulate a hung mount.
var statFn = os.Stat

// statDir stats one directory within cwdStatTimeout.
func statDir(path string) dirState {
	return statDirs([]string{path}, cwdStatTimeout)[path]
}

// statDirs stats every distinct path in parallel and waits at most timeout
// for all of them; a path whose stat has not answered by then is
// dirUnavailable (its goroutine finishes, or stays blocked, on its own).
func statDirs(paths []string, timeout time.Duration) map[string]dirState {
	out := make(map[string]dirState, len(paths))
	if len(paths) == 0 {
		return out
	}
	type result struct {
		path  string
		state dirState
	}
	ch := make(chan result, len(paths))
	stat := statFn
	pending := 0
	for _, p := range paths {
		if _, dup := out[p]; dup {
			continue
		}
		out[p] = dirUnavailable
		pending++
		go func() {
			st := dirMissing
			if fi, err := stat(p); err == nil && fi.IsDir() {
				st = dirOK
			}
			ch <- result{p, st}
		}()
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for ; pending > 0; pending-- {
		select {
		case r := <-ch:
			out[r.path] = r.state
		case <-timer.C:
			return out
		}
	}
	return out
}
