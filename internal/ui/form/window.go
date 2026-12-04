package form

import (
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"os"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"golang.org/x/term"

	"github.com/ChahwanSong/adhoc/internal/guardwin"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/ui/fuzzy"
)

// WindowOps are the maintenance-window popup's daemon calls (tests
// replace them).
type WindowOps struct {
	Prepare func(sid string) (rpc.GuardWindowPrepare, error)
	Open    func(p rpc.GuardWindowOpenParams) (rpc.WindowView, error)
	Close   func(sid string) error
}

// ErrWindowCode is RunWindow's error after three wrong codes.
var ErrWindowCode = errors.New("wrong code typed three times")

// windowTries is how many wrong codes close the popup.
const windowTries = 3

// newCode draws the 4-digit code (crypto/rand). It exists only in this
// process: never in argv, the environment, a file or an RPC. A variable
// for tests.
var newCode = func() string {
	var b strings.Builder
	for range 4 {
		n, err := rand.Int(rand.Reader, big.NewInt(10))
		if err != nil {
			n = big.NewInt(int64(time.Now().UnixNano() % 10))
		}
		b.WriteByte(byte('0' + n.Int64()))
	}
	return b.String()
}

// RunWindow is the maintenance-window popup (`adhoc form window`, M-i,
// the sidebar's m, the palette): it shows the session, Claude's
// permission mode, the hosts (critical ones cannot be ticked), the
// durations and what is covered, and opens the window once the user types
// the code it shows. An open window can be closed with Enter or changed
// (a new code). It returns ErrWindowCode after three wrong codes.
func RunWindow(sock, sid string) error {
	home, _ := os.UserHomeDir()
	ops := WindowOps{
		Prepare: func(sid string) (rpc.GuardWindowPrepare, error) {
			var res rpc.GuardWindowPrepare
			err := send(sock, rpc.MethodGuardWindowPrepare, rpc.GuardWindowPrepareParams{SID: sid}, &res)
			return res, OldDaemonErr(rpc.MethodGuardWindowPrepare, err)
		},
		Open: func(p rpc.GuardWindowOpenParams) (rpc.WindowView, error) {
			var res rpc.WindowView
			err := send(sock, rpc.MethodGuardWindowOpen, p, &res)
			return res, OldDaemonErr(rpc.MethodGuardWindowOpen, err)
		},
		Close: func(sid string) error {
			return OldDaemonErr(rpc.MethodGuardWindowClose, send(sock, rpc.MethodGuardWindowClose, rpc.GuardWindowCloseParams{SID: sid}, nil))
		},
	}
	// prepare runs before the terminal UI starts, so a refusal (the
	// daemon's peer checks) is reported even where no terminal is; on a
	// terminal (the popup) it is also shown until a key is pressed.
	res, err := ops.Prepare(sid)
	if err != nil && !term.IsTerminal(int(os.Stdin.Fd())) {
		return err
	}
	wm := newWindowForm(ops, sid, home, time.Now)
	wm.pre = &preparedMsg{res: res, err: err}
	m, rerr := run(wm)
	if err != nil {
		return err
	}
	if rerr != nil {
		return rerr
	}
	if wm, ok := m.(*windowModel); ok && wm.failed {
		return ErrWindowCode
	}
	return nil
}

type preparedMsg struct {
	res rpc.GuardWindowPrepare
	err error
}

type openedMsg struct {
	res rpc.WindowView
	err error
}

type closedMsg struct{ err error }

// Popup screens.
const (
	winLoading = iota
	winRefused
	winExisting
	winForm
)

// Form focus.
const (
	focusHosts = iota
	focusDuration
	focusCode
)

type windowModel struct {
	pre    *preparedMsg // prepared before the program started
	st     styles
	ops    WindowOps
	sid    string
	home   string
	now    func() time.Time
	screen int
	prep   rpc.GuardWindowPrepare
	err    string

	ticked  map[string]bool
	cursor  int // index into visible()
	offset  int
	filter  textinput.Model
	filting bool
	durIdx  int
	durSec  int64 // the selected duration (kept across a re-prepare when still offered)
	focus   int
	code    string // the code to type
	typed   string
	tries   int
	busy    bool
	failed  bool // three wrong codes
	done    bool
	w, h    int
}

func newWindowForm(ops WindowOps, sid, home string, now func() time.Time) *windowModel {
	st := newStyles(popupTheme)
	m := &windowModel{st: st, ops: ops, sid: sid, home: home, now: now, ticked: map[string]bool{},
		filter: st.input("", "filter hosts"), w: 76, h: 24}
	m.filter.SetWidth(30)
	return m
}

func (m *windowModel) prepare() tea.Cmd {
	prep, sid := m.ops.Prepare, m.sid
	return func() tea.Msg {
		res, err := prep(sid)
		return preparedMsg{res, err}
	}
}

func (m *windowModel) Init() tea.Cmd {
	if pre := m.pre; pre != nil {
		m.pre = nil
		return func() tea.Msg { return *pre }
	}
	return m.prepare()
}

// visible are the indexes of the hosts the filter keeps.
func (m *windowModel) visible() []int {
	q := strings.TrimSpace(m.filter.Value())
	var out []int
	for i, h := range m.prep.Hosts {
		if q == "" {
			out = append(out, i)
			continue
		}
		if _, _, ok := fuzzy.Match(q, h.Name+" "+h.Group); ok {
			out = append(out, i)
		}
	}
	return out
}

func (m *windowModel) startForm() {
	m.screen, m.focus, m.typed, m.err = winForm, focusHosts, "", ""
	m.code = newCode()
	m.pickDuration()
	if m.prep.Open != nil {
		for _, h := range m.prep.Open.Hosts {
			m.ticked[h] = true
		}
		if len(m.chosenHosts()) > 0 {
			m.focus = focusCode // hosts already filled in: the code is next
		}
	}
}

// pickDuration selects the default duration, or keeps the selected one
// while it is still offered (a failed open may offer fewer).
func (m *windowModel) pickDuration() {
	if m.durIdx >= 0 && m.durIdx < len(m.prep.Durations) && m.durSec != 0 && m.prep.Durations[m.durIdx] == m.durSec {
		return
	}
	m.durIdx = 0
	for i, sec := range m.prep.Durations {
		if sec == m.prep.DefaultSec {
			m.durIdx = i
		}
	}
	m.durSec = 0
	if m.durIdx < len(m.prep.Durations) {
		m.durSec = m.prep.Durations[m.durIdx]
	}
}

// setDur selects duration i.
func (m *windowModel) setDur(i int) {
	if i >= 0 && i < len(m.prep.Durations) {
		m.durIdx, m.durSec = i, m.prep.Durations[i]
	}
}

func (m *windowModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		return m, nil
	case preparedMsg:
		m.busy = false
		if msg.err != nil {
			m.screen, m.err = winRefused, msg.err.Error()
			return m, nil
		}
		reopen := m.screen == winForm
		m.prep = msg.res
		switch {
		case m.prep.Refusal != "":
			m.screen, m.err = winRefused, m.prep.Refusal
		case reopen:
			// A fresh nonce after a failed open: a new code too, and the
			// durations offered now (Claude's mode may have changed).
			m.code, m.typed = newCode(), ""
			m.pickDuration()
		case m.prep.Open != nil:
			m.screen = winExisting
		default:
			m.startForm()
		}
		return m, nil
	case openedMsg:
		m.busy = false
		if msg.err != nil {
			// The nonce is spent: fetch a new one (and a new code).
			m.err, m.typed = msg.err.Error(), ""
			m.busy = true
			return m, m.prepare()
		}
		m.done = true
		return m, tea.Quit
	case closedMsg:
		m.busy = false
		if msg.err != nil {
			m.err = msg.err.Error()
			return m, nil
		}
		m.done = true
		return m, tea.Quit
	case tea.KeyPressMsg:
		return m.key(msg)
	}
	return m, nil
}

func (m *windowModel) key(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if k.String() == "ctrl+c" {
		return m, tea.Quit
	}
	switch m.screen {
	case winLoading:
		if k.String() == "esc" {
			return m, tea.Quit
		}
		return m, nil
	case winRefused:
		return m, tea.Quit // any key closes
	case winExisting:
		switch letter(k) {
		case "esc":
			return m, tea.Quit
		case "enter":
			if m.busy {
				return m, nil
			}
			m.busy = true
			cl, sid := m.ops.Close, m.prep.Session.ID
			return m, func() tea.Msg { return closedMsg{cl(sid)} }
		case "c":
			m.startForm()
		}
		return m, nil
	}
	if m.busy {
		if k.String() == "esc" {
			return m, tea.Quit
		}
		return m, nil
	}
	if m.filting {
		switch k.String() {
		case "esc", "enter", "tab":
			m.filting = false
			m.filter.Blur()
			if k.String() == "esc" {
				m.filter.SetValue("")
			}
			m.cursor, m.offset = 0, 0
			return m, nil
		case "up", "down", "ctrl+p", "ctrl+n":
		default:
			var cmd tea.Cmd
			m.filter, cmd = m.filter.Update(k)
			m.cursor, m.offset = 0, 0
			return m, cmd
		}
	}
	switch k.String() {
	case "esc":
		return m, tea.Quit
	case "tab":
		m.focus = (m.focus + 1) % 3
		return m, nil
	case "shift+tab":
		m.focus = (m.focus + 2) % 3
		return m, nil
	}
	if s := letter(k); len(s) == 1 && s[0] >= '0' && s[0] <= '9' {
		// Digits always type the code, whatever row has the focus.
		m.typed += s
		if len(m.typed) == 4 {
			return m.submit()
		}
		return m, nil
	}
	switch m.focus {
	case focusHosts:
		vis := m.visible()
		switch letter(k) {
		case "up", "ctrl+p", "k":
			m.cursor = max(m.cursor-1, 0)
		case "down", "ctrl+n", "j":
			m.cursor = min(m.cursor+1, max(len(vis)-1, 0))
		case "space", " ":
			if m.cursor < len(vis) {
				h := m.prep.Hosts[vis[m.cursor]]
				if h.Eligible {
					m.ticked[h.Name] = !m.ticked[h.Name]
					m.err = ""
				}
			}
		case "/":
			m.filting = true
			m.filter.Focus()
		case "enter":
			m.focus = focusDuration
		}
	case focusDuration:
		switch letter(k) {
		case "left", "h":
			m.setDur(m.durIdx - 1)
		case "right", "l":
			m.setDur(m.durIdx + 1)
		case "enter":
			m.focus = focusCode
		}
	case focusCode:
		if letter(k) == "backspace" && m.typed != "" {
			m.typed = m.typed[:len(m.typed)-1]
		}
	}
	return m, nil
}

// chosenHosts are the ticked hosts in list order.
func (m *windowModel) chosenHosts() []string {
	var out []string
	for _, h := range m.prep.Hosts {
		if h.Eligible && m.ticked[h.Name] {
			out = append(out, h.Name)
		}
	}
	return out
}

func (m *windowModel) submit() (tea.Model, tea.Cmd) {
	typed := m.typed
	m.typed = ""
	if typed != m.code {
		m.tries++
		if m.tries >= windowTries {
			m.failed = true
			m.screen, m.err = winRefused, "wrong code typed three times: nothing was opened"
			return m, nil
		}
		m.err = fmt.Sprintf("wrong code, %d tries left", windowTries-m.tries)
		return m, nil
	}
	hosts := m.chosenHosts()
	if len(hosts) == 0 {
		m.err, m.focus = "tick at least one host", focusHosts
		return m, nil
	}
	if m.durIdx < 0 || m.durIdx >= len(m.prep.Durations) {
		m.err = "no duration is offered"
		return m, nil
	}
	m.busy, m.err = true, ""
	p := rpc.GuardWindowOpenParams{Nonce: m.prep.Nonce, SID: m.prep.Session.ID, Hosts: hosts, DurationSec: m.prep.Durations[m.durIdx]}
	open := m.ops.Open
	return m, func() tea.Msg {
		res, err := open(p)
		return openedMsg{res, err}
	}
}

// modeLine is the Claude permission mode line and whether it is a
// warning (red).
func (m *windowModel) modeLine() (string, bool) {
	switch {
	case !m.prep.ModeSeen:
		return "Claude mode: unknown — treated as unable to prompt: nothing else will ask for covered commands", true
	case m.prep.NoPrompt:
		mode := cleanText(m.prep.Mode)
		return fmt.Sprintf("Claude mode: %s — Claude cannot prompt: nothing else will ask for covered commands", mode), true
	}
	return fmt.Sprintf("Claude mode: %s — Claude still asks before running a command", cleanText(m.prep.Mode)), false
}

// hostRows is how many host rows fit (one line is kept for the "more"
// mark).
func (m *windowModel) hostRows() int { return max(min(m.h-18, len(m.prep.Hosts)), 3) }

func (m *windowModel) View() tea.View {
	st := m.st
	w := max(m.w-2, 30)
	ses := m.prep.Session
	head := fmt.Sprintf("⚒ Maintenance window: %q  %s  %s", cleanText(ses.Name), cleanText(ses.Short), homePath(cleanText(ses.Cwd), m.home))
	lines := []string{st.title.Render(ansi.Truncate(head, w, "…"))}
	switch m.screen {
	case winLoading:
		lines[0] = st.title.Render("⚒ Maintenance window")
		lines = append(lines, "", st.muted.Render("loading…"))
		return screen(lines, nil)
	case winRefused:
		if ses.ID == "" {
			lines[0] = st.title.Render("⚒ Maintenance window")
		}
		lines = append(lines, "")
		for _, l := range wrap("✗ "+m.err, w) {
			lines = append(lines, st.err.Render(l))
		}
		lines = append(lines, "", st.muted.Render("any key closes"))
		return screen(lines, nil)
	case winExisting:
		o := m.prep.Open
		left := o.Left(m.now())
		lines = append(lines, "",
			st.text.Render("Open on "+strings.Join(o.Hosts, ", ")),
			st.text.Render(fmt.Sprintf("%s left · %d skipped so far", leftText(left), o.Skipped)))
		switch {
		case o.NoPrompt:
			lines = append(lines, st.err.Render("Claude cannot prompt: nothing else asks for covered commands"))
		case o.CappedMode != "":
			for _, l := range wrap(cappedText(o.CappedMode), w) {
				lines = append(lines, st.muted.Render(l))
			}
		}
		lines = append(lines, "", st.chosen.Render("Close now")+"  "+st.choice.Render("Change or restart (c)"), "")
		if m.busy {
			lines = append(lines, st.muted.Render("closing…"))
		}
		if m.err != "" {
			lines = append(lines, st.err.Render(ansi.Truncate("✗ "+m.err, w, "…")))
		}
		lines = append(lines, st.fitHints(w, "enter", "close now", "c", "change (new code)", "esc", "keep it open"))
		return screen(lines, nil)
	}
	mode, warn := m.modeLine()
	ms := st.text
	if warn {
		ms = st.err
	}
	for _, l := range wrap(mode, w) {
		lines = append(lines, ms.Render(l))
	}
	label := func(name string, f int) string {
		if m.focus == f {
			return st.focus.Render(name)
		}
		return st.label.Render(name)
	}
	hostHead := label("Hosts", focusHosts) + st.muted.Render("  (space toggles, / filters)")
	if m.filting || m.filter.Value() != "" {
		hostHead = label("Hosts", focusHosts) + "  " + st.focus.Render("/") + m.filter.View()
	}
	lines = append(lines, hostHead)
	filterY := len(lines) - 1
	vis := m.visible()
	rows := m.hostRows()
	if m.cursor < m.offset {
		m.offset = m.cursor
	}
	if m.cursor >= m.offset+rows {
		m.offset = m.cursor - rows + 1
	}
	if len(vis) == 0 {
		lines = append(lines, st.muted.Render("  no host"))
	}
	end := min(m.offset+rows, len(vis))
	for k := m.offset; k < end; k++ {
		h := m.prep.Hosts[vis[k]]
		box, style := "[ ]", st.text
		risk := h.Risk
		switch {
		case !h.Eligible:
			box, style = "[-]", st.muted
			risk = strings.ToUpper(risk)
		case m.ticked[h.Name]:
			box = "[x]"
		}
		text := fmt.Sprintf("%s %-10s %-9s %s", box, cleanText(h.Name), cleanText(risk), cleanText(h.Group))
		if !h.Eligible {
			text += "  never (" + cleanText(h.Why) + ")"
		}
		text = ansi.Truncate(text, w-2, "…")
		if k == m.cursor && m.focus == focusHosts {
			lines = append(lines, st.focus.Render("› ")+style.Render(text))
		} else {
			lines = append(lines, "  "+style.Render(text))
		}
	}
	if above, below := m.offset, len(vis)-end; above > 0 || below > 0 {
		lines = append(lines, st.muted.Render(fmt.Sprintf("  %d more above · %d more below (↑/↓)", above, below)))
	}
	var durs []string
	for i, sec := range m.prep.Durations {
		d := guardwin.FormatDur(time.Duration(sec) * time.Second)
		if i == m.durIdx {
			durs = append(durs, st.chosen.Render(d))
		} else {
			durs = append(durs, st.choice.Render(d))
		}
	}
	durLine := label("Duration", focusDuration) + " " + strings.Join(durs, "")
	if m.prep.NoPrompt {
		durLine += "  " + st.muted.Render("max "+guardwin.FormatDur(time.Duration(slices.Max(append(m.prep.Durations, 0)))*time.Second)+" while Claude cannot prompt")
	}
	lines = append(lines, durLine)
	var covered []string
	for _, n := range m.prep.Coverable {
		covered = append(covered, guardwin.Label(n))
	}
	for _, l := range wrap("Covered: "+strings.Join(covered, " · "), w) {
		lines = append(lines, st.muted.Render(l))
	}
	still := "Still asks: critical and unlisted hosts, other patterns, " + strings.Join(m.prep.NeverShort, " · ") +
		"…, subagents, protected files, unreadable commands"
	for _, l := range wrap(still, w) {
		lines = append(lines, st.muted.Render(l))
	}
	digits := strings.Join(strings.Split(m.code, ""), " ")
	typed := m.typed + strings.Repeat("_", 4-len(m.typed))
	lines = append(lines, label("Type "+digits+" to open:", focusCode)+"  "+st.text.Render(typed)+"        "+st.muted.Render("Esc cancels"))
	switch {
	case m.busy:
		lines = append(lines, st.muted.Render("opening…"))
	case m.err != "":
		lines = append(lines, st.err.Render(ansi.Truncate("✗ "+m.err, w, "…")))
	default:
		lines = append(lines, st.muted.Render("Did not open this yourself? Press Esc."))
	}
	lines = append(lines, st.fitHints(w, "tab", "next", "space", "tick", "←/→", "duration", "digits", "code", "esc", "cancel"))
	var cur *tea.Cursor
	if m.filting {
		if c := m.filter.Cursor(); c != nil {
			c.X += ansi.StringWidth("Hosts  /")
			c.Y += filterY
			cur = c
		}
	}
	return screen(lines, cur)
}

// cappedText explains the cap of a window opened while Claude could not
// prompt (mode at open: "unknown" or a no-prompt mode) whose Claude can
// prompt now.
func cappedText(mode string) string {
	if mode == "unknown" {
		return "Capped at 30m: opened while Claude's mode was unknown"
	}
	return "Capped at 30m: opened while Claude could not prompt (" + cleanText(mode) + ")"
}

// leftText is a remaining time as "23m" (ceil), or "<1m" under a minute
// (the popup does not redraw every second).
func leftText(left time.Duration) string {
	if left < time.Minute {
		return "<1m"
	}
	return fmt.Sprintf("%dm", int((left+time.Minute-1)/time.Minute))
}
