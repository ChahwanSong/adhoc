// Package palette is adhoc's fuzzy command palette (`adhoc palette`, M-x,
// spec §6.8/§6.9): one searchable list of sessions, actions and recent
// directories, run inside a tmux display-popup (whose rounded border and
// title tmux draws).
//
// Typing filters with package fuzzy (초성 search included: "ㄹㅍ" finds
// "리포트"), Tab / Shift+Tab cycle the kind filter (All, Sessions, Actions,
// Dirs), ↑/↓ (Ctrl+P/N) select, Enter or a click runs, Esc closes.
package palette

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/ui/form"
	"github.com/ChahwanSong/adhoc/internal/ui/fuzzy"
	"github.com/ChahwanSong/adhoc/internal/ui/keyhint"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

// Options configures RunWith.
type Options struct {
	Theme theme.Theme
	Icons theme.Icons
	Env   Env
}

// Run opens the palette for the daemon at sock with theme th, unicode
// icons and DefaultEnv(sock) (no Exec/Tmux items). The CLI uses RunWith.
func Run(sock string, th theme.Theme) error {
	return RunWith(Options{Theme: th, Icons: theme.IconSet("unicode"), Env: DefaultEnv(sock)})
}

// RunWith opens the palette. The chosen item runs after the palette
// closes; if it fails, the palette reopens (fresh state, same query and
// filter) with the error in its footer, until an item succeeds or the user
// closes it.
func RunWith(o Options) error {
	var (
		query, flash string
		filter       int
	)
	for {
		var snap rpc.Snapshot
		if o.Env.Call == nil {
			flash = "daemon not configured"
		} else if err := o.Env.Call(rpc.MethodStateGet, nil, &snap); err != nil && flash == "" {
			flash = "daemon not reachable"
		}
		if th, ok := theme.Lookup(snap.Theme); ok && th.Name != o.Theme.Name {
			// The daemon's theme (switched at runtime) wins; the forms an
			// item opens follow it.
			o.Theme = th
			form.UseTheme(th)
		}
		m := newModel(Items(snap, o.Env), o.Theme, o.Icons)
		m.newKey = keyhint.Global(snap.Keys, "new")
		m.filter = filter
		m.flash = flash
		m.in.SetValue(query)
		m.in.CursorEnd()
		m.refilter()
		if err := runProgram(m); err != nil {
			return err
		}
		if m.chosen == nil || m.chosen.Run == nil {
			return nil
		}
		err := m.chosen.Run()
		if err == nil {
			return nil
		}
		query, filter, flash = m.in.Value(), m.filter, errText(err)
	}
}

// runProgram runs the palette UI; tests replace it.
var runProgram = func(m *model) error {
	_, err := tea.NewProgram(m, theme.ProgramColorProfile()).Run()
	return err
}

// errText shortens an RPC error for the footer.
func errText(err error) string {
	s := err.Error()
	s = strings.TrimPrefix(s, "rpc: ")
	return cleanLine(s)
}

// callTimeout bounds one daemon call; session.new and session.show wait
// for tmux.
const callTimeout = 15 * time.Second

func call(sock, method string, params, result any) error {
	c, err := rpc.Dial(sock, 2*time.Second)
	if err != nil {
		return errors.New("daemon not reachable")
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	return c.Call(ctx, method, params, result)
}

// filters are the Tab-cycled kind filters; "" is All.
var filters = []struct{ kind, label string }{
	{"", "All"},
	{KindSession, "Sessions"},
	{KindAction, "Actions"},
	{KindDir, "Dirs"},
}

// hit is one visible result.
type hit struct {
	item     int
	score    int
	titlePos []int // rune positions in Item.Title
	subPos   []int // rune positions in Item.Subtitle
}

type model struct {
	items  []Item
	th     theme.Theme
	ic     theme.Icons
	in     textinput.Model
	filter int      // index into filters
	all    []hit    // matches of every kind, ranked
	hits   []hit    // matches of the current filter
	counts [4]int   // matches per filter
	cursor int      // index into hits
	offset int      // first visible hit
	w, h   int      // screen size
	flash  string   // error shown in the footer
	chosen *Item    // set when the user runs an item
	lay    layout   // geometry for the current size (scrolling, mouse)
	query  []string // terms of the last refilter
	newKey string   // the new-session key in effect, for the empty state ("" = unbound)
}

func newModel(items []Item, th theme.Theme, ic theme.Icons) *model {
	clean := make([]Item, len(items))
	for i, it := range items {
		it.Title, it.Subtitle, it.Key = cleanLine(it.Title), cleanLine(it.Subtitle), cleanLine(it.Key)
		clean[i] = it
	}
	in := textinput.New()
	in.Prompt = ""
	in.Placeholder = "search sessions, actions, folders…"
	// A real terminal cursor lets the Korean IME draw its preedit in place.
	in.SetVirtualCursor(false)
	ts := textinput.DefaultStyles(true)
	text := lipgloss.NewStyle().Foreground(th.Fg)
	ph := lipgloss.NewStyle().Foreground(th.Muted)
	ts.Focused.Text, ts.Blurred.Text = text, text
	ts.Focused.Placeholder, ts.Blurred.Placeholder = ph, ph
	in.SetStyles(ts)
	in.Focus()
	m := &model{items: clean, th: th, ic: ic, in: in, newKey: keyhint.Global(nil, "new")}
	m.refilter()
	return m
}

// subtitleWeight scales a subtitle match below a title match.
const subtitleWeight = 2

// matchItem scores it against the query terms: every term must match the
// title, the subtitle or one of the aliases (whichever scores best;
// subtitle scores are divided by subtitleWeight). An alias counts only
// when the term matches from its first letter ("re" finds "remove", "mv"
// does not); it then scores in full, so a word typed whole ("delete")
// ranks its item before a title that merely contains its letters
// scattered ("Update: install the latest release"). Aliases are never
// highlighted.
func matchItem(terms []string, it Item) (hit, bool) {
	var h hit
	for _, t := range terms {
		ts, tp, tok := fuzzy.Match(t, it.Title)
		ss, sp, sok := fuzzy.Match(t, it.Subtitle)
		ss /= subtitleWeight
		as, aok := 0, false
		for _, a := range it.Aliases {
			s, p, ok := fuzzy.Match(t, a)
			if ok && len(p) > 0 && p[0] == 0 && (!aok || s > as) {
				as, aok = s, true
			}
		}
		switch {
		case tok && (!sok || ts >= ss) && (!aok || ts >= as):
			h.score += ts
			h.titlePos = append(h.titlePos, tp...)
		case sok && (!aok || ss >= as):
			h.score += ss
			h.subPos = append(h.subPos, sp...)
		case aok:
			h.score += as
		default:
			return hit{}, false
		}
	}
	h.titlePos = uniqueSorted(h.titlePos)
	h.subPos = uniqueSorted(h.subPos)
	return h, true
}

func uniqueSorted(p []int) []int {
	if len(p) == 0 {
		return nil
	}
	slices.Sort(p)
	return slices.Compact(p)
}

// refilter recomputes the matches after a query or filter change.
func (m *model) refilter() {
	terms := strings.Fields(m.in.Value())
	if !slices.Equal(terms, m.query) || m.all == nil {
		m.query = terms
		m.all = m.all[:0]
		for i, it := range m.items {
			h, ok := matchItem(terms, it)
			if !ok {
				continue
			}
			h.item = i
			m.all = append(m.all, h)
		}
		if len(terms) > 0 {
			sort.SliceStable(m.all, func(a, b int) bool { return m.all[a].score > m.all[b].score })
		}
		m.cursor, m.offset = 0, 0
	}
	m.counts = [4]int{}
	m.hits = m.hits[:0]
	kind := filters[m.filter].kind
	for _, h := range m.all {
		k := m.items[h.item].Kind
		m.counts[0]++
		for fi := 1; fi < len(filters); fi++ {
			if filters[fi].kind == k {
				m.counts[fi]++
			}
		}
		if kind == "" || kind == k {
			m.hits = append(m.hits, h)
		}
	}
	m.cursor = min(m.cursor, max(len(m.hits)-1, 0))
	m.offset = scrollOffset(m.offset, m.cursor, m.lay.rows, len(m.hits))
}

func (m *model) Init() tea.Cmd { return nil }

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.resize(msg.Width, msg.Height)
		return m, nil
	case tea.MouseWheelMsg:
		switch msg.Button {
		case tea.MouseWheelUp:
			m.move(-1)
		case tea.MouseWheelDown:
			m.move(1)
		}
		return m, nil
	case tea.MouseClickMsg:
		if msg.Button != tea.MouseLeft {
			return m, nil
		}
		if i, ok := m.lay.rowAt(msg.Y); ok && m.offset+i < len(m.hits) {
			m.cursor = m.offset + i
			return m, m.run()
		}
		return m, nil
	case tea.KeyPressMsg:
		switch msg.String() {
		case "ctrl+c", "esc":
			return m, tea.Quit
		case "enter":
			return m, m.run()
		case "up", "ctrl+p":
			m.move(-1)
			return m, nil
		case "down", "ctrl+n":
			m.move(1)
			return m, nil
		case "pgup":
			m.move(-max(m.lay.rows-1, 1))
			return m, nil
		case "pgdown":
			m.move(max(m.lay.rows-1, 1))
			return m, nil
		case "tab":
			m.filter = (m.filter + 1) % len(filters)
			m.cursor, m.offset = 0, 0
			m.refilter()
			return m, nil
		case "shift+tab":
			m.filter = (m.filter + len(filters) - 1) % len(filters)
			m.cursor, m.offset = 0, 0
			m.refilter()
			return m, nil
		}
	}
	var cmd tea.Cmd
	before := m.in.Value()
	m.in, cmd = m.in.Update(msg)
	if m.in.Value() != before {
		m.flash = ""
		m.refilter()
	}
	return m, cmd
}

// move moves the selection by d rows, clamped (no wrap-around: holding ↓
// must not jump back to the top).
func (m *model) move(d int) {
	if len(m.hits) == 0 {
		return
	}
	m.cursor = min(max(m.cursor+d, 0), len(m.hits)-1)
	m.offset = scrollOffset(m.offset, m.cursor, m.lay.rows, len(m.hits))
}

func (m *model) resize(w, h int) {
	m.w, m.h = w, h
	m.lay = computeLayout(h)
	m.in.SetWidth(inputWidth(w))
	m.offset = scrollOffset(m.offset, m.cursor, m.lay.rows, len(m.hits))
}

func (m *model) run() tea.Cmd {
	if m.cursor < 0 || m.cursor >= len(m.hits) {
		return nil
	}
	it := m.items[m.hits[m.cursor].item]
	m.chosen = &it
	return tea.Quit
}

func (m *model) View() tea.View {
	content, cur := m.render()
	v := tea.NewView(content)
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	v.Cursor = cur
	return v
}
