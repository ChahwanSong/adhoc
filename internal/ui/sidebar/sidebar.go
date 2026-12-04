// Package sidebar is the Bubble Tea v2 UI of `adhoc sidebar`, the left pane
// of the main window (spec §6.9). Sessions and their order live in the
// daemon: the sidebar renders its snapshots (header counts, attention
// strip, the stable session list, key hints) in the snapshot's theme and
// sends user actions over RPC. View state is local: the fuzzy filter ('/'),
// the group-by-status view ('o'), the sessions marked for the grid view
// (Space; 'w' tiles them) and the cursor.
//
// Keys pressed before the first snapshot are queued and replayed once it
// arrives. Mouse: a click selects a row (a second click on it within
// doubleClick shows it), a click on an attention chip shows that session,
// the wheel moves the selection. Below compactHeight rows the layout turns
// compact (one line per session).
//
// In every tab (quit.go, v0.10.5) Ctrl+C detaches the client, Ctrl+D asks
// to quit adhoc, and < > = make the sidebar narrower, wider or the
// configured width again (persisted by the daemon).
//
// Tab switches to the Hosts tab (hosts.go, v0.7): the remote inventory
// with reachability, SSH windows and quick exec. M-h (a daemon focus
// request, Snapshot.TabSeq) opens it from anywhere. The Flows tab
// (flows.go, v0.8) follows the flow engine's flows and is always in the
// tab line, even before the first flow (v0.10.4); Tab cycles through the
// tabs of the tab line, Shift+Tab backwards.
package sidebar

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/ui/fuzzy"
	"github.com/ChahwanSong/adhoc/internal/ui/keys"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

const (
	// animInterval is the spinner's frame time; the needs_input pulse
	// changes shade every pulseFrames frames, so while nothing spins the
	// sidebar ticks only that often.
	animInterval    = 120 * time.Millisecond
	pulseFrames     = 4
	redialInterval  = 500 * time.Millisecond
	refreshInterval = 30 * time.Second // keeps elapsed times fresh
	callTimeout     = 3 * time.Second
	flashDuration   = 4 * time.Second
	// While the daemon is unreachable for longer than nudgeAfter the
	// sidebar pokes tmux every nudgeEvery (see nudgeTmux).
	nudgeAfter = time.Second
	nudgeEvery = 5 * time.Second
	// startGrace is how long the sidebar shows "starting…" while it has
	// never received a snapshot (the launcher waits as long for the daemon).
	startGrace = 5 * time.Second
	// maxPending caps the keys queued before the first snapshot (the
	// oldest are dropped).
	maxPending = 64
	// maxPendingAge drops the queued keys when the first snapshot comes
	// this long after the first of them (a daemon that was down for long;
	// the launcher waits daemonWait = 5 s).
	maxPendingAge = 15 * time.Second
	// doubleClick is the longest gap between two clicks on a row that
	// shows it.
	doubleClick = 400 * time.Millisecond
)

// Messages.
type (
	connMsg struct {
		client *rpc.Client
		ch     <-chan rpc.Snapshot
	}
	snapMsg struct {
		snap rpc.Snapshot
		ch   <-chan rpc.Snapshot
	}
	lostMsg      struct{}
	animMsg      struct{}
	refreshMsg   struct{}
	actionErrMsg struct{ err error }
	flashDoneMsg struct{ seq int }
)

type model struct {
	client *rpc.Client // nil while disconnected
	sock   string
	pop    popupEnv

	th     theme.Theme
	icons  theme.Icons
	width  int
	height int

	snap     rpc.Snapshot
	haveSnap bool
	cursor   int
	cursorID string

	online   bool
	lostAt   time.Time // first failed (re)dial of the current outage
	nudgedAt time.Time
	frame    int
	animOn   bool
	animStep int // frames the pending animation tick advances
	flash    string
	flashSeq int

	groups    bool              // group-by-status view ('o')
	marked    []string          // session ids marked for the grid (Space), in marking order
	filter    textinput.Model   // fuzzy filter ('/'); its value filters rows
	editing   bool              // the filter input has the keyboard
	pending   []tea.KeyPressMsg // keys pressed before the first snapshot
	pendingAt time.Time         // when the first of them was pressed

	clickAt time.Time // last left click on a row (double-click detection)
	clickID string

	// visible() result, valid while visOK: for the current snapshot (apply
	// clears it), query visQuery and grouping visGroups.
	visOK     bool
	visQuery  string
	visGroups bool
	visOrder  []int
	visMatch  map[int][]int

	// Hosts tab (hosts.go, v0.7): the active tab (rpc.TabSessions or
	// rpc.TabHosts), the selected row's key ("g:<group>" or "h:<host>")
	// and the folded groups.
	tab        string
	hostCursor string
	folded     map[string]bool

	// Flows tab (flows.go, v0.8): the selected row's key ("f:<flow>" or
	// "t:<flow>/<task>") and the flows the user folded (false) or
	// unfolded (true); the others follow flowExpanded's default.
	flowCursor string
	flowOpen   map[string]bool

	// Reports tab (reports.go, v0.9): the selected report's path.
	reportCursor string

	// The Sessions tab's "Claude BG" section (bg.go, v0.9): bgOn while
	// the cursor is in it (bgCursor 0 = its header, i+1 = background
	// session i), bgOpen while it is unfolded (folded by default).
	bgOn     bool
	bgCursor int
	bgOpen   bool
}

// Option configures New.
type Option func(*model)

// GroupByStatus starts the sidebar in the group-by-status view
// (ui.group_by_status); 'o' toggles it.
func GroupByStatus(on bool) Option { return func(m *model) { m.groups = on } }

// New returns the sidebar model. client is a connected daemon client
// (redialled via client.Path() when the connection drops); width is the
// configured sidebar width; th is used until a snapshot names the theme.
func New(client *rpc.Client, th theme.Theme, icons theme.Icons, width int, opts ...Option) tea.Model {
	m := &model{client: client, th: th, icons: icons, width: width, tab: rpc.TabSessions}
	m.filter = newFilterInput(th, icons)
	for _, o := range opts {
		o(m)
	}
	p, _ := paths.Resolve(os.Getenv)
	if client != nil {
		m.sock = client.Path()
	} else {
		m.sock = p.CtlSocket
	}
	m.pop = newPopupEnv(p.Socket)
	return m
}

func (m *model) Init() tea.Cmd {
	refresh := tea.Tick(refreshInterval, func(time.Time) tea.Msg { return refreshMsg{} })
	if m.client == nil {
		return tea.Batch(m.redial(0), refresh)
	}
	c := m.client
	return tea.Batch(func() tea.Msg {
		ch, err := c.Subscribe(context.Background())
		if err != nil {
			return lostMsg{}
		}
		return connMsg{c, ch}
	}, refresh)
}

// redial reconnects after delay. Only one subscription chain exists at a
// time: every lostMsg comes from the current chain and starts exactly one
// redial.
func (m *model) redial(delay time.Duration) tea.Cmd {
	sock := m.sock
	return tea.Tick(delay, func(time.Time) tea.Msg {
		if sock == "" {
			return lostMsg{}
		}
		c, err := rpc.Dial(sock, time.Second)
		if err != nil {
			return lostMsg{}
		}
		ch, err := c.Subscribe(context.Background())
		if err != nil {
			c.Close()
			return lostMsg{}
		}
		return connMsg{c, ch}
	})
}

func waitSnap(ch <-chan rpc.Snapshot) tea.Cmd {
	return func() tea.Msg {
		s, ok := <-ch
		if !ok {
			return lostMsg{}
		}
		return snapMsg{s, ch}
	}
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case connMsg:
		if m.client != nil && m.client != msg.client {
			m.client.Close()
		}
		m.client, m.online = msg.client, true
		m.lostAt = time.Time{}
		return m, waitSnap(msg.ch)
	case snapMsg:
		m.apply(msg.snap)
		cmds := []tea.Cmd{waitSnap(msg.ch), m.animate()}
		// Keys typed before the first snapshot act on it now, unless
		// the daemon took so long that they are stale.
		if now().Sub(m.pendingAt) <= maxPendingAge {
			for _, k := range m.pending {
				cmds = append(cmds, m.key(k))
			}
		}
		m.pending = nil
		return m, tea.Batch(cmds...)
	case lostMsg:
		if m.client != nil {
			m.client.Close()
			m.client = nil
		}
		m.online = false
		now := time.Now()
		if m.lostAt.IsZero() {
			m.lostAt = now
		}
		var nudge tea.Cmd
		if now.Sub(m.lostAt) >= nudgeAfter && now.Sub(m.nudgedAt) >= nudgeEvery {
			m.nudgedAt = now
			nudge = nudgeTmux(m.pop.socket)
		}
		return m, tea.Batch(m.redial(redialInterval), nudge)
	case animMsg:
		m.frame += max(m.animStep, 1)
		m.animOn = false
		return m, m.animate()
	case refreshMsg:
		return m, tea.Tick(refreshInterval, func(time.Time) tea.Msg { return refreshMsg{} })
	case actionErrMsg:
		return m, m.setFlash("! " + msg.err.Error())
	case infoMsg:
		return m, m.setFlash(msg.text)
	case reportURLCopiedMsg:
		return m, tea.Batch(tea.SetClipboard(msg.url), m.setFlash(msg.text))
	case flashDoneMsg:
		if msg.seq == m.flashSeq {
			m.flash = ""
		}
	case tea.KeyPressMsg:
		if s := msg.String(); !m.haveSnap && (s == "ctrl+c" || s == "ctrl+d") {
			// Detaching and quitting need no snapshot (nor a daemon).
			cmd, _ := m.commonKey(msg)
			return m, cmd
		}
		if !m.haveSnap {
			if len(m.pending) == maxPending {
				m.pending = m.pending[1:]
			}
			if len(m.pending) == 0 {
				m.pendingAt = now()
			}
			m.pending = append(m.pending, msg)
			return m, nil
		}
		return m, m.key(msg)
	case tea.PasteMsg:
		if m.editing {
			return m, m.filterInput(msg)
		}
	case tea.MouseClickMsg:
		if m.haveSnap && msg.Button == tea.MouseLeft {
			return m, m.click(msg.X, msg.Y)
		}
	case tea.MouseWheelMsg:
		switch msg.Button {
		case tea.MouseWheelUp:
			m.cursorStep(-1)
		case tea.MouseWheelDown:
			m.cursorStep(1)
		}
	}
	return m, nil
}

// animate schedules the next spinner/pulse frame while anything animates.
func (m *model) animate() tea.Cmd {
	if m.animOn {
		return nil
	}
	step := animSteps(m.snap)
	if m.tab == rpc.TabFlows && len(m.snap.Grid) == 0 {
		// The Flows tab spins for running flows, not for sessions.
		step = flowsAnimating(m.snap)
	}
	if m.tab == rpc.TabReports {
		step = 0 // nothing moves in the Reports tab
	}
	if step == 0 {
		return nil
	}
	m.animOn, m.animStep = true, step
	return tea.Tick(time.Duration(step)*animInterval, func(time.Time) tea.Msg { return animMsg{} })
}

// animSteps is how many animation frames the next tick advances: 1 while a
// spinner turns (a working session or a running agent), pulseFrames while only a needs_input
// icon pulses (it changes shade no more often), 0 when nothing animates or
// the sidebar is out of sight behind the grid view (the snapshot after the
// grid closes starts it again).
func animSteps(s rpc.Snapshot) int {
	if len(s.Grid) > 0 {
		return 0
	}
	steps := 0
	for _, v := range s.Sessions {
		for _, a := range v.Agents {
			if a.State == rpc.AgentRunning {
				return 1 // its tree spinner
			}
		}
		switch v.State {
		case string(status.Working):
			return 1
		case string(status.NeedsInput):
			steps = pulseFrames
		}
	}
	return steps
}

// apply installs a snapshot, keeping the cursor on the same session id
// (rows never reorder on status changes, but they can be added, removed,
// pinned or moved). When the shown session changes (M-j, M-1, a new
// session, ...) the cursor follows it, so the selection bar marks what the
// slot displays. The snapshot's theme (ui.theme) restyles the sidebar.
func (m *model) apply(s rpc.Snapshot) {
	shownChanged := !m.haveSnap || s.Shown != m.snap.Shown
	// A focus request for a tab (M-h) switches to it; Tab in the sidebar
	// switches locally, so only a new request counts. A sidebar that has
	// no snapshot yet (just started, still dialing the daemon) follows the
	// last request: M-h pressed before it subscribed must not be lost.
	if s.Tab != "" && s.TabSeq != 0 && (!m.haveSnap || s.TabSeq != m.snap.TabSeq) {
		defer m.setTab(s.Tab)
	}
	// The host cursor follows the SSH window put in the slot.
	if s.ShownSSH != "" && (!m.haveSnap || s.ShownSSH != m.snap.ShownSSH) {
		m.hostCursor = "h:" + s.ShownSSH
	}
	// Where the cursor's row is on screen, in case its session goes.
	pos := -1
	if m.haveSnap {
		order, _ := m.visible()
		pos = slices.Index(order, m.cursor)
	}
	if s.Theme != "" && s.Theme != m.th.Name {
		m.th = theme.ByName(s.Theme)
		styleFilterInput(&m.filter, m.th)
	}
	bgSel := m.bgSelectedID()
	m.snap, m.haveSnap = s, true
	m.visOK = false
	m.followBG(bgSel)
	m.fixBG()
	defer m.keepVisible()
	m.marked = slices.DeleteFunc(m.marked, func(id string) bool {
		return !slices.ContainsFunc(s.Sessions, func(v rpc.SessionView) bool { return v.ID == id })
	})
	n := len(s.Sessions)
	if n == 0 {
		m.cursor, m.cursorID = 0, ""
		return
	}
	target := m.cursorID
	if shownChanged && s.Shown != "" {
		target = s.Shown
		m.bgOn = false // the cursor follows the shown session
	}
	if i := slices.IndexFunc(s.Sessions, func(v rpc.SessionView) bool { return v.ID == target }); i >= 0 {
		m.cursor = i
	} else if order, _ := m.visible(); pos >= 0 && len(order) > 0 {
		// The session under the cursor is gone (killed): select the row
		// that now takes its place on screen, which in the grouped or
		// filtered view is not the next one in the stable order.
		m.cursor = order[min(pos, len(order)-1)]
	}
	m.cursor = min(max(m.cursor, 0), n-1)
	m.cursorID = s.Sessions[m.cursor].ID
}

// selected is the session under the cursor, if it is visible (a filter
// may hide every row).
func (m *model) selected() (rpc.SessionView, bool) {
	if m.cursor < 0 || m.cursor >= len(m.snap.Sessions) {
		return rpc.SessionView{}, false
	}
	if order, _ := m.visible(); !slices.Contains(order, m.cursor) {
		return rpc.SessionView{}, false
	}
	return m.snap.Sessions[m.cursor], true
}

// move puts the cursor on session index to (clamped).
func (m *model) move(to int) {
	n := len(m.snap.Sessions)
	if n == 0 {
		return
	}
	m.cursor = min(max(to, 0), n-1)
	m.cursorID = m.snap.Sessions[m.cursor].ID
}

// step moves the cursor delta rows through the visible rows (display
// order), stopping at the ends.
func (m *model) step(delta int) {
	order, _ := m.visible()
	if len(order) == 0 {
		return
	}
	i := slices.Index(order, m.cursor)
	if i < 0 {
		i = 0
	} else {
		i = min(max(i+delta, 0), len(order)-1)
	}
	m.move(order[i])
}

// stepTo puts the cursor on the first (end false) or last visible row.
func (m *model) stepTo(end bool) {
	order, _ := m.visible()
	if len(order) == 0 {
		return
	}
	if end {
		m.move(order[len(order)-1])
	} else {
		m.move(order[0])
	}
}

// keepVisible moves the cursor to the first visible row when the filter
// hides the selected one.
func (m *model) keepVisible() {
	order, _ := m.visible()
	if len(order) > 0 && !slices.Contains(order, m.cursor) {
		m.move(order[0])
	}
}

// query is the filter text.
func (m *model) query() string { return strings.TrimSpace(m.filter.Value()) }

// visible lists the sessions shown, in display order: those the filter
// matches (matchSession), grouped by status in the group-by-status view.
// match holds the name match positions. The result is cached until the
// snapshot, the query or the grouping changes; callers must not modify it.
func (m *model) visible() (order []int, match map[int][]int) {
	q := m.query()
	if m.visOK && m.visQuery == q && m.visGroups == m.groups {
		return m.visOrder, m.visMatch
	}
	order = make([]int, 0, len(m.snap.Sessions))
	for i, v := range m.snap.Sessions {
		if q != "" {
			pos, ok := matchSession(q, v)
			if !ok {
				continue
			}
			if len(pos) > 0 {
				if match == nil {
					match = map[int][]int{}
				}
				match[i] = pos
			}
		}
		order = append(order, i)
	}
	if m.groups {
		slices.SortStableFunc(order, func(a, b int) int {
			return groupOf(m.snap.Sessions[a]) - groupOf(m.snap.Sessions[b])
		})
	}
	m.visOK, m.visQuery, m.visGroups, m.visOrder, m.visMatch = true, q, m.groups, order, match
	return order, match
}

// matchSession matches the filter query q against a session term by term
// (whitespace separated), like the palette: each term must match the name
// (its positions are highlighted) or else the folder, so "api ops" finds
// api-refactor in ~/ops.
func matchSession(q string, v rpc.SessionView) (namePos []int, ok bool) {
	name, dir := displayName(v.Name), shortPath(v.Cwd)
	for _, term := range strings.Fields(q) {
		if _, pos, ok := fuzzy.Match(term, name); ok {
			namePos = append(namePos, pos...)
			continue
		}
		if _, _, ok := fuzzy.Match(term, dir); !ok {
			return nil, false
		}
	}
	slices.Sort(namePos)
	return slices.Compact(namePos), true
}

// keyName normalises a key press: printable runes go through keys.Latin so
// Hangul-mode jamo act like their Latin keys (Shift+jamo like the upper
// case letter, when the terminal reports Shift); others use tea's names
// ("enter", "up", "esc", ...).
func keyName(k tea.KeyPressMsg) string {
	if rs := []rune(k.Text); len(rs) == 1 && k.Mod&^tea.ModShift == 0 {
		l := keys.Latin(rs[0])
		if l != rs[0] && k.Mod&tea.ModShift != 0 {
			l = unicode.ToUpper(l)
		}
		return string(l)
	}
	return k.String()
}

func (m *model) key(k tea.KeyPressMsg) tea.Cmd {
	if m.editing {
		return m.filterKey(k)
	}
	if cmd, ok := m.commonKey(k); ok {
		return cmd
	}
	switch m.tab {
	case rpc.TabHosts:
		return m.hostKey(k)
	case rpc.TabFlows:
		return m.flowKey(k)
	case rpc.TabReports:
		return m.reportKey(k)
	}
	if m.bgOn {
		if cmd, ok := m.bgKey(k); ok {
			return cmd
		}
	}
	switch keyName(k) {
	case "tab":
		m.cycleTab(1)
	case "shift+tab":
		m.cycleTab(-1)
	case "N":
		return m.pop.open(popupFlowNew())
	case "j", "down":
		if !m.stepIntoBG() {
			m.step(1)
		}
	case "k", "up":
		m.step(-1)
	case "home":
		m.stepTo(false)
	case "G", "end":
		m.stepTo(true)
	case "g": // also ㅎ: the git popup (status, diff, log, commit, push)
		// Opened even without a badge (not polled yet, or a folder that
		// became a repository since the last check): the view itself says
		// when the directory is not in a git work tree.
		if v, ok := m.selected(); ok {
			return m.pop.open(popupGit(v))
		}
	case "/":
		m.editing = true
		m.filter.CursorEnd()
		return m.filter.Focus()
	case "esc":
		if m.query() != "" {
			m.clearFilter()
			return nil
		}
		if len(m.marked) > 0 {
			m.marked = nil
			return nil
		}
		return m.call(rpc.MethodUIFocus, rpc.FocusParams{Target: rpc.FocusSlot})
	case " ", "space":
		if v, ok := m.selected(); ok {
			return m.mark(v)
		}
	case "w": // also ㅈ
		return m.grid()
	case "q":
		return m.call(rpc.MethodUIFocus, rpc.FocusParams{Target: rpc.FocusSlot})
	case "o":
		m.groups = !m.groups
	case "?":
		return m.pop.open(popupHelp())
	case "n":
		return m.pop.open(popupNew())
	case "enter":
		if v, ok := m.selected(); ok {
			return m.activate(v)
		}
	case "p":
		if v, ok := m.selected(); ok {
			return m.call(rpc.MethodSessionPin, rpc.PinParams{ID: v.ID, Pinned: !v.Pinned})
		}
	case "a": // also ㅁ: orchestration on/off (from the session's next prompt)
		if v, ok := m.selected(); ok {
			on := !v.Orchestrate
			return m.call(rpc.MethodSessionOrchestrate, rpc.OrchestrateParams{ID: v.ID, On: &on})
		}
	case "J", "shift+down":
		// Shift+↓/↑ also work in Hangul IME mode, where Shift+j gives ㅓ
		// like j does.
		return m.reorder(1)
	case "K", "shift+up":
		return m.reorder(-1)
	case "r":
		if v, ok := m.selected(); ok {
			return m.pop.open(popupRename(v))
		}
	case "x":
		if v, ok := m.selected(); ok {
			return m.pop.open(popupKill(v))
		}
	case "R":
		if v, ok := m.selected(); ok {
			return m.call(rpc.MethodSessionResume, rpc.IDParams{ID: v.ID})
		}
	case "z": // also ㅋ: suspend (stop claude to free memory; showing resumes it)
		if v, ok := m.selected(); ok {
			return m.suspend(v)
		}
	case "l": // also ㅣ (keyName maps Hangul jamo)
		if v, ok := m.selected(); ok {
			return m.pop.open(popupEvents(v))
		}
	case "m": // also ㅡ: the maintenance-window popup (hosts, duration, code)
		if v, ok := m.selected(); ok && v.Kind != rpc.KindBG {
			return m.pop.open(popupWindow(v))
		}
	}
	return nil
}

// reorder moves the selected session past the next displayed row below
// (dir 1) or above (-1) it. The daemon moves a session within its pinned
// or unpinned group of the stable order (session.move), while the list may
// hide rows (filter) or group them by status, so the delta is the distance
// in the stable order to that displayed neighbour; hidden rows in between
// keep their relative order. A neighbour in the other pin group, or in
// another status group of the grouped view, means the row is already at
// that end of its group: nothing moves.
func (m *model) reorder(dir int) tea.Cmd {
	order, _ := m.visible()
	i := slices.Index(order, m.cursor)
	j := i + dir
	if i < 0 || j < 0 || j >= len(order) {
		return nil
	}
	cur, nb := m.snap.Sessions[order[i]], m.snap.Sessions[order[j]]
	if cur.Pinned != nb.Pinned || (m.groups && groupOf(cur) != groupOf(nb)) {
		return nil
	}
	return m.call(rpc.MethodSessionMove, rpc.MoveParams{ID: cur.ID, Delta: order[j] - order[i]})
}

// mark toggles v's mark for the grid view and moves to the next row, so a
// run of sessions is marked with repeated Space. A grid holds at most
// rpc.MaxGrid sessions.
func (m *model) mark(v rpc.SessionView) tea.Cmd {
	if i := slices.Index(m.marked, v.ID); i >= 0 {
		m.marked = slices.Delete(m.marked, i, i+1)
	} else {
		if len(m.marked) == rpc.MaxGrid {
			return func() tea.Msg {
				return actionErrMsg{fmt.Errorf("a grid holds %d sessions; Space unmarks one", rpc.MaxGrid)}
			}
		}
		m.marked = append(m.marked, v.ID)
	}
	m.step(1)
	return nil
}

// grid is 'w': the grid view of the marked sessions, in the sidebar's
// order (the same set again leaves it), or with nothing marked the
// daemon's toggle. The marks are cleared.
func (m *model) grid() tea.Cmd {
	var ids []string
	for _, v := range m.snap.Sessions {
		if slices.Contains(m.marked, v.ID) {
			ids = append(ids, v.ID)
		}
	}
	m.marked = nil
	return m.call(rpc.MethodGridToggle, rpc.GridParams{IDs: ids})
}

// suspend is 'z' (v0.10): session.suspend for v, which stops its claude
// to free memory (showing it resumes it). A refusal (busy, shown, in the
// grid, not running) is flashed like a failed call, in its short form that
// fits the footer; success and "already suspended" are flashed too.
func (m *model) suspend(v rpc.SessionView) tea.Cmd {
	c, id := m.client, v.ID
	return func() tea.Msg {
		if c == nil {
			return actionErrMsg{errors.New("daemon not connected")}
		}
		ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
		defer cancel()
		var res rpc.SuspendResult
		if err := c.Call(ctx, rpc.MethodSessionSuspend, rpc.SuspendParams{IDs: []string{id}}, &res); err != nil {
			return actionErrMsg{err}
		}
		if len(res.Refused) > 0 {
			r := res.Refused[0]
			why := r.Short
			if why == "" {
				why = r.Reason
			}
			return actionErrMsg{errors.New(cleanLine(why))}
		}
		if len(res.Already) > 0 {
			return infoMsg{"already suspended · Enter resumes"}
		}
		return infoMsg{"suspended · Enter resumes"}
	}
}

// activate is Enter on a row: resume restarts an exited session (or one
// without a pane, such as a suspended one) and then shows it; showing
// starts only a suspended session.
func (m *model) activate(v rpc.SessionView) tea.Cmd {
	if v.Dead || v.State == string(status.Exited) {
		return m.call(rpc.MethodSessionResume, rpc.IDParams{ID: v.ID})
	}
	return m.call(rpc.MethodSessionShow, rpc.IDParams{ID: v.ID})
}

// filterKey handles a key while the filter input has the keyboard: Enter
// keeps the filter and returns to the list, Esc (or Ctrl+C) clears it,
// ↑/↓ move through the matches; everything else edits the query (Hangul
// typed as is: the filter does 초성 search).
func (m *model) filterKey(k tea.KeyPressMsg) tea.Cmd {
	switch k.String() {
	case "esc", "ctrl+c":
		m.clearFilter()
		return nil
	case "enter":
		m.editing = false
		m.filter.Blur()
		return nil
	case "up", "ctrl+p":
		m.cursorStep(-1)
		return nil
	case "down", "ctrl+n":
		m.cursorStep(1)
		return nil
	}
	return m.filterInput(k)
}

// cursorStep moves the cursor of the active tab delta rows.
func (m *model) cursorStep(delta int) {
	switch m.tab {
	case rpc.TabHosts:
		m.hostStep(delta)
	case rpc.TabFlows:
		m.flowStep(delta)
	case rpc.TabReports:
		m.reportStep(delta)
	default:
		if m.bgOn {
			m.bgStep(delta)
		} else if delta < 0 || !m.stepIntoBG() {
			m.step(delta)
		}
	}
}

// filterInput feeds msg to the filter input; a changed query puts the
// cursor on the first match.
func (m *model) filterInput(msg tea.Msg) tea.Cmd {
	before := m.filter.Value()
	var cmd tea.Cmd
	m.filter, cmd = m.filter.Update(msg)
	if m.filter.Value() != before {
		switch m.tab {
		case rpc.TabHosts:
			m.firstHostRow()
		case rpc.TabFlows:
			m.flowMove(m.flowRows(), 0)
		case rpc.TabReports:
			m.reportMove(m.reportRows(), 0)
		default:
			m.bgOn = false
			m.stepTo(false)
		}
	}
	return cmd
}

// clearFilter empties and closes the filter; the cursor stays on the
// session it was on.
func (m *model) clearFilter() {
	m.filter.SetValue("")
	m.filter.Blur()
	m.editing = false
	m.keepVisible()
}

// click handles a left click at (x, y): a row is selected, and shown when
// it was already clicked within doubleClick; an attention chip shows its
// session.
func (m *model) click(x, y int) tea.Cmd {
	h, ok := m.compose().hitAt(x, y)
	if ok && h.tab != "" {
		m.setTab(h.tab)
		return nil
	}
	if ok && m.tab == rpc.TabHosts {
		return m.clickHost(h.session)
	}
	if ok && m.tab == rpc.TabFlows {
		return m.clickFlow(h.session)
	}
	if ok && m.tab == rpc.TabReports {
		return m.clickReport(h.session)
	}
	if ok && h.bg > 0 {
		return m.clickBG(h.bg - 1)
	}
	if !ok || h.session < 0 || h.session >= len(m.snap.Sessions) {
		return nil
	}
	m.bgOn = false
	v := m.snap.Sessions[h.session]
	if h.chip {
		m.move(h.session)
		return m.activate(v)
	}
	t := now()
	double := m.clickID == v.ID && t.Sub(m.clickAt) <= doubleClick
	m.move(h.session)
	if double {
		m.clickID, m.clickAt = "", time.Time{}
		return m.activate(v)
	}
	m.clickID, m.clickAt = v.ID, t
	return nil
}

type rpcCall struct {
	method string
	params any
}

func (m *model) call(method string, params any) tea.Cmd {
	return m.run(rpcCall{method, params})
}

// run runs calls in order on the current connection, stopping at the
// first error, which is flashed in the footer.
func (m *model) run(calls ...rpcCall) tea.Cmd {
	c := m.client
	return func() tea.Msg {
		if c == nil {
			return actionErrMsg{errors.New("daemon not connected")}
		}
		for _, call := range calls {
			ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
			err := c.Call(ctx, call.method, call.params, nil)
			cancel()
			if err != nil {
				return actionErrMsg{err}
			}
		}
		return nil
	}
}

// compose renders the current state (View and mouse hit-testing share it).
func (m *model) compose() frame {
	order, match := m.visible()
	o := renderOpts{flash: m.flash, order: order, match: match, groups: m.groups, marked: m.marked,
		tabs: len(visibleTabs(m.snap, m.tab)) > 1}
	if !m.online {
		o.banner = "daemon reconnecting" + m.icons.Ellipsis
	}
	var rows []hostRow
	var frows []flowRow
	var rrows []reportRow
	shown, total := len(order), len(m.snap.Sessions)
	switch m.tab {
	case rpc.TabHosts:
		rows = m.hostRows()
		shown, total = 0, len(m.snap.Hosts)
		for _, r := range rows {
			if r.host >= 0 {
				shown++
			}
		}
	case rpc.TabFlows:
		frows = m.flowRows()
		shown, total = 0, len(m.snap.Flows)
		for _, r := range frows {
			if r.task < 0 {
				shown++
			}
		}
	case rpc.TabReports:
		rrows = m.reportRows()
		shown, total = len(rrows), len(m.snap.Reports)
	}
	if m.editing || m.query() != "" {
		m.filter.SetWidth(max(m.width-12, 4))
		f := filterView{input: m.filter.View(), cursorX: -1, shown: shown, total: total}
		if c := m.filter.Cursor(); c != nil && m.editing {
			f.cursorX = c.X
		}
		o.filter = &f
	}
	p := painter{th: m.th, ic: m.icons, w: max(m.width, 1), frame: m.frame,
		compact: m.height > 0 && m.height < compactHeight, pulseAlt: m.th.PulseShade()}
	switch m.tab {
	case rpc.TabHosts:
		return hostsLayout(m.snap, rows, m.hostIndex(rows), m.width, m.height, m.folded, o, p)
	case rpc.TabFlows:
		return flowsLayout(m.snap, frows, m.flowIndex(frows), m.height, m.flowOpen, o, p)
	case rpc.TabReports:
		cur := -1
		if len(rrows) > 0 {
			cur = m.reportIndex(rrows)
		}
		return reportsLayout(m.snap, rrows, cur, m.height, o, p)
	}
	o.bg = m.bgSection()
	cursor := m.cursor
	if o.bg != nil && m.bgOn {
		cursor = -1 // the selection is in the Claude BG section
	}
	return layout(m.snap, cursor, m.width, m.height, m.th, m.icons, m.frame, o)
}

func (m *model) View() tea.View {
	var v tea.View
	if !m.haveSnap && (m.lostAt.IsZero() || time.Since(m.lostAt) < startGrace) {
		// On first launch the sidebar starts before the daemon has split
		// the window, so a full frame drawn now would be at the full
		// window width and re-wrapped by tmux. One short line survives.
		v = tea.NewView(" adhoc starting" + m.icons.Ellipsis)
	} else {
		f := m.compose()
		v = tea.NewView(f.content())
		// A real cursor on the filter input lets the Korean IME draw its
		// composition in place.
		v.Cursor = f.cursor
	}
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	return v
}

// newFilterInput is the filter's text input, styled for th (its short
// placeholder fits the narrow sidebar next to the match count). It uses the
// terminal cursor (not a drawn one) so an IME can compose in place.
func newFilterInput(th theme.Theme, icons theme.Icons) textinput.Model {
	in := textinput.New()
	in.Prompt = ""
	in.Placeholder = "name or folder" + icons.Ellipsis
	in.SetVirtualCursor(false)
	styleFilterInput(&in, th)
	return in
}

func styleFilterInput(in *textinput.Model, th theme.Theme) {
	ts := textinput.DefaultStyles(true)
	text := lipgloss.NewStyle().Foreground(th.Fg)
	ph := lipgloss.NewStyle().Foreground(th.Muted)
	ts.Focused.Text, ts.Blurred.Text = text, text
	ts.Focused.Placeholder, ts.Blurred.Placeholder = ph, ph
	in.SetStyles(ts)
}

// setFlash shows text in the footer for flashDuration.
func (m *model) setFlash(text string) tea.Cmd {
	m.flashSeq++
	m.flash = text
	seq := m.flashSeq
	return tea.Tick(flashDuration, func(time.Time) tea.Msg { return flashDoneMsg{seq} })
}
