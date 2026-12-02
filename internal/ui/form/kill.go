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
	// Others names the other sessions working inside the worktree, as the
	// caller saw them: the worktree is kept whatever is chosen. The
	// daemon's answer (rpc.KillResult.Others) is checked again.
	Others []string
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
// first and then removes it whatever it holds. The branch is always kept;
// the worktree is kept while other sessions work in it, and removing it
// first waits for claude and what it started to leave it
// (gitx.RemoveWorktree).
func RunKill(sock string, t KillTarget) error {
	ops := KillOps{
		Kill: func(id string) (rpc.KillResult, error) {
			var res rpc.KillResult
			err := send(sock, rpc.MethodSessionKill, rpc.IDParams{ID: id}, &res)
			return res, err
		},
		Remove: func(path string, force bool) (gitx.RemoveResult, error) {
			ctx, cancel := context.WithTimeout(context.Background(), gitx.LongTimeout+gitx.IdleWait+30*time.Second)
			defer cancel()
			return gitx.RemoveWorktree(ctx, path, force)
		},
	}
	_, err := run(newKill(t, ops))
	return err
}

// RemoveHint is the command that removes the kept worktree at path later.
func RemoveHint(path string) string {
	return "adhoc worktree remove " + shellWord(path)
}

// RestoreHint is the command that restores the killed session ref (its
// short id keeps the command short and unambiguous; a name works too).
func RestoreHint(ref string) string {
	return "adhoc restore " + shellWord(cleanText(ref))
}

// KillRestore is what a kill confirmation promises about restoring.
type KillRestore int

const (
	// KillRestorable: session.restore brings the conversation back.
	KillRestorable KillRestore = iota
	// KillNoConversation: no conversation seen yet (never prompted).
	KillNoConversation
	// KillReattach: attached to a Claude background session, which goes on.
	KillReattach
)

// KillRestoreOf guesses from v's sidebar row what killing it leaves to
// restore: no token usage and no answer yet means claude never got a
// prompt (the daemon checks the transcript when it kills).
func KillRestoreOf(v rpc.SessionView) KillRestore {
	switch {
	case v.Kind == rpc.KindBG:
		return KillReattach
	case v.Usage == nil && v.LastMessage == "":
		return KillNoConversation
	}
	return KillRestorable
}

// shellWord quotes s for a command line shown to the user.
func shellWord(s string) string {
	if s == "" || strings.ContainsAny(s, " '\"\\$`!*?[]{}()<>|&;#~") {
		return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	}
	return s
}

// KillDetails is what the kill confirmation says under "Kill <name>?"
// (v0.10.5; the sidebar's popup, the palette): which session it is (its
// short id and folder, cwd already shortened by the caller), what a kill
// does and how to undo it. Every line fits 52 cells (the sidebar popup's
// text width) when cwd does: the restore command names the short id.
func KillDetails(id8, cwd string, r KillRestore) string {
	head := cleanText(id8) + " · " + cleanText(cwd) + "\n" +
		"Stops claude and removes the session from the list.\n"
	switch r {
	case KillReattach:
		return head + "Its Claude background session goes on: reattach it\n" +
			"from the palette (Claude background sessions)."
	case KillNoConversation:
		return head + "It has no conversation yet (never prompted), so\n" +
			"there may be nothing to restore."
	}
	return head + "The conversation is kept. Bring it back with\n" +
		`"Restore killed session" or ` + RestoreHint(id8)
}

// ConfirmHeight is how many rows RunConfirmDetails draws question and
// details in on a terminal width cells wide (popups size themselves to
// it, so the key hints never fall off the bottom).
func ConfirmHeight(question, details string, width int) int {
	m := &confirmModel{st: newStyles(popupTheme), title: question, details: details, width: width}
	return len(m.titleLines()) + 5 // a blank row on top (screen), the choices and hints below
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
	killed bool     // the session is stopped
	report []string // the refusal's findings (UnsafeRemoveError.Lines)
	scroll int      // first report line shown
	result []string
	resOK  bool
	err    string
	width  int
	height int // rows of the popup (0 = unknown)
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
	m := &killModel{st: st, t: t, ops: ops, in: st.input("", ""), width: 64}
	m.in.SetWidth(20)
	return m
}

func (m *killModel) Init() tea.Cmd { return nil }

func (m *killModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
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
	case "up", "down", "pgup", "pgdown":
		if m.step == killRefused {
			step := map[string]int{"up": -1, "down": 1, "pgup": -5, "pgdown": 5}[k.String()]
			m.scroll = max(0, m.scroll+step)
			return m, nil
		}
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
	others := msg.res.Others
	if len(others) == 0 && msg.res.Worktree == "" {
		others = m.t.Others // a daemon that does not report them
	}
	switch {
	case m.t.Worktree == "":
		return m, tea.Quit
	case m.choice == choiceKeep:
		m.done(true, "✓ session stopped; worktree kept", m.keptLines()...)
		return m, nil
	case len(others) > 0:
		m.done(false, "✗ session stopped; worktree kept: still used by "+sessionNames(others),
			m.t.Worktree, "kill those first, then remove it with:", RemoveHint(m.t.Worktree))
		return m, nil
	case m.choice == choiceRemove:
		return m, m.remove(false)
	}
	return m, m.remove(true)
}

// sessionNames lists session names: "session a" or "sessions a, b".
func sessionNames(names []string) string {
	if len(names) == 1 {
		return "session " + names[0]
	}
	return "sessions " + strings.Join(names, ", ")
}

func (m *killModel) remove(force bool) tea.Cmd {
	m.step, m.busy = killBusy, "waiting for claude to exit, then removing the worktree…"
	path, remove := m.t.Worktree, m.ops.Remove
	return func() tea.Msg {
		res, err := remove(path, force)
		return removedMsg{force: force, res: res, err: err}
	}
}

func (m *killModel) onRemoved(msg removedMsg) (tea.Model, tea.Cmd) {
	var ue *gitx.UnsafeRemoveError
	var be *gitx.BusyError
	switch {
	case errors.As(msg.err, &ue) && !msg.force:
		m.step, m.report, m.scroll, m.err = killRefused, ue.Lines(), 0, ""
		if ue.Branch != "" {
			m.t.Branch = ue.Branch
		}
		m.in.SetValue("")
		return m, m.in.Focus()
	case errors.As(msg.err, &be):
		m.done(false, "✗ session stopped; worktree kept: still in use by "+strings.Join(be.Procs, ", "),
			m.t.Worktree, "stop them, then remove it with:", RemoveHint(m.t.Worktree))
		return m, nil
	case msg.err != nil:
		m.done(false, "✗ session stopped; the worktree could not be removed", msg.err.Error())
		return m, nil
	}
	branch := msg.res.Branch
	if branch == "" {
		branch = m.t.Branch
	}
	var lines []string
	if branch != "" {
		lines = append(lines, "branch "+branch+" is kept")
	}
	for _, r := range msg.res.KeptRefs {
		lines = append(lines, "commits only it had are kept as "+r)
	}
	if msg.res.Gone && msg.res.Unregistered {
		m.done(true, "✓ session stopped; the worktree was already gone", lines...)
		return m, nil
	}
	if msg.res.Gone {
		m.done(true, "✓ session stopped; the worktree was already gone (registration cleaned up)", lines...)
		return m, nil
	}
	m.done(true, "✓ session stopped; worktree removed", lines...)
	return m, nil
}

func (m *killModel) keptLines() []string {
	lines := []string{m.t.Worktree}
	if m.t.Branch != "" {
		lines = append(lines, "branch "+m.t.Branch)
	}
	return append(lines, "remove it later with:", RemoveHint(m.t.Worktree))
}

func (m *killModel) done(ok bool, head string, lines ...string) {
	m.step, m.resOK = killDone, ok
	m.result = append([]string{head}, lines...)
}

// wrap cleans and wraps text (one or more lines) to w cells. A line's
// leading spaces are kept, and its continuation lines get the same
// indent.
func wrap(text string, w int) []string {
	var out []string
	for _, raw := range strings.Split(text, "\n") {
		trimmed := strings.TrimLeft(raw, " ")
		indent := strings.Repeat(" ", min(len(raw)-len(trimmed), w/2))
		iw := max(w-len(indent), 4)
		// Wordwrap may leave a breakpoint one cell past the limit: wrap
		// one short, then hard-wrap whatever still overflows.
		body := ansi.Hardwrap(ansi.Wordwrap(cleanText(trimmed), iw-1, " /"), iw, true)
		for _, l := range strings.Split(body, "\n") {
			out = append(out, indent+l)
		}
	}
	return out
}

func (m *killModel) View() tea.View {
	st := m.st
	w := max(m.width-2, 20)
	wrapLines := func(style lipgloss.Style, text string) []string {
		var out []string
		for _, l := range wrap(text, w) {
			out = append(out, style.Render(l))
		}
		return out
	}
	lines := []string{st.warning.Render(ansi.Truncate("Kill "+cleanText(m.t.Name)+"?", w, "…"))}
	if m.t.Worktree != "" {
		lines = append(lines, wrapLines(st.muted, "worktree "+m.t.Worktree+" (branch "+m.t.Branch+")")...)
	}
	id := m.t.ID
	if len(id) > 8 {
		id = id[:8]
	}
	lines = append(lines, wrapLines(st.muted, "session "+id+" is removed from the list; the conversation is kept (restore: palette \"Restore killed session\", or "+RestoreHint(id)+")")...)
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
		lines = append(lines, "")
		if len(m.t.Others) > 0 {
			lines = append(lines, wrapLines(st.warning, "also used by "+sessionNames(m.t.Others)+": the worktree is kept either way")...)
		}
		// The letters act at once; Enter takes the highlighted row (field
		// demo git I4: "k/r/f choose · enter ok" read as two steps).
		lines = append(lines, st.muted.Render("the branch is kept either way"),
			st.muted.Render(ansi.Truncate("restoring it later needs the worktree: k keeps it", w, "…")),
			st.hints("k/r/f", "do it now", "↑/↓ enter", "choose", "esc", "cancel"))
	case killTyping, killRefused:
		var tail []string
		if m.step == killRefused {
			tail = append(tail, "", st.text.Render("The session is stopped and the worktree kept."))
		} else {
			lines = append(lines, wrapLines(st.text, "This deletes the worktree with its uncommitted, untracked and ignored files.")...)
		}
		prompt := fmt.Sprintf("Type %s to delete it:", DeleteWord)
		if m.step == killRefused {
			prompt = fmt.Sprintf("Type %s to delete it anyway:", DeleteWord) // only after a refusal (field demo git I6)
		}
		tail = append(tail, st.warning.Render(prompt))
		inY := len(tail)
		tail = append(tail, st.focus.Render("› ")+m.in.View())
		if m.err != "" {
			tail = append(tail, st.err.Render("✗ "+m.err))
		}
		back := "back"
		if m.step == killRefused {
			back = "keep it"
		}
		hints := []string{"enter", "delete", "esc", back}
		if m.step == killRefused {
			report := wrapLines(st.text, strings.Join(m.report, "\n"))
			if m.t.Branch != "" {
				report = append(report, wrapLines(st.muted, "(branch "+m.t.Branch+" is kept either way)")...)
			}
			// The prompt, the input and the hints always show; the report
			// gets the rows left and scrolls when it needs more.
			room := len(report)
			if m.height > 0 {
				room = m.height - 2 - len(lines) - len(tail) - 1
			}
			if room < len(report) {
				room = max(room-1, 1)
				m.scroll = min(m.scroll, len(report)-room)
				end := m.scroll + room
				lines = append(lines, report[m.scroll:end]...)
				lines = append(lines, st.muted.Render(fmt.Sprintf("lines %d-%d of %d", m.scroll+1, end, len(report))))
				hints = append([]string{"↑/↓", "scroll"}, hints...)
			} else {
				m.scroll = 0
				lines = append(lines, report...)
			}
		}
		inY += len(lines)
		lines = append(lines, tail...)
		lines = append(lines, st.hints(hints...))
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
