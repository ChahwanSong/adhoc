package form

import (
	"strconv"
	"strings"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

const (
	// EventsLimit is how many recent events the events view loads.
	EventsLimit = 200
	// eventsRefresh is the events view's poll period.
	eventsRefresh = time.Second
	// eventsKindWidth is the kind column width in cells.
	eventsKindWidth = 18
)

// RunEvents shows the recent events of session id (`adhoc events` in a
// terminal, e.g. the sidebar's events popup): newest at the bottom,
// refreshed every second, scrollable with j/k, ↑/↓, PgUp/PgDn, g/G; q, Esc
// or Ctrl-C quits. title names the session.
func RunEvents(sock, id, title string) error {
	m := newEvents(title, func() ([]rpc.EventView, error) {
		var res rpc.EventsResult
		err := send(sock, rpc.MethodSessionEvents, rpc.EventsParams{ID: id, Limit: EventsLimit}, &res)
		return res.Events, err
	})
	_, err := run(m)
	return err
}

type eventsMsg struct {
	evs []rpc.EventView
	err error
}

type eventsTick struct{}

type eventsModel struct {
	st    styles
	title string
	fetch func() ([]rpc.EventView, error)
	evs   []rpc.EventView
	err   string
	w, h  int
	off   int // rows scrolled up from the newest
}

func newEvents(title string, fetch func() ([]rpc.EventView, error)) *eventsModel {
	return &eventsModel{st: newStyles(popupTheme), title: title, fetch: fetch, w: 80, h: 24}
}

func (m *eventsModel) load() tea.Cmd {
	fetch := m.fetch
	return func() tea.Msg {
		evs, err := fetch()
		return eventsMsg{evs, err}
	}
}

func (m *eventsModel) Init() tea.Cmd { return m.load() }

// rows is how many event rows fit (title, rule and hints take 3), so the
// view fills the terminal exactly (no blank row above the popup border).
func (m *eventsModel) rows() int { return max(m.h-3, 1) }

func (m *eventsModel) maxOff() int { return max(len(m.evs)-m.rows(), 0) }

func (m *eventsModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
	case eventsMsg:
		if msg.err != nil {
			m.err = msg.err.Error()
		} else {
			// Keep the same rows in view while scrolled up.
			if m.off > 0 {
				m.off += len(msg.evs) - len(m.evs)
			}
			m.evs, m.err = msg.evs, ""
		}
		m.off = min(max(m.off, 0), m.maxOff())
		return m, tea.Tick(eventsRefresh, func(time.Time) tea.Msg { return eventsTick{} })
	case eventsTick:
		return m, m.load()
	case tea.KeyPressMsg:
		switch msg.String() {
		case "ctrl+c", "esc":
			return m, tea.Quit
		}
		switch letter(msg) {
		case "q":
			return m, tea.Quit
		case "k", "up":
			m.off++
		case "j", "down":
			m.off--
		case "pgup", "b":
			m.off += m.rows()
		case "pgdown", "space", "f":
			m.off -= m.rows()
		case "g", "home":
			m.off = m.maxOff()
		case "G", "end":
			m.off = 0
		}
		m.off = min(max(m.off, 0), m.maxOff())
	}
	return m, nil
}

func (m *eventsModel) View() tea.View {
	st := m.st
	w := max(m.w-2, 10)
	head := st.title.Render(clipCells("Events · "+cleanText(m.title), w-12)) +
		st.muted.Render("  "+strconv.Itoa(len(m.evs)))
	lines := []string{head, st.muted.Render(strings.Repeat("─", w))}

	rows := m.rows()
	end := len(m.evs) - m.off
	start := max(end-rows, 0)
	switch {
	case m.err != "" && len(m.evs) == 0:
		lines = append(lines, st.err.Render("✗ "+clipCells(cleanText(m.err), w-2)))
	case len(m.evs) == 0:
		lines = append(lines, st.muted.Render("no events yet"))
	}
	for _, ev := range m.evs[start:end] {
		lines = append(lines, m.row(ev, w))
	}
	for len(lines) < rows+2 {
		lines = append(lines, "")
	}
	hint := st.hints("j/k", "scroll", "g/G", "oldest/newest", "q", "close")
	if m.err != "" && len(m.evs) > 0 {
		hint = st.err.Render("✗ " + clipCells(cleanText(m.err), w-2))
	}
	lines = append(lines, hint)
	v := tea.NewView(" " + strings.Join(lines, "\n "))
	v.AltScreen = true
	return v
}

// row renders "15:04:05  Kind              detail" clipped to w cells. A
// subagent event's detail leads with the agent's role, drawn in its role
// colour ("adhoc:reviewer · a6417e54 · PASS ...").
func (m *eventsModel) row(ev rpc.EventView, w int) string {
	st := m.st
	ts := ev.TS.Local().Format("15:04:05")
	if time.Since(ev.TS) > 24*time.Hour {
		ts = ev.TS.Local().Format("01-02 15:04")
	}
	kind := clipCells(cleanText(ev.Kind), eventsKindWidth-1)
	kind += strings.Repeat(" ", eventsKindWidth-lipgloss.Width(kind))
	rest := max(w-lipgloss.Width(ts)-2-eventsKindWidth, 0)
	detail := clipCells(cleanText(ev.Detail), rest)
	line := st.muted.Render(ts+"  ") + m.kindStyle(ev.Kind).Render(kind)
	if (ev.Kind == hookSubagentStart || ev.Kind == hookSubagentStop) && detail != "" {
		role, _, _ := strings.Cut(detail, " · ")
		return line + lipgloss.NewStyle().Foreground(st.th.Role(role)).Render(role) + st.text.Render(detail[len(role):])
	}
	return line + st.text.Render(detail)
}

// Hook event kinds of the agent team (hook.SubagentStart/Stop; the form
// package does not import hook).
const (
	hookSubagentStart = "SubagentStart"
	hookSubagentStop  = "SubagentStop"
)

func (m *eventsModel) kindStyle(kind string) lipgloss.Style {
	s := lipgloss.NewStyle()
	th := m.st.th
	switch kind {
	case "PermissionRequest", "Notification", "guard-ask", "guard-window", "guard-skip":
		return s.Foreground(th.NeedsInput)
	case "Stop", hookSubagentStop:
		return s.Foreground(th.Done)
	case hookSubagentStart:
		return s.Foreground(th.Working)
	case "StopFailure", "PostToolUseFailure", "guard-window-refused":
		return s.Foreground(th.Error)
	case "status", "trust", "rekey":
		return s.Foreground(th.Muted)
	}
	return s.Foreground(th.Accent)
}

// cleanText makes untrusted text safe for one terminal line: control
// characters (escape sequences included) and bidi overrides become
// spaces, and whitespace runs collapse.
func cleanText(s string) string {
	s = strings.ToValidUTF8(s, "�")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) {
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// clipCells cuts s to at most w display cells, ending with "…" when cut.
// Wide (CJK) characters are never split.
func clipCells(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if lipgloss.Width(s) <= w {
		return s
	}
	var b strings.Builder
	used := 0
	for _, r := range s {
		rw := lipgloss.Width(string(r))
		if used+rw > w-1 {
			break
		}
		b.WriteRune(r)
		used += rw
	}
	return b.String() + "…"
}
