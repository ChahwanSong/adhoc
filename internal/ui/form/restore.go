package form

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/ui/fuzzy"
)

// RestoreOps are the restore picker's daemon calls (tests replace them).
type RestoreOps struct {
	List    func() (rpc.ArchivedResult, error)
	Restore func(id string) (rpc.RestoreResult, error)
}

// RunRestore is the "Restore killed session…" picker (v0.10.5, `adhoc form
// restore`): the killed sessions newest first, filtered as you type (fuzzy
// over name and folder, 초성 included); Enter restores the selected one
// (session.restore: claude --resume, no prompt; the daemon shows it) and
// closes, a refusal stays on screen with the daemon's reason; Esc closes.
func RunRestore(sock string) error {
	home, _ := os.UserHomeDir()
	ops := RestoreOps{
		List: func() (rpc.ArchivedResult, error) {
			var res rpc.ArchivedResult
			err := send(sock, rpc.MethodSessionArchived, rpc.ArchivedParams{}, &res)
			return res, OldDaemonErr(rpc.MethodSessionArchived, err)
		},
		Restore: func(id string) (rpc.RestoreResult, error) {
			var res rpc.RestoreResult
			err := send(sock, rpc.MethodSessionRestore, rpc.IDParams{ID: id}, &res)
			return res, OldDaemonErr(rpc.MethodSessionRestore, err)
		},
	}
	_, err := run(newRestore(ops, home, time.Now))
	return err
}

// ErrOldDaemon is the message for a daemon that predates a method this
// adhoc calls (the binary was upgraded while the old daemon kept running).
const ErrOldDaemon = "the running daemon is older than this adhoc; run: adhoc restart-daemon"

// OldDaemonErr maps a daemon's "unknown method" answer for method to
// ErrOldDaemon; other errors (and nil) pass through.
func OldDaemonErr(method string, err error) error {
	if err != nil && strings.Contains(err.Error(), fmt.Sprintf("unknown method %q", method)) {
		return errors.New(ErrOldDaemon)
	}
	return err
}

type archivedMsg struct {
	res rpc.ArchivedResult
	err error
}

type restoredMsg struct {
	res rpc.RestoreResult
	err error
}

type restoreModel struct {
	st     styles
	ops    RestoreOps
	home   string
	now    func() time.Time
	in     textinput.Model
	all    []rpc.ArchivedView
	keep   int
	loaded bool
	hits   []int // indexes into all, best match first
	cursor int
	offset int
	busy   bool
	err    string
	done   bool // restored: the program quits
	w, h   int
}

func newRestore(ops RestoreOps, home string, now func() time.Time) *restoreModel {
	st := newStyles(popupTheme)
	m := &restoreModel{st: st, ops: ops, home: home, now: now, in: st.input("", "filter by name or folder"), w: 80, h: 20}
	m.in.Focus()
	m.in.SetWidth(40)
	return m
}

func (m *restoreModel) Init() tea.Cmd {
	list := m.ops.List
	return func() tea.Msg {
		res, err := list()
		return archivedMsg{res, err}
	}
}

// searchText is what the filter matches for one row.
func (m *restoreModel) searchText(v rpc.ArchivedView) string {
	return cleanText(v.Name) + "  " + homePath(cleanText(v.Cwd), m.home)
}

func (m *restoreModel) refilter() {
	q := strings.TrimSpace(m.in.Value())
	type scored struct{ i, score int }
	var hits []scored
	for i, v := range m.all {
		s, _, ok := fuzzy.Match(q, m.searchText(v))
		if ok {
			hits = append(hits, scored{i, s})
		}
	}
	if q != "" {
		sort.SliceStable(hits, func(a, b int) bool { return hits[a].score > hits[b].score })
	}
	m.hits = m.hits[:0]
	for _, h := range hits {
		m.hits = append(m.hits, h.i)
	}
	m.cursor, m.offset = 0, 0
}

func (m *restoreModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		m.in.SetWidth(max(m.w-6, 8))
		return m, nil
	case archivedMsg:
		m.loaded = true
		if msg.err != nil {
			m.err = msg.err.Error()
			return m, nil
		}
		m.all, m.keep = msg.res.Sessions, msg.res.Keep
		m.refilter()
		return m, nil
	case restoredMsg:
		m.busy = false
		if msg.err != nil {
			m.err = msg.err.Error()
			return m, nil
		}
		m.done = true
		return m, tea.Quit
	case tea.KeyPressMsg:
		if m.loaded && len(m.all) == 0 {
			return m, tea.Quit // the empty notice: any key closes
		}
		switch msg.String() {
		case "ctrl+c", "esc":
			return m, tea.Quit
		case "up", "ctrl+p":
			m.move(-1)
			return m, nil
		case "down", "ctrl+n":
			m.move(1)
			return m, nil
		case "pgup":
			m.move(-m.rows())
			return m, nil
		case "pgdown":
			m.move(m.rows())
			return m, nil
		case "enter":
			if m.busy || len(m.hits) == 0 {
				return m, nil
			}
			id, restore := m.all[m.hits[m.cursor]].ID, m.ops.Restore
			m.busy, m.err = true, ""
			return m, func() tea.Msg {
				res, err := restore(id)
				return restoredMsg{res, err}
			}
		}
	}
	before := m.in.Value()
	var cmd tea.Cmd
	m.in, cmd = m.in.Update(msg)
	if m.in.Value() != before {
		m.err = ""
		m.refilter()
	}
	return m, cmd
}

func (m *restoreModel) move(delta int) {
	if len(m.hits) == 0 {
		return
	}
	m.cursor = min(max(m.cursor+delta, 0), len(m.hits)-1)
}

// rows is how many session rows fit: the title, the input, two blank
// rows, the footer (hints, and the error when there is one) and the
// screen's top margin take the rest.
func (m *restoreModel) rows() int {
	used := 6
	if m.err != "" {
		used += len(wrap("✗ "+m.err, max(m.w-2, 20)))
	}
	return max(m.h-used, 1)
}

// rowText is one session row, at most w cells: name · killed 2h ago[ ·
// wt][ · model], " — <problem>" when the daemon would refuse it now, and
// then the folder, cut from the left into the room left (a long path
// never hides why a row is refused).
func (m *restoreModel) rowText(v rpc.ArchivedView, w int) string {
	parts := []string{cleanText(v.Name), "killed " + ago(m.now().Sub(v.KilledAt))}
	if v.Worktree != "" {
		parts = append(parts, "wt")
	}
	if v.Model != "" {
		parts = append(parts, cleanText(v.Model))
	}
	text := strings.Join(parts, " · ")
	if v.Problem != "" {
		text += " — " + cleanText(v.Problem)
	}
	if c := homePath(cleanText(v.Cwd), m.home); c != "" {
		if room := w - ansi.StringWidth(text) - 3; room >= 8 {
			text += " · " + keepTail(c, room)
		}
	}
	return ansi.Truncate(text, w, "…")
}

// keepTail cuts s to at most w cells keeping its end: "…/repo/wt1".
func keepTail(s string, w int) string {
	if ansi.StringWidth(s) <= w {
		return s
	}
	rs := []rune(s)
	used, i := 0, len(rs)
	for i > 0 {
		rw := ansi.StringWidth(string(rs[i-1]))
		if used+rw > w-1 {
			break
		}
		used += rw
		i--
	}
	return "…" + string(rs[i:])
}

func (m *restoreModel) View() tea.View {
	st := m.st
	w := max(m.w-2, 20)
	lines := []string{st.title.Render("Restore killed session")}
	if !m.loaded {
		lines = append(lines, "", st.muted.Render("loading…"))
		return screen(lines, nil)
	}
	if len(m.all) == 0 && m.err == "" {
		keep := m.keep
		if keep <= 0 {
			keep = 200
		}
		lines = append(lines, "", st.text.Render("no killed sessions"),
			st.muted.Render(fmt.Sprintf("adhoc keeps the newest %d", keep)), "", st.muted.Render("any key closes"))
		return screen(lines, nil)
	}
	lines = append(lines, "")
	inY := len(lines)
	lines = append(lines, st.focus.Render("› ")+m.in.View(), "")
	rows := m.rows()
	if m.cursor < m.offset {
		m.offset = m.cursor
	}
	if m.cursor >= m.offset+rows {
		m.offset = m.cursor - rows + 1
	}
	switch {
	case len(m.hits) == 0:
		lines = append(lines, st.muted.Render("no match"))
	default:
		end := min(m.offset+rows, len(m.hits))
		for k := m.offset; k < end; k++ {
			v := m.all[m.hits[k]]
			text := m.rowText(v, w-2)
			style := st.text
			if v.Problem != "" {
				style = st.muted
			}
			if k == m.cursor {
				lines = append(lines, st.focus.Render("› ")+style.Render(text))
			} else {
				lines = append(lines, "  "+style.Render(text))
			}
		}
	}
	for len(lines) < inY+2+rows {
		lines = append(lines, "")
	}
	switch {
	case m.busy:
		lines = append(lines, st.muted.Render("restoring…"))
	case m.err != "":
		for _, l := range wrap("✗ "+m.err, w) {
			lines = append(lines, st.err.Render(l))
		}
	}
	lines = append(lines, st.fitHints(w, "enter", "restore", "↑/↓", "choose", "type", "filter", "esc", "close"))
	var cur *tea.Cursor
	if c := m.in.Cursor(); c != nil {
		c.X += 2
		c.Y += inY
		cur = c
	}
	return screen(lines, cur)
}

// homePath shows path with the home directory as ~.
func homePath(path, home string) string {
	if home == "" || path == "" {
		return path
	}
	home = strings.TrimSuffix(home, "/")
	if path == home {
		return "~"
	}
	if rest, ok := strings.CutPrefix(path, home+"/"); ok {
		return "~/" + rest
	}
	return path
}

// ago says how long ago d was, coarsely ("just now", "5m ago", "3h ago",
// "4d ago").
func ago(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d/time.Minute))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d/time.Hour))
	}
	return fmt.Sprintf("%dd ago", int(d/(24*time.Hour)))
}
