// Package form implements the small popup UIs run inside tmux display-popup
// (`adhoc form new|rename|confirm`): the new-session form, rename and yes/no
// confirmation (spec §6.3).
package form

import (
	"context"
	"errors"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/ui/keys"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

// callTimeout bounds one daemon call; session.new also shows the session.
const callTimeout = 15 * time.Second

// send performs one RPC on a fresh connection to sock.
func send(sock, method string, params, result any) error {
	return sendTimeout(sock, method, params, result, callTimeout)
}

// sendTimeout is send waiting at most timeout for the answer.
func sendTimeout(sock, method string, params, result any, timeout time.Duration) error {
	c, err := rpc.Dial(sock, 2*time.Second)
	if err != nil {
		return errors.New("daemon not reachable")
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return c.Call(ctx, method, params, result)
}

func run(m tea.Model) (tea.Model, error) {
	return tea.NewProgram(m, theme.ProgramColorProfile()).Run()
}

// popupTheme colours every form; UseTheme sets it from ui.theme.
var popupTheme = theme.ByName("")

// UseTheme makes the forms use th (the configured ui.theme) instead of the
// default theme. Call it before running a form.
func UseTheme(th theme.Theme) { popupTheme = th }

// styles are the popup styles derived from the theme.
type styles struct {
	th      theme.Theme
	title   lipgloss.Style
	label   lipgloss.Style
	focus   lipgloss.Style
	text    lipgloss.Style
	muted   lipgloss.Style
	key     lipgloss.Style
	err     lipgloss.Style
	choice  lipgloss.Style
	chosen  lipgloss.Style
	warning lipgloss.Style
}

func newStyles(th theme.Theme) styles {
	s := lipgloss.NewStyle()
	return styles{
		th:      th,
		title:   s.Foreground(th.Accent).Bold(true),
		label:   s.Foreground(th.Muted),
		focus:   s.Foreground(th.Accent).Bold(true),
		text:    s.Foreground(th.Fg),
		muted:   s.Foreground(th.Muted),
		key:     s.Foreground(th.Accent),
		err:     s.Foreground(th.Error),
		choice:  s.Foreground(th.Muted).Padding(0, 2),
		chosen:  s.Foreground(th.Fg).Background(th.SelBg).Bold(true).Padding(0, 2),
		warning: s.Foreground(th.NeedsInput).Bold(true),
	}
}

// hints renders "enter create · esc cancel" style key help.
func (st styles) hints(pairs ...string) string {
	var parts []string
	for i := 0; i+1 < len(pairs); i += 2 {
		parts = append(parts, st.key.Render(pairs[i])+" "+st.muted.Render(pairs[i+1]))
	}
	return strings.Join(parts, st.muted.Render(" · "))
}

// fitHints is hints for pairs (in display order) fitted to w cells: the
// pairs before the last one are left out from the end until the line
// fits, so the first (the main action) and the last (cancel) stay.
func (st styles) fitHints(w int, pairs ...string) string {
	for len(pairs) > 4 && lipgloss.Width(st.hints(pairs...)) > w {
		pairs = append(pairs[:len(pairs)-4:len(pairs)-4], pairs[len(pairs)-2:]...)
	}
	return st.hints(pairs...)
}

func (st styles) input(value, placeholder string) textinput.Model {
	in := textinput.New()
	in.Prompt = ""
	in.Placeholder = placeholder
	in.SetValue(value)
	in.CursorEnd()
	// A real terminal cursor (instead of the virtual block) lets the
	// Korean IME draw its preedit at the right place.
	in.SetVirtualCursor(false)
	ts := textinput.DefaultStyles(true)
	// A value is drawn in the text colour focused or not: only placeholders
	// (and suggestions) are muted, so a pre-filled value does not pass for one.
	ts.Focused.Text, ts.Blurred.Text = st.text, st.text
	ts.Focused.Placeholder, ts.Blurred.Placeholder = st.muted, st.muted
	in.SetStyles(ts)
	return in
}

// letter returns the Latin key of a printable key press (Hangul jamo
// mapped), or tea's key name for special keys.
func letter(k tea.KeyPressMsg) string {
	if rs := []rune(k.Text); len(rs) == 1 && k.Mod&^tea.ModShift == 0 {
		return string(keys.Latin(rs[0]))
	}
	return k.String()
}

// screen wraps body lines with a one-cell margin and places the cursor
// (relative to the body) if any.
func screen(lines []string, cur *tea.Cursor) tea.View {
	v := tea.NewView("\n" + " " + strings.Join(lines, "\n ") + "\n")
	if cur != nil {
		cur.X++
		cur.Y++
		v.Cursor = cur
	}
	v.AltScreen = true
	return v
}

// RunRename asks for a new name (pre-filled with name) and sends
// session.rename for id. Cancelling returns nil.
func RunRename(sock, id, name string) error {
	m := newRename(name, func(n string) error {
		return send(sock, rpc.MethodSessionRename, rpc.RenameParams{ID: id, Name: n}, nil)
	})
	_, err := run(m)
	return err
}

type renameModel struct {
	st     styles
	in     textinput.Model
	err    string
	busy   bool
	rename func(string) error
}

type doneMsg struct{ err error }

func newRename(name string, rename func(string) error) *renameModel {
	st := newStyles(popupTheme)
	m := &renameModel{st: st, in: st.input(name, "session name"), rename: rename}
	m.in.Focus()
	m.in.SetWidth(40)
	return m
}

func (m *renameModel) Init() tea.Cmd { return nil }

func (m *renameModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.in.SetWidth(max(msg.Width-4, 8))
	case doneMsg:
		m.busy = false
		if msg.err != nil {
			m.err = msg.err.Error()
			return m, nil
		}
		return m, tea.Quit
	case tea.KeyPressMsg:
		switch msg.String() {
		case "ctrl+c", "esc":
			return m, tea.Quit
		case "enter":
			if m.busy {
				return m, nil
			}
			name := strings.TrimSpace(m.in.Value())
			if name == "" {
				m.err = "name cannot be empty"
				return m, nil
			}
			m.busy, m.err = true, ""
			return m, func() tea.Msg { return doneMsg{m.rename(name)} }
		}
	}
	var cmd tea.Cmd
	m.in, cmd = m.in.Update(msg)
	return m, cmd
}

func (m *renameModel) View() tea.View {
	st := m.st
	status := ""
	switch {
	case m.busy:
		status = st.muted.Render("renaming…")
	case m.err != "":
		status = st.err.Render("✗ " + m.err)
	}
	lines := []string{
		st.title.Render("Rename session"),
		"",
		st.focus.Render("› ") + m.in.View(),
		status,
		st.hints("enter", "save", "esc", "cancel"),
	}
	var cur *tea.Cursor
	if c := m.in.Cursor(); c != nil {
		c.X += 2
		c.Y += 2
		cur = c
	}
	return screen(lines, cur)
}

// RunConfirm asks a yes/no question titled title; Esc/n answer false.
// The title is word-wrapped to the terminal width (a newline in it starts
// a new paragraph), so a long question is never cut. Every paragraph is
// drawn in the warning style (a guard's findings matter as much as the
// question).
func RunConfirm(title string) (bool, error) {
	return RunConfirmDetails(title, "")
}

// RunConfirmDetails is RunConfirm with details (which session a kill
// targets, what is kept) drawn muted below the question.
func RunConfirmDetails(question, details string) (bool, error) {
	m := &confirmModel{st: newStyles(popupTheme), title: question, details: details}
	if _, err := run(m); err != nil {
		return false, err
	}
	return m.answer, nil
}

type confirmModel struct {
	st      styles
	title   string
	details string // drawn muted below the title ("" for none)
	width   int    // terminal width (0 until known)
	yes     bool   // highlighted choice; "No" is the default
	answer  bool
}

// titleLines is the title, then the details, wrapped to the width
// (one-cell margins).
func (m *confirmModel) titleLines() []string {
	w := m.width - 2
	if w < 10 {
		w = 78
	}
	var out []string
	add := func(text string, style lipgloss.Style) {
		for _, para := range strings.Split(text, "\n") {
			out = append(out, strings.Split(style.Width(w).Render(para), "\n")...)
		}
	}
	add(m.title, m.st.warning)
	if m.details != "" {
		add(m.details, m.st.muted)
	}
	return out
}

func (m *confirmModel) Init() tea.Cmd { return nil }

func (m *confirmModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if ws, ok := msg.(tea.WindowSizeMsg); ok {
		m.width = ws.Width
		return m, nil
	}
	k, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return m, nil
	}
	switch letter(k) {
	case "y":
		m.answer = true
		return m, tea.Quit
	case "n", "q", "esc", "ctrl+c":
		m.answer = false
		return m, tea.Quit
	case "enter":
		m.answer = m.yes
		return m, tea.Quit
	case "left", "right", "tab", "shift+tab", "h", "l":
		m.yes = !m.yes
	}
	return m, nil
}

func (m *confirmModel) View() tea.View {
	st := m.st
	yes, no := st.choice, st.chosen
	if m.yes {
		yes, no = st.chosen, st.choice
	}
	lines := append(m.titleLines(),
		"",
		yes.Render("Yes")+" "+no.Render("No"),
		"",
		st.hints("y", "yes", "n", "no", "enter", "choose"))
	return screen(lines, nil)
}
