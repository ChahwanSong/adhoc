// Package flowview is the live view of one flow (`adhoc flow show <id>
// --follow` on a terminal, plan v0.8 Task 4): the flow's state and its
// task list, refreshed twice a second, and below it the tail of the
// selected task's latest worker log. j/k select a task, q closes. It
// opens in a popup from the sidebar's Flows tab (Enter).
//
// Everything drawn comes from the journal and worker logs, which hold
// model text: it is stripped of escape sequences and control characters
// before drawing.
package flowview

import (
	"fmt"
	"image/color"
	"strings"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

// Flow is the view's data for one flow.
type Flow struct {
	ID, State, Goal, Error, Summary string
	// Spend is a one-line account of what the flow spent against its
	// budget and its liveness events ("" = nothing to show).
	Spend       string
	Done, Total int
	Running     bool // a runner is active
	Tasks       []Task
}

// Task is one task of a Flow.
type Task struct {
	ID, Title, Role, Kind, State, Detail string
	Attempt                              int
}

// Source reads the flow and its logs. Load returns the flow's current
// state; Tail returns the last (at most n) rendered lines of task's
// latest worker log and that log's stage ("work", "verify", ...).
// Both are called off the UI goroutine.
type Source struct {
	Load func() (Flow, error)
	Tail func(task string, n int) (lines []string, stage string)
}

// refresh is how often the view reloads the flow and the log.
const refresh = 500 * time.Millisecond

// maxTail is the most log lines asked for.
const maxTail = 200

// Run shows flow src until q, Esc or Ctrl-C, with task selected first
// ("" = the first running task, else one waiting for approval, else the
// first).
func Run(src Source, task string, th theme.Theme) error {
	_, err := tea.NewProgram(New(src, task, th), theme.ProgramColorProfile()).Run()
	return err
}

type (
	loadedMsg struct {
		flow  Flow
		err   error
		task  string
		tail  []string
		stage string
	}
	tickMsg struct{}
)

// Model is the view's Bubble Tea model.
type Model struct {
	src    Source
	th     theme.Theme
	flow   Flow
	loaded bool
	err    string
	sel    string // selected task id
	picked bool   // the user (or --task) chose sel
	tail   []string
	stage  string
	tailOf string // the task tail belongs to
	width  int
	height int
	frame  int
}

// New returns the view's model.
func New(src Source, task string, th theme.Theme) *Model {
	return &Model{src: src, th: th, sel: task, picked: task != "", width: 100, height: 30}
}

func (m *Model) Init() tea.Cmd { return m.load() }

// load reads the flow and the selected task's log in the background.
func (m *Model) load() tea.Cmd {
	src, sel, picked := m.src, m.sel, m.picked
	return func() tea.Msg {
		f, err := src.Load()
		if err != nil {
			return loadedMsg{err: err}
		}
		if !picked || !hasTask(f, sel) {
			sel = defaultTask(f, sel)
		}
		msg := loadedMsg{flow: f, task: sel}
		if sel != "" && src.Tail != nil {
			msg.tail, msg.stage = src.Tail(sel, maxTail)
		}
		return msg
	}
}

func hasTask(f Flow, id string) bool {
	for _, t := range f.Tasks {
		if t.ID == id {
			return true
		}
	}
	return false
}

// defaultTask keeps cur when the flow has it, else picks the first
// running task, else the first waiting for approval, else the first.
func defaultTask(f Flow, cur string) string {
	if cur != "" && hasTask(f, cur) {
		return cur
	}
	for _, want := range []string{"running", "needs_approval", "failed", "interrupted"} {
		for _, t := range f.Tasks {
			if t.State == want {
				return t.ID
			}
		}
	}
	if len(f.Tasks) > 0 {
		return f.Tasks[0].ID
	}
	return ""
}

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case loadedMsg:
		if msg.err != nil {
			m.err = msg.err.Error()
		} else {
			m.err = ""
			m.flow, m.loaded = msg.flow, true
			if !m.picked || !hasTask(m.flow, m.sel) {
				m.sel = msg.task
			}
			if msg.task == m.sel {
				m.tail, m.stage, m.tailOf = msg.tail, msg.stage, msg.task
			}
		}
		return m, tea.Tick(refresh, func(time.Time) tea.Msg { return tickMsg{} })
	case tickMsg:
		m.frame++
		return m, m.load()
	case tea.KeyPressMsg:
		switch msg.String() {
		case "q", "esc", "ctrl+c":
			return m, tea.Quit
		case "j", "down":
			return m, m.move(1)
		case "k", "up":
			return m, m.move(-1)
		case "g", "home":
			return m, m.move(-len(m.flow.Tasks))
		case "G", "end":
			return m, m.move(len(m.flow.Tasks))
		}
	}
	return m, nil
}

// move selects the task delta rows away and loads its log at once.
func (m *Model) move(delta int) tea.Cmd {
	if len(m.flow.Tasks) == 0 {
		return nil
	}
	i := 0
	for k, t := range m.flow.Tasks {
		if t.ID == m.sel {
			i = k
		}
	}
	i = min(max(i+delta, 0), len(m.flow.Tasks)-1)
	if m.flow.Tasks[i].ID == m.sel {
		return nil
	}
	m.sel, m.picked = m.flow.Tasks[i].ID, true
	src, sel := m.src, m.sel
	if src.Tail == nil {
		return nil
	}
	flow := m.flow
	return func() tea.Msg {
		tail, stage := src.Tail(sel, maxTail)
		return loadedMsg{flow: flow, task: sel, tail: tail, stage: stage}
	}
}

// View draws the flow.
func (m *Model) View() tea.View {
	v := tea.NewView(strings.Join(m.lines(), "\n"))
	v.AltScreen = true
	return v
}

func (m *Model) style(fg color.Color, bold bool) lipgloss.Style {
	return lipgloss.NewStyle().Foreground(fg).Bold(bold)
}

// lines renders the view into at most m.height lines of m.width cells.
func (m *Model) lines() []string {
	w := max(m.width, 20)
	th := m.th
	fit := func(s string) string { return ansi.Truncate(s, w, "…") }
	var out []string
	if !m.loaded {
		msg := "loading…"
		if m.err != "" {
			msg = "! " + clean(m.err)
		}
		return []string{fit(" " + msg)}
	}
	f := m.flow
	head := m.style(th.Accent, true).Render(" flow "+clean(f.ID)) + "  " +
		m.style(stateColor(th, f.State), true).Render(words(f.State)) +
		m.style(th.Muted, false).Render(fmt.Sprintf("  %d/%d tasks", f.Done, f.Total))
	if f.Running {
		head += m.style(th.Muted, false).Render("  · runner active")
	}
	out = append(out, fit(head))
	out = append(out, fit(" "+m.style(th.Fg, false).Render(clean(f.Goal))))
	if f.Spend != "" {
		out = append(out, fit(" "+m.style(th.Muted, false).Render(clean(f.Spend))))
	}
	if f.Error != "" {
		out = append(out, fit(" "+m.style(th.Error, false).Render("! "+clean(f.Error))))
	}
	if m.err != "" {
		out = append(out, fit(" "+m.style(th.Error, false).Render("! "+clean(m.err))))
	}
	out = append(out, "")

	// Task list: up to half the screen, scrolled to the selection.
	room := max(m.height-len(out)-4, 3)
	listRoom := min(len(f.Tasks), max(room/2, 3))
	sel := 0
	for i, t := range f.Tasks {
		if t.ID == m.sel {
			sel = i
		}
	}
	start := min(max(sel-listRoom/2, 0), max(len(f.Tasks)-listRoom, 0))
	if len(f.Tasks) == 0 {
		out = append(out, " "+m.style(th.Muted, false).Render("no tasks yet (planning)"))
	}
	idW := 4
	for _, t := range f.Tasks {
		idW = max(idW, min(lipgloss.Width(clean(t.ID)), 24))
	}
	for i := start; i < start+listRoom && i < len(f.Tasks); i++ {
		t := f.Tasks[i]
		mark := "  "
		if t.ID == m.sel {
			mark = m.style(th.Accent, true).Render("› ")
		}
		icon, col := m.icon(t.State)
		id := ansi.Truncate(clean(t.ID), idW, "…")
		line := mark + m.style(col, false).Render(icon) + " " +
			m.style(th.Fg, t.ID == m.sel).Render(id+strings.Repeat(" ", idW-lipgloss.Width(id))) + " " +
			m.style(stateColor(th, t.State), false).Render(fmt.Sprintf("%-14s", words(t.State))) +
			m.style(th.Muted, false).Render(fmt.Sprintf(" %-12s", clean(t.Role)))
		if t.Attempt > 1 {
			line += m.style(th.NeedsInput, false).Render(fmt.Sprintf(" try %d", t.Attempt))
		}
		if d := clean(t.Detail); d != "" {
			line += m.style(th.Muted, false).Render("  " + d)
		}
		out = append(out, fit(line))
	}
	if hidden := len(f.Tasks) - listRoom; hidden > 0 {
		out = append(out, m.style(th.Muted, false).Render(fmt.Sprintf("   %d more (j/k)", hidden)))
	}

	// The selected task's log tail fills the rest.
	label := " log "
	if m.sel != "" {
		label = " log: " + clean(m.sel)
		if m.stage != "" && m.tailOf == m.sel {
			label += " (" + clean(m.stage) + ")"
		}
		label += " "
	}
	ruleW := max(w-2-lipgloss.Width(label), 0)
	out = append(out, m.style(th.Muted, false).Render("──")+m.style(th.Accent, false).Render(label)+
		m.style(th.Muted, false).Render(strings.Repeat("─", ruleW)))
	footer := m.style(th.Accent, false).Render(" j/k") + m.style(th.Muted, false).Render(" task  ") +
		m.style(th.Accent, false).Render("q") + m.style(th.Muted, false).Render(" close")
	logRoom := m.height - len(out) - 1
	var tail []string
	if m.tailOf == m.sel {
		for _, l := range m.tail {
			tail = append(tail, " "+cleanKeep(l))
		}
	}
	if len(tail) == 0 && logRoom > 0 {
		tail = []string{m.style(th.Muted, false).Render(" (no log yet)")}
	}
	if logRoom > 0 && len(tail) > logRoom {
		tail = tail[len(tail)-logRoom:]
	}
	for _, l := range tail {
		if logRoom <= 0 {
			break
		}
		out = append(out, fit(l))
		logRoom--
	}
	for m.height > 0 && len(out) < m.height-1 {
		out = append(out, "")
	}
	out = append(out, footer)
	if m.height > 0 && len(out) > m.height {
		out = out[len(out)-m.height:]
	}
	return out
}

func (m *Model) icon(state string) (string, color.Color) {
	th := m.th
	switch state {
	case "running", "planning":
		frames := []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
		return frames[m.frame%len(frames)], th.Working
	case "done":
		return "✓", th.Done
	case "failed":
		return "✗", th.Error
	case "needs_approval":
		return "!", th.NeedsInput
	case "budget_exhausted":
		return "$", th.NeedsInput
	case "blocked":
		return "⊘", th.Muted
	case "skipped":
		return "↷", th.Muted
	case "interrupted", "cancelled":
		// Stopped with its flow, as the Flows tab shows it (field demo
		// flow N4: it kept a spinner).
		return "■", th.Muted
	}
	return "○", th.Muted
}

func stateColor(th theme.Theme, state string) color.Color {
	switch state {
	case "running", "planning":
		return th.Working
	case "done":
		return th.Done
	case "failed":
		return th.Error
	case "needs_approval", "budget_exhausted":
		return th.NeedsInput
	}
	return th.Muted
}

func words(state string) string { return strings.ReplaceAll(state, "_", " ") }

// clean strips escape sequences and control characters and folds the
// text onto one line.
func clean(s string) string { return strings.Join(strings.Fields(cleanKeep(s)), " ") }

// cleanKeep strips escape sequences and control characters (tabs become
// spaces), keeping the text's own spacing.
func cleanKeep(s string) string {
	s = ansi.Strip(strings.ToValidUTF8(s, "�"))
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t' || r == '\n' || r == '\r':
			return ' '
		case unicode.IsControl(r), r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069, r == 0x200e, r == 0x200f, r == 0x061c:
			return -1
		}
		return r
	}, s)
}
