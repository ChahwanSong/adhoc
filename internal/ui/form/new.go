package form

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// NewDefaults pre-fills the new-session form.
type NewDefaults struct {
	Cwd      string   // initial directory field
	Profiles []string // selectable profiles; Profiles[0] is preselected
	// ClaudeJSON is the claude.json path read (never written) by
	// claude.IsTrusted to decide whether to ask the trust question; ""
	// skips the question.
	ClaudeJSON string
}

// RunNew shows the new-session form (name, directory with "~" expansion
// that must exist, profile, trust prompt when the directory is untrusted)
// and sends session.new to the daemon at sock. Cancelling returns nil.
func RunNew(sock string, defaults NewDefaults) error {
	home, _ := os.UserHomeDir()
	m := newNew(defaults, home)
	if defaults.ClaudeJSON != "" {
		m.trusted = func(dir string) (bool, error) { return claude.IsTrusted(defaults.ClaudeJSON, dir) }
	}
	m.create = func(p rpc.NewParams) error {
		return send(sock, rpc.MethodSessionNew, p, &rpc.NewResult{})
	}
	_, err := run(m)
	return err
}

// resolveDir turns the directory field into an absolute, existing
// directory: "~" and "~/..." expand to home, relative paths are taken
// from base.
func resolveDir(input, home, base string) (string, error) {
	in := strings.TrimSpace(input)
	if in == "" {
		return "", errors.New("directory is required")
	}
	if in == "~" || strings.HasPrefix(in, "~/") {
		if home == "" {
			return "", errors.New("cannot expand ~: HOME is not set")
		}
		in = filepath.Join(home, in[1:])
	}
	if !filepath.IsAbs(in) {
		if base == "" {
			return "", fmt.Errorf("not an absolute path: %s", input)
		}
		in = filepath.Join(base, in)
	}
	in = filepath.Clean(in)
	fi, err := os.Stat(in)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "", fmt.Errorf("no such directory: %s", input)
	case err != nil:
		return "", err
	case !fi.IsDir():
		return "", fmt.Errorf("not a directory: %s", input)
	}
	return in, nil
}

// tildePath shortens home to "~" for display.
func tildePath(p, home string) string {
	if home != "" && home != "/" {
		if p == home {
			return "~"
		}
		if strings.HasPrefix(p, home+"/") {
			return "~" + p[len(home):]
		}
	}
	return p
}

type step int

const (
	stepForm step = iota
	stepTrust
	stepBusy
)

const (
	fieldName = iota
	fieldDir
	fieldProfile
)

const labelWidth = 12

type newModel struct {
	st       styles
	home     string
	base     string
	name     textinput.Model
	dir      textinput.Model
	profiles []string
	profile  int
	field    int
	step     step
	err      string
	pending  rpc.NewParams // filled when asking the trust question

	trusted func(dir string) (bool, error) // nil = never ask
	create  func(rpc.NewParams) error
}

func newNew(d NewDefaults, home string) *newModel {
	st := newStyles(popupTheme)
	m := &newModel{
		st:       st,
		home:     home,
		base:     d.Cwd,
		name:     st.input("", "folder name"),
		dir:      st.input(tildePath(d.Cwd, home), "~/path/to/project"),
		profiles: d.Profiles,
	}
	m.name.Focus()
	m.setWidth(64)
	return m
}

func (m *newModel) setWidth(w int) {
	iw := max(w-labelWidth-4, 8)
	m.name.SetWidth(iw)
	m.dir.SetWidth(iw)
}

func (m *newModel) fields() int {
	if len(m.profiles) > 0 {
		return 3
	}
	return 2
}

func (m *newModel) focus(f int) {
	n := m.fields()
	m.field = ((f % n) + n) % n
	m.name.Blur()
	m.dir.Blur()
	switch m.field {
	case fieldName:
		m.name.Focus()
	case fieldDir:
		m.dir.Focus()
	}
}

func (m *newModel) Init() tea.Cmd { return nil }

func (m *newModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.setWidth(msg.Width)
		return m, nil
	case doneMsg:
		if msg.err != nil {
			m.step, m.err = stepForm, msg.err.Error()
			return m, nil
		}
		return m, tea.Quit
	case tea.KeyPressMsg:
		if msg.String() == "ctrl+c" {
			return m, tea.Quit
		}
		switch m.step {
		case stepBusy:
			return m, nil
		case stepTrust:
			return m, m.trustKey(msg)
		}
		switch msg.String() {
		case "esc":
			return m, tea.Quit
		case "enter":
			return m, m.submit()
		case "tab", "down":
			m.focus(m.field + 1)
			return m, nil
		case "shift+tab", "up":
			m.focus(m.field - 1)
			return m, nil
		}
		if m.field == fieldProfile {
			switch msg.String() {
			case "left", "h":
				m.profile = (m.profile + len(m.profiles) - 1) % len(m.profiles)
			case "right", "l", "space":
				m.profile = (m.profile + 1) % len(m.profiles)
			}
			return m, nil
		}
	}
	var cmd tea.Cmd
	switch m.field {
	case fieldName:
		m.name, cmd = m.name.Update(msg)
	case fieldDir:
		m.dir, cmd = m.dir.Update(msg)
		m.err = ""
	}
	return m, cmd
}

// submit validates the form and either asks the trust question or sends
// session.new. An empty name defaults to the directory's base name.
func (m *newModel) submit() tea.Cmd {
	dir, err := resolveDir(m.dir.Value(), m.home, m.base)
	if err != nil {
		m.err = err.Error()
		m.focus(fieldDir)
		return nil
	}
	name := strings.TrimSpace(m.name.Value())
	if name == "" {
		name = filepath.Base(dir)
	}
	p := rpc.NewParams{Name: name, Cwd: dir}
	if len(m.profiles) > 0 {
		p.Profile = m.profiles[m.profile]
	}
	if m.trusted != nil {
		// A claude.json we cannot read counts as untrusted: asking is safe.
		if ok, err := m.trusted(dir); err != nil || !ok {
			m.pending, m.step, m.err = p, stepTrust, ""
			return nil
		}
	}
	return m.send(p)
}

func (m *newModel) send(p rpc.NewParams) tea.Cmd {
	m.step, m.err = stepBusy, ""
	create := m.create
	return func() tea.Msg { return doneMsg{create(p)} }
}

// trustKey handles the trust question (spec §6.3). "y" (or Enter, the
// highlighted answer) creates the session with Trust, and the daemon then
// accepts claude's trust dialog for it (Down, Enter, once per launch);
// "n" creates it without, leaving the dialog to the user; Esc goes back.
// ~/.claude.json is never written either way.
func (m *newModel) trustKey(k tea.KeyPressMsg) tea.Cmd {
	switch letter(k) {
	case "y", "enter":
		p := m.pending
		p.Trust = true
		return m.send(p)
	case "n":
		return m.send(m.pending)
	case "esc":
		m.step = stepForm
	}
	return nil
}

func (m *newModel) View() tea.View {
	st := m.st
	if m.step == stepTrust {
		return screen([]string{
			st.warning.Render("Trust this folder?"),
			"",
			st.text.Render(tildePath(m.pending.Cwd, m.home)),
			"",
			st.muted.Render("Claude does not trust it yet and will ask first."),
			st.muted.Render(`y: adhoc answers "Yes, I trust this folder" for you.`),
			st.muted.Render(`n: you answer Claude's prompt ("No, exit" ends it).`),
			"",
			st.hints("y", "trust", "n", "don't", "esc", "back"),
		}, nil)
	}

	label := func(f int, text string) string {
		if m.field == f && m.step == stepForm {
			return st.focus.Render(lipgloss.NewStyle().Width(labelWidth).Render("› " + text))
		}
		return st.label.Render(lipgloss.NewStyle().Width(labelWidth).Render("  " + text))
	}
	lines := []string{
		st.title.Render("New session"),
		"",
		label(fieldName, "Name") + m.name.View(),
		label(fieldDir, "Directory") + m.dir.View(),
	}
	if len(m.profiles) > 0 {
		// The value starts in the same column as the text inputs.
		val := st.text.Render(m.profiles[m.profile])
		if m.field == fieldProfile {
			val += st.key.Render("  ← →")
		}
		lines = append(lines, label(fieldProfile, "Profile")+val)
	}
	status := ""
	switch {
	case m.step == stepBusy:
		status = st.muted.Render("starting session…")
	case m.err != "":
		status = st.err.Render("✗ " + m.err)
	}
	lines = append(lines, "", status, st.hints("enter", "create", "tab", "next", "esc", "cancel"))

	var cur *tea.Cursor
	if m.step == stepForm {
		var c *tea.Cursor
		switch m.field {
		case fieldName:
			c = m.name.Cursor()
			if c != nil {
				c.Y = 2
			}
		case fieldDir:
			c = m.dir.Cursor()
			if c != nil {
				c.Y = 3
			}
		}
		if c != nil {
			c.X += labelWidth
			cur = c
		}
	}
	return screen(lines, cur)
}
