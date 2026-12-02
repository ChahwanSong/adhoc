package form

// This file holds the flow engine's popup forms (plan v0.8 Task 4): the
// new-flow form (`adhoc form flow-new`: goal, folder, max workers, in-place,
// model) and the action form (`adhoc form flow <verb> <id> [task]`),
// which describes a journal operation, asks first when it should, runs
// it and shows its result or error before closing.

import (
	"os"
	"strconv"
	"strings"
	"time"

	kb "charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// FlowNewDefaults pre-fill the new-flow form. MaxWorkers and Model are the
// configured defaults, shown as placeholders (an empty field keeps them).
type FlowNewDefaults struct {
	Cwd        string
	MaxWorkers int
	Model      string
}

// FlowNewParams are what the new-flow form submits.
type FlowNewParams struct {
	Goal       string
	Cwd        string // absolute, existing
	MaxWorkers int    // 0 = the configured default
	InPlace    bool
	Model      string // "" = the configured default
}

// RunFlowNew runs the new-flow form; create records and starts the flow
// and returns a line to show (the flow id). Cancelling returns nil.
func RunFlowNew(d FlowNewDefaults, create func(FlowNewParams) (string, error)) error {
	home, _ := os.UserHomeDir()
	_, err := run(newFlowNew(d, home, create))
	return err
}

// Fields of the new-flow form, in Tab order.
const (
	flowFieldGoal = iota
	flowFieldDir
	flowFieldMaxWorkers
	flowFieldInPlace
	flowFieldModel
	flowFields
)

// flowDoneDelay is how long a form shows its success before closing.
const flowDoneDelay = 1200 * time.Millisecond

// flowLabelWidth is the new-flow form's label column: "› Max workers"
// and a space.
const flowLabelWidth = 14

// Hints under the new-flow form while its Max workers or Model field has
// the focus (the field names alone do not say what they mean).
const (
	flowMaxWorkersHint = "most claude processes this flow runs at once (planner, workers, reviewers, resolver, reporter); all flows together: CPUs/2"
	flowModelHint      = "passed as is to claude --model, e.g. glm-5.3 (a gateway model) or sonnet; empty = the config default, else claude's own"
)

type flowNewModel struct {
	st         styles
	home       string
	goal       textarea.Model
	dir        textinput.Model
	maxWorkers textinput.Model
	model      textinput.Model
	inPlace    bool
	field      int
	width      int
	height     int
	err        string
	busy       bool
	done       string
	create     func(FlowNewParams) (string, error)
}

type flowCreatedMsg struct {
	text string
	err  error
}

type flowCloseMsg struct{}

func newFlowNew(d FlowNewDefaults, home string, create func(FlowNewParams) (string, error)) *flowNewModel {
	st := newStyles(popupTheme)
	m := &flowNewModel{st: st, home: home, create: create}
	m.goal = textarea.New()
	m.goal.Prompt = ""
	m.goal.ShowLineNumbers = false
	m.goal.Placeholder = "what the flow should do, e.g. README에 사용법을 추가하고 add 함수와 테스트를 작성해"
	m.goal.SetVirtualCursor(false)
	m.goal.CharLimit = 4000
	// Enter submits the form; these keys start a new line (as in Claude
	// Code).
	m.goal.KeyMap.InsertNewline = kb.NewBinding(kb.WithKeys("alt+enter", "ctrl+j", "shift+enter"))
	ts := textarea.DefaultStyles(true)
	for _, s := range []*textarea.StyleState{&ts.Focused, &ts.Blurred} {
		s.Text, s.Placeholder = st.text, st.muted
		s.CursorLine = lipgloss.NewStyle()
		s.EndOfBuffer = st.muted
	}
	m.goal.SetStyles(ts)
	m.goal.SetHeight(4)
	m.dir = st.input(tildePath(d.Cwd, home), "folder of the repository")
	maxPH := "config default"
	if d.MaxWorkers > 0 {
		maxPH = strconv.Itoa(d.MaxWorkers) + " (config default)"
	}
	m.maxWorkers = st.input("", maxPH)
	modelPH := "claude's default (ANTHROPIC_MODEL or settings)"
	if d.Model != "" {
		modelPH = d.Model + " (config default)"
	}
	m.model = st.input("", modelPH)
	m.setSize(78, 22)
	m.focus(flowFieldGoal)
	return m
}

func (m *flowNewModel) setSize(w, h int) {
	m.width, m.height = w, h
	inner := max(w-2-flowLabelWidth, 10)
	m.goal.SetWidth(inner)
	m.goal.SetHeight(max(min(h-14, 6), 2))
	for _, in := range []*textinput.Model{&m.dir, &m.maxWorkers, &m.model} {
		in.SetWidth(inner)
	}
}

func (m *flowNewModel) focus(f int) tea.Cmd {
	m.field = f
	m.goal.Blur()
	m.dir.Blur()
	m.maxWorkers.Blur()
	m.model.Blur()
	switch f {
	case flowFieldGoal:
		return m.goal.Focus()
	case flowFieldDir:
		return m.dir.Focus()
	case flowFieldMaxWorkers:
		return m.maxWorkers.Focus()
	case flowFieldModel:
		return m.model.Focus()
	}
	return nil
}

func (m *flowNewModel) Init() tea.Cmd { return nil }

// params validates the fields.
func (m *flowNewModel) params() (FlowNewParams, string) {
	goal := strings.TrimSpace(m.goal.Value())
	if goal == "" {
		return FlowNewParams{}, "the goal cannot be empty"
	}
	base, _ := os.Getwd()
	dir, err := resolveDir(m.dir.Value(), m.home, base)
	if err != nil {
		return FlowNewParams{}, err.Error()
	}
	p := FlowNewParams{Goal: goal, Cwd: dir, InPlace: m.inPlace, Model: strings.TrimSpace(m.model.Value())}
	if v := strings.TrimSpace(m.maxWorkers.Value()); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 64 {
			return FlowNewParams{}, "max workers must be a number from 1 to 64"
		}
		p.MaxWorkers = n
	}
	if strings.ContainsAny(p.Model, " \t") {
		return FlowNewParams{}, "the model is one word (e.g. sonnet, glm-5.3, any id claude --model takes)"
	}
	return p, ""
}

func (m *flowNewModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.setSize(msg.Width, msg.Height)
		return m, nil
	case flowCreatedMsg:
		m.busy = false
		if msg.err != nil {
			m.err = msg.err.Error()
			return m, nil
		}
		m.done = msg.text
		return m, tea.Tick(flowDoneDelay, func(time.Time) tea.Msg { return flowCloseMsg{} })
	case flowCloseMsg:
		return m, tea.Quit
	case tea.KeyPressMsg:
		if m.done != "" {
			return m, tea.Quit
		}
		if m.busy {
			return m, nil
		}
		switch msg.String() {
		case "esc", "ctrl+c":
			return m, tea.Quit
		case "tab":
			return m, m.focus((m.field + 1) % flowFields)
		case "shift+tab":
			return m, m.focus((m.field + flowFields - 1) % flowFields)
		case "enter", "ctrl+s":
			p, problem := m.params()
			if problem != "" {
				m.err = problem
				return m, nil
			}
			m.busy, m.err = true, ""
			return m, func() tea.Msg {
				text, err := m.create(p)
				return flowCreatedMsg{text, err}
			}
		case "down":
			if m.field != flowFieldGoal || m.goal.Line() == m.goal.LineCount()-1 {
				return m, m.focus(min(m.field+1, flowFields-1))
			}
		case "up":
			if m.field != flowFieldGoal || m.goal.Line() == 0 {
				return m, m.focus(max(m.field-1, 0))
			}
		}
		if m.field == flowFieldInPlace {
			switch letter(msg) {
			case " ", "space", "left", "right", "h", "l", "y", "n":
				m.inPlace = !m.inPlace
				if letter(msg) == "y" {
					m.inPlace = true
				} else if letter(msg) == "n" {
					m.inPlace = false
				}
			}
			return m, nil
		}
		m.err = ""
	}
	var cmd tea.Cmd
	switch m.field {
	case flowFieldGoal:
		m.goal, cmd = m.goal.Update(msg)
	case flowFieldDir:
		m.dir, cmd = m.dir.Update(msg)
	case flowFieldMaxWorkers:
		m.maxWorkers, cmd = m.maxWorkers.Update(msg)
	case flowFieldModel:
		m.model, cmd = m.model.Update(msg)
	}
	return m, cmd
}

func (m *flowNewModel) View() tea.View {
	st := m.st
	if m.done != "" {
		return screen([]string{st.title.Render("New flow"), "", st.text.Render(m.done), "", st.muted.Render("Flows tab: Tab in the sidebar")}, nil)
	}
	label := func(f int, text string) string {
		if m.field == f {
			return st.focus.Render(lipgloss.NewStyle().Width(flowLabelWidth).Render("› " + text))
		}
		return st.label.Render(lipgloss.NewStyle().Width(flowLabelWidth).Render("  " + text))
	}
	lines := []string{st.title.Render("New flow") + st.muted.Render("  plan → parallel workers → integrate → verify"), ""}
	var cur *tea.Cursor
	place := func(c *tea.Cursor, dy int) {
		if c != nil {
			c.X += flowLabelWidth
			c.Y += len(lines) + dy
			cur = c
		}
	}
	goalLines := strings.Split(m.goal.View(), "\n")
	if m.field == flowFieldGoal {
		place(m.goal.Cursor(), 0)
	}
	for i, l := range goalLines {
		lead := strings.Repeat(" ", flowLabelWidth)
		if i == 0 {
			lead = label(flowFieldGoal, "Goal")
		}
		lines = append(lines, lead+l)
	}
	input := func(f int, text string, in textinput.Model) {
		if m.field == f {
			place(in.Cursor(), 0)
		}
		lines = append(lines, label(f, text)+in.View())
	}
	input(flowFieldDir, "Folder", m.dir)
	input(flowFieldMaxWorkers, "Max workers", m.maxWorkers)
	yes, no := st.choice.Render("worktrees"), st.chosen.Render("worktrees")
	if m.inPlace {
		yes, no = st.chosen.Render("in place"), st.choice.Render("worktrees")
	} else {
		yes = st.choice.Render("in place")
	}
	lines = append(lines, label(flowFieldInPlace, "Writes")+no+" "+yes)
	input(flowFieldModel, "Model", m.model)
	lines = append(lines, "")
	switch {
	case m.busy:
		lines = append(lines, st.muted.Render("starting the flow…"))
	case m.err != "":
		lines = append(lines, st.err.Render("✗ "+m.err))
	default:
		note := "workers run headless; denied commands wait for your approval (a)"
		switch {
		case m.field == flowFieldMaxWorkers:
			note = flowMaxWorkersHint
		case m.field == flowFieldModel:
			note = flowModelHint
		case m.inPlace:
			note = "write tasks run one at a time in the folder itself, without worktrees"
		}
		for _, l := range wrap(note, max(m.width-2, 20)) {
			lines = append(lines, st.muted.Render(l))
		}
	}
	lines = append(lines, st.fitHints(max(m.width-2, 20), "enter", "start", "M-enter", "newline", "tab", "next field", "esc", "cancel"))
	return screen(lines, cur)
}

// FlowAction is one journal operation of the action form.
type FlowAction struct {
	Title string   // heading, e.g. "Approve task rm-build of flow 3f2a9c1b"
	Lines []string // what it does (plain text; control characters are removed)
	// Confirm asks yes/no first (No is the default); otherwise the
	// operation runs at once.
	Confirm bool
	// Run performs the operation and returns a line describing the result.
	Run func() (string, error)
}

// RunFlowAction runs the action form. An error of the operation is shown
// until a key is pressed; success closes the form after a moment.
func RunFlowAction(a FlowAction) error {
	_, err := run(newFlowAction(a))
	return err
}

type flowActionModel struct {
	st     styles
	a      FlowAction
	width  int
	height int
	asking bool
	yes    bool
	busy   bool
	result string
	err    string
}

type flowActedMsg struct {
	text string
	err  error
}

func newFlowAction(a FlowAction) *flowActionModel {
	return &flowActionModel{st: newStyles(popupTheme), a: a, asking: a.Confirm}
}

func (m *flowActionModel) Init() tea.Cmd {
	if m.asking {
		return nil
	}
	return m.start()
}

func (m *flowActionModel) start() tea.Cmd {
	m.busy = true
	run := m.a.Run
	return func() tea.Msg {
		text, err := run()
		return flowActedMsg{text, err}
	}
}

func (m *flowActionModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case flowActedMsg:
		m.busy = false
		if msg.err != nil {
			m.err = msg.err.Error()
			return m, nil
		}
		m.result = msg.text
		return m, tea.Tick(flowDoneDelay, func(time.Time) tea.Msg { return flowCloseMsg{} })
	case flowCloseMsg:
		return m, tea.Quit
	case tea.KeyPressMsg:
		switch {
		case m.busy:
			return m, nil
		case !m.asking:
			return m, tea.Quit // result or error shown: any key closes
		}
		switch letter(msg) {
		case "y":
			m.asking = false
			return m, m.start()
		case "n", "q", "esc", "ctrl+c":
			return m, tea.Quit
		case "enter":
			if !m.yes {
				return m, tea.Quit
			}
			m.asking = false
			return m, m.start()
		case "left", "right", "tab", "shift+tab", "h", "l":
			m.yes = !m.yes
		}
	}
	return m, nil
}

func (m *flowActionModel) View() tea.View {
	st := m.st
	w := m.width - 2
	if w < 20 {
		w = 74
	}
	// fit lays the lines out, tighter at each level: 1 puts the first
	// line (the flow's goal) on one row, 2 also drops the blank lines, 3
	// also puts every line on one row.
	fit := func(level int) []string {
		var body []string
		for i, l := range m.a.Lines {
			if level >= 2 && strings.TrimSpace(l) == "" {
				continue
			}
			ws := wrap(l, w)
			if len(ws) > 1 && (level >= 3 || (level >= 1 && i == 0)) {
				ws = []string{clipCells(ws[0]+"…", w)}
			}
			body = append(body, ws...)
		}
		return body
	}
	body := fit(0)
	var foot []string
	switch {
	case m.asking:
		yes, no := st.choice, st.chosen
		if m.yes {
			yes, no = st.chosen, st.choice
		}
		foot = append(foot, yes.Render("Yes")+" "+no.Render("No"), "", st.hints("y", "yes", "n", "no", "enter", "choose"))
	case m.busy:
		foot = append(foot, st.muted.Render("working…"))
	case m.err != "":
		for _, l := range wrap("✗ "+clean(m.err), w) {
			foot = append(foot, st.err.Render(l))
		}
		foot = append(foot, "", st.hints("any key", "close"))
	default:
		for _, l := range wrap("✓ "+clean(m.result), w) {
			foot = append(foot, st.text.Render(l))
		}
	}
	// The buttons, hints and result always show: a body taller than the
	// popup gets tighter (the goal first, then the blank lines, then
	// every line on one row) and is cut last, with a "…" line (field
	// demo flow I2: a long goal pushed Yes/No out of the 18-row popup;
	// N2: the rule being approved was cut while blank lines stayed).
	if m.height > 0 {
		room := m.height - 4 - len(foot) // top margin, title, blank, blank before foot
		if room < 1 {
			room = 1
		}
		for level := 1; level <= 3 && len(body) > room; level++ {
			body = fit(level)
		}
		if len(body) > room {
			body = append(body[:room-1:room-1], st.muted.Render("…"))
		}
	}
	lines := append([]string{st.title.Render(clean(m.a.Title)), ""}, body...)
	lines = append(lines, "")
	lines = append(lines, foot...)
	return screen(lines, nil)
}

// clean removes control characters (model and journal text) and folds
// whitespace runs, keeping one line.
func clean(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, "�"))
	return strings.Join(strings.Fields(s), " ")
}
