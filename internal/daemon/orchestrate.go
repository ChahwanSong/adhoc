package daemon

// This file holds in-session orchestration (spec §6.6(a), plan v0.5 Tasks
// 2-3): the session.context answer for the sync UserPromptSubmit and
// SessionStart hooks, the per-session orchestrate flag (session.orchestrate,
// M-a), and the subagent cap a session's claude is launched with.
//
// session.context sits on the path of every user prompt, so it must answer
// in a few milliseconds even while d.mu is held for a slow tmux operation
// (a session launch takes far longer than the hook's 150 ms budget). It
// therefore never takes d.mu: publishLocked, which runs after every state
// change, stores an immutable ctxIndex (sessions, panes, the protocol text)
// that the handler reads through an atomic pointer. The index may trail the
// truth by one change; the own-claude check then falls back on the pane and
// tmux server pids exactly like ingest does.

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"time"

	"github.com/ChahwanSong/adhoc/internal/hook"
	"github.com/ChahwanSong/adhoc/internal/orchestrate"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/store"
)

// EnvMaxSubagents is claude's per-session cap on concurrently running
// subagents; adhoc sets it from the profile's max_subagents.
const EnvMaxSubagents = "CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS"

// eventKindOrchestrate records an orchestrate toggle in the event log.
const eventKindOrchestrate = "orchestrate"

// offNotice is injected once into the first user prompt after the flag
// was turned off in a conversation that received the protocol, so the
// model stops following the earlier injections. It must not contain
// orchestrate.Marker.
const offNotice = "[adhoc] Orchestration mode is now OFF for this session. " +
	"The earlier [adhoc] orchestration instructions no longer apply: handle requests directly " +
	"and use subagents only when the user asks for them."

// kvOrchOffPrefix + session id = the claude session id of a conversation
// that received the protocol when orchestration was turned off and has not
// had a user prompt since: the off notice is still owed after a restart.
const kvOrchOffPrefix = "orchestrate-off/"

// ctxIndex is the read-only view session.context answers from (see the
// file comment). It is never modified after it is published.
type ctxIndex struct {
	sessions  []ctxSession
	paneSID   map[string]string // pane id -> @adhoc_sid
	panePID   map[string]int    // pane id -> pid of the pane's process (live panes)
	serverPID int               // tmux server pid, 0 = unknown
}

// ctxSession is one session in a ctxIndex.
type ctxSession struct {
	id, claudeSessionID, paneID string
	claudePID                   int
	orchestrate                 bool
	// protocol is the session's orchestrate.Protocol: {{max_parallel}} is
	// capped by its subagent limit ("" when orchestrate is off).
	protocol string
}

// publishCtxIndex stores a fresh ctxIndex. Callers hold d.mu (it runs from
// publishLocked).
func (d *Daemon) publishCtxIndex() {
	ix := &ctxIndex{
		sessions:  make([]ctxSession, 0, len(d.sessions)),
		paneSID:   make(map[string]string, len(d.panes)),
		panePID:   make(map[string]int, len(d.panes)),
		serverPID: d.tmuxServerPID(),
	}
	for _, p := range d.panes {
		if p.SID != "" {
			ix.paneSID[p.ID] = p.SID
		}
		if !p.Dead && p.PID > 0 {
			ix.panePID[p.ID] = p.PID
		}
	}
	for _, s := range d.sessions {
		cs := ctxSession{
			id: s.rec.ID, claudeSessionID: s.rec.ClaudeSessionID, paneID: s.rec.PaneID,
			claudePID: s.rec.ClaudePID, orchestrate: s.rec.Orchestrate,
		}
		if cs.orchestrate {
			cs.protocol = d.protocolFor(s)
		}
		ix.sessions = append(ix.sessions, cs)
	}
	d.ctxIx.Store(ix)
}

// match maps ev to a session like matchHook: ADHOC_SID, then the pane's
// @adhoc_sid, then the claude session id. nil = no match.
func (ix *ctxIndex) match(ev hook.Event) (*ctxSession, string) {
	find := func(id string) *ctxSession {
		for i := range ix.sessions {
			if ix.sessions[i].id == id {
				return &ix.sessions[i]
			}
		}
		return nil
	}
	if ev.SID != "" {
		if s := find(ev.SID); s != nil {
			return s, "sid"
		}
	}
	if sid := ix.paneSID[ev.Pane]; ev.Pane != "" && sid != "" {
		if s := find(sid); s != nil {
			return s, "pane"
		}
	}
	if ev.SessionID != "" {
		for i := range ix.sessions {
			if ix.sessions[i].claudeSessionID == ev.SessionID {
				return &ix.sessions[i], "session_id"
			}
		}
	}
	return nil, ""
}

// own is fromOwnClaude for an index entry.
func (ix *ctxIndex) own(s ctxSession, ev hook.Event, how string) bool {
	return ownClaude(ev, how, claudeOwner{
		claudeSessionID: s.claudeSessionID,
		claudePID:       s.claudePID,
		panePID:         ix.panePID[s.paneID],
		serverPID:       func() int { return ix.serverPID },
	})
}

// sessionContext answers session.context without d.mu: the orchestration
// protocol for a user prompt or session start of an orchestrated session's
// own claude; nothing for automatic <task-notification> turns, other
// events, unknown sessions, nested claudes (fromOwnClaude) and sessions
// with the flag off, except the one-time offNotice after a switch-off.
func (d *Daemon) sessionContext(params []byte) (rpc.ContextResult, error) {
	p, err := decode[rpc.ContextParams](params)
	if err != nil {
		return rpc.ContextResult{}, err
	}
	ix := d.ctxIx.Load()
	if ix == nil {
		return rpc.ContextResult{}, nil // still starting
	}
	ev := hook.Event{Event: p.Event, SID: p.SID, Pane: p.Pane, ClaudePID: p.ClaudePID,
		PromptHead: p.PromptHead, SessionID: p.SessionID, Source: p.Source}.Clip()
	if !hook.WantsContext(ev) {
		return rpc.ContextResult{}, nil
	}
	s, how := ix.match(ev)
	if s == nil || !ix.own(*s, ev, how) {
		return rpc.ContextResult{}, nil
	}
	return rpc.ContextResult{Context: d.contextFor(*s, ev)}, nil
}

// contextFor decides the context for an own-claude event of s and
// remembers which conversation got the protocol. Every SessionStart
// (startup, resume, /clear, compact) gets the full protocol, and so does
// the first user prompt of a conversation that has not had it from this
// daemon; later user prompts get only orchestrate.Reminder, so the
// protocol is not repeated into the context on every prompt. Turning the
// flag off injects offNotice once into the next user prompt of the
// conversation that got the protocol; a new conversation (/clear) needs no
// notice.
func (d *Daemon) contextFor(s ctxSession, ev hook.Event) string {
	d.ctxMu.Lock()
	defer d.ctxMu.Unlock()
	if s.orchestrate {
		if conv, ok := d.injected[s.id]; ok && conv == ev.SessionID && ev.SessionID != "" && ev.Event == hook.UserPromptSubmit {
			return orchestrate.Reminder
		}
		d.injected[s.id] = ev.SessionID
		return s.protocol
	}
	if ev.Event != hook.UserPromptSubmit {
		return ""
	}
	conv, ok := d.injected[s.id]
	if !ok {
		return ""
	}
	delete(d.injected, s.id)
	if conv != ev.SessionID {
		return ""
	}
	return offNotice
}

// setOrchestrate answers session.orchestrate: it sets (or, with On nil,
// toggles) the flag of the session p.ID ("" = the shown one), persists it
// and flashes the new state. It takes effect from the session's next
// prompt; the snapshot published after the call shows it at once. Callers
// hold d.mu.
func (d *Daemon) setOrchestrate(ctx context.Context, p rpc.OrchestrateParams) (rpc.OrchestrateResult, error) {
	var s *session
	if p.ID == "" {
		if s = d.shownSession(); s == nil {
			return rpc.OrchestrateResult{}, errors.New("no session is shown")
		}
	} else {
		var err error
		if s, err = d.resolve(p.ID); err != nil {
			return rpc.OrchestrateResult{}, err
		}
	}
	on := !s.rec.Orchestrate
	if p.On != nil {
		on = *p.On
	}
	state := "off"
	if on {
		state = "on"
	}
	if on != s.rec.Orchestrate {
		s.rec.Orchestrate = on
		d.noteOffNotice(ctx, s)
		d.save(ctx, s)
		d.addEvent(ctx, s, time.Now(), eventKindOrchestrate, state)
		d.log.Printf("session %s: orchestration %s", short(s.rec.ID), state)
	}
	d.flash(ctx, fmt.Sprintf("%s orchestration %s for %s (from the next prompt)", d.icons.Orchestrate, state, oneLine(s.rec.Name)))
	return rpc.OrchestrateResult{ID: s.rec.ID, On: on}, nil
}

// noteOffNotice keeps the off notice owed to s's conversation across a
// daemon restart. Turning the flag off owes it to the conversation that got
// the protocol (from this daemon, else the session's current one: it got
// it at its last SessionStart or prompt while the flag was on); turning it
// on again cancels it. Callers hold d.mu.
func (d *Daemon) noteOffNotice(ctx context.Context, s *session) {
	key := kvOrchOffPrefix + s.rec.ID
	if s.rec.Orchestrate {
		if s.offOwed {
			d.deleteKV(ctx, key)
			s.offOwed = false
		}
		return
	}
	d.ctxMu.Lock()
	conv, ok := d.injected[s.rec.ID]
	if !ok && s.rec.ClaudeSessionID != "" {
		conv, ok = s.rec.ClaudeSessionID, true
		d.injected[s.rec.ID] = conv
	}
	d.ctxMu.Unlock()
	if ok && conv != "" {
		if err := d.st.SetKV(ctx, key, conv); err != nil {
			d.logOnce("store orchestration off notice: %v", err)
		}
		s.offOwed = true
	}
}

// loadOffNotice restores the off notice owed to s's conversation (see
// noteOffNotice) when the daemon starts. Callers hold d.mu.
func (d *Daemon) loadOffNotice(ctx context.Context, s *session) {
	conv, err := d.st.GetKV(ctx, kvOrchOffPrefix+s.rec.ID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return
	case err != nil:
		d.log.Printf("load orchestration off notice of %s: %v", short(s.rec.ID), err)
		return
	case s.rec.Orchestrate:
		d.deleteKV(ctx, kvOrchOffPrefix+s.rec.ID)
		return
	}
	d.ctxMu.Lock()
	d.injected[s.rec.ID] = conv
	d.ctxMu.Unlock()
	s.offOwed = true
}

// offNoticeDone drops the stored off notice of s once a user prompt of
// it was ingested: session.context answered that prompt first, so the
// notice was delivered then (the in-memory record still covers a context
// call that failed). Callers hold d.mu.
func (d *Daemon) offNoticeDone(ctx context.Context, s *session, ev hook.Event) {
	if !s.offOwed || s.rec.Orchestrate || ev.Event != hook.UserPromptSubmit || ev.IsAutomaticTurn() {
		return
	}
	d.ctxMu.Lock()
	_, owed := d.injected[s.rec.ID]
	d.ctxMu.Unlock()
	if !owed {
		d.deleteKV(ctx, kvOrchOffPrefix+s.rec.ID)
		s.offOwed = false
	}
}

// forgetContext drops the context bookkeeping of s, which is going away.
// Callers hold d.mu.
func (d *Daemon) forgetContext(ctx context.Context, s *session) {
	d.ctxMu.Lock()
	delete(d.injected, s.rec.ID)
	d.ctxMu.Unlock()
	if s.offOwed {
		d.deleteKV(ctx, kvOrchOffPrefix+s.rec.ID)
		s.offOwed = false
	}
}

// maxParallel is the {{max_parallel}} of s's protocol: the configured
// orchestration.max_parallel, capped by the session's subagent limit (the
// model must not be told to launch more agents at once than claude runs).
func (d *Daemon) maxParallel(s *session) int {
	n := d.cfg.Orchestration.MaxParallel
	if n <= 0 {
		n = orchestrate.DefaultMaxParallel
	}
	if lim := d.subagentLimit(s); lim > 0 && lim < n {
		n = lim
	}
	return n
}

// protocolFor is the orchestration protocol for s, cached per
// {{max_parallel}} until the configuration is reloaded. A bad
// protocol_file falls back to the built-in text; doctor.ConfigProblems
// reports it. Callers hold d.mu.
func (d *Daemon) protocolFor(s *session) string {
	n := d.maxParallel(s)
	if p, ok := d.protocols[n]; ok {
		return p
	}
	p, _ := orchestrate.Load(n, d.cfg.Orchestration.ProtocolFile)
	d.protocols[n] = p
	return p
}

// subagentLimit is the CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS value for s's
// claude, <= 0 for none: the value recorded at creation, or for a row from
// before v0.5 (0) the profile's current one.
func (d *Daemon) subagentLimit(s *session) int {
	if n := s.rec.MaxSubagents; n != 0 {
		return n
	}
	return d.cfg.Profile(s.rec.Profile).SubagentLimit()
}

// launchEnv is the environment a launch of s sets on its pane process on
// top of the server's: ADHOC_SID and the subagent cap.
func (d *Daemon) launchEnv(s *session) map[string]string {
	env := map[string]string{"ADHOC_SID": s.rec.ID}
	if n := d.subagentLimit(s); n > 0 {
		env[EnvMaxSubagents] = strconv.Itoa(n)
	}
	return env
}

// envArgs turns env into tmux "-e KEY=VALUE" arguments in key order.
func envArgs(env map[string]string) []string {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	args := make([]string, 0, 2*len(keys))
	for _, k := range keys {
		args = append(args, "-e", k+"="+env[k])
	}
	return args
}

// loadProtocol drops the cached protocols, so the next publish reads the
// orchestration config (protocol_file, max_parallel) afresh. Callers hold
// d.mu or own d.
func (d *Daemon) loadProtocol() {
	d.protocols = map[int]string{}
}
