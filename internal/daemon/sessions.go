package daemon

// This file holds session lifecycle operations (spec §6.3): new, show
// (which starts a suspended session, v0.3), next/prev/jump/attention, kill
// (SIGHUP via kill-pane, archive), resume (ensureRunning in restore.go:
// --resume when a transcript exists, else --session-id), rename,
// pane-death handling and startup reconcile. Every function here runs with
// d.mu held.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/store"
	"github.com/ChahwanSong/adhoc/internal/tmux"
)

// detailNotRunning marks a session whose pane disappeared while the daemon
// ran (its window was closed). After a restart the restore reconciler
// decides instead (restore.go).
const detailNotRunning = "not running"

// minPrefix is the shortest id prefix resolve accepts.
const minPrefix = 4

// maxDescendantDepth bounds the ppid walk from a claude pid to the pane pid.
const maxDescendantDepth = 4

// isShown reports whether s's pane is in the slot.
func (d *Daemon) isShown(s *session) bool {
	return !s.missing && s.rec.PaneID != "" && s.rec.PaneID == d.lay.slot
}

func (d *Daemon) shownSession() *session {
	for _, s := range d.sessions {
		if d.isShown(s) {
			return s
		}
	}
	return nil
}

// resolve finds a session by exact id, then exact name, then unambiguous
// id prefix (at least minPrefix characters). Names come before prefixes so
// a name like "b" or "cafe" is not mistaken for an id prefix.
func (d *Daemon) resolve(id string) (*session, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, errors.New("session id required")
	}
	for _, s := range d.sessions {
		if s.rec.ID == id {
			return s, nil
		}
	}
	var matches []*session
	for _, s := range d.sessions {
		if s.rec.Name == id {
			matches = append(matches, s)
		}
	}
	if len(matches) == 0 && len(id) >= minPrefix {
		for _, s := range d.sessions {
			if strings.HasPrefix(s.rec.ID, id) {
				matches = append(matches, s)
			}
		}
	}
	switch len(matches) {
	case 0:
		return nil, fmt.Errorf("no session %q", id)
	case 1:
		return matches[0], nil
	}
	return nil, fmt.Errorf("session %q is ambiguous (%d matches)", id, len(matches))
}

// save persists s's status into its store row.
func (d *Daemon) save(ctx context.Context, s *session) {
	s.rec.Status = string(s.info.State)
	s.rec.StatusDetail = s.info.Detail
	s.rec.Unread = s.info.Unread
	// LastActiveAt carries status.Info.Since across daemon restarts.
	s.rec.LastActiveAt = s.info.Since
	if err := d.st.UpdateSession(ctx, s.rec); err != nil {
		d.log.Printf("save session %s: %v", short(s.rec.ID), err)
	}
}

type persisted struct {
	info                             status.Info
	pane, window, transcript, claude string
	pid                              int
}

func snapshotOf(s *session) persisted {
	return persisted{s.info, s.rec.PaneID, s.rec.WindowID, s.rec.TranscriptPath, s.rec.ClaudeSessionID, s.rec.ClaudePID}
}

// storedEqual reports whether p and q produce the same session row, i.e.
// whether save would write anything new. Only State, Detail, Unread and
// Since of status.Info are stored; Tool, Subagents, LastMessage and the
// per-source times live in memory, so a hook that changes only those (most
// PreToolUse/PostToolUse of a turn) costs no UpdateSession, which is an
// fsync taken while d.mu is held.
func (p persisted) storedEqual(q persisted) bool {
	return p.info.State == q.info.State && p.info.Detail == q.info.Detail &&
		p.info.Unread == q.info.Unread && p.info.Since.Equal(q.info.Since) &&
		p.pane == q.pane && p.window == q.window &&
		p.transcript == q.transcript && p.claude == q.claude && p.pid == q.pid
}

// observe folds the current panes (d.panes) and claude sessions files into
// every session: pane death and disappearance, proc status, auto-seen for
// the shown session, and respawn of dead sidebar/placeholder panes.
//
// A session whose hooks have been heard from (Info.HookAt set) merges its
// sessions json with status.Merge, which lets a recent hook win and only
// trusts an "idle" once it has stood for status.SourceGrace (the Esc-deny
// fallback); a session without hooks (plugin not loaded) keeps the v0.1
// reducer status.ApplyProc.
func (d *Daemon) observe(ctx context.Context, procs []claude.ProcStatus) {
	now := time.Now()
	bySID := map[string]tmux.Pane{}
	present := map[string]bool{}
	for _, p := range d.panes {
		present[p.ID] = true
		switch {
		case p.SID != "":
			if old, dup := bySID[p.SID]; !dup || (old.Dead && !p.Dead) {
				bySID[p.SID] = p
			}
		case p.Dead && (p.Role == tmux.RoleSidebar || p.Role == tmux.RolePlaceholder || p.Role == tmux.RoleTile):
			d.respawnRole(ctx, p)
		}
		if !p.Dead {
			delete(d.nudged, p.ID)
		}
	}
	for id := range d.nudged {
		if !present[id] {
			delete(d.nudged, id)
		}
	}
	for id := range d.respawns {
		if !present[id] {
			delete(d.respawns, id)
		}
	}
	panePIDs := map[int]bool{}
	for _, p := range bySID {
		if !p.Dead && p.PID > 0 {
			panePIDs[p.PID] = true
		}
	}
	byPane := procsByPane(procs, panePIDs)
	nudge := false
	for _, s := range d.sessions {
		if s.suspending {
			// Its claude is being stopped on purpose (suspend.go): a dead
			// or vanished pane is no exit, and its status stays as it is
			// until the suspend settles it.
			continue
		}
		before := snapshotOf(s)
		source := sourceProc
		p, ok := bySID[s.rec.ID]
		switch {
		case !ok:
			s.missing, s.dead, s.proc = true, true, nil
			source = sourcePane
			switch {
			case awaitingLaunch(s):
				// Suspended or queued by the restore: no pane on purpose.
			case s.info.State == status.Exited && (s.info.Detail == detailCwdMissing || s.info.Detail == detailRestoreFailed):
				// Keep why it is not running (the restore set it); a
				// later tick must not reduce it to "not running".
			case s.info.State != status.Exited:
				s.info = status.Info{State: status.Exited, Detail: detailNotRunning, Unread: s.info.Unread,
					Since: now, LastMessage: s.info.LastMessage}
			default:
				s.info.Detail = detailNotRunning
			}
		case p.Dead:
			s.missing, s.dead, s.proc = false, true, nil
			source = sourcePane
			d.adoptPane(s, p)
			next := status.ApplyDeath(s.info, p.DeadStatus, p.DeadSignal, now)
			if s.info.State != status.Exited || next.Detail != s.info.Detail {
				s.info = next
			}
			// tmux 3.4 sometimes misses SIGCHLD: the pane reads dead with
			// empty status and pane-died does not fire until another child
			// of the server exits. Any job reaps it; the real status then
			// shows up on a later tick.
			if p.DeadStatus == 0 && p.DeadSignal == 0 && !d.nudged[p.ID] {
				d.nudged[p.ID] = true
				nudge = true
			}
		default:
			if (s.dead || s.missing) && (s.info.State == status.Exited || s.info.State == status.Suspended) {
				// The pane came back to life (respawned): a new launch.
				s.info = status.Info{State: status.Starting, Since: now, LastMessage: s.info.LastMessage}
			}
			s.queued, s.pendingPrompt = false, ""
			s.missing, s.dead, s.proc = false, false, nil
			d.adoptPane(s, p)
			if ps, ok := byPane[p.PID]; ok {
				s.proc = &ps
				s.rec.ClaudePID, s.claudeStart = ps.PID, ps.ProcStart
			}
			switch {
			case s.info.HookAt.IsZero() && s.proc != nil:
				s.info = status.ApplyProc(s.info, *s.proc, now)
			case !s.info.HookAt.IsZero():
				// Merge also with no file: it is idempotent then, and a
				// fresh file needs a later pass once its "idle" settled.
				s.info = status.Merge(s.info, s.info.HookAt, s.proc, nil, now)
			}
		}
		d.commit(ctx, s, before, source)
	}
	if nudge {
		if _, err := d.tm.Run(ctx, "run-shell", "-b", "true"); err != nil {
			d.logOnce("nudge tmux: %v", err)
		}
	}
}

// adoptPane records the pane carrying s's @adhoc_sid. Its home window is
// only known while it is neither in the slot nor tiled in the grid.
func (d *Daemon) adoptPane(s *session, p tmux.Pane) {
	s.rec.PaneID = p.ID
	if p.WindowID != d.lay.mainW && p.WindowID != d.grid.window {
		s.rec.WindowID = p.WindowID
	}
}

// procsByPane maps each live pane pid to the claude sessions file of its
// process tree: the pane pid itself or, failing that, the most recently
// updated descendant within maxDescendantDepth. Files whose procStart does
// not match /proc (left by a crash, or a reused pid) are ignored. Each
// proc's ancestry is walked once per tick, so /proc reads grow with the
// number of procs rather than procs x panes.
func procsByPane(procs []claude.ProcStatus, panePIDs map[int]bool) map[int]claude.ProcStatus {
	out := map[int]claude.ProcStatus{}
	direct := map[int]bool{}
	for _, ps := range procs {
		pane := ownerPane(ps.PID, panePIDs, maxDescendantDepth)
		if pane == 0 || direct[pane] || !claude.ProcStartMatches(ps.PID, ps.ProcStart) {
			continue
		}
		if ps.PID == pane {
			out[pane], direct[pane] = ps, true
			continue
		}
		if best, ok := out[pane]; !ok || ps.UpdatedAt.After(best.UpdatedAt) {
			out[pane] = ps
		}
	}
	return out
}

// ownerPane returns pid if it is in panes, else its nearest ancestor in
// panes at most depth generations up, else 0.
func ownerPane(pid int, panes map[int]bool, depth int) int {
	for i := 0; pid > 1; i++ {
		if panes[pid] {
			return pid
		}
		if i == depth {
			break
		}
		pid = parentPID(pid)
	}
	return 0
}

// parentPID reads field 4 of /proc/<pid>/stat, counting after the last ')'
// because the comm field may contain spaces and parentheses.
func parentPID(pid int) int {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0
	}
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return 0
	}
	f := strings.Fields(string(b[i+1:]))
	if len(f) < 2 {
		return 0
	}
	n, _ := strconv.Atoi(f[1])
	return n
}

func validName(name string) error {
	if name == "" {
		return errors.New("name is empty")
	}
	if strings.ContainsFunc(name, unicode.IsControl) {
		return errors.New("name contains control characters")
	}
	return nil
}

// nameTaken reports whether a session other than except is named name.
// Callers hold d.mu.
func (d *Daemon) nameTaken(name string, except *session) bool {
	for _, s := range d.sessions {
		if s != except && s.rec.Name == name {
			return true
		}
	}
	return false
}

// uniqueSessionName returns name, or name-2, name-3… whichever no
// session has (the new-session form suggests names the same way).
// Callers hold d.mu.
func (d *Daemon) uniqueSessionName(name string) string {
	if !d.nameTaken(name, nil) {
		return name
	}
	for i := 2; ; i++ {
		if c := fmt.Sprintf("%s-%d", name, i); !d.nameTaken(c, nil) {
			return c
		}
	}
}

// errNameTaken is the error for a name another session has: session names
// must be unique, or the CLI, notifications and the kill dialog could not
// tell the sessions apart. Callers hold d.mu.
func (d *Daemon) errNameTaken(name string) error {
	return fmt.Errorf("a session named %q already exists; names must be unique (try %q)", name, d.uniqueSessionName(name))
}

// profileName maps a requested profile to a configured one: unknown or
// empty names fall back to claude.default_profile, then "default".
func (d *Daemon) profileName(name string) string {
	for _, n := range []string{name, d.cfg.Claude.DefaultProfile} {
		if _, ok := d.cfg.Profiles[n]; ok && n != "" {
			return n
		}
	}
	return "default"
}

// newSession creates the store row and the session's hidden home window
// running claude, then shows it. A worktree session (wt != nil, created by
// newSessionRPC) runs in wt.cwd and records the worktree and its branch.
func (d *Daemon) newSession(ctx context.Context, p rpc.NewParams, wt *newWorktree) (rpc.NewResult, error) {
	cwd := strings.TrimSpace(p.Cwd)
	if cwd == "" {
		cwd = d.p.Home
	}
	// A name the user typed must be free; one derived from the directory
	// gets a -2, -3… suffix instead.
	derived := strings.TrimSpace(p.Name) == ""
	if wt != nil {
		if strings.TrimSpace(p.Name) == "" {
			// The name the user would have got without a worktree.
			p.Name = filepath.Base(filepath.Clean(cwd))
		}
		cwd = wt.cwd
	}
	if !filepath.IsAbs(cwd) {
		return rpc.NewResult{}, fmt.Errorf("directory %q is not absolute", p.Cwd)
	}
	cwd = filepath.Clean(cwd)
	switch statDir(cwd) {
	case dirMissing:
		return rpc.NewResult{}, fmt.Errorf("directory %q does not exist", cwd)
	case dirUnavailable:
		return rpc.NewResult{}, fmt.Errorf("directory %q is not responding (a hung mount?)", cwd)
	}
	name := strings.TrimSpace(p.Name)
	if name == "" {
		name = filepath.Base(cwd)
	}
	if err := validName(name); err != nil {
		return rpc.NewResult{}, err
	}
	if d.nameTaken(name, nil) {
		if !derived {
			return rpc.NewResult{}, d.errNameTaken(name)
		}
		name = d.uniqueSessionName(name)
	}
	if err := d.checkClaude(); err != nil {
		return rpc.NewResult{}, err
	}
	claudeID, err := d.resumeTarget(p, wt)
	if err != nil {
		return rpc.NewResult{}, err
	}
	profName := d.profileName(p.Profile)
	prof := d.cfg.Profile(profName)
	order, err := d.st.NextSortOrder(ctx)
	if err != nil {
		return rpc.NewResult{}, err
	}
	id := uuid.NewString()
	if claudeID == "" {
		claudeID = id
	}
	now := time.Now()
	rec := &store.Session{
		ID: id, ClaudeSessionID: claudeID, Name: name, Cwd: cwd,
		Profile: profName, Model: prof.Model, PermissionMode: prof.PermissionMode, Orchestrate: prof.Orchestrate,
		MaxSubagents: prof.SubagentLimit(), DesiredState: store.DesiredRunning, Status: string(status.Starting),
		SortOrder: order, LaunchCount: 1, CreatedAt: now, LastActiveAt: now,
	}
	if wt != nil {
		rec.Worktree, rec.Branch = wt.path, wt.branch
	}
	if err := d.st.CreateSession(ctx, rec); err != nil {
		return rpc.NewResult{}, err
	}
	s := &session{rec: rec, info: status.Info{State: status.Starting, Since: rec.LastActiveAt}, trust: p.Trust}
	if p.Trust {
		// Persisted so a restarted daemon still answers this launch's
		// dialog (spec §6.3; ~/.claude.json is never written).
		if err := d.st.SetKV(ctx, kvTrustPrefix+id, "0"); err != nil {
			d.log.Printf("record trust flag of %s: %v", short(id), err)
		}
	}
	if err := d.launchWindow(ctx, s, claude.Command(d.launchSpec(s, ""))); err != nil {
		if derr := d.st.DeleteSession(ctx, id); derr != nil {
			d.log.Printf("drop failed session %s: %v", short(id), derr)
		}
		return rpc.NewResult{}, err
	}
	d.sessions = append(d.sessions, s)
	d.sortSessions()
	d.save(ctx, s)
	d.log.Printf("session %s %q created in %s (profile %s, pane %s, trust %v)", short(id), name, cwd, profName, rec.PaneID, p.Trust)
	// With Trust the screen poller answers claude's trust dialog (Down,
	// Enter) once per launch; without it the user answers it.
	if err := d.show(ctx, s); err != nil {
		d.log.Printf("show new session %s: %v", short(id), err)
	}
	res := rpc.NewResult{ID: id, Worktree: rec.Worktree, Branch: rec.Branch, Warning: d.sessionsWarning()}
	if res.Warning != "" {
		d.flash(ctx, res.Warning)
	}
	return res, nil
}

// sessionsWarning is the limits.max_sessions_warn warning when more live
// sessions than that exist, else "". Callers hold d.mu.
func (d *Daemon) sessionsWarning() string {
	limit := d.cfg.Limits.MaxSessionsWarn
	if limit <= 0 || len(d.sessions) <= limit {
		return ""
	}
	return fmt.Sprintf("%d sessions open (limits.max_sessions_warn = %d): every claude takes 0.3-1 GB; see adhoc doctor",
		len(d.sessions), limit)
}

// resumeTarget validates session.new's Resume (v0.8 flow promote): the
// claude session id the new session continues, "" for a new
// conversation. Its transcript must exist (launchSpec then starts claude
// with --resume), and no session may hold it already: two claude
// processes on one conversation would interleave their writes.
func (d *Daemon) resumeTarget(p rpc.NewParams, wt *newWorktree) (string, error) {
	id := strings.TrimSpace(p.Resume)
	if id == "" {
		return "", nil
	}
	if wt != nil {
		return "", errors.New("a resumed conversation cannot start in a new worktree")
	}
	if u, err := uuid.Parse(id); err != nil || u.String() != id {
		return "", fmt.Errorf("invalid claude session id %q", id)
	}
	for _, s := range d.sessions {
		if s.rec.ClaudeSessionID == id {
			return "", fmt.Errorf("conversation %s is already open as session %q", short(id), s.rec.Name)
		}
	}
	if _, ok := claude.FindTranscript(d.p.ClaudeHome, id); !ok {
		return "", fmt.Errorf("no conversation %s to resume (claude kept no transcript of it)", id)
	}
	return id, nil
}

// checkClaude fails early when the claude binary cannot be found on the
// daemon's PATH (the tmux server's), which would otherwise only show up as
// a session that exits with status 127.
func (d *Daemon) checkClaude() error {
	if _, err := exec.LookPath(d.claudeBin); err != nil {
		return fmt.Errorf("claude binary %q not found (set claude.binary in config.toml or ADHOC_CLAUDE)", d.claudeBin)
	}
	return nil
}

// launchSpec builds the claude command for s: --resume when a transcript
// exists (the conversation has started), else --session-id. prompt is
// passed as the positional prompt of a resumed conversation only (a fresh
// --session-id start has nothing to continue). The model and permission
// mode recorded at creation are kept; the rest of the profile comes from
// the current config.
func (d *Daemon) launchSpec(s *session, prompt string) claude.LaunchSpec {
	prof := d.cfg.Profile(s.rec.Profile)
	prof.Model = s.rec.Model
	prof.PermissionMode = s.rec.PermissionMode
	prof.Orchestrate = s.rec.Orchestrate
	spec := claude.LaunchSpec{Bin: d.claudeBin, UUID: s.rec.ClaudeSessionID, Name: s.rec.Name, Profile: prof}
	if path, ok := claude.FindTranscript(d.p.ClaudeHome, s.rec.ClaudeSessionID); ok {
		spec.Resume = true
		spec.Prompt = prompt
		s.rec.TranscriptPath = path
	}
	return spec
}

// launchArgv is the pane command that (re)starts s and how it starts: for
// a bg session `claude attach <id>` (prompt is ignored), else claude per
// launchSpec.
func (d *Daemon) launchArgv(s *session, prompt string) ([]string, launchMode, error) {
	if s.rec.Kind == store.KindBG {
		argv, err := claude.AttachCommand(d.claudeBin, s.rec.AttachID)
		if err != nil {
			return nil, notLaunched, err
		}
		return argv, launchAttach, nil
	}
	spec := d.launchSpec(s, prompt)
	mode := launchFresh
	switch {
	case spec.Resume && spec.Prompt != "":
		mode = launchPrompt
	case spec.Resume:
		mode = launchResume
	}
	return claude.Command(spec), mode, nil
}

// launchWindow creates s's hidden home window running argv (claude, see
// launchSpec, or `claude attach <id>` for a bg session) directly as the
// pane command, pre-sized to the slot, with @adhoc_sid on the pane and
// launchEnv in its environment.
func (d *Daemon) launchWindow(ctx context.Context, s *session, argv []string) error {
	pane, win, err := d.tm.NewWindow(ctx, tmux.WindowOpts{
		Session:  d.lay.session,
		Name:     "s-" + short(s.rec.ID),
		Cwd:      s.rec.Cwd,
		Command:  claude.ShellQuote(argv),
		Env:      d.launchEnv(s),
		Detached: true,
	})
	if err != nil {
		return fmt.Errorf("create session window: %w", err)
	}
	cmds := [][]string{setPaneCmd(pane, tmux.OptSID, s.rec.ID)}
	if w, h, ok := d.slotSize(); ok {
		cmds = append(cmds, resizeWindowCmds(win, w, h)...)
	} else {
		cmds = append(cmds, []string{"set-option", "-w", "-t", win, "window-size", "manual"})
	}
	if _, err := d.tm.Batch(ctx, cmds...); err != nil {
		// Without @adhoc_sid the pane would be an orphan; remove it.
		_, _ = d.tm.Run(ctx, "kill-window", "-t", win)
		return fmt.Errorf("prepare session window: %w", err)
	}
	s.rec.PaneID, s.rec.WindowID = pane, win
	s.missing, s.dead = false, false
	// The window exists and carries @adhoc_sid, so the session is launched
	// even if this listing fails; the next refresh picks the pane up.
	if panes, err := d.queryPanes(ctx); err != nil {
		d.logOnce("list panes after launch: %v", err)
	} else {
		d.panes = panes
	}
	return nil
}

// show puts s in the slot and focuses it. A suspended session (or one
// queued by the restore) is started first: the restore policy defers it to
// its first view (spec §6.7). Any other session without a pane (its window
// was closed, its cwd is gone) is not started by showing it; it starts
// again only on an explicit resume.
func (d *Daemon) show(ctx context.Context, s *session) error {
	if s.suspending {
		err := fmt.Errorf("session %q is being suspended; show it again in a moment to resume it", s.rec.Name)
		d.flash(ctx, err.Error())
		return err
	}
	if s.missing {
		if !awaitingLaunch(s) {
			err := fmt.Errorf("session %q is not running; resume it with Enter in the sidebar or 'adhoc resume %s'", s.rec.Name, short(s.rec.ID))
			d.flash(ctx, err.Error())
			return err
		}
		if _, err := d.ensureRunning(ctx, s, ""); err != nil {
			d.flash(ctx, err.Error())
			return err
		}
	}
	// Showing anything ends the grid: every tiled pane goes home first.
	if err := d.leaveGrid(ctx, false); err != nil {
		return err
	}
	if err := d.putInSlot(ctx, s.rec.PaneID, true); err != nil {
		return err
	}
	d.recordShown(ctx, s)
	if next := status.MarkSeen(s.info); !next.Equal(s.info) {
		s.info = next
		d.save(ctx, s)
	}
	return nil
}

// step shows the session delta places from the shown one in stable order,
// wrapping around; with nothing shown, next starts at the first and prev
// at the last. Showing ends the grid (see show). Sessions without a pane are skipped unless show starts them
// (suspended or queued, see show).
func (d *Daemon) step(ctx context.Context, delta int) error {
	var ids []string
	byID := map[string]*session{}
	for _, s := range d.sessions {
		if (!s.missing || awaitingLaunch(s)) && !s.suspending {
			ids = append(ids, s.rec.ID)
			byID[s.rec.ID] = s
		}
	}
	cur := ""
	if s := d.shownSession(); s != nil {
		cur = s.rec.ID
	} else if d.gridActive() {
		// From the grid, step from the session it took out of the slot.
		cur = d.grid.prev
	}
	i, ok := stepIndex(ids, cur, delta)
	if !ok {
		return nil
	}
	return d.show(ctx, byID[ids[i]])
}

// flash shows msg on the attached client's status line (best effort: with
// no client attached tmux has nowhere to show it).
func (d *Daemon) flash(ctx context.Context, msg string) {
	if d.onFlash != nil {
		d.onFlash(msg)
	}
	_, _ = d.tm.Run(ctx, "display-message", "-d", "4000", tmux.FormatLiteral(msg))
}

func stepIndex(ids []string, cur string, delta int) (int, bool) {
	n := len(ids)
	if n == 0 {
		return 0, false
	}
	for i, id := range ids {
		if id == cur {
			return ((i+delta)%n + n) % n, true
		}
	}
	if delta < 0 {
		return n - 1, true
	}
	return 0, true
}

func (d *Daemon) jump(ctx context.Context, index int) error {
	if index < 1 || index > len(d.sessions) {
		return fmt.Errorf("no session #%d", index)
	}
	return d.show(ctx, d.sessions[index-1])
}

// attentionOrder lists sessions needing the user: needs_input first, then
// unread results (done, or suspended by a restore before they were seen),
// each oldest Since first (spec §6.8 M-u). Moving onto a suspended one
// starts it (show).
func attentionOrder(views []rpc.SessionView) []string {
	var needs, done []rpc.SessionView
	for _, v := range views {
		switch {
		case v.State == string(status.NeedsInput):
			needs = append(needs, v)
		case v.Unread && (v.State == string(status.Done) || v.State == string(status.Suspended)):
			done = append(done, v)
		}
	}
	bySince := func(vs []rpc.SessionView) {
		sort.SliceStable(vs, func(i, j int) bool { return vs[i].Since.Before(vs[j].Since) })
	}
	bySince(needs)
	bySince(done)
	ids := make([]string, 0, len(needs)+len(done))
	for _, v := range append(needs, done...) {
		ids = append(ids, v.ID)
	}
	return ids
}

// attentionNone is M-u's message when there is nowhere to go: n is the
// length of the attention list (0, or 1 when that one is shown).
func attentionNone(n int) string {
	if n == 0 {
		return "adhoc: nothing needs attention (no prompt waiting, no unread result)"
	}
	return "adhoc: only the shown session needs attention"
}

// attentionTarget cycles through the attention list: the entry after the
// shown session, or the first one. ok is false when there is nothing else
// to show.
func attentionTarget(order []string, shown string) (string, bool) {
	for i, id := range order {
		if id == shown {
			if len(order) == 1 {
				return "", false
			}
			return order[(i+1)%len(order)], true
		}
	}
	if len(order) == 0 {
		return "", false
	}
	return order[0], true
}

// attention is M-u: show the next session needing the user. With none
// (or only the shown one) it says so on the status line instead of doing
// nothing (field demo core I3).
func (d *Daemon) attention(ctx context.Context) error {
	snap := d.buildSnapshot()
	order := attentionOrder(snap.Sessions)
	id, ok := attentionTarget(order, snap.Shown)
	if !ok {
		d.flash(ctx, attentionNone(len(order)))
		return nil
	}
	s, err := d.resolve(id)
	if err != nil {
		return err
	}
	return d.show(ctx, s)
}

// kill sends SIGHUP to claude by killing the pane (which closes its home
// window) and archives the row. A shown session is replaced in the slot by
// its neighbour (the next session in order, else the previous one) in the
// same tmux call, or by the placeholder when there is none; a neighbour
// without a pane (suspended) is started afterwards. While the grid is up
// the placeholder takes the slot (showing the neighbour would end the
// grid), and a tiled session goes home before the kill, so its tile shows
// the tile placeholder. A worktree session's worktree is left in place and
// returned for the caller to remove (see worktree.go). The row keeps
// everything session.restore needs (archive.go); a status-line message
// says how to bring it back.
func (d *Daemon) kill(ctx context.Context, id string) (rpc.KillResult, error) {
	s, err := d.resolve(id)
	if err != nil {
		return rpc.KillResult{}, err
	}
	return d.killSession(ctx, s, nil, true)
}

// killSession is kill of the resolved session s. The neighbour shown in
// its place is never one in avoid (the other sessions a bulk removal is
// about to kill). flash shows the kill message with the restore hint.
// The archived rows beyond store.MaxArchivedSessions are pruned after.
func (d *Daemon) killSession(ctx context.Context, s *session, avoid map[*session]bool, flash bool) (rpc.KillResult, error) {
	var err error
	res := rpc.KillResult{Worktree: s.rec.Worktree, Branch: s.rec.Branch, Others: d.othersIn(s, s.rec.Worktree),
		NoRestore: d.noRestore(s)}
	var nb *session
	if d.isShown(s) && !d.gridActive() {
		nb = d.neighbour(s, avoid)
	}
	d.closeWindow(ctx, s, whyKilled)
	d.rememberDying(s)
	d.persistDying(ctx)
	if s.rec.Worktree != "" {
		if repo := worktreeRepo(s.rec.Worktree); repo != "" {
			if err := d.st.SetKV(ctx, kvKilledRepoPrefix+s.rec.ID, repo); err != nil {
				d.logOnce("record the repository of %s: %v", short(s.rec.ID), err)
			}
		}
	}
	if !s.missing {
		var cmds [][]string
		target := d.lay.placeholder
		if nb != nil && !nb.missing {
			target = nb.rec.PaneID
		}
		shown := d.isShown(s)
		if shown {
			cmds = d.chain(target)
			if target != d.lay.placeholder && d.focus == rpc.FocusSlot {
				cmds = append(cmds, []string{"select-pane", "-t", target})
			}
		}
		if p, ok := paneByID(d.panes, s.rec.PaneID); ok && d.inGrid(p.ID) {
			if t, ok := d.anchor(p); ok {
				cmds = append(cmds, swapCmd(p.ID, t.ID), setPaneCmd(t.ID, tmux.OptLabel, ""))
				d.redrawSoon()
			}
		}
		cmds = append(cmds, []string{"kill-pane", "-t", s.rec.PaneID})
		if _, err := d.tm.Batch(ctx, cmds...); err != nil {
			if rerr := d.refresh(ctx); rerr != nil {
				return rpc.KillResult{}, errors.Join(err, rerr)
			}
			if _, alive := paneByID(d.panes, s.rec.PaneID); alive {
				return rpc.KillResult{}, err
			}
			nb = nil // the layout was repaired; leave the slot to it
		} else if shown {
			d.lay.slot = target
		}
	}
	s.rec.DesiredState = store.DesiredArchived
	s.rec.ArchivedAt = time.Now()
	d.deleteKV(ctx, kvRestorePrefix+s.rec.ID)
	d.deleteKV(ctx, kvInterruptedPrefix+s.rec.ID)
	d.deleteKV(ctx, kvSuspendedPrefix+s.rec.ID)
	s.suspending = false
	d.forgetContext(ctx, s)
	d.forgetUsage(s.rec.ID)
	d.save(ctx, s)
	for i, x := range d.sessions {
		if x == s {
			d.sessions = append(d.sessions[:i], d.sessions[i+1:]...)
			break
		}
	}
	d.log.Printf("session %s %q killed", short(s.rec.ID), s.rec.Name)
	d.addEvent(ctx, s, time.Now(), eventKindKill, "")
	if d.panes, err = d.queryPanes(ctx); err != nil {
		d.logOnce("list panes: %v", err)
	}
	d.shownAfterKill(ctx, nb)
	if flash {
		d.flash(ctx, d.killedMessage(s.rec.Name, res.NoRestore))
	}
	d.forgetExited(ctx)
	d.pruneArchived(ctx)
	return res, nil
}

// resumeByID resumes the session id, or the shown session when id is "".
func (d *Daemon) resumeByID(ctx context.Context, id string) error {
	var s *session
	if id == "" {
		if s = d.shownSession(); s == nil {
			return errors.New("no session is shown")
		}
	} else {
		var err error
		if s, err = d.resolve(id); err != nil {
			return err
		}
	}
	return d.resume(ctx, s)
}

// resume restarts claude for an exited session in place (respawn-pane -k
// keeps the pane id and @adhoc_sid) or, when the pane is gone (a suspended
// session, a closed window), in a new home window, then shows it (see
// ensureRunning). A running session is only shown.
func (d *Daemon) resume(ctx context.Context, s *session) error {
	if _, err := d.ensureRunning(ctx, s, ""); err != nil {
		return err
	}
	return d.show(ctx, s)
}

func (d *Daemon) rename(ctx context.Context, id, name string) error {
	s, err := d.resolve(id)
	if err != nil {
		return err
	}
	name = strings.TrimSpace(name)
	if err := validName(name); err != nil {
		return err
	}
	if d.nameTaken(name, s) {
		return d.errNameTaken(name)
	}
	s.rec.Name = name
	d.save(ctx, s)
	return nil
}

// setFocus selects the sidebar or the slot pane of the main window. It
// ends the grid first (the session the grid took out of the slot returns).
func (d *Daemon) setFocus(ctx context.Context, target string) error {
	if target == rpc.FocusToggle {
		target = rpc.FocusSidebar
		if d.focus == rpc.FocusSidebar {
			target = rpc.FocusSlot
		}
	}
	if err := d.leaveGrid(ctx, true); err != nil {
		return err
	}
	var pane string
	switch target {
	case rpc.FocusSidebar:
		pane = d.lay.sidebar
	case rpc.FocusSlot:
		pane = d.lay.slot
	default:
		return fmt.Errorf("unknown focus target %q", target)
	}
	if _, err := d.tm.Batch(ctx,
		[]string{"select-window", "-t", d.lay.mainW},
		[]string{"select-pane", "-t", pane}); err != nil {
		return err
	}
	d.focus = target
	return nil
}

// tmuxEvent handles `adhoc hook-tmux died <pane> <status> <signal>`. The
// pane is re-checked against list-panes so a late hook cannot mark a pane
// that was already respawned.
func (d *Daemon) tmuxEvent(ctx context.Context, p rpc.TmuxEventParams) error {
	if p.Kind != "died" {
		return fmt.Errorf("unknown tmux event %q", p.Kind)
	}
	pane, ok := paneByID(d.panes, p.Pane)
	if !ok || !pane.Dead {
		return nil
	}
	if pane.Role == tmux.RoleSidebar || pane.Role == tmux.RolePlaceholder || pane.Role == tmux.RoleTile {
		d.respawnRole(ctx, pane)
		return nil
	}
	for _, s := range d.sessions {
		if s.rec.ID == pane.SID && !s.suspending {
			before := snapshotOf(s)
			s.dead, s.missing, s.proc = true, false, nil
			s.info = status.ApplyDeath(s.info, p.Status, p.Signal, time.Now())
			d.commit(ctx, s, before, sourcePane)
			d.log.Printf("session %s exited: %s", short(s.rec.ID), s.info.Detail)
		}
	}
	if d.inGrid(pane.ID) {
		d.reconcileGrid(ctx) // the tile shows its placeholder right away
	}
	return nil
}
