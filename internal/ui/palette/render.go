package palette

import (
	"fmt"
	"image/color"
	"slices"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

// layout is the vertical arrangement for a screen size. From the top:
// query, kind tabs, rule, result rows, rule, key hints; the rules, then
// the hints, then the tabs give way on short popups (a 60x15 terminal gets
// a 7-row popup body: query, tabs, 4 rows, hints).
type layout struct {
	tabs, rules, footer bool
	rowsTop             int // screen line of the first result row
	rows                int // result rows
}

func computeLayout(h int) layout {
	l := layout{tabs: h >= 6, rules: h >= 10, footer: h >= 4}
	l.rowsTop = 1 // query
	if l.tabs {
		l.rowsTop++
	}
	if l.rules {
		l.rowsTop++
	}
	below := 0
	if l.rules {
		below++
	}
	if l.footer {
		below++
	}
	l.rows = max(h-l.rowsTop-below, 0)
	return l
}

// rowAt maps a screen line to a result row index.
func (l layout) rowAt(y int) (int, bool) {
	i := y - l.rowsTop
	return i, i >= 0 && i < l.rows
}

// painter draws lines exactly w cells wide.
type painter struct {
	th theme.Theme
	ic theme.Icons
	w  int
}

// seg is a run of plain text in one style.
type seg struct {
	text      string
	fg, bg    color.Color
	bold      bool
	underline bool
}

func (s seg) style() lipgloss.Style {
	st := lipgloss.NewStyle().Bold(s.bold).Underline(s.underline)
	if s.fg != nil {
		st = st.Foreground(s.fg)
	}
	if s.bg != nil {
		st = st.Background(s.bg)
	}
	return st
}

func segsWidth(segs []seg) int {
	n := 0
	for _, s := range segs {
		n += lipgloss.Width(s.text)
	}
	return n
}

// line joins segs, cutting what does not fit, and pads to p.w cells on bg
// (nil = terminal default).
func (p painter) line(bg color.Color, segs ...seg) string {
	var b strings.Builder
	used := 0
	for _, s := range segs {
		t := truncate(s.text, p.w-used, "")
		if t == "" {
			continue
		}
		if s.bg == nil {
			s.bg = bg
		}
		b.WriteString(s.style().Render(t))
		used += lipgloss.Width(t)
	}
	if used < p.w {
		pad := strings.Repeat(" ", p.w-used)
		b.WriteString(seg{text: pad, bg: bg}.style().Render(pad))
	}
	return b.String()
}

func (m *model) painter() painter { return painter{th: m.th, ic: m.ic, w: max(m.w, 1)} }

// inputWidth is the query field width for screen width w: " ❯ " before it,
// the "n/m" counter and a margin after it.
func inputWidth(w int) int { return max(w-3-1-9, 4) }

// render draws the palette and returns the terminal cursor position (the
// query caret) for the IME. It is pure apart from reading the model.
func (m *model) render() (string, *tea.Cursor) {
	if m.w <= 0 || m.h <= 0 {
		return "", nil
	}
	p := m.painter()
	l := computeLayout(m.h)
	var lines []string

	query, cur := m.queryLine(p)
	lines = append(lines, query)
	if l.tabs {
		lines = append(lines, m.tabsLine(p))
	}
	if l.rules {
		lines = append(lines, p.rule())
	}
	lines = append(lines, m.rowLines(p, l.rows)...)
	if l.rules {
		lines = append(lines, p.rule())
	}
	if l.footer {
		lines = append(lines, m.footerLine(p))
	}
	return strings.Join(lines, "\n"), cur
}

func (p painter) rule() string {
	return p.line(nil, seg{text: strings.Repeat(p.ic.Border.Top, p.w), fg: p.th.Muted})
}

func (m *model) prompt() string {
	if m.ic.ASCII {
		return ">"
	}
	return "❯"
}

func (m *model) queryLine(p painter) (string, *tea.Cursor) {
	lead := " " + m.prompt() + " "
	leadW := lipgloss.Width(lead)
	field := lipgloss.NewStyle().MaxWidth(inputWidth(p.w)).Render(m.in.View())
	used := leadW + lipgloss.Width(field)
	count := fmt.Sprintf("%d/%d", len(m.hits), m.total(m.filter))

	var b strings.Builder
	b.WriteString(" ")
	b.WriteString(seg{text: m.prompt(), fg: m.th.Accent, bold: true}.style().Render(m.prompt()))
	b.WriteString(" ")
	b.WriteString(field)
	if gap := p.w - used - lipgloss.Width(count) - 1; gap >= 1 {
		b.WriteString(strings.Repeat(" ", gap))
		b.WriteString(seg{text: count, fg: m.th.Muted}.style().Render(count))
		b.WriteString(" ")
	} else if pad := p.w - used; pad > 0 {
		b.WriteString(strings.Repeat(" ", pad))
	}
	line := b.String()
	if lipgloss.Width(line) > p.w {
		line = lipgloss.NewStyle().MaxWidth(p.w).Render(line)
	}

	var cur *tea.Cursor
	if c := m.in.Cursor(); c != nil {
		c.X += leadW
		c.Y = 0
		if c.X < p.w {
			cur = c
		}
	}
	return line, cur
}

// total counts the items a filter shows with an empty query.
func (m *model) total(fi int) int {
	n := 0
	for _, it := range m.items {
		if filters[fi].kind == "" || filters[fi].kind == it.Kind {
			n++
		}
	}
	return n
}

// tabsLine draws the kind filters as pills: " All 18   Sessions 4  …",
// the active one on the selection background. Counts go first, then
// labels shrink to initials, when the line is too narrow.
func (m *model) tabsLine(p painter) string {
	build := func(withCounts, short bool) []seg {
		segs := []seg{{text: " "}}
		for i, f := range filters {
			label := f.label
			if short {
				label = label[:1]
			}
			if withCounts {
				label += " " + strconv.Itoa(m.counts[i])
			}
			s := seg{text: " " + label + " ", fg: m.th.Muted}
			switch {
			case i == m.filter:
				s.fg, s.bg, s.bold = m.th.Accent, m.th.SelBg, true
			case m.counts[i] == 0:
				s.fg = m.th.Exited
			}
			if i > 0 {
				segs = append(segs, seg{text: " "})
			}
			segs = append(segs, s)
		}
		return segs
	}
	segs := build(true, false)
	if segsWidth(segs) > p.w {
		segs = build(false, false)
	}
	if segsWidth(segs) > p.w {
		segs = build(false, true)
	}
	return p.line(nil, segs...)
}

// rowLines draws rows result rows (or the empty state), scrolled so the
// selection is visible.
func (m *model) rowLines(p painter, rows int) []string {
	if rows <= 0 {
		return nil
	}
	out := make([]string, 0, rows)
	if len(m.hits) == 0 {
		msg := m.emptyState()
		top := max((rows-len(msg))/2, 0)
		for len(out) < top {
			out = append(out, p.line(nil))
		}
		for _, segs := range msg {
			if len(out) == rows {
				break
			}
			pad := max((p.w-segsWidth(segs))/2, 0)
			out = append(out, p.line(nil, append([]seg{{text: strings.Repeat(" ", pad)}}, segs...)...))
		}
	} else {
		off := scrollOffset(m.offset, m.cursor, rows, len(m.hits)) // m.offset is kept current; this only guards
		vis := m.hits[off:min(off+rows, len(m.hits))]
		col := titleColumn(p.w, vis, m.items)
		// Icons differ in width (⚡ takes two cells): pad them to the
		// widest one shown, so titles and subtitles stay in line.
		iconW := 1
		for _, h := range vis {
			icon, _ := m.kindIcon(m.items[h.item])
			iconW = max(iconW, lipgloss.Width(icon))
		}
		for i, h := range vis {
			out = append(out, m.row(p, h, off+i == m.cursor, col, iconW))
		}
	}
	for len(out) < rows {
		out = append(out, p.line(nil))
	}
	return out
}

// titleColumn is where the visible rows' subtitles start (relative to the
// title): the widest visible title, capped at 40% of the width so one long
// name does not push every subtitle out.
func titleColumn(w int, vis []hit, items []Item) int {
	col := 0
	for _, h := range vis {
		col = max(col, lipgloss.Width(items[h.item].Title))
	}
	return min(col, max(w*2/5, 8))
}

// scrollOffset returns the first visible row keeping cursor inside a
// window of rows lines, moving the previous offset as little as possible.
func scrollOffset(off, cursor, rows, n int) int {
	if rows <= 0 {
		return 0
	}
	if cursor < off {
		off = cursor
	}
	if cursor >= off+rows {
		off = cursor - rows + 1
	}
	return min(max(off, 0), max(n-rows, 0))
}

// emptyState explains an empty result list.
func (m *model) emptyState() [][]seg {
	kind := filters[m.filter]
	q := strings.Join(m.query, " ")
	muted, key := m.th.Muted, m.th.Accent
	if q == "" {
		var title string
		switch kind.kind {
		case KindSession:
			title = "No sessions yet"
		case KindDir:
			title = "No recent folders"
		default:
			title = "Nothing to show"
		}
		create := []seg{{text: m.newKey, fg: key}, {text: " creates a session", fg: muted}}
		if m.newKey == "" {
			create = []seg{{text: "n", fg: key}, {text: " in the sidebar creates a session", fg: muted}}
		}
		return [][]seg{{{text: title, fg: m.th.Fg, bold: true}}, create}
	}
	title := "No matches for “" + truncate(q, max(m.w-20, 4), m.ic.Ellipsis) + "”"
	if kind.kind != "" {
		title = "No " + strings.ToLower(kind.label) + " match “" + truncate(q, max(m.w-24, 4), m.ic.Ellipsis) + "”"
	}
	hint := []seg{{text: "fewer letters, or initials like ", fg: muted}, {text: "ㄹㅍ", fg: key}}
	if kind.kind != "" && m.counts[0] > 0 {
		hint = []seg{{text: "tab", fg: key}, {text: fmt.Sprintf(" shows all kinds (%d)", m.counts[0]), fg: muted}}
	}
	return [][]seg{{{text: title, fg: m.th.Fg, bold: true}}, hint}
}

// kindIcon is the leading glyph: the state icon for sessions, a run mark
// for actions and a folder mark for directories.
func (m *model) kindIcon(it Item) (string, color.Color) {
	switch it.Kind {
	case KindAction:
		if m.ic.ASCII {
			return ">", m.th.Accent
		}
		return "»", m.th.Accent
	case KindDir:
		if m.ic.ASCII {
			return "/", m.th.Working
		}
		return "⌂", m.th.Working
	case KindHost:
		// The host type, as in the sidebar's Hosts tab.
		switch {
		case it.State == "switch" && m.ic.ASCII:
			return "S", m.th.Accent
		case it.State == "switch":
			return "⇄", m.th.Accent
		case m.ic.ASCII:
			return "L", m.th.Accent
		}
		return "▣", m.th.Accent
	}
	switch status.State(it.State) {
	case status.Working:
		// The palette does not animate: the static busy icon (as in the
		// sidebar header and the status line), not a frozen spinner frame.
		return m.ic.Busy, m.th.Working
	case status.NeedsInput:
		return m.ic.NeedsInput, m.th.NeedsInput
	case status.Done:
		return m.ic.Done, m.th.Done
	case status.Error:
		return m.ic.Error, m.th.Error
	case status.Exited:
		return m.ic.Exited, m.th.Exited
	case status.Starting, status.Restoring:
		return m.ic.Starting, m.th.Accent
	case status.Suspended:
		return m.ic.Suspended, m.th.Idle
	}
	return m.ic.Idle, m.th.Idle
}

// row draws one result:
//
//	▌ ⚠ infra-check   ~/ops · needs input               M-2
//
// Subtitles start in one column, col+2 cells after the icon; the key hint
// gives way first when the row is narrow. Matched runes are drawn in the
// accent colour, bold and underlined (visible without colour too); the
// selected row has the selection background and the accent bar.
func (m *model) row(p painter, h hit, selected bool, col, iconW int) string {
	it := m.items[h.item]
	var bg color.Color
	bar := " "
	if selected {
		bg, bar = m.th.SelBg, m.ic.Bar
	}
	icon, iconCol := m.kindIcon(it)
	icon += strings.Repeat(" ", max(iconW-lipgloss.Width(icon), 0))
	titleFg, subFg, keyFg := m.th.Fg, m.th.Muted, m.th.Muted
	if it.Kind == KindSession && it.State == string(status.Exited) {
		titleFg = m.th.Muted
	}
	if selected {
		keyFg = m.th.Accent
	}

	fixed := 1 + 1 + lipgloss.Width(icon) + 1 + 1 // bar, space, icon, space, right margin
	key := it.Key
	keyW := 0
	if key != "" {
		keyW = lipgloss.Width(key) + 2
	}
	avail := p.w - fixed - keyW
	if avail < 6 && key != "" {
		key, keyW = "", 0
		avail = p.w - fixed
	}
	avail = max(avail, 0)

	// Subtitles start in one column (col, two cells after the titles): a
	// longer title is cut to col (a folder keeps its tail) so its subtitle
	// lines up; a subtitle with no room there is left out rather than
	// shifted out of line.
	titleW := min(lipgloss.Width(it.Title), avail)
	subStart := col + 2
	hasSub := it.Subtitle != "" && avail-subStart >= 4
	if hasSub && titleW > col {
		titleW = col
	}
	segs := []seg{{text: bar, fg: m.th.Accent}, {text: " "}, {text: icon, fg: iconCol}, {text: " "}}
	title := m.highlight(it.Title, h.titlePos, titleW, titleFg, selected, it.Kind == KindDir)
	segs = append(segs, title...)
	// What was drawn, not what was asked for: cutting before a
	// double-width rune leaves one cell less.
	drawn := segsWidth(title)
	used := drawn
	if hasSub {
		sub := m.highlight(it.Subtitle, h.subPos, avail-subStart, subFg, false, false)
		segs = append(segs, seg{text: strings.Repeat(" ", max(subStart-drawn, 0))})
		segs = append(segs, sub...)
		used = subStart + segsWidth(sub)
	}
	if key != "" {
		gap := p.w - fixed - used - lipgloss.Width(key) // >= 2 by the choice of avail
		segs = append(segs, seg{text: strings.Repeat(" ", max(gap, 2))}, seg{text: key, fg: keyFg, bold: selected})
	}
	return p.line(bg, segs...)
}

// highlight cuts text to w cells and splits it into segments, matched
// runes (pos) in the accent style. A cut text ends in the ellipsis, or
// starts with it when keepTail is set (paths: the tail tells them apart).
func (m *model) highlight(text string, pos []int, w int, fg color.Color, bold, keepTail bool) []seg {
	if w <= 0 {
		return nil
	}
	rs := []rune(text)
	from, to := 0, len(rs) // the drawn runes
	ell := ""
	if lipgloss.Width(text) > w {
		ell = m.ic.Ellipsis
		if lipgloss.Width(ell) > w {
			ell = ""
		}
		limit := w - lipgloss.Width(ell)
		used := 0
		if keepTail {
			from = len(rs)
			for from > 0 && used+lipgloss.Width(string(rs[from-1])) <= limit {
				from--
				used += lipgloss.Width(string(rs[from]))
			}
		} else {
			to = 0
			for to < len(rs) && used+lipgloss.Width(string(rs[to])) <= limit {
				used += lipgloss.Width(string(rs[to]))
				to++
			}
		}
	}
	var segs []seg
	if ell != "" && keepTail {
		segs = append(segs, seg{text: ell, fg: m.th.Muted})
	}
	for i := from; i < to; i++ {
		s := seg{text: string(rs[i]), fg: fg, bold: bold}
		if _, ok := slices.BinarySearch(pos, i); ok {
			s = seg{text: string(rs[i]), fg: m.th.Accent, bold: true, underline: true}
		}
		if n := len(segs); n > 0 && sameStyle(segs[n-1], s) {
			segs[n-1].text += s.text
		} else {
			segs = append(segs, s)
		}
	}
	if ell != "" && !keepTail {
		segs = append(segs, seg{text: ell, fg: m.th.Muted})
	}
	return segs
}

func sameStyle(a, b seg) bool {
	return a.fg == b.fg && a.bg == b.bg && a.bold == b.bold && a.underline == b.underline
}

type hint struct{ key, label string }

// footerLine shows the key hints, or the last error.
func (m *model) footerLine(p painter) string {
	if m.flash != "" {
		return p.line(nil, seg{text: " " + m.ic.Error + " " + m.flash, fg: m.th.Error})
	}
	hints := []hint{{"↑↓", "select"}, {"enter", "run"}, {"tab", "filter"}, {"esc", "close"}}
	if m.ic.ASCII {
		hints[0].key = "up/dn"
	}
	segs := []seg{{text: " "}}
	used := 1
	for _, h := range hints {
		w := lipgloss.Width(h.key) + 1 + lipgloss.Width(h.label)
		sep := 0
		if used > 1 {
			sep = 3
		}
		if used+sep+w > p.w {
			break
		}
		if sep > 0 {
			segs = append(segs, seg{text: " " + m.ic.Dot + " ", fg: m.th.Muted})
		}
		segs = append(segs, seg{text: h.key, fg: m.th.Accent}, seg{text: " " + h.label, fg: m.th.Muted})
		used += sep + w
	}
	return p.line(nil, segs...)
}

// truncate cuts s to at most w display cells, ending with ell when cut.
func truncate(s string, w int, ell string) string {
	if w <= 0 {
		return ""
	}
	if lipgloss.Width(s) <= w {
		return s
	}
	ew := lipgloss.Width(ell)
	if ew > w {
		ell, ew = "", 0
	}
	var b strings.Builder
	used := 0
	for _, r := range s {
		rw := lipgloss.Width(string(r))
		if used+rw > w-ew {
			break
		}
		b.WriteRune(r)
		used += rw
	}
	return b.String() + ell
}
