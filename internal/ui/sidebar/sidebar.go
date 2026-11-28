// Package sidebar is the Bubble Tea v2 UI of `adhoc sidebar`, the left pane
// of the main window (spec §6.9). It holds no state of its own: it renders
// daemon snapshots (header counts, attention strip, the stable session list,
// key hints) and sends user actions to the daemon over RPC.
package sidebar

import (
	"context"
	"errors"
	"os"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/ui/keys"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

const (
	animInterval    = 120 * time.Millisecond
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
	flash    string
	flashSeq int
}

// New returns the sidebar model. client is a connected daemon client
// (redialled via client.Path() when the connection drops); width is the
// configured sidebar width.
func New(client *rpc.Client, th theme.Theme, icons theme.Icons, width int) tea.Model {
	m := &model{client: client, th: th, icons: icons, width: width}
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
		return m, tea.Batch(waitSnap(msg.ch), m.animate())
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
		m.frame++
		m.animOn = false
		return m, m.animate()
	case refreshMsg:
		return m, tea.Tick(refreshInterval, func(time.Time) tea.Msg { return refreshMsg{} })
	case actionErrMsg:
		m.flashSeq++
		m.flash = "! " + msg.err.Error()
		seq := m.flashSeq
		return m, tea.Tick(flashDuration, func(time.Time) tea.Msg { return flashDoneMsg{seq} })
	case flashDoneMsg:
		if msg.seq == m.flashSeq {
			m.flash = ""
		}
	case tea.KeyPressMsg:
		return m, m.key(msg)
	}
	return m, nil
}

// animate schedules the next spinner/pulse frame while anything animates.
func (m *model) animate() tea.Cmd {
	if m.animOn || !animating(m.snap) {
		return nil
	}
	m.animOn = true
	return tea.Tick(animInterval, func(time.Time) tea.Msg { return animMsg{} })
}

func animating(s rpc.Snapshot) bool {
	for _, v := range s.Sessions {
		if v.State == string(status.Working) || v.State == string(status.NeedsInput) {
			return true
		}
	}
	return false
}

// apply installs a snapshot, keeping the cursor on the same session id
// (rows never reorder on status changes, but they can be added/removed).
// When the shown session changes (M-j, M-1, a new session, ...) the cursor
// follows it, so the selection bar marks what the slot displays.
func (m *model) apply(s rpc.Snapshot) {
	shownChanged := !m.haveSnap || s.Shown != m.snap.Shown
	m.snap, m.haveSnap = s, true
	n := len(s.Sessions)
	if n == 0 {
		m.cursor, m.cursorID = 0, ""
		return
	}
	target := m.cursorID
	if shownChanged && s.Shown != "" {
		target = s.Shown
	}
	for i, v := range s.Sessions {
		if v.ID == target {
			m.cursor = i
			break
		}
	}
	m.cursor = min(max(m.cursor, 0), n-1)
	m.cursorID = s.Sessions[m.cursor].ID
}

func (m *model) selected() (rpc.SessionView, bool) {
	if m.cursor < 0 || m.cursor >= len(m.snap.Sessions) {
		return rpc.SessionView{}, false
	}
	return m.snap.Sessions[m.cursor], true
}

func (m *model) move(to int) {
	n := len(m.snap.Sessions)
	if n == 0 {
		return
	}
	m.cursor = min(max(to, 0), n-1)
	m.cursorID = m.snap.Sessions[m.cursor].ID
}

// keyName normalises a key press: printable runes go through keys.Latin so
// Hangul-mode jamo act like their Latin keys; others use tea's names
// ("enter", "up", "esc", ...).
func keyName(k tea.KeyPressMsg) string {
	if rs := []rune(k.Text); len(rs) == 1 && k.Mod&^tea.ModShift == 0 {
		return string(keys.Latin(rs[0]))
	}
	return k.String()
}

func (m *model) key(k tea.KeyPressMsg) tea.Cmd {
	switch keyName(k) {
	case "j", "down":
		m.move(m.cursor + 1)
	case "k", "up":
		m.move(m.cursor - 1)
	case "g", "home":
		m.move(0)
	case "G", "end":
		m.move(len(m.snap.Sessions) - 1)
	case "q", "esc":
		return m.call(rpc.MethodUIFocus, rpc.FocusParams{Target: rpc.FocusSlot})
	case "n":
		return m.pop.open(popupNew())
	case "enter":
		if v, ok := m.selected(); ok {
			// Resume restarts an exited session (or one without a pane,
			// such as a suspended one) and then shows it; showing starts
			// only a suspended session.
			if v.Dead || v.State == string(status.Exited) {
				return m.call(rpc.MethodSessionResume, rpc.IDParams{ID: v.ID})
			}
			return m.call(rpc.MethodSessionShow, rpc.IDParams{ID: v.ID})
		}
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
	case "l": // also ㅣ (keyName maps Hangul jamo)
		if v, ok := m.selected(); ok {
			return m.pop.open(popupEvents(v))
		}
	}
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

func (m *model) View() tea.View {
	var content string
	if !m.haveSnap && (m.lostAt.IsZero() || time.Since(m.lostAt) < startGrace) {
		// On first launch the sidebar starts before the daemon has split
		// the window, so a full frame drawn now would be at the full
		// window width and re-wrapped by tmux. One short line survives.
		content = " adhoc starting" + m.icons.Ellipsis
	} else {
		o := renderOpts{flash: m.flash}
		if !m.online {
			o.banner = "daemon reconnecting" + m.icons.Ellipsis
		}
		content = render(m.snap, m.cursor, m.width, m.height, m.th, m.icons, m.frame, o)
	}
	v := tea.NewView(content)
	v.AltScreen = true
	return v
}
