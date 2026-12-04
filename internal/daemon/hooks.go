package daemon

// This file holds hook ingestion (spec §6.4 source 1, plan v0.2 Task 4):
// the hook.ingest handler queues events for one worker, which maps each
// event to a session (ADHOC_SID, then TMUX_PANE's @adhoc_sid, then the
// claude session id), folds it in with status.ApplyHook + status.Merge,
// records it in the event log and publishes. Spooled events (written by
// `adhoc hook` while the daemon was unreachable) are drained at startup and
// whenever the spool file is non-empty, in TS order. A SessionStart that
// carries a new claude session id (/clear, /resume) re-keys the session.
//
// Only the session's own claude may change its status: a claude started
// inside the session (e.g. `claude -p` run by the Bash tool) inherits
// ADHOC_SID, TMUX_PANE and the plugin dir, so its hooks carry the session's
// ids too. Events are checked against the pane's claude pid (fromOwnClaude)
// and foreign ones are dropped.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ChahwanSong/adhoc/internal/hook"
	"github.com/ChahwanSong/adhoc/internal/plugin"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/store"
)

const (
	// ingestQueue bounds hook events waiting for the worker. When it is
	// full, hook.ingest waits up to enqueueTimeout and then answers
	// hook.BusyAnswer, so `adhoc hook` spools the event (well inside its
	// own 300 ms deadline, so the event is never both queued and spooled).
	ingestQueue = 1024
	// enqueueTimeout bounds the wait for a slot in a full ingest queue.
	enqueueTimeout = 150 * time.Millisecond
	// ingestBatch is the most queued events applied under one d.mu hold
	// (one publish per batch).
	ingestBatch = 64
	// staleReplay: a spooled event older than this replays silently (its
	// state change is applied but notifies nobody: it is old news).
	staleReplay = 30 * time.Second
	// recentHooks is how many recent hook events are remembered to drop
	// duplicate deliveries (a hook that timed out after the daemon queued
	// its event, and spooled it too).
	recentHooks = 1024
	// defaultEventsLimit is session.events' default Limit.
	defaultEventsLimit = 50
	// pruneEvery: the event log is pruned to store.MaxEventsPerSession per
	// session after this many inserts (and at startup).
	pruneEvery = 256
	// maxEventDetail caps the detail text stored per event, in bytes.
	maxEventDetail = 160
)

// Event kinds the daemon records besides hook event names.
const (
	eventKindStatus = "status" // a state change from a non-hook source (sessions json, screen, pane death)
	eventKindTrust  = "trust"  // trust dialog auto-answer
	eventKindRekey  = "rekey"  // claude session id changed (/clear)
)

// Status sources passed to commit (they label recorded state changes).
const (
	sourceHook   = "hook"
	sourceProc   = "sessions json"
	sourceScreen = "screen"
	sourcePane   = "pane"
	// sourceRestore: restore decisions and launches (restore.go). They are
	// recorded with their own event kinds, not as status events.
	sourceRestore = "restore"
)

// installPlugin installs (or refreshes) the embedded claude plugin so its
// bin/adhoc symlink points at this binary (plan v0.2 Task 1: the daemon
// start also installs, idempotently). The launcher exports
// CLAUDE_CODE_PLUGIN_DIRS; the daemon never changes the tmux environment.
func (d *Daemon) installPlugin() {
	if d.p.DataDir == "" {
		return
	}
	if _, err := plugin.Install(d.p.DataDir, d.adhocBin, d.version); err != nil {
		d.log.Printf("install claude plugin: %v (status hooks may be stale)", err)
	}
}

// errIngestBusy makes `adhoc hook` spool the event (hook.BusyAnswer).
var errIngestBusy = errors.New(hook.BusyAnswer)

// enqueueHook is the hook.ingest handler: it decodes the event and hands it
// to the ingest worker. It never touches tmux or SQLite, so `adhoc hook`
// gets its answer in well under its deadline. Malformed or nameless events
// are dropped without an error (an error answer would not make the hook
// retry anyway). When the queue stays full for enqueueTimeout, or the
// worker has stopped (shutdown), it answers errIngestBusy and the hook
// spools the event for the next daemon to replay.
func (d *Daemon) enqueueHook(ctx context.Context, params []byte) error {
	ev, err := decode[hook.Event](params)
	if err != nil || ev.Event == "" {
		return nil
	}
	d.ingestMu.RLock()
	defer d.ingestMu.RUnlock()
	if d.ingestClosed || ctx.Err() != nil {
		return errIngestBusy
	}
	select {
	case d.ingest <- ev.Clip():
		return nil
	default:
	}
	t := time.NewTimer(enqueueTimeout)
	defer t.Stop()
	select {
	case d.ingest <- ev.Clip():
		return nil
	case <-t.C:
	case <-ctx.Done():
	case <-d.ingestStop:
	}
	return errIngestBusy
}

// ingestLoop applies queued hook events until ctx is done, up to
// ingestBatch events per d.mu hold and publish. On exit it stops
// enqueueHook and spools what is left in the queue, so events the hooks
// were told were delivered reach the next daemon.
func (d *Daemon) ingestLoop(ctx context.Context) {
	defer d.closeIngest()
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-d.ingest:
			d.mu.Lock()
			if !d.ready || ctx.Err() != nil {
				d.mu.Unlock()
				d.spoolEvent(ev)
				return
			}
			d.ingestLocked(ctx, ev)
		batch:
			for range ingestBatch - 1 {
				select {
				case ev := <-d.ingest:
					d.ingestLocked(ctx, ev)
				default:
					break batch
				}
			}
			d.publishSoon(ctx)
			d.mu.Unlock()
		}
	}
}

// closeIngest stops enqueueHook (waiting for handlers in flight) and spools
// the events still queued.
func (d *Daemon) closeIngest() {
	close(d.ingestStop)
	d.ingestMu.Lock()
	d.ingestClosed = true
	d.ingestMu.Unlock()
	n := 0
	for {
		select {
		case ev := <-d.ingest:
			d.spoolEvent(ev)
			n++
		default:
			if n > 0 {
				d.log.Printf("spooled %d queued hook events at shutdown", n)
			}
			return
		}
	}
}

// spoolEvent appends ev to the spool for the next daemon (best effort).
func (d *Daemon) spoolEvent(ev hook.Event) {
	if d.p.SpoolFile == "" {
		return
	}
	if err := hook.AppendSpool(d.p.SpoolFile, ev); err != nil {
		d.log.Printf("spool hook event %s: %v", ev.Event, err)
	}
}

// drainSpool replays the spool file, if it holds anything, in TS order.
// Callers hold d.mu; the caller publishes.
func (d *Daemon) drainSpool(ctx context.Context) {
	if d.p.SpoolFile == "" {
		return
	}
	if fi, err := os.Stat(d.p.SpoolFile); err != nil || fi.Size() == 0 {
		return
	}
	evs, err := hook.DrainSpool(d.p.SpoolFile)
	if err != nil {
		d.logOnce("drain hook spool: %v", err)
		return
	}
	slices.SortStableFunc(evs, func(a, b hook.Event) int { return cmp.Compare(a.TS, b.TS) })
	now := time.Now()
	for _, ev := range evs {
		if ev.Event != "" {
			// Old events (a long outage) update the state silently.
			d.muteNotes = now.Sub(ev.Time()) > staleReplay
			d.ingestLocked(ctx, ev.Clip())
		}
	}
	d.muteNotes = false
	if len(evs) > 0 {
		d.log.Printf("replayed %d spooled hook events", len(evs))
	}
}

// matchHook maps ev to a session: ADHOC_SID, then the @adhoc_sid of
// TMUX_PANE, then the stored claude session id. nil = no match.
func (d *Daemon) matchHook(ev hook.Event) (*session, string) {
	if ev.SID != "" {
		for _, s := range d.sessions {
			if s.rec.ID == ev.SID {
				return s, "sid"
			}
		}
	}
	if ev.Pane != "" {
		if p, ok := paneByID(d.panes, ev.Pane); ok && p.SID != "" {
			for _, s := range d.sessions {
				if s.rec.ID == p.SID {
					return s, "pane"
				}
			}
		}
	}
	if ev.SessionID != "" {
		for _, s := range d.sessions {
			if s.rec.ClaudeSessionID == ev.SessionID {
				return s, "session_id"
			}
		}
	}
	return nil, ""
}

// fromOwnClaude reports whether ev, mapped to s by how, was fired by s's
// own claude rather than a claude started inside the session (which
// inherits ADHOC_SID and TMUX_PANE). Callers hold d.mu.
//
//   - matched by the stored claude session id, or carrying it: the same
//     conversation
//   - ClaudePID 0 (unknown: the hook was reparented and CLAUDE_PID unset):
//     accepted, but never re-keys (see ingestLocked)
//   - ClaudePID equal to the recorded claude pid or the pane's pid (claude
//     is the pane command, spec §6.3)
//   - ClaudePID whose parent is the tmux server: the process of a pane with
//     this session's environment, e.g. just respawned (d.panes is stale)
//   - ClaudePID whose parent is the pane process when that runs another
//     program (a wrapper script that does not exec claude); a child running
//     the same program as the pane process is a nested claude
func (d *Daemon) fromOwnClaude(s *session, ev hook.Event, how string) bool {
	o := claudeOwner{claudeSessionID: s.rec.ClaudeSessionID, claudePID: s.rec.ClaudePID, serverPID: d.tmuxServerPID}
	if pane, ok := paneByID(d.panes, s.rec.PaneID); ok {
		o.panePID = pane.PID
	}
	return ownClaude(ev, how, o)
}

// claudeOwner is what ownClaude weighs a hook's claude against: the
// session's claude session id and pid, its pane's process (0 = unknown)
// and the tmux server pid (asked only when needed).
type claudeOwner struct {
	claudeSessionID string
	claudePID       int
	panePID         int
	serverPID       func() int
}

// ownClaude is the rule of fromOwnClaude, shared with session.context
// (which runs without d.mu on a ctxIndex).
func ownClaude(ev hook.Event, how string, o claudeOwner) bool {
	if how == "session_id" || (ev.SessionID != "" && ev.SessionID == o.claudeSessionID) {
		return true
	}
	pid := ev.ClaudePID
	if pid == 0 || (o.claudePID != 0 && pid == o.claudePID) {
		return true
	}
	if o.panePID > 0 && pid == o.panePID {
		return true
	}
	ppid := parentPID(pid)
	if ppid <= 1 {
		return false
	}
	if srv := o.serverPID(); srv > 0 && ppid == srv {
		return true
	}
	return o.panePID > 0 && ppid == o.panePID && !sameExe(pid, o.panePID)
}

// tmuxServerPID is the tmux server's pid: the parent of every pane
// process, found from any live pane and cached. 0 = unknown. Callers hold
// d.mu.
func (d *Daemon) tmuxServerPID() int {
	if d.serverPID == 0 {
		for _, p := range d.panes {
			if !p.Dead && p.PID > 0 {
				if pp := parentPID(p.PID); pp > 1 {
					d.serverPID = pp
					break
				}
			}
		}
	}
	return d.serverPID
}

// sameExe reports whether processes a and b run the same executable.
func sameExe(a, b int) bool {
	ea, err1 := os.Readlink("/proc/" + strconv.Itoa(a) + "/exe")
	eb, err2 := os.Readlink("/proc/" + strconv.Itoa(b) + "/exe")
	return err1 == nil && err2 == nil && ea == eb
}

// hookKey identifies one hook invocation: no claude starts the same hook
// event twice in the same nanosecond.
type hookKey struct {
	ts    int64
	event string
	pid   int
	agent string
	tool  string
}

// duplicate reports whether ev was already ingested (remembering it if
// not). A hook that timed out after the daemon queued its event also
// spools it; the replayed copy must not be applied twice. Callers hold
// d.mu.
func (d *Daemon) duplicate(ev hook.Event) bool {
	k := hookKey{ev.TS, ev.Event, ev.ClaudePID, ev.AgentID, ev.ToolName}
	if _, ok := d.recent[k]; ok {
		return true
	}
	if d.recent == nil {
		d.recent = make(map[hookKey]struct{}, recentHooks)
	}
	if len(d.recentRing) == recentHooks {
		delete(d.recent, d.recentRing[d.recentPos])
		d.recentRing[d.recentPos] = k
		d.recentPos = (d.recentPos + 1) % recentHooks
	} else {
		d.recentRing = append(d.recentRing, k)
	}
	d.recent[k] = struct{}{}
	return false
}

// ingestLocked folds one hook event into its session, records it and fires
// notifications. Callers hold d.mu and publish afterwards.
func (d *Daemon) ingestLocked(ctx context.Context, ev hook.Event) {
	if d.duplicate(ev) {
		return
	}
	s, how := d.matchHook(ev)
	if s == nil {
		d.unmatched++
		if d.unmatched == 1 || d.unmatched%100 == 0 {
			d.log.Printf("dropped %d unmatched hook events (last: %s sid=%q pane=%q session=%q)",
				d.unmatched, ev.Event, ev.SID, ev.Pane, short(ev.SessionID))
		}
		return
	}
	if ev.Event == hook.GuardAsk {
		// Not a Claude hook: the guard's record of an ask. Only the
		// session's own claude counts; it changes no status.
		if d.fromOwnClaude(s, ev, how) {
			d.ingestGuardAsk(ctx, s, ev)
		} else {
			d.foreign++
		}
		return
	}
	if d.git != nil && gitRefreshEvent(ev) {
		// Also for a claude running inside the session (dropped below):
		// its edits change the same files.
		cause := causeEdit
		if ev.ToolName == "Bash" {
			cause = causeShell // it may have run git init or git clone
		}
		d.git.request(time.Now(), s.rec.Cwd, cause)
	}
	// A report written by a claude running inside the session belongs to
	// the session too.
	d.registerReport(ev, s.rec.ID, s.rec.Cwd)
	if !d.fromOwnClaude(s, ev, how) {
		d.foreign++
		if d.foreign == 1 || d.foreign%100 == 0 {
			d.log.Printf("dropped %d hook events of a claude running inside a session (last: %s session %s, pid %d, claude session %s)",
				d.foreign, ev.Event, short(s.rec.ID), ev.ClaudePID, short(ev.SessionID))
		}
		return
	}
	before := snapshotOf(s)
	if ev.Event == hook.SessionStart && ev.ClaudePID != 0 {
		if how != "session_id" {
			d.rekey(ctx, s, ev)
		}
		// Spec §6.4: SessionStart records the claude pid and transcript.
		s.rec.ClaudePID = ev.ClaudePID
		s.claudeStart = pidStart(ev.ClaudePID)
		if ev.TranscriptPath != "" && ev.SessionID == s.rec.ClaudeSessionID {
			s.rec.TranscriptPath = ev.TranscriptPath
		}
	}
	switch {
	case s.dead || s.missing || s.suspending:
		// The pane is gone or dead: a late hook (SessionEnd, a final Stop)
		// must not override the exit status read from tmux. A suspending
		// session's SessionEnd is the suspend's own doing (suspend.go).
	case ev.Event == hook.SessionEnd && ev.Reason == hook.SourceClear:
		// /clear ends the conversation, not the process; the SessionStart
		// (clear) that follows carries the new session.
	default:
		now := time.Now()
		s.info = status.ApplyHook(s.info, ev, d.seenOnScreen(ctx, s))
		s.info = status.Merge(s.info, s.info.HookAt, s.proc, nil, now)
	}
	d.windowHookEvent(ctx, s, ev)
	if !internalAgentEvent(ev) {
		d.addEvent(ctx, s, ev.Time(), ev.Event, hookDetail(ev))
	}
	d.offNoticeDone(ctx, s, ev)
	d.commit(ctx, s, before, sourceHook)
	if ev.Event == hook.Stop || ev.Event == hook.SubagentStop || ev.Event == hook.StopFailure {
		// The turn's responses are in the transcript now.
		transcript := ""
		if ev.SessionID != "" && ev.SessionID == s.rec.ClaudeSessionID {
			transcript = ev.TranscriptPath
		}
		d.requestUsage(s, transcript)
	}
}

// internalAgentEvent reports a SubagentStart/Stop of a claude-internal
// agent (empty agent_type): ignored for status and, since claude runs one
// at the end of nearly every turn, not recorded in the event log either.
func internalAgentEvent(ev hook.Event) bool {
	return (ev.Event == hook.SubagentStart || ev.Event == hook.SubagentStop) && ev.AgentType == ""
}

// rekey follows a SessionStart whose claude session id differs from the
// stored one (/clear starts a new conversation in the same pane; /resume
// may switch to another): later resumes use the new id (spec §6.3).
func (d *Daemon) rekey(ctx context.Context, s *session, ev hook.Event) {
	if ev.SessionID == "" || ev.SessionID == s.rec.ClaudeSessionID {
		return
	}
	old := s.rec.ClaudeSessionID
	s.rec.ClaudeSessionID = ev.SessionID
	s.rec.TranscriptPath = ev.TranscriptPath
	d.log.Printf("session %s: claude session %s -> %s (%s)", short(s.rec.ID), short(old), short(ev.SessionID), ev.Source)
	d.addEvent(ctx, s, ev.Time(), eventKindRekey, fmt.Sprintf("%s → %s (%s)", short(old), short(ev.SessionID), ev.Source))
}

func (d *Daemon) pruneEvents(ctx context.Context) {
	if _, err := d.st.PruneEvents(ctx, store.MaxEventsPerSession); err != nil {
		d.logOnce("prune events: %v", err)
	}
}

// sessionEvents answers session.events. The session is resolved like
// IDParams (archived sessions are not reachable).
func (d *Daemon) sessionEvents(ctx context.Context, params []byte) (rpc.EventsResult, error) {
	p, err := decode[rpc.EventsParams](params)
	if err != nil {
		return rpc.EventsResult{}, err
	}
	d.mu.Lock()
	if !d.ready {
		d.mu.Unlock()
		return rpc.EventsResult{}, errors.New("daemon is not running")
	}
	s, err := d.resolve(p.ID)
	var id string
	if s != nil {
		id = s.rec.ID
	}
	d.mu.Unlock()
	if err != nil {
		return rpc.EventsResult{}, err
	}
	d.flushEvents(ctx) // the rows buffered so far belong to the answer
	limit := p.Limit
	if limit <= 0 {
		limit = defaultEventsLimit
	}
	rows, err := d.st.ListEvents(ctx, id, limit)
	if err != nil {
		return rpc.EventsResult{}, err
	}
	res := rpc.EventsResult{Events: make([]rpc.EventView, 0, len(rows))}
	for _, r := range rows {
		res.Events = append(res.Events, rpc.EventView{TS: r.TS, Kind: r.Kind, Detail: r.Detail})
	}
	return res, nil
}

// kvLastPrefix + session id = the session's last assistant message
// (status.Info.LastMessage), kept across daemon restarts.
const kvLastPrefix = "last/"

// toolEvents are the event kinds whose recorded detail starts with the
// tool name.
var toolEvents = map[string]bool{hook.PreToolUse: true, hook.PostToolUse: true,
	hook.PostToolUseFailure: true, hook.PermissionRequest: true}

// restoreHookInfo brings back the in-memory parts of s.info a restart
// loses: LastMessage from the store and, for a Working or NeedsInput
// session, Tool from the newest tool event in the event log. Called at
// startup.
func (d *Daemon) restoreHookInfo(ctx context.Context, s *session) {
	if v, err := d.st.GetKV(ctx, kvLastPrefix+s.rec.ID); err == nil {
		s.info.LastMessage = v
	} else if !errors.Is(err, store.ErrNotFound) {
		d.log.Printf("load last message of %s: %v", short(s.rec.ID), err)
	}
	if s.info.State != status.Working && s.info.State != status.NeedsInput {
		return
	}
	evs, err := d.st.ListEvents(ctx, s.rec.ID, 20)
	if err != nil {
		d.log.Printf("load events of %s: %v", short(s.rec.ID), err)
		return
	}
	for i := len(evs) - 1; i >= 0; i-- {
		switch {
		case toolEvents[evs[i].Kind]:
			s.info.Tool, _, _ = strings.Cut(evs[i].Detail, " · ")
			return
		case evs[i].Kind == hook.UserPromptSubmit, evs[i].Kind == hook.SessionStart:
			return // a turn boundary: no tool since
		}
	}
}

// saveLastMessage stores s's LastMessage when it changed from prev.
// Callers hold d.mu.
func (d *Daemon) saveLastMessage(ctx context.Context, s *session, prev string) {
	if s.info.LastMessage == prev {
		return
	}
	if err := d.st.SetKV(ctx, kvLastPrefix+s.rec.ID, s.info.LastMessage); err != nil {
		d.logOnce("store last message: %v", err)
	}
}

// hookDetail is the short human-readable detail recorded for ev.
func hookDetail(ev hook.Event) string {
	var parts []string
	add := func(s string) {
		if s = oneLine(s); s != "" {
			parts = append(parts, s)
		}
	}
	switch ev.Event {
	case hook.PreToolUse, hook.PostToolUse, hook.PermissionRequest:
		add(ev.ToolName)
	case hook.PostToolUseFailure:
		add(ev.ToolName)
		add(ev.Error)
	case hook.Notification:
		add(ev.NotificationType)
		add(ev.Message)
	case hook.SubagentStart, hook.SubagentStop:
		// The role (agent_type, e.g. "adhoc:reviewer") leads; a finished
		// agent adds the head of its result.
		if ev.AgentType == "" {
			add("internal")
		}
		add(ev.AgentType)
		add(short(ev.AgentID))
		if ev.Event == hook.SubagentStop && ev.AgentType != "" {
			add(ev.LastMessage)
		}
	case hook.Stop:
		if ev.BackgroundTasks > 0 {
			add(strconv.Itoa(ev.BackgroundTasks) + " background")
		}
		add(ev.LastMessage)
	case hook.StopFailure:
		add(ev.Error)
		add(ev.LastMessage)
	case hook.UserPromptSubmit:
		if ev.IsAutomaticTurn() {
			add("automatic turn")
		} else {
			add(ev.PromptHead)
		}
	case hook.SessionStart:
		add(ev.Source)
		add(short(ev.SessionID))
	case hook.SessionEnd:
		add(ev.Reason)
	}
	return strings.Join(parts, " · ")
}

// oneLine collapses whitespace runs (newlines included) into one space.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// clipBytes cuts s to at most n bytes on a rune boundary, marking a cut
// with "…".
func clipBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n - len("…")
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}
