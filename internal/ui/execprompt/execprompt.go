// Package execprompt is the command line of the quick-exec popup (the
// Hosts tab's 'x', the palette's "Exec on group"): it names the target
// hosts and reads one shell command to run on them with `adhoc exec`.
package execprompt

import (
	"strings"
	"unicode"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

// Options configure Run.
type Options struct {
	Theme theme.Theme
	// Target names what the command runs on, e.g. "group gpu" or "gpu1".
	Target string
	// Hosts are the selected host names (shown, shortened to fit).
	Hosts []string
	// Value pre-fills the input (the previous command).
	Value string
	// Note is an extra line under the hosts (e.g. a critical-host warning).
	Note string
}

// Run reads a command; ok is false when the user cancelled (Esc, Ctrl+C)
// or entered nothing.
func Run(o Options) (cmd string, ok bool, err error) {
	m := New(o)
	if _, err := tea.NewProgram(m, theme.ProgramColorProfile()).Run(); err != nil {
		return "", false, err
	}
	return m.Result()
}

// Model is the prompt's Bubble Tea model (exported for tests).
type Model struct {
	o      Options
	in     textinput.Model
	width  int
	done   bool
	result string
	// fresh: the input still holds Options.Value untouched; typing a
	// character replaces it instead of appending (field demo remote I5:
	// "df -h /" then typing "reboot" ran "df -h /reboot").
	fresh bool
}

// New returns the prompt model.
func New(o Options) *Model {
	in := textinput.New()
	in.Prompt = ""
	in.Placeholder = "command, e.g. uptime"
	in.SetValue(o.Value)
	in.CursorEnd()
	// A real terminal cursor lets the Korean IME compose in place.
	in.SetVirtualCursor(false)
	ts := textinput.DefaultStyles(true)
	text := lipgloss.NewStyle().Foreground(o.Theme.Fg)
	ph := lipgloss.NewStyle().Foreground(o.Theme.Muted)
	ts.Focused.Text, ts.Blurred.Text = text, text
	ts.Focused.Placeholder, ts.Blurred.Placeholder = ph, ph
	in.SetStyles(ts)
	in.Focus()
	in.SetWidth(60)
	return &Model{o: o, in: in, width: 80, fresh: o.Value != ""}
}

// Result is the entered command after the program quit.
func (m *Model) Result() (string, bool, error) {
	if !m.done || m.result == "" {
		return "", false, nil
	}
	return m.result, true, nil
}

func (m *Model) Init() tea.Cmd { return nil }

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.in.SetWidth(max(msg.Width-6, 8))
	case tea.KeyPressMsg:
		switch msg.String() {
		case "esc", "ctrl+c":
			return m, tea.Quit
		case "enter":
			m.result = strings.TrimSpace(m.in.Value())
			m.done = true
			return m, tea.Quit
		}
		if m.fresh {
			m.fresh = false
			if msg.Text != "" && msg.Mod&^tea.ModShift == 0 {
				m.in.SetValue("") // a typed character starts a new command
			}
		}
	}
	var cmd tea.Cmd
	m.in, cmd = m.in.Update(msg)
	return m, cmd
}

func (m *Model) View() tea.View {
	th := m.o.Theme
	s := lipgloss.NewStyle()
	title := s.Foreground(th.Accent).Bold(true)
	muted := s.Foreground(th.Muted)
	key := s.Foreground(th.Accent)
	warn := s.Foreground(th.NeedsInput).Bold(true)
	w := max(m.width-2, 10)
	lines := []string{title.Render("Run on " + Clean(m.o.Target))}
	if len(m.o.Hosts) > 0 { // none when the title already names them
		lines = append(lines, muted.Render(fitHosts(m.o.Hosts, w)))
	}
	if m.o.Note != "" {
		lines = append(lines, warn.Render(truncate(Clean(m.o.Note), w)))
	}
	keys := key.Render("enter") + muted.Render(" run · ")
	if m.fresh {
		keys = key.Render("enter") + muted.Render(" run again · typing replaces it · ") + key.Render("←→") + muted.Render(" edit · ")
	}
	lines = append(lines, "", s.Foreground(th.Accent).Bold(true).Render("$ ")+m.in.View(), "",
		keys+key.Render("esc")+
			muted.Render(" cancel · dangerous commands ask first · ssh never asks for passwords · 30s limit"))
	v := tea.NewView("\n " + strings.Join(lines, "\n ") + "\n")
	if c := m.in.Cursor(); c != nil {
		c.X += 1 + 2 // margin, "$ "
		c.Y += 1 + len(lines) - 3
		v.Cursor = c
	}
	v.AltScreen = true
	return v
}

// fitHosts lists names in at most w cells ("gpu1 gpu2 … +5").
func fitHosts(names []string, w int) string {
	if len(names) == 0 {
		return "no hosts"
	}
	var b strings.Builder
	for i, n := range names {
		n = Clean(n)
		more := ""
		if rest := len(names) - i - 1; rest > 0 {
			more = " +" + itoa(rest)
		}
		sep := ""
		if i > 0 {
			sep = " "
		}
		if lipgloss.Width(b.String()+sep+n+more) > w {
			return b.String() + " +" + itoa(len(names)-i)
		}
		b.WriteString(sep + n)
	}
	return b.String()
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var d []byte
	for ; n > 0; n /= 10 {
		d = append([]byte{byte('0' + n%10)}, d...)
	}
	return string(d)
}

func truncate(s string, w int) string {
	r := []rune(s)
	for len(r) > 0 && lipgloss.Width(string(r)) > w {
		r = r[:len(r)-1]
	}
	return string(r)
}

// Clean puts untrusted text on one line without control characters.
func Clean(s string) string {
	return strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069) {
			return ' '
		}
		return r
	}, s)), " ")
}
