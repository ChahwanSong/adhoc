package form

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/ChahwanSong/adhoc/internal/gitx"
	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// DeleteWord is what the user types to confirm deleting a worktree.
const DeleteWord = "delete"

// KillTarget is the session the kill form stops.
type KillTarget struct {
	ID, Name         string
	Worktree, Branch string // "" for an ordinary session
}

// KillOps are the kill form's side effects (tests replace them).
type KillOps struct {
	Kill   func(id string) (rpc.KillResult, error)
	Remove func(path string, force bool) (gitx.RemoveResult, error)
}

// RunKill asks how to kill a worktree session (spec §6.11, plan v0.6 Task
// 4): k stops it and keeps the worktree; r stops it and removes the
// worktree only if nothing would be lost, else shows what would be (and
// offers the forced removal after typing "delete"); f asks for "delete"
// first and then removes it whatever it holds. The branch is always kept,
// and the worktree is touched only after claude has stopped.
func RunKill(sock string, t KillTarget) error {
	ops := KillOps{
		Kill: func(id string) (rpc.KillResult, error) {
			var res rpc.KillResult
			err := send(sock, rpc.MethodSessionKill, rpc.IDParams{ID: id}, &res)
			return res, err
		},
		Remove: func(path string, force bool) (gitx.RemoveResult, error) {
			ctx, cancel := context.WithTimeout(context.Background(), gitx.LongTimeout+30*time.Second)
			defer cancel()
			return gitx.RemoveWorktree(ctx, path, force)
		},
	}
	_, err := run(newKill(t, ops))
	return err
}

type killStep int

const (
	killChoose  killStep = iota // keep / remove / force
	killTyping                  // type "delete" before a forced removal
	killBusy                    // stopping the session or removing the worktree
	killRefused                 // the safe removal refused: report, type "delete" to force
	killDone                    // result; any key closes
)

// Choices of the first step.
const (
	choiceKeep = iota
	choiceRemove
	choiceForce
	numChoices
)

type killModel struct {
	st     styles
	t      KillTarget
	ops    KillOps
	step   killStep
	choice int
	in     textinput.Model
	busy   string
	killed bool // the session is stopped
	report string
	result []string
	resOK  bool
	err    string
	width  int
}

type killedMsg struct {
	res rpc.KillResult
	err error
}

type removedMsg struct {
	force bool
	res   gitx.RemoveResult
	err   error
}

func newKill(t KillTarget, ops KillOps) *killModel {
	st := newStyles(popupTheme)
	m := &killModel{st: st, t: t, ops: ops, in: st.input("", DeleteWord), width: 64}
	m.in.SetWidth(20)
	return m
}

func (m *killModel) Init() tea.Cmd { return nil }

func (m *killModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		return m, nil
	case killedMsg:
		return m.onKilled(msg)
	case removedMsg:
		return m.onRemoved(msg)
	case tea.PasteMsg:
		if m.step == killTyping || m.step == killRefused {
			var cmd tea.Cmd
			m.in, cmd = m.in.Update(msg)
			return m, cmd
		}
	case tea.KeyPressMsg:
		if msg.String() == "ctrl+c" && m.step != killBusy {
			return m, tea.Quit
		}
		switch m.step {
		case killChoose:
			return m.chooseKey(msg)
		case killTyping, killRefused:
			return m.typeKey(msg)
		case killDone:
			return m, tea.Quit
		}
	}
	return m, nil
}

func (m *killModel) chooseKey(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch letter(k) {
	case "esc", "q", "n":
		return m, tea.Quit
	case "k":
		return m, m.kill(choiceKeep)
	case "r":
		return m, m.kill(choiceRemove)
	case "f":
		m.choice = choiceForce
		return m, m.typing()
	case "up", "shift+tab":
		m.choice = (m.choice + numChoices - 1) % numChoices
	case "down", "tab":
		m.choice = (m.choice + 1) % numChoices
	case "enter":
		if m.choice == choiceForce {
			return m, m.typing()
		}
		return m, m.kill(m.choice)
	}
	return m, nil
}

func (m *killModel) typing() tea.Cmd {
	m.step, m.err = killTyping, ""
	m.in.SetValue("")
	return m.in.Focus()
}

func (m *killModel) typeKey(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch k.String() {
	case "esc":
		if m.step == killRefused {
			m.done(true, "✓ session stopped; worktree kept", m.keptLines()...)
			return m, nil
		}
		m.step, m.err = killChoose, ""
		m.in.Blur()
		return m, nil
	case "enter":
		if strings.TrimSpace(m.in.Value()) != DeleteWord {
			m.err = fmt.Sprintf("type %q to confirm, or esc", DeleteWord)
			return m, nil
		}
		m.in.Blur()
		if m.killed {
			return m, m.remove(true)
		}
		return m, m.kill(choiceForce)
	}
	var cmd tea.Cmd
	m.in, cmd = m.in.Update(k)
	return m, cmd
}

// kill stops the session, then acts on the worktree per choice.
func (m *killModel) kill(choice int) tea.Cmd {
	m.choice, m.step, m.busy, m.err = choice, killBusy, "stopping the session…", ""
	id, kill := m.t.ID, m.ops.Kill
	return func() tea.Msg {
		res, err := kill(id)
		return killedMsg{res: res, err: err}
	}
}

func (m *killModel) onKilled(msg killedMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		m.done(false, "✗ kill failed", msg.err.Error())
		return m, nil
	}
	m.killed = true
	if msg.res.Worktree != "" {
		m.t.Worktree, m.t.Branch = msg.res.Worktree, msg.res.Branch
	}
	switch {
	case m.t.Worktree == "":
		return m, tea.Quit
	case m.choice == choiceRemove:
		return m, m.remove(false)
	case m.choice == choiceForce:
		return m, m.remove(true)
	}
	return m, tea.Quit // keep
}

func (m *killModel) remove(force bool) tea.Cmd {
	m.step, m.busy = killBusy, "removing the worktree…"
	path, remove := m.t.Worktree, m.ops.Remove
	return func() tea.Msg {
		res, err := remove(path, force)
		return removedMsg{force: force, res: res, err: err}
	}
}

func (m *killModel) onRemoved(msg removedMsg) (tea.Model, tea.Cmd) {
	var ue *gitx.UnsafeRemoveError
	switch {
	case errors.As(msg.err, &ue) && !msg.force:
		m.step, m.report, m.err = killRefused, ue.Error(), ""
		m.in.SetValue("")
		return m, m.in.Focus()
	case msg.err != nil:
		m.done(false, "✗ session stopped; the worktree could not be removed", msg.err.Error())
		return m, nil
	}
	branch := msg.res.Branch
	if branch == "" {
		branch = m.t.Branch
	}
	lines := []string{"branch " + branch + " is kept"}
	if msg.res.KeptRef != "" {
		lines = append(lines, "the detached HEAD is kept as "+msg.res.KeptRef)
	}
	m.done(true, "✓ session stopped; worktree removed", lines...)
	return m, nil
}

func (m *killModel) keptLines() []string {
	return []string{m.t.Worktree, "branch " + m.t.Branch}
}

func (m *killModel) done(ok bool, head string, lines ...string) {
	m.step, m.resOK = killDone, ok
	m.result = append([]string{head}, lines...)
}

func (m *killModel) View() tea.View {
	st := m.st
	w := max(m.width-2, 20)
	wrapLines := func(style lipgloss.Style, text string) []string {
		var out []string
		for _, raw := range strings.Split(text, "\n") {
			for _, l := range strings.Split(ansi.Wordwrap(cleanText(raw), w, " /"), "\n") {
				out = append(out, style.Render(ansi.Truncate(l, w, "…")))
			}
		}
		return out
	}
	lines := []string{st.warning.Render(ansi.Truncate("Kill "+cleanText(m.t.Name)+"?", w, "…"))}
	if m.t.Worktree != "" {
		lines = append(lines, wrapLines(st.muted, "worktree "+m.t.Worktree+" (branch "+m.t.Branch+")")...)
	}
	lines = append(lines, "")
	var cur *tea.Cursor
	switch m.step {
	case killChoose:
		texts := [numChoices][2]string{
			{"k", "stop it, keep the worktree"},
			{"r", "stop it, remove the worktree if nothing would be lost"},
			{"f", "stop it, delete the worktree and everything in it"},
		}
		for i, c := range texts {
			row := st.key.Render(c[0]) + " " + c[1]
			if i == m.choice {
				row = st.focus.Render("› ") + row
			} else {
				row = "  " + st.text.Render(row)
			}
			lines = append(lines, ansi.Truncate(row, w, "…"))
		}
		lines = append(lines, "", st.muted.Render("the branch is kept either way"),
			st.hints("k/r/f", "choose", "enter", "ok", "esc", "cancel"))
	case killTyping, killRefused:
		if m.step == killRefused {
			lines = append(lines, wrapLines(st.text, m.report)...)
			lines = append(lines, "", st.text.Render("The session is stopped and the worktree kept."))
		} else {
			lines = append(lines, wrapLines(st.text, "This deletes the worktree with its uncommitted, untracked and ignored files.")...)
		}
		lines = append(lines, st.warning.Render(fmt.Sprintf("Type %s to delete it anyway:", DeleteWord)))
		inY := len(lines)
		lines = append(lines, st.focus.Render("› ")+m.in.View())
		if m.err != "" {
			lines = append(lines, st.err.Render("✗ "+m.err))
		}
		back := "back"
		if m.step == killRefused {
			back = "keep it"
		}
		lines = append(lines, st.hints("enter", "delete", "esc", back))
		if c := m.in.Cursor(); c != nil {
			c.X += 2
			c.Y = inY
			cur = c
		}
	case killBusy:
		lines = append(lines, st.muted.Render(m.busy))
	case killDone:
		style := st.err
		if m.resOK {
			style = lipgloss.NewStyle().Foreground(st.th.Done).Bold(true)
		}
		lines = append(lines, wrapLines(style, m.result[0])...)
		for _, l := range m.result[1:] {
			lines = append(lines, wrapLines(st.text, l)...)
		}
		lines = append(lines, "", st.hints("any key", "close"))
	}
	return screen(lines, cur)
}
