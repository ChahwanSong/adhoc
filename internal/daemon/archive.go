package daemon

// This file holds the v0.10.5 removal and restore of sessions: the
// removal of every ended session in one pass (session.killEnded), the
// list of killed sessions (session.archived) and their restore
// (session.restore), which un-archives the same store row and starts
// claude --resume with no prompt, and the bound on archived rows
// (store.MaxArchivedSessions). Claude's transcripts are never deleted.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/store"
	"github.com/ChahwanSong/adhoc/internal/tmux"
	"github.com/ChahwanSong/adhoc/internal/usage"
)

const (
	// eventKindKill records a kill in the session's event log (the row
	// is archived, its events stay until it is pruned).
	eventKindKill = "kill"
	// flashNameCells caps the session name in the kill message.
	flashNameCells = 24
	// kvKilledRepoPrefix + session id holds the main repository of a
	// killed worktree session's worktree, read at the kill, so a restore
	// refused for a removed worktree can say where to recreate it.
	kvKilledRepoPrefix = "killed-repo/"
)

// ArchivedView.Problem values.
const (
	problemCwdMissing     = "cwd missing"
	problemWorktreeGone   = "worktree missing"
	problemCwdUnavailable = "cwd not responding"
	problemNoTranscript   = "no transcript"
	problemStillRunning   = "claude still running"
	problemOpenAs         = "open as "
)

// procRef names one process: its pid and its start time (field 22 of
// /proc/<pid>/stat), so a reused pid is not taken for it.
type procRef struct {
	pid   int
	start string
}

// pidStart reads the start time of process pid ("" when it is gone).
func pidStart(pid int) string {
	if pid <= 0 {
		return ""
	}
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return ""
	}
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return ""
	}
	f := strings.Fields(string(b[i+1:]))
	if len(f) <= 19 {
		return ""
	}
	return f[19]
}

// rememberDying records the processes of s's claude before its pane is
// killed (the sessions json's pid, the pid its SessionStart hook gave,
// the pane's process): kill-pane only sends SIGHUP, and claude may take a
// while to exit (its SessionEnd hooks). restore waits for them. Callers
// hold d.mu.
func (d *Daemon) rememberDying(s *session) {
	uuid := s.rec.ClaudeSessionID
	if uuid == "" {
		return
	}
	var refs []procRef
	add := func(pid int, start string) {
		if pid <= 0 {
			return
		}
		if start == "" {
			start = pidStart(pid)
		}
		if start == "" {
			return
		}
		for _, r := range refs {
			if r.pid == pid {
				return
			}
		}
		refs = append(refs, procRef{pid, start})
	}
	if s.proc != nil {
		add(s.proc.PID, s.proc.ProcStart)
	}
	add(s.rec.ClaudePID, "")
	if !s.missing {
		if p, ok := paneByID(d.panes, s.rec.PaneID); ok && !p.Dead {
			add(p.PID, "")
		}
	}
	if len(refs) == 0 {
		return
	}
	if d.dying == nil {
		d.dying = map[string][]procRef{}
	}
	d.dying[uuid] = refs
}

// claudeHolders returns the live processes holding conversation uuid:
// those of a killed session still shutting down (d.dying, pruned of the
// ones gone) and any claude whose sessions json names uuid (one started
// outside adhoc with claude --resume, or a killed one adhoc never saw the
// pid of). Callers hold d.mu.
func (d *Daemon) claudeHolders(uuid string) []procRef {
	if uuid == "" {
		return nil
	}
	var out []procRef
	for _, r := range d.dying[uuid] {
		if d.procAlive(r.pid, r.start) {
			out = append(out, r)
		}
	}
	if len(out) == 0 {
		delete(d.dying, uuid)
	} else {
		d.dying[uuid] = append([]procRef(nil), out...)
	}
	procs, _ := claude.ReadSessionsDir(d.sessionsDir())
	for _, ps := range procs {
		if ps.SessionID != uuid || !d.procAlive(ps.PID, ps.ProcStart) {
			continue
		}
		dup := false
		for _, r := range out {
			dup = dup || r.pid == ps.PID
		}
		if !dup {
			out = append(out, procRef{ps.PID, ps.ProcStart})
		}
	}
	return out
}

// awaitArchivedExit is the first step of session.restore, without d.mu:
// when the killed session ref names still has a claude running on its
// conversation (the kill's SIGHUP was just sent), it waits for those
// processes to exit, at most suspendWait. restoreArchived checks again
// and refuses if one is still there.
func (d *Daemon) awaitArchivedExit(ctx context.Context, ref string) {
	d.mu.Lock()
	if !d.ready {
		d.mu.Unlock()
		return
	}
	var refs []procRef
	if rec, err := d.resolveArchived(ctx, ref); err == nil && !d.conversationOpen(rec.ClaudeSessionID) {
		refs = d.claudeHolders(rec.ClaudeSessionID)
	}
	d.mu.Unlock()
	if len(refs) == 0 {
		return
	}
	deadline := d.after(suspendWait)
	for {
		alive := false
		for _, r := range refs {
			alive = alive || d.procAlive(r.pid, r.start)
		}
		if !alive {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-deadline:
			return
		case <-d.after(suspendPoll):
		}
	}
}

// forgetExited drops the d.dying entries whose processes have all exited
// (a kill that was never restored), so the map stays small. Callers hold
// d.mu.
func (d *Daemon) forgetExited() {
	for uuid, refs := range d.dying {
		alive := false
		for _, r := range refs {
			alive = alive || d.procAlive(r.pid, r.start)
		}
		if !alive {
			delete(d.dying, uuid)
		}
	}
}

// conversationOpen reports whether a live session uses claude session
// uuid. Callers hold d.mu.
func (d *Daemon) conversationOpen(uuid string) bool {
	for _, s := range d.sessions {
		if s.rec.ClaudeSessionID == uuid {
			return true
		}
	}
	return false
}

// ended reports whether s's claude has ended without being stopped on
// purpose: Exited (a crash, a failed start, /exit, a closed window, a
// missing cwd), not suspended, not being suspended and not queued for a
// launch. session.killEnded removes only such sessions. Callers hold d.mu.
func ended(s *session) bool {
	return s.info.State == status.Exited && !s.suspending && !s.queued
}

// endedWord says what a session that is not ended is now ("suspended",
// "starting", "being suspended", "queued").
func endedWord(s *session) string {
	switch {
	case s.suspending:
		return "being suspended"
	case s.queued:
		return "queued"
	}
	return stateWord(s.info.State)
}

// killEnded is session.killEnded: it kills each session of p.IDs that is
// still ended (re-checked here, under d.mu, against the state the user
// confirmed), never removing a worktree. The neighbour shown in place of
// a removed session is never one being removed. Callers hold d.mu.
func (d *Daemon) killEnded(ctx context.Context, p rpc.KillEndedParams) (rpc.KillEndedResult, error) {
	var res rpc.KillEndedResult
	if len(p.IDs) == 0 {
		return res, errors.New("no session to remove")
	}
	var todo []*session
	picked := map[*session]bool{}
	for _, id := range p.IDs {
		s, err := d.resolve(id)
		if err != nil {
			res.Skipped = append(res.Skipped, rpc.KillSkip{ID: strings.TrimSpace(id), Reason: err.Error()})
			continue
		}
		if picked[s] {
			continue
		}
		if !ended(s) {
			res.Skipped = append(res.Skipped, rpc.KillSkip{ID: s.rec.ID, Name: s.rec.Name,
				Reason: fmt.Sprintf("%s is no longer ended (%s)", s.rec.Name, endedWord(s))})
			continue
		}
		picked[s] = true
		todo = append(todo, s)
	}
	for _, s := range todo {
		kr, err := d.killSession(ctx, s, picked, false)
		if err != nil {
			res.Skipped = append(res.Skipped, rpc.KillSkip{ID: s.rec.ID, Name: s.rec.Name, Reason: err.Error()})
			continue
		}
		res.Killed = append(res.Killed, rpc.KilledSession{ID: s.rec.ID, Name: s.rec.Name, Worktree: kr.Worktree,
			Branch: kr.Branch, NoRestore: kr.NoRestore})
	}
	if n := len(res.Killed); n > 0 {
		restorable := 0
		for _, k := range res.Killed {
			if k.NoRestore == "" {
				restorable++
			}
		}
		d.log.Printf("removed %d ended sessions", n)
		d.flash(ctx, d.removedMessage(n, restorable))
	}
	return res, nil
}

// restoreHint is how the status line names the way back: the palette key
// and its "Restore killed session" entry, or the CLI when the palette is
// unbound.
func (d *Daemon) restoreHint() (key string, ok bool) {
	key = tmux.PrimaryKeys(d.bindings)["palette"]
	return key, key != ""
}

// noRestore says why a kill of s could not be undone by session.restore
// (rpc.NoRestoreBG, rpc.NoRestoreFresh: no transcript, looked up the way
// restore does), "" when it can. Callers hold d.mu.
func (d *Daemon) noRestore(s *session) string {
	if s.rec.Kind == store.KindBG {
		return rpc.NoRestoreBG
	}
	if _, ok := claude.FindTranscript(d.p.ClaudeHome, s.rec.ClaudeSessionID); !ok {
		return rpc.NoRestoreFresh
	}
	return ""
}

// worktreeRepo returns the main repository of the linked worktree wt,
// from its .git file ("gitdir: <repo>/.git/worktrees/<name>"), or, for
// the v0.6 layout <repo>/.adhoc/worktrees/<slug>, from the path; "" when
// neither tells.
func worktreeRepo(wt string) string {
	if b, err := os.ReadFile(filepath.Join(wt, ".git")); err == nil {
		line := strings.TrimSpace(string(b))
		if gd, ok := strings.CutPrefix(line, "gitdir:"); ok {
			gd = strings.TrimSpace(gd)
			if !filepath.IsAbs(gd) {
				gd = filepath.Join(wt, gd)
			}
			// <repo>/.git/worktrees/<name>
			if dot := filepath.Dir(filepath.Dir(gd)); filepath.Base(filepath.Dir(gd)) == "worktrees" {
				if filepath.Base(dot) == ".git" {
					return filepath.Dir(dot)
				}
				return dot // a bare repository
			}
		}
	}
	if dir := filepath.Dir(wt); filepath.Base(dir) == "worktrees" && filepath.Base(filepath.Dir(dir)) == ".adhoc" {
		return filepath.Dir(filepath.Dir(dir))
	}
	return ""
}

// hashedRepoName returns <base> of a worktree parent folder named
// <base>-<8 hex digits> (gitx's layout under the worktree root).
func hashedRepoName(dir string) (string, bool) {
	i := strings.LastIndexByte(dir, '-')
	if i <= 0 || len(dir)-i-1 != 8 {
		return "", false
	}
	for _, c := range dir[i+1:] {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return "", false
		}
	}
	return dir[:i], true
}

// killedMessage is the status-line message after a kill; why is
// noRestore's answer.
func (d *Daemon) killedMessage(name, why string) string {
	clean := cleanLine(name)
	short := ansi.Truncate(clean, flashNameCells, "…")
	switch why {
	case rpc.NoRestoreBG:
		return fmt.Sprintf("killed %s · reattach: Claude background sessions", short)
	case rpc.NoRestoreFresh:
		return fmt.Sprintf("killed %s (no conversation yet; nothing to restore)", short)
	}
	if key, ok := d.restoreHint(); ok {
		return fmt.Sprintf("killed %s · restore: %s Restore", short, key)
	}
	return fmt.Sprintf("killed %s · restore: adhoc restore %s", short, claude.ShellQuote([]string{clean}))
}

// removedMessage is the status-line message after a bulk removal of n
// sessions, restorable of which session.restore can bring back.
func (d *Daemon) removedMessage(n, restorable int) string {
	what := fmt.Sprintf("removed %d ended session", n)
	if n != 1 {
		what += "s"
	}
	if restorable == 0 {
		return what
	}
	if key, ok := d.restoreHint(); ok {
		return fmt.Sprintf("%s · restore: %s Restore", what, key)
	}
	return what + " · restore: adhoc restore"
}

// pruneArchived keeps the newest store.MaxArchivedSessions archived rows
// and deletes the per-session KV entries of the rows it removed. It logs
// and never fails (a kill or the startup goes on).
func (d *Daemon) pruneArchived(ctx context.Context) {
	ids, err := d.st.PruneArchived(ctx, store.MaxArchivedSessions)
	if err != nil {
		d.logOnce("prune killed sessions: %v", err)
		return
	}
	for _, id := range ids {
		for _, prefix := range []string{kvTrustPrefix, kvLastPrefix, usage.KVPrefix, kvInterruptedPrefix,
			kvRestorePrefix, kvSuspendedPrefix, kvOrchOffPrefix, kvKilledRepoPrefix} {
			d.deleteKV(ctx, prefix+id)
		}
	}
	if len(ids) > 0 {
		d.log.Printf("pruned %d killed sessions beyond the newest %d (transcripts kept)", len(ids), store.MaxArchivedSessions)
	}
}

// archivedList is session.archived. It runs without d.mu (handleIO)
// except for a short look at the live sessions: the directory stats and
// transcript lookups may be slow.
func (d *Daemon) archivedList(ctx context.Context, p rpc.ArchivedParams) (rpc.ArchivedResult, error) {
	res := rpc.ArchivedResult{Sessions: []rpc.ArchivedView{}, Keep: store.MaxArchivedSessions}
	recs, err := d.st.ListArchived(ctx, 0)
	if err != nil {
		return res, err
	}
	var rows []*store.Session
	for _, rec := range recs {
		if rec.Kind == store.KindBG {
			continue
		}
		rows = append(rows, rec)
		if p.Limit > 0 && len(rows) == p.Limit {
			break
		}
	}
	d.mu.Lock()
	live := make(map[string]string, len(d.sessions))
	for _, s := range d.sessions {
		live[s.rec.ClaudeSessionID] = s.rec.Name
	}
	dying := make(map[string][]procRef, len(d.dying))
	for k, v := range d.dying {
		dying[k] = v
	}
	d.mu.Unlock()
	running := map[string]bool{}
	for uuid, refs := range dying {
		for _, r := range refs {
			running[uuid] = running[uuid] || d.procAlive(r.pid, r.start)
		}
	}
	if procs, err := claude.ReadSessionsDir(d.sessionsDir()); err == nil {
		for _, ps := range procs {
			if ps.SessionID != "" && d.procAlive(ps.PID, ps.ProcStart) {
				running[ps.SessionID] = true
			}
		}
	}
	var dirs []string
	for _, rec := range rows {
		dirs = append(dirs, rec.Cwd)
		if rec.Worktree != "" {
			dirs = append(dirs, rec.Worktree)
		}
	}
	states := statDirs(dirs, cwdStatTimeout)
	for _, rec := range rows {
		v := rpc.ArchivedView{
			ID: rec.ID, Short: short(rec.ID), Name: rec.Name, Cwd: rec.Cwd, ClaudeSessionID: rec.ClaudeSessionID,
			KilledAt: rec.ArchivedAt, Worktree: rec.Worktree, Branch: rec.Branch, Profile: rec.Profile,
			Model: rec.Model, PermissionMode: rec.PermissionMode,
		}
		if v.KilledAt.IsZero() {
			v.KilledAt = rec.UpdatedAt
		}
		if name, ok := live[rec.ClaudeSessionID]; ok && rec.ClaudeSessionID != "" {
			v.Problem = problemOpenAs + name
		} else if rec.ClaudeSessionID != "" && running[rec.ClaudeSessionID] {
			v.Problem = problemStillRunning
		} else {
			switch states[rec.Cwd] {
			case dirMissing:
				v.Problem = problemCwdMissing
				if rec.Worktree != "" && states[rec.Worktree] == dirMissing {
					v.Problem = problemWorktreeGone
				}
			case dirUnavailable:
				v.Problem = problemCwdUnavailable
			default:
				if _, ok := claude.FindTranscript(d.p.ClaudeHome, rec.ClaudeSessionID); !ok {
					v.Problem = problemNoTranscript
				}
			}
		}
		res.Sessions = append(res.Sessions, v)
	}
	return res, nil
}

// errBGRestore is the refusal for a row that attached to a Claude
// background session (its pane only ran `claude attach`).
func errBGRestore(name string) error {
	return fmt.Errorf("cannot restore %q: it was attached to a Claude background session; attach it again from the palette (Claude background sessions)", name)
}

// resolveArchived finds a killed session by exact id, then exact name
// (the newest when the same name was killed more than once), then
// unambiguous id prefix of at least minPrefix characters. A live session
// matching ref gets its own error. Callers hold d.mu.
func (d *Daemon) resolveArchived(ctx context.Context, ref string) (*store.Session, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, errors.New("session id required")
	}
	recs, err := d.st.ListArchived(ctx, 0)
	if err != nil {
		return nil, err
	}
	pick := func(rec *store.Session) (*store.Session, error) {
		if rec.Kind == store.KindBG {
			return nil, errBGRestore(rec.Name)
		}
		return rec, nil
	}
	for _, rec := range recs {
		if rec.ID == ref {
			return pick(rec)
		}
	}
	for _, rec := range recs { // newest first
		if rec.Name == ref {
			return pick(rec)
		}
	}
	if len(ref) >= minPrefix {
		var matches []*store.Session
		for _, rec := range recs {
			if rec.Kind != store.KindBG && strings.HasPrefix(rec.ID, ref) {
				matches = append(matches, rec)
			}
		}
		switch len(matches) {
		case 1:
			return matches[0], nil
		case 0:
		default:
			return nil, fmt.Errorf("killed session %q is ambiguous (%d matches); use more of its id", ref, len(matches))
		}
	}
	if _, err := d.resolve(ref); err == nil {
		return nil, fmt.Errorf("session %q is not killed (it is in the session list)", ref)
	}
	return nil, fmt.Errorf("no killed session %q (adhoc restore lists them)", ref)
}

// restoreArchived is session.restore: every check passes before anything
// changes (the conversation is not open in another session, the cwd and
// the transcript exist, claude can be found), then the same row is
// un-archived (a taken name becomes name-2…, it goes to the end of the
// list) and started with claude --resume and no prompt (ensureRunning:
// kill dropped the interrupted mark, so no resume prompt is owed), and
// shown. A failed launch puts the row back as it was. Callers hold d.mu.
func (d *Daemon) restoreArchived(ctx context.Context, ref string) (rpc.RestoreResult, error) {
	rec, err := d.resolveArchived(ctx, ref)
	if err != nil {
		return rpc.RestoreResult{}, err
	}
	name := rec.Name
	for _, s := range d.sessions {
		if s.rec.ClaudeSessionID == rec.ClaudeSessionID {
			return rpc.RestoreResult{}, fmt.Errorf("cannot restore %q: its conversation %s is already open as session %q",
				name, short(rec.ClaudeSessionID), s.rec.Name)
		}
	}
	if procs := d.claudeHolders(rec.ClaudeSessionID); len(procs) > 0 {
		return rpc.RestoreResult{}, fmt.Errorf("cannot restore %q: a claude (pid %d) is still running on its conversation %s "+
			"(still shutting down after the kill, or started outside adhoc); try again in a moment, or quit that claude",
			name, procs[0].pid, short(rec.ClaudeSessionID))
	}
	switch statDir(rec.Cwd) {
	case dirMissing:
		if rec.Worktree != "" {
			branch := rec.Branch
			if branch == "" {
				branch = "adhoc/" + filepath.Base(rec.Worktree)
			}
			add := "git worktree add " + claude.ShellQuote([]string{rec.Worktree, branch})
			where := "inside its repository"
			if repo, ok := hashedRepoName(filepath.Base(filepath.Dir(rec.Worktree))); ok {
				where = fmt.Sprintf("inside repository %s (the folder %s is named after it)",
					repo, filepath.Base(filepath.Dir(rec.Worktree)))
			}
			if repo, err := d.st.GetKV(ctx, kvKilledRepoPrefix+rec.ID); err == nil && repo != "" {
				add = "git -C " + claude.ShellQuote([]string{repo}) + " worktree add " + claude.ShellQuote([]string{rec.Worktree, branch})
				where = "in repository " + repo
			}
			return rpc.RestoreResult{}, fmt.Errorf("cannot restore %q: its worktree %s no longer exists; branch %s may still exist: "+
				"recreate the worktree %s with \"%s\", then restore again", name, rec.Worktree, branch, where, add)
		}
		return rpc.RestoreResult{}, fmt.Errorf("cannot restore %q: directory %s no longer exists", name, rec.Cwd)
	case dirUnavailable:
		return rpc.RestoreResult{}, fmt.Errorf("cannot restore %q: directory %s is not responding (a hung mount?); try again later", name, rec.Cwd)
	}
	if _, ok := claude.FindTranscript(d.p.ClaudeHome, rec.ClaudeSessionID); !ok {
		return rpc.RestoreResult{}, fmt.Errorf("cannot restore %q: claude kept no transcript of conversation %s "+
			"(it never got a prompt, or ~/.claude/projects was cleaned)", name, short(rec.ClaudeSessionID))
	}
	if err := d.checkClaude(); err != nil {
		return rpc.RestoreResult{}, err
	}
	order, err := d.st.NextSortOrder(ctx)
	if err != nil {
		return rpc.RestoreResult{}, err
	}
	old := *rec
	newName, renamed := name, false
	if d.nameTaken(name, nil) {
		newName, renamed = d.uniqueSessionName(name), true
	}
	rec.Name = newName
	rec.DesiredState = store.DesiredRunning
	rec.ArchivedAt = time.Time{}
	rec.SortOrder = order
	rec.PaneID, rec.WindowID, rec.ClaudePID = "", "", 0
	now := time.Now()
	s := &session{rec: rec, missing: true, dead: true,
		info: status.Info{State: status.Exited, Detail: detailNotRunning, Since: now}}
	d.loadTrust(ctx, s)
	rollback := func(cause error) (rpc.RestoreResult, error) {
		if s.rec.WindowID != "" {
			_, _ = d.tm.Run(ctx, "kill-window", "-t", s.rec.WindowID)
		}
		back := old
		if back.ArchivedAt.IsZero() {
			// A row archived before v0.10.5 sorts by updated_at, which
			// UpdateSession renews: keep its place in the list.
			back.ArchivedAt = old.UpdatedAt
		}
		if err := d.st.UpdateSession(ctx, &back); err != nil {
			d.log.Printf("restore %s: put the row back: %v", short(old.ID), err)
		}
		if panes, err := d.queryPanes(ctx); err == nil {
			d.panes = panes
		}
		return rpc.RestoreResult{}, cause
	}
	mode, err := d.ensureRunning(ctx, s, "")
	if err != nil {
		return rollback(fmt.Errorf("cannot restore %q: %w", name, err))
	}
	if mode != launchResume {
		return rollback(fmt.Errorf("cannot restore %q: claude would start with %s instead of --resume", name, mode))
	}
	delete(d.dying, rec.ClaudeSessionID)
	d.deleteKV(ctx, kvKilledRepoPrefix+rec.ID)
	d.sessions = append(d.sessions, s)
	d.sortSessions()
	d.addEvent(ctx, s, time.Now(), eventKindRestore, "restored a killed session ("+mode.String()+")")
	d.restartUsage(s)
	d.log.Printf("session %s %q restored (claude --resume %s)", short(rec.ID), newName, short(rec.ClaudeSessionID))
	if err := d.show(ctx, s); err != nil {
		d.log.Printf("show restored session %s: %v", short(rec.ID), err)
	}
	if renamed {
		d.flash(ctx, fmt.Sprintf("restored as %s (%s is taken)", cleanLine(newName), cleanLine(name)))
	}
	res := rpc.RestoreResult{ID: rec.ID, Name: newName, Renamed: renamed, Worktree: rec.Worktree, ClaudeSessionID: rec.ClaudeSessionID}
	if renamed {
		res.OldName = name
	}
	return res, nil
}
