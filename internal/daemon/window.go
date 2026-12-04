package daemon

// This file holds the maintenance window (v0.11, "점검 창", guardwin): a
// human opens it for one session from the popup (adhoc form window, M-i)
// with a code only the popup shows, naming a few non-critical inventory
// hosts and a duration. While it is open, the guard hook of that session's
// own main agent asks guard.window.check before it asks; a covered ask
// becomes no output (the guard never prints "allow").
//
// The window lives only in daemon memory (d.windows, under d.mu): nothing
// is written to the store, a file or a tmux option, so a crash, a reboot
// or a daemon restart closes it. guard.window.check sits on the path of a
// tool call, so it never takes d.mu: publishLocked stores an immutable
// winIndex it reads through an atomic pointer, like session.context.
//
// Coverage is the AND of the hook's guardwin.Covers, the daemon's
// guardwin.Covers against the window's frozen hosts, and strict identity:
// the hook's parent is the session's claude (same pid, same start time,
// same launch), no subagent, neither clock past the deadline, not idle.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/guardwin"
	"github.com/ChahwanSong/adhoc/internal/hook"
	"github.com/ChahwanSong/adhoc/internal/remote"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/store"
)

// Event kinds of the maintenance window.
const (
	eventKindGuardWindow  = "guard-window"
	eventKindGuardSkip    = "guard-skip"
	eventKindGuardRefused = "guard-window-refused"
)

// Notification kinds (debounce keys) of the maintenance window.
const (
	noteWindowEnding  = "window-ending"
	noteWindowEnded   = "window-ended"
	noteWindowRefused = "window-refused"
)

const (
	// nonceTTL bounds how long a prepare nonce may be used by open.
	nonceTTL = 2 * time.Minute
	// maxNonces caps the live nonces (the oldest is dropped).
	maxNonces = 8
	// windowWarnBefore: the toast before a window ends.
	windowWarnBefore = 2 * time.Minute
	// windowConfigEvery: how often windowTick re-reads [guard.window]
	// enable.
	windowConfigEvery = 5 * time.Second
	// windowSkipEventsMax caps the guard-skip events of one window (every
	// skip is recorded up to it; the close event counts the rest).
	windowSkipEventsMax = 500
)

// Reasons a window ends (guard-window event details).
const (
	whyExpired         = "expired"
	whyUser            = "closed by user"
	whyRestarted       = "claude restarted"
	whyClear           = "new conversation"
	whyResumed         = "resumed another conversation"
	whyRelaunched      = "relaunched"
	whySuspended       = "suspended"
	whyKilled          = "killed"
	whyExited          = "claude exited"
	whyQuit            = "adhoc quit"
	whyStopping        = "daemon stopping"
	whyDisabled        = "disabled in config"
	whyReplaced        = "replaced"
	refuseDisabled     = "maintenance windows are disabled in config.toml ([guard.window] enable = false)"
	refuseBG           = "background session"
	refuseNoClaude     = "no claude running"
	refuseNonce        = "nonce missing, expired or used"
	refuseChanged      = "session changed since the popup opened"
	refusePeer         = "peer unknown"
	refuseNotAdhoc     = "not the adhoc program"
	refuseNotPopup     = "not started by tmux display-popup"
	refuseEnv          = "has session or flow environment"
	refuseNoTTY        = "no terminal"
	refusePaneTTY      = "terminal is a pane, not a popup"
	refuseNotServerTTY = "terminal was not opened by adhoc's tmux server"
	refuseStdio        = "stdio is not the popup terminal"
	refuseNested       = "another terminal multiplexer is attached (allow_nested is off; set [guard.window] allow_nested = true if that is yours)"
	refuseClaudeClient = "a terminal attached to adhoc runs inside a session"
	refuseClients      = "cannot list the attached terminals"
	refuseNoDuration   = "that duration is not offered"
)

// guardWindow is one open window. It is never modified after it is
// opened (a change replaces it); live counters are in winStat.
type guardWindow struct {
	id             string // 8 hex digits, the winStats key
	sid            string
	launch         int
	claudePID      int
	claudeStart    string
	hosts          []string // canonical inventory names, sorted
	openedWall     time.Time
	openedMono     time.Duration
	dur            time.Duration
	modeAtOpen     string
	noPromptAtOpen bool
	openedBy       string
}

// winStat are a window's live counters, written by the lock-free check
// (under d.winStatMu).
type winStat struct {
	lastActive time.Duration
	skipped    int
	skippedBy  map[string]int // "gpu3 reboot" -> count
	warned     bool           // the T-2m toast was sent
	// skipEvents are the guard-skip events recorded, and unrecorded the
	// skips past windowSkipEventsMax (counted in the close event).
	skipEvents, unrecorded int
}

// winClock is the window clock: a monotonic reading (WSL sleep stops it)
// and the wall clock; a window expires on whichever passes first.
type winClock struct {
	mono func() time.Duration
	wall func() time.Time
}

func defaultWinClock() winClock {
	start := time.Now()
	return winClock{mono: func() time.Duration { return time.Since(start) }, wall: func() time.Time { return time.Now().Round(0) }}
}

// winCfg is the [guard.window] section as the check uses it.
type winCfg struct {
	enable      bool
	coverable   map[string]bool
	max         time.Duration
	noPromptMax time.Duration
	def         time.Duration
	idle        time.Duration
	allowNested bool
}

func makeWinCfg(g config.Guard) winCfg {
	w := g.Window
	return winCfg{enable: w.Enabled(), coverable: g.CoverableSet(), max: w.MaxDur(), noPromptMax: w.NoPromptMaxDur(),
		def: w.DefaultDur(), idle: w.IdleDur(), allowNested: w.AllowNested}
}

// winEntry is a window and its session's identity now, in a winIndex.
type winEntry struct {
	w           guardWindow
	claudePID   int
	claudeStart string
	launch      int
	kind        string
	liveAgents  int
	// mode and modeSeen are the session's last seen permission mode (a
	// check whose payload has none falls back to it).
	mode     string
	modeSeen bool
	gone     bool // pane dead or missing
}

// winIndex is the read-only view the check and the peer checks use.
type winIndex struct {
	bySID      map[string]winEntry
	claudePID  map[string]int // every session's claude pid (logging)
	claudePIDs map[int]string // claude pid -> session id (ancestry check)
	serverPID  int
	cfg        winCfg
	hosts      []remote.Host // the inventory, ShareCriticalRisk applied
	sockName   string        // adhoc's tmux socket name
}

// nonceRec is one prepare nonce, bound to the popup process and the
// session as it was.
type nonceRec struct {
	peerPID   int
	peerStart string
	sid       string
	launch    int
	claudePID int
	at        time.Time
}

// windowState is the daemon's maintenance-window state.
type windowState struct {
	windows map[string]*guardWindow // session id -> open window (d.mu)
	nonces  map[string]nonceRec     // (d.mu)
	ix      atomic.Pointer[winIndex]
	statMu  sync.Mutex
	stats   map[string]*winStat // window id -> counters (statMu)
	asks    guardAskLimit       // events the check records (statMu)
	clock   winClock
	proc    winProc
	// cfgAt is when windowTick last re-read [guard.window] (d.mu).
	cfgAt time.Time
}

func newWindowState() *windowState {
	return &windowState{windows: map[string]*guardWindow{}, nonces: map[string]nonceRec{}, stats: map[string]*winStat{},
		clock: defaultWinClock()}
}

// win returns the window state, creating it (tests build a Daemon by
// hand). Callers hold d.mu or run before Run.
func (d *Daemon) win() *windowState {
	if d.wins == nil {
		d.wins = newWindowState()
		d.wins.proc = procWin{d: d}
	}
	return d.wins
}

// deadline is how long w stays open while Claude can (or cannot) prompt.
func (w *guardWindow) deadline(noPrompt bool, cfg winCfg) time.Duration {
	dl := w.dur
	if noPrompt || w.noPromptAtOpen {
		dl = min(dl, cfg.noPromptMax)
	}
	return dl
}

// expired reports whether either clock passed dl since w opened.
func (w *guardWindow) expired(dl time.Duration, c winClock) bool {
	return c.mono()-w.openedMono >= dl || c.wall().Sub(w.openedWall) >= dl
}

// sessionNoPrompt reports whether s's claude, as last seen, cannot prompt.
func sessionNoPrompt(s *session) bool { return guardwin.NoPrompt(s.lastMode, s.lastModeSeen) }

// publishWinIndex stores a fresh winIndex. Callers hold d.mu (it runs from
// publishLocked).
func (d *Daemon) publishWinIndex() {
	ws := d.win()
	ix := &winIndex{
		bySID:      make(map[string]winEntry, len(ws.windows)),
		claudePID:  make(map[string]int, len(d.sessions)),
		claudePIDs: make(map[int]string, len(d.sessions)),
		serverPID:  d.tmuxServerPID(),
		cfg:        makeWinCfg(d.cfg.Guard),
		sockName:   d.p.Socket,
	}
	if d.hosts != nil {
		ix.hosts = remote.ShareCriticalRisk(d.hosts.hosts())
	}
	for _, s := range d.sessions {
		ix.claudePID[s.rec.ID] = s.rec.ClaudePID
		if s.rec.ClaudePID > 0 {
			ix.claudePIDs[s.rec.ClaudePID] = s.rec.ID
		}
		if w, ok := ws.windows[s.rec.ID]; ok {
			ix.bySID[s.rec.ID] = winEntry{w: *w, claudePID: s.rec.ClaudePID, claudeStart: s.claudeStart,
				launch: s.rec.LaunchCount, kind: s.rec.Kind, liveAgents: s.liveAgents, mode: s.lastMode, modeSeen: s.lastModeSeen,
				gone: s.dead || s.missing}
		}
	}
	ws.ix.Store(ix)
}

// critical reports whether the index's inventory makes host h critical
// (unknown hosts count as critical: never covered).
func (ix *winIndex) critical(h string) bool {
	for _, x := range ix.hosts {
		if guardwin.NormHost(x.Name) == guardwin.NormHost(h) {
			return x.IsCritical()
		}
	}
	return true
}

// windowCheck is guard.window.check. It never takes d.mu.
func (d *Daemon) windowCheck(ctx context.Context, p rpc.GuardWindowCheckParams) rpc.GuardWindowCheckResult {
	ws := d.wins
	if ws == nil {
		return rpc.GuardWindowCheckResult{}
	}
	ix := ws.ix.Load()
	if ix == nil || p.SID == "" || p.ClaudePID <= 1 {
		return rpc.GuardWindowCheckResult{}
	}
	// The caller must be the hook of that claude: its parent is the
	// claude pid it names, which is the session's claude.
	peer, ok := rpc.PeerFrom(ctx)
	if !ok {
		return rpc.GuardWindowCheckResult{}
	}
	st, ok := ws.proc.stat(peer.PID)
	if !ok || st.ppid != p.ClaudePID {
		return rpc.GuardWindowCheckResult{}
	}
	cpid, known := ix.claudePID[p.SID]
	if !known || cpid != p.ClaudePID {
		return rpc.GuardWindowCheckResult{}
	}
	covered, hosts, w := d.windowCovers(ix, p)
	summary := oneLine(p.Summary)
	now := ws.clock.wall()
	if covered {
		ws.statMu.Lock()
		stat := ws.stats[w.id]
		if stat == nil {
			// Closed since the index was published (open creates the
			// counters before it publishes): not covered.
			ws.statMu.Unlock()
			covered = false
		}
	}
	if covered {
		stat := ws.stats[w.id]
		stat.skipped++
		if stat.skippedBy == nil {
			stat.skippedBy = map[string]int{}
		}
		for _, r := range p.Refs {
			stat.skippedBy[r.Host+" "+r.Pattern]++
		}
		stat.lastActive = ws.clock.mono()
		record := stat.skipEvents < windowSkipEventsMax
		if record {
			stat.skipEvents++
		} else {
			stat.unrecorded++
		}
		ws.statMu.Unlock()
		if record {
			d.addEventID(ctx, p.SID, now, eventKindGuardSkip, "skipped (maintenance window): "+summary)
		}
		d.log.Printf("guard window %s: skipped %s", short(p.SID), summary)
		d.kickPublish()
		return rpc.GuardWindowCheckResult{Covered: true, Hosts: hosts, Logged: true}
	}
	if e, ok := ix.bySID[p.SID]; ok {
		ws.touch(e.w.id)
	}
	ws.statMu.Lock()
	record := ws.asks.allow(p.SID, summary, now)
	ws.statMu.Unlock()
	if record {
		d.addEventID(ctx, p.SID, now, eventKindGuardAsk, guardAskDetail(hook.Event{Message: summary, AgentID: p.AgentID,
			AgentType: p.AgentType, PermissionMode: modeOf(p.PermissionMode, p.ModeKnown)}))
	}
	return rpc.GuardWindowCheckResult{Logged: true}
}

func modeOf(mode string, known bool) string {
	if !known {
		return ""
	}
	return mode
}

// windowCovers is the daemon's half of the coverage rule (see the file
// comment).
func (d *Daemon) windowCovers(ix *winIndex, p rpc.GuardWindowCheckParams) (bool, []string, guardWindow) {
	ws := d.wins
	e, ok := ix.bySID[p.SID]
	if !ok || !ix.cfg.enable || e.gone || e.kind == store.KindBG {
		return false, nil, guardWindow{}
	}
	w := e.w
	if e.claudePID != p.ClaudePID || w.claudePID != p.ClaudePID || e.launch != w.launch ||
		e.claudeStart == "" || e.claudeStart != w.claudeStart {
		return false, nil, w
	}
	if st, ok := ws.proc.stat(p.ClaudePID); !ok || st.start != w.claudeStart {
		return false, nil, w
	}
	// Main agent only: no agent_id, and no subagent running (a subagent's
	// call that came without agent_id would look like the main agent's).
	if p.AgentID != "" || e.liveAgents > 0 {
		return false, nil, w
	}
	// The stricter of the payload's mode and the session's last seen one:
	// a payload without a mode counts as a Claude that cannot prompt (a
	// stale last-seen "default" must not lift the no-prompt cap). The
	// last seen mode alone is for display.
	noPrompt := guardwin.NoPrompt(p.PermissionMode, p.ModeKnown) || (e.modeSeen && guardwin.NoPrompt(e.mode, true))
	if w.expired(w.deadline(noPrompt, ix.cfg), ws.clock) {
		return false, nil, w
	}
	if ix.cfg.idle > 0 && ws.idleFor(w) >= ix.cfg.idle {
		return false, nil, w
	}
	if ok, _ := guardwin.Covers(p.Refs, guardwin.Scope{Hosts: w.hosts, Coverable: ix.cfg.coverable, NoPrompt: noPrompt}); !ok {
		return false, nil, w
	}
	for _, r := range p.Refs {
		if ix.critical(r.Host) {
			return false, nil, w
		}
	}
	return true, slices.Clone(w.hosts), w
}

// touch records activity of window id (a tool call of its session).
func (ws *windowState) touch(id string) {
	ws.statMu.Lock()
	defer ws.statMu.Unlock()
	if st := ws.stats[id]; st != nil {
		st.lastActive = ws.clock.mono()
	}
}

// idleFor is how long w saw no activity.
func (ws *windowState) idleFor(w guardWindow) time.Duration {
	ws.statMu.Lock()
	defer ws.statMu.Unlock()
	last := w.openedMono
	if st := ws.stats[w.id]; st != nil && st.lastActive > last {
		last = st.lastActive
	}
	return ws.clock.mono() - last
}

// stat returns a copy of window id's counters.
func (ws *windowState) stat(id string) winStat {
	ws.statMu.Lock()
	defer ws.statMu.Unlock()
	if st := ws.stats[id]; st != nil {
		c := *st
		c.skippedBy = maps2(st.skippedBy)
		return c
	}
	return winStat{}
}

func maps2(m map[string]int) map[string]int {
	out := make(map[string]int, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// kickPublish makes the status loop publish soon (the skipped count in
// the snapshot), without d.mu.
func (d *Daemon) kickPublish() { d.kickTick() }

// windowActivity records a tool call or prompt of s's own claude. Callers
// hold d.mu.
func (d *Daemon) windowActivity(s *session) {
	if w := d.win().windows[s.rec.ID]; w != nil {
		d.wins.touch(w.id)
	}
}

// windowView is w as the snapshot and the CLI show it. Callers hold d.mu.
func (d *Daemon) windowView(s *session, w *guardWindow) rpc.WindowView {
	cfg := makeWinCfg(d.cfg.Guard)
	np := sessionNoPrompt(s)
	mode := s.lastMode
	if !s.lastModeSeen {
		mode = ""
	}
	capped := ""
	if w.noPromptAtOpen && !np {
		capped = w.modeAtOpen
	}
	return rpc.WindowView{SID: s.rec.ID, Name: s.rec.Name, Hosts: slices.Clone(w.hosts), OpenedAt: w.openedWall,
		Until: w.openedWall.Add(w.deadline(np, cfg)), NoPrompt: np, CappedMode: capped, Mode: mode, Skipped: d.wins.stat(w.id).skipped}
}

// windowViewOf is s's window view, nil when none is open. Callers hold
// d.mu.
func (d *Daemon) windowViewOf(s *session) *rpc.WindowView {
	if d.wins == nil {
		return nil
	}
	w := d.wins.windows[s.rec.ID]
	if w == nil {
		return nil
	}
	v := d.windowView(s, w)
	return &v
}

// windowLabel is the border part of s's window (" · ⚒ 23m"), "" when none
// is open. No host names: the border colours the label by matching state
// words in this part. Callers hold d.mu.
func (d *Daemon) windowLabel(s *session) string {
	v := d.windowViewOf(s)
	if v == nil {
		return ""
	}
	return " · " + d.icons.Window + " " + leftText(v.Left(d.wins.clock.wall()))
}

// leftText is a remaining time as "23m" (ceil), or "<1m" under a minute
// (the border is not redrawn every second).
func leftText(left time.Duration) string {
	if left < time.Minute {
		return "<1m"
	}
	return fmt.Sprintf("%dm", int((left+time.Minute-1)/time.Minute))
}

// openWindows counts the open windows. Callers hold d.mu.
func (d *Daemon) openWindows() int {
	if d.wins == nil {
		return 0
	}
	return len(d.wins.windows)
}

// closeWindow ends s's window, if any: the only close path. It publishes
// the index at once, records the event, logs, and (unless quiet) flashes
// and queues a note. Callers hold d.mu.
func (d *Daemon) closeWindow(ctx context.Context, s *session, why string) bool {
	return d.closeWindowSID(ctx, s.rec.ID, s.rec.Name, why, false)
}

func (d *Daemon) closeWindowSID(ctx context.Context, sid, name, why string, quiet bool) bool {
	ws := d.win()
	w := ws.windows[sid]
	if w == nil {
		return false
	}
	delete(ws.windows, sid)
	d.publishWinIndex()
	st := ws.stat(w.id)
	ws.statMu.Lock()
	delete(ws.stats, w.id)
	ws.statMu.Unlock()
	var detail string
	switch why {
	case whyUser:
		detail = fmt.Sprintf("closed by user: %d skipped", st.skipped)
	case whyExpired:
		detail = fmt.Sprintf("expired: %d skipped", st.skipped)
	default:
		detail = fmt.Sprintf("ended (%s): %d skipped", why, st.skipped)
	}
	if st.unrecorded > 0 {
		detail += fmt.Sprintf(" (%d not recorded as events)", st.unrecorded)
	}
	d.addEventID(ctx, sid, ws.clock.wall(), eventKindGuardWindow, detail)
	d.log.Printf("guard window %s %q: %s (hosts %s)", short(sid), name, detail, strings.Join(w.hosts, ","))
	if quiet || why == whyReplaced {
		return true
	}
	msg := fmt.Sprintf("%s maintenance window on %s ended (%s): %d skipped", d.icons.Window, clipCells(name, 24), why, st.skipped)
	if top := topSkipped(st.skippedBy, 3); top != "" {
		msg += " (" + top + ")"
	}
	d.flash(ctx, msg)
	select {
	case d.notes <- note{session: sid, kind: noteWindowEnded, title: "adhoc: " + name, body: msg}:
	default:
	}
	return true
}

// topSkipped is the n most skipped "host pattern ×k".
func topSkipped(by map[string]int, n int) string {
	type kv struct {
		k string
		v int
	}
	var all []kv
	for k, v := range by {
		all = append(all, kv{k, v})
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].v != all[j].v {
			return all[i].v > all[j].v
		}
		return all[i].k < all[j].k
	})
	var parts []string
	for i, x := range all {
		if i == n {
			break
		}
		parts = append(parts, fmt.Sprintf("%s ×%d", x.k, x.v))
	}
	return strings.Join(parts, ", ")
}

// clipCells cuts s to n runes.
func clipCells(s string, n int) string {
	s = oneLine(s)
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// closeAllWindows ends every window (quit, daemon stop). Callers hold
// d.mu.
func (d *Daemon) closeAllWindows(ctx context.Context, why string, quiet bool) []string {
	if d.wins == nil {
		return nil
	}
	var closed []string
	for _, s := range d.sessions {
		if d.closeWindowSID(ctx, s.rec.ID, s.rec.Name, why, quiet) {
			closed = append(closed, s.rec.Name)
		}
	}
	for sid := range d.wins.windows {
		if d.closeWindowSID(ctx, sid, short(sid), why, quiet) {
			closed = append(closed, short(sid))
		}
	}
	return closed
}

// windowTick ends windows past their deadline, idle, of a claude that is
// gone or changed, or disabled in config, and toasts two minutes before
// the end. It runs from the status loop. Callers hold d.mu.
func (d *Daemon) windowTick(ctx context.Context) {
	ws := d.wins
	if ws == nil {
		return
	}
	d.windowEnableReread(false)
	if len(ws.windows) == 0 {
		return
	}
	cfg := makeWinCfg(d.cfg.Guard)
	byID := map[string]*session{}
	for _, s := range d.sessions {
		byID[s.rec.ID] = s
	}
	for sid, w := range ws.windows {
		s := byID[sid]
		if s == nil {
			d.closeWindowSID(ctx, sid, short(sid), whyKilled, false)
			continue
		}
		dl := w.deadline(sessionNoPrompt(s), cfg)
		switch {
		case !cfg.enable:
			d.closeWindow(ctx, s, whyDisabled)
		case w.expired(dl, ws.clock):
			d.closeWindow(ctx, s, whyExpired)
		case s.rec.LaunchCount != w.launch:
			d.closeWindow(ctx, s, whyRelaunched)
		case s.dead || s.missing:
			d.closeWindow(ctx, s, whyExited)
		case s.rec.ClaudePID != 0 && s.rec.ClaudePID != w.claudePID:
			d.closeWindow(ctx, s, whyRestarted)
		case cfg.idle > 0 && ws.idleFor(*w) >= cfg.idle:
			d.closeWindow(ctx, s, "idle "+guardwin.FormatDur(cfg.idle))
		default:
			left := dl - max(ws.clock.mono()-w.openedMono, ws.clock.wall().Sub(w.openedWall))
			if left <= windowWarnBefore {
				ws.statMu.Lock()
				warn := false
				if st := ws.stats[w.id]; st != nil {
					warn, st.warned = !st.warned, true
				}
				ws.statMu.Unlock()
				if warn {
					select {
					case d.notes <- note{session: sid, kind: noteWindowEnding,
						title: fmt.Sprintf("%s %s: maintenance window ends in 2m", d.icons.Window, clipCells(s.rec.Name, 24))}:
					default:
					}
				}
			}
		}
	}
}

// windowEnableReread re-reads [guard.window] enable and allow_nested from
// config.toml (every windowConfigEvery, or now when force), so the daemon
// follows the file without waiting for a launcher's reload, in both
// directions. A change republishes the winIndex, whose copy the lock-free
// peer checks read. A file that does not parse changes nothing. Callers
// hold d.mu.
func (d *Daemon) windowEnableReread(force bool) {
	ws := d.win()
	now := ws.clock.wall()
	if !force && now.Sub(ws.cfgAt) < windowConfigEvery && !now.Before(ws.cfgAt) {
		return
	}
	ws.cfgAt = now
	cfg, err := config.Load(d.p.ConfigFile)
	if err != nil {
		return
	}
	w, f := &d.cfg.Guard.Window, cfg.Guard.Window
	changed := w.Enabled() != f.Enabled() || w.AllowNested != f.AllowNested
	w.Enable, w.AllowNested = f.Enable, f.AllowNested
	if changed {
		d.publishWinIndex()
	}
}

// addEventID is addEvent for a session id, without d.mu (the lock-free
// check).
func (d *Daemon) addEventID(ctx context.Context, sid string, ts time.Time, kind, detail string) {
	d.addEvent(ctx, &session{rec: &store.Session{ID: sid}}, ts, kind, detail)
}

// refuseWindow records a refused open request: an event on the target
// session (if known), the log, a flash and a note. Callers hold d.mu.
func (d *Daemon) refuseWindow(ctx context.Context, s *session, reason string) error {
	name, sid := "?", ""
	if s != nil {
		name, sid = s.rec.Name, s.rec.ID
	}
	if sid != "" {
		d.addEventID(ctx, sid, d.win().clock.wall(), eventKindGuardRefused, "refused: "+reason)
	}
	d.log.Printf("guard window: refused a request for %s: %s", name, reason)
	d.flash(ctx, fmt.Sprintf("%s %s: maintenance window refused: %s", d.icons.Window, clipCells(name, 24), reason))
	select {
	case d.notes <- note{session: sid, kind: noteWindowRefused, title: "adhoc: " + name,
		body: fmt.Sprintf("%s maintenance window refused: %s", d.icons.Window, reason)}:
	default:
	}
	return errors.New(reason)
}

// windowTarget resolves the session a popup names ("" = the shown one).
// Callers hold d.mu.
func (d *Daemon) windowTarget(id string) (*session, error) {
	if strings.TrimSpace(id) == "" {
		if s := d.shownSession(); s != nil {
			return s, nil
		}
		return nil, errors.New("no session is shown")
	}
	return d.resolve(id)
}

// windowPrepare is guard.window.prepare after the peer checks (refusal
// set when they failed). Callers hold d.mu.
func (d *Daemon) windowPrepare(ctx context.Context, p rpc.GuardWindowPrepareParams, pi peerInfo, refusal string) (any, error) {
	s, err := d.windowTarget(p.SID)
	if refusal != "" {
		var target *session
		if err == nil {
			target = s
		}
		return nil, d.refuseWindow(ctx, target, refusal)
	}
	if err != nil {
		return nil, err
	}
	ws := d.win()
	d.windowEnableReread(true)
	cfg := makeWinCfg(d.cfg.Guard)
	res := rpc.GuardWindowPrepare{
		Session: rpc.GuardWindowSession{ID: s.rec.ID, Short: short(s.rec.ID), Name: s.rec.Name, Cwd: s.rec.Cwd, Kind: s.rec.Kind,
			ClaudeRunning: d.claudeAlive(s)},
		Mode: s.lastMode, ModeSeen: s.lastModeSeen, NoPrompt: sessionNoPrompt(s),
		Coverable: coverableList(cfg.coverable), NeverShort: slices.Clone(guardwin.NeverShort),
		Open: d.windowViewOf(s),
	}
	if !res.ModeSeen {
		res.Mode = ""
	}
	switch {
	case !cfg.enable:
		res.Refusal = refuseDisabled
	case s.rec.Kind == store.KindBG:
		res.Refusal = refuseBG
	case !res.Session.ClaudeRunning:
		res.Refusal = refuseNoClaude
	}
	if res.Refusal != "" {
		return res, nil
	}
	for _, dur := range guardwin.Durations(cfg.max, cfg.noPromptMax, res.NoPrompt) {
		res.Durations = append(res.Durations, int64(dur/time.Second))
	}
	def := min(cfg.def, guardwin.Cap(cfg.max, cfg.noPromptMax, res.NoPrompt))
	for _, sec := range res.Durations {
		if time.Duration(sec)*time.Second <= def {
			res.DefaultSec = sec
		}
	}
	if res.DefaultSec == 0 && len(res.Durations) > 0 {
		res.DefaultSec = res.Durations[0]
	}
	res.Hosts = d.windowHosts()
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	res.Nonce = hex.EncodeToString(nonce)
	if len(ws.nonces) >= maxNonces {
		oldest := ""
		for k, r := range ws.nonces {
			if oldest == "" || r.at.Before(ws.nonces[oldest].at) {
				oldest = k
			}
		}
		delete(ws.nonces, oldest)
	}
	ws.nonces[res.Nonce] = nonceRec{peerPID: pi.pid, peerStart: pi.start, sid: s.rec.ID, launch: s.rec.LaunchCount,
		claudePID: s.rec.ClaudePID, at: ws.clock.wall()}
	return res, nil
}

// coverableList is the coverable set in DefaultCoverable order, then the
// rest sorted.
func coverableList(set map[string]bool) []string {
	var out []string
	for _, n := range guardwin.DefaultCoverable {
		if set[n] {
			out = append(out, n)
		}
	}
	var rest []string
	for n := range set {
		if !slices.Contains(guardwin.DefaultCoverable, n) {
			rest = append(rest, n)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

// windowHosts are the inventory hosts as the popup lists them.
func (d *Daemon) windowHosts() []rpc.GuardWindowHost {
	if d.hosts == nil {
		return nil
	}
	orig := d.hosts.hosts()
	eff := remote.ShareCriticalRisk(orig)
	out := make([]rpc.GuardWindowHost, 0, len(eff))
	for i, h := range eff {
		v := rpc.GuardWindowHost{Name: h.Name, Group: h.Group, Risk: h.Risk, Eligible: true}
		switch {
		case strings.ContainsAny(h.Name, "*?![]"):
			v.Eligible, v.Why = false, "wildcard alias"
		case orig[i].IsCritical():
			v.Eligible, v.Why = false, "critical"
		case h.IsCritical():
			v.Eligible, v.Why = false, "same address as a critical host"
			for _, c := range orig {
				if c.IsCritical() && (strings.EqualFold(c.Address, h.Address) && c.Address != "" ||
					strings.EqualFold(c.Name, h.Address) || strings.EqualFold(c.Address, h.Name)) {
					v.Why = "same address as " + c.Name
					break
				}
			}
		}
		out = append(out, v)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Group != out[j].Group {
			return out[i].Group < out[j].Group
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// claudeAlive reports whether s's claude runs. Callers hold d.mu.
func (d *Daemon) claudeAlive(s *session) bool {
	if s.dead || s.missing || s.rec.ClaudePID <= 1 {
		return false
	}
	st, ok := d.win().proc.stat(s.rec.ClaudePID)
	return ok && st.start != ""
}

// windowOpen is guard.window.open after the peer checks. Callers hold
// d.mu.
func (d *Daemon) windowOpen(ctx context.Context, p rpc.GuardWindowOpenParams, pi peerInfo, refusal string) (any, error) {
	s, err := d.windowTarget(p.SID)
	if refusal != "" {
		var target *session
		if err == nil {
			target = s
		}
		return nil, d.refuseWindow(ctx, target, refusal)
	}
	if err != nil {
		return nil, err
	}
	ws := d.win()
	rec, ok := ws.nonces[p.Nonce]
	delete(ws.nonces, p.Nonce)
	switch {
	case p.Nonce == "" || !ok || rec.peerPID != pi.pid || rec.peerStart != pi.start || rec.sid != s.rec.ID ||
		ws.clock.wall().Sub(rec.at) > nonceTTL || ws.clock.wall().Before(rec.at.Add(-time.Second)):
		return nil, d.refuseWindow(ctx, s, refuseNonce)
	case rec.launch != s.rec.LaunchCount || rec.claudePID != s.rec.ClaudePID:
		return nil, d.refuseWindow(ctx, s, refuseChanged)
	}
	d.windowEnableReread(true)
	cfg := makeWinCfg(d.cfg.Guard)
	switch {
	case !cfg.enable:
		return nil, errors.New(refuseDisabled)
	case s.rec.Kind == store.KindBG:
		return nil, errors.New(refuseBG)
	case !d.claudeAlive(s):
		return nil, errors.New(refuseNoClaude)
	}
	if len(p.Hosts) == 0 {
		return nil, errors.New("tick at least one host")
	}
	eff := remote.ShareCriticalRisk(d.hosts.hosts())
	var hosts []string
	for _, h := range p.Hosts {
		var found *remote.Host
		for i := range eff {
			if guardwin.NormHost(eff[i].Name) == guardwin.NormHost(h) && !strings.ContainsAny(eff[i].Name, "*?![]") {
				found = &eff[i]
				break
			}
		}
		switch {
		case found == nil:
			return nil, d.refuseWindow(ctx, s, "unknown host "+oneLine(h))
		case found.IsCritical():
			return nil, d.refuseWindow(ctx, s, "critical host "+found.Name)
		}
		if !slices.Contains(hosts, found.Name) {
			hosts = append(hosts, found.Name)
		}
	}
	sort.Strings(hosts)
	noPrompt := sessionNoPrompt(s)
	dur := time.Duration(p.DurationSec) * time.Second
	if !slices.Contains(guardwin.Durations(cfg.max, cfg.noPromptMax, noPrompt), dur) {
		msg := refuseNoDuration
		if noPrompt {
			msg += fmt.Sprintf(" (at most %s while Claude cannot prompt)", guardwin.FormatDur(guardwin.Cap(cfg.max, cfg.noPromptMax, true)))
		}
		return nil, errors.New(msg)
	}
	st, ok := ws.proc.stat(s.rec.ClaudePID)
	if !ok || st.start == "" {
		return nil, errors.New(refuseNoClaude)
	}
	if s.claudeStart == "" {
		s.claudeStart = st.start
	}
	if s.claudeStart != st.start {
		return nil, errors.New(refuseNoClaude)
	}
	id := make([]byte, 4)
	if _, err := rand.Read(id); err != nil {
		return nil, err
	}
	mode := s.lastMode
	if !s.lastModeSeen {
		mode = "unknown"
	}
	if old := ws.windows[s.rec.ID]; old != nil {
		d.closeWindow(ctx, s, whyReplaced)
	}
	w := &guardWindow{
		id: hex.EncodeToString(id), sid: s.rec.ID, launch: s.rec.LaunchCount, claudePID: s.rec.ClaudePID, claudeStart: st.start,
		hosts: hosts, openedWall: ws.clock.wall(), openedMono: ws.clock.mono(), dur: dur, modeAtOpen: mode,
		noPromptAtOpen: noPrompt, openedBy: fmt.Sprintf("popup pid %d %s", pi.pid, pi.tty),
	}
	ws.windows[s.rec.ID] = w
	ws.statMu.Lock()
	ws.stats[w.id] = &winStat{lastActive: w.openedMono}
	ws.statMu.Unlock()
	d.publishWinIndex()
	d.addEventID(ctx, s.rec.ID, w.openedWall, eventKindGuardWindow,
		fmt.Sprintf("opened: %s for %s [mode %s] by %s", strings.Join(hosts, ","), guardwin.FormatDur(dur), mode, w.openedBy))
	d.log.Printf("guard window %s %q: opened on %s for %s [mode %s] by %s", short(s.rec.ID), s.rec.Name,
		strings.Join(hosts, ","), guardwin.FormatDur(dur), mode, w.openedBy)
	msg := fmt.Sprintf("%s maintenance window on %s: %s for %s", d.icons.Window, clipCells(s.rec.Name, 24),
		strings.Join(hosts, ","), guardwin.FormatDur(w.deadline(noPrompt, cfg)))
	switch {
	case !s.lastModeSeen:
		msg += " · Claude's mode is unknown (treated as unable to prompt)"
	case noPrompt:
		msg += " · Claude cannot prompt in " + mode
	}
	d.flash(ctx, msg)
	return d.windowView(s, w), nil
}

// windowClose is guard.window.close. Callers hold d.mu.
func (d *Daemon) windowClose(ctx context.Context, p rpc.GuardWindowCloseParams) (any, error) {
	res := rpc.GuardWindowCloseResult{Closed: []string{}}
	if p.All {
		for _, s := range d.sessions {
			if d.closeWindow(ctx, s, whyUser) {
				res.Closed = append(res.Closed, s.rec.Name)
			}
		}
		return res, nil
	}
	s, err := d.windowTarget(p.SID)
	if err != nil {
		return nil, err
	}
	if d.closeWindow(ctx, s, whyUser) {
		res.Closed = append(res.Closed, s.rec.Name)
	}
	return res, nil
}

// windowStatus is guard.window.status.
func (d *Daemon) windowStatus() rpc.GuardWindowStatus {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.windowStatusLocked()
}

// windowStatusLocked is windowStatus. Callers hold d.mu.
func (d *Daemon) windowStatusLocked() rpc.GuardWindowStatus {
	res := rpc.GuardWindowStatus{Windows: []rpc.WindowView{}}
	for _, s := range d.sessions {
		if v := d.windowViewOf(s); v != nil {
			res.Windows = append(res.Windows, *v)
		}
	}
	return res
}

// windowHookEvent follows an own-claude hook event of s: the permission
// mode, subagents, activity, and the SessionStart resets. Callers hold
// d.mu.
func (d *Daemon) windowHookEvent(ctx context.Context, s *session, ev hook.Event) {
	if ev.PermissionMode != "" {
		s.lastMode, s.lastModeAt, s.lastModeSeen = ev.PermissionMode, ev.Time(), true
	}
	switch ev.Event {
	case hook.SessionStart:
		if ev.Source != hook.SourceCompact {
			s.liveAgents = 0
		}
		if w := d.win().windows[s.rec.ID]; w != nil {
			switch {
			case ev.Source == hook.SourceClear:
				d.closeWindow(ctx, s, whyClear)
			case ev.Source == hook.SourceResume:
				// Claude's own /resume: another conversation, same pid.
				d.closeWindow(ctx, s, whyResumed)
			case ev.ClaudePID != 0 && ev.ClaudePID != w.claudePID:
				d.closeWindow(ctx, s, whyRestarted)
			}
		}
	case hook.SubagentStart:
		s.liveAgents++
	case hook.SubagentStop:
		if s.liveAgents > 0 {
			s.liveAgents--
		}
	case hook.Stop:
		// Only a Stop that carries background_tasks says how many
		// subagents still run: one without the field leaves the count.
		if ev.HasBackgroundTasks && ev.BackgroundTasks < s.liveAgents {
			s.liveAgents = ev.BackgroundTasks
		}
	case hook.PreToolUse:
		d.windowActivity(s)
	case hook.UserPromptSubmit:
		d.windowActivity(s)
	}
}
