package sidebar

import (
	"fmt"
	"image/color"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/ui/fuzzy"
	"github.com/ChahwanSong/adhoc/internal/ui/keyhint"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
	"github.com/ChahwanSong/adhoc/internal/usage"
)

// compactHeight: below this many rows the sidebar switches to its compact
// layout (one-line header and footer, one line per session; the selected
// session keeps its detail line, the last-message panel is dropped).
const compactHeight = 20

// renderOpts are model-only decorations on top of the snapshot.
type renderOpts struct {
	banner string // line under the header, e.g. "daemon reconnecting…"
	flash  string // replaces the key hints (last action error)

	// order lists the visible sessions (indices into Snapshot.Sessions) in
	// display order; nil = every session in the stable order. A non-nil
	// empty order means the filter matched nothing.
	order []int
	// match holds the matched rune positions in displayName(Name) of
	// sessions the filter matched by name (highlighted).
	match  map[int][]int
	groups bool        // group-by-status view: a header before each group
	filter *filterView // the filter line under the header; nil = none
	marked []string    // session ids marked for the grid view (Space)
	// tabs draws the Sessions | Hosts tab line under the header (v0.7:
	// when the inventory has hosts); the sessions layout is the Sessions
	// tab.
	tabs bool
	// bg is the "Claude BG" section under the session list (v0.9); nil =
	// hidden.
	bg *bgSection
}

// filterView is the filter line: the text input's rendering, where its
// cursor is (cells into input; -1 = not editing) and the match count.
type filterView struct {
	input        string
	cursorX      int
	shown, total int
}

// frame is one rendered sidebar: its lines, the terminal cursor (on the
// filter input while editing) and the clickable regions.
type frame struct {
	lines  []string
	cursor *tea.Cursor
	hits   []hit
}

// hit maps a screen region (line y, cells [x0, x1)) to a session index.
// chip marks an attention-strip chip (a click shows the session) as
// opposed to a list row (a click selects it).
type hit struct {
	y, x0, x1 int
	session   int
	chip      bool
	tab       string // a tab label of the tab line (rpc.TabSessions, rpc.TabHosts)
	bg        int    // a line of the Claude BG section: 1 = its header, i+2 = session i
}

func (f frame) content() string { return strings.Join(f.lines, "\n") }

// hitAt returns the region under (x, y).
func (f frame) hitAt(x, y int) (hit, bool) {
	for _, h := range f.hits {
		if h.y == y && x >= h.x0 && x < h.x1 {
			return h, true
		}
	}
	return hit{}, false
}

// Render draws snapshot s with the cursor on row index cursor (0-based into
// s.Sessions) into a width x height area. frame selects the spinner frame.
// It is pure so tests can call it directly; no line exceeds width cells.
func Render(s rpc.Snapshot, cursor int, width, height int, th theme.Theme, icons theme.Icons, frame int) string {
	return render(s, cursor, width, height, th, icons, frame, renderOpts{})
}

func render(s rpc.Snapshot, cursor, width, height int, th theme.Theme, icons theme.Icons, frameNo int, o renderOpts) string {
	return layout(s, cursor, width, height, th, icons, frameNo, o).content()
}

// layout composes header, filter line, attention strip, session list,
// detail panel and footer into at most height lines (0 = unlimited).
func layout(s rpc.Snapshot, cursor, width, height int, th theme.Theme, icons theme.Icons, frameNo int, o renderOpts) frame {
	p := painter{th: th, ic: icons, w: max(width, 1), frame: frameNo, compact: height > 0 && height < compactHeight,
		pulseAlt: th.PulseShade()}
	var f frame

	head := p.header(s)
	if o.tabs {
		tl, tabHits := p.tabLine(s, rpc.TabSessions)
		for _, h := range tabHits {
			h.y = len(head)
			f.hits = append(f.hits, h)
		}
		head = append(head, tl)
	}
	if o.banner != "" {
		head = append(head, p.line(nil, seg{text: " " + o.banner, fg: th.Error, bold: true}))
	}
	if o.filter != nil {
		line, cx := p.filterLine(*o.filter)
		head = append(head, line)
		if cx >= 0 {
			f.cursor = tea.NewCursor(cx, len(head)-1)
		}
	}
	strip, chips := p.strip(s)
	foot := p.footer(s, o.flash, o.filter != nil && o.filter.cursorX >= 0, len(o.marked))
	if o.bg != nil && o.bg.cursor >= 0 && o.flash == "" && s.Focus != rpc.FocusSlot {
		foot = p.footerWith("", bgHints(o.bg))
	}

	budget := 0 // 0 = unlimited
	if height > 0 {
		budget = height - len(head) - len(strip) - len(foot)
		if budget < 2 {
			foot = nil
			budget = height - len(head) - len(strip)
		}
		if budget < 2 {
			strip, chips = nil, nil
			budget = max(height-len(head), 1)
		}
	}

	// The Claude BG section sits under the list when it fits.
	var bgLines []string
	var bgAt []int
	if o.bg != nil {
		bgLines, bgAt = p.bgLines(s, o.bg)
		if budget > 0 {
			if budget-len(bgLines)-1 < 4 {
				bgLines, bgAt = bgLines[:1], bgAt[:1] // just the header
			}
			if budget-len(bgLines)-1 < 2 {
				bgLines, bgAt = nil, nil
			} else {
				budget -= len(bgLines) + 1 // and a blank line above
			}
		}
	}

	order := o.order
	if order == nil {
		order = make([]int, len(s.Sessions))
		for i := range order {
			order[i] = i
		}
	}
	entries := p.entries(s, order, cursor, o)
	need := 0
	for _, e := range entries {
		need += e.n
	}
	if len(entries) == 0 {
		need = 3 // empty state
	}

	// The detail panel only takes space the session list can spare.
	var panel []string
	if o.bg != nil && o.bg.cursor > 0 && !p.compact {
		room := panelMaxLines
		if budget > 0 {
			room = min(room, budget-min(need, minListLines)-1)
		}
		panel = p.bgPanel(o.bg, room)
		budget = max(budget-len(panel), 0)
	} else if !p.compact && cursor >= 0 && cursor < len(s.Sessions) && containsInt(order, cursor) {
		room := panelMaxLines
		if len(s.Sessions[cursor].Agents) > 0 {
			room = panelAgentsMaxLines
		}
		if budget > 0 {
			room = min(room, budget-min(need, minListLines)-1) // -1: panel rule
		}
		panel = p.panel(s.Sessions[cursor], room)
		budget = max(budget-len(panel), 0)
	}

	var list []string
	var rowAt []int
	switch {
	case len(s.Sessions) == 0:
		list = p.empty(s, budget)
	case len(entries) == 0:
		list = p.noMatch(budget, "session")
	default:
		list, rowAt = p.window(entries, cursor, budget, func(e entry) []string { return p.draw(s, e, order, cursor, o) })
	}

	lines := append(head, strip...)
	for _, c := range chips {
		c.y += len(head)
		f.hits = append(f.hits, c)
	}
	top := len(lines)
	for i, sess := range rowAt {
		if sess >= 0 {
			f.hits = append(f.hits, hit{y: top + i, x0: 0, x1: p.w, session: sess})
		}
	}
	lines = append(lines, list...)
	if len(bgLines) > 0 {
		lines = append(lines, p.line(nil))
		for i, at := range bgAt {
			f.hits = append(f.hits, hit{y: len(lines) + i, x0: 0, x1: p.w, session: -1, bg: at + 1})
		}
		lines = append(lines, bgLines...)
	}
	if height > 0 {
		for len(lines) < height-len(foot)-len(panel) {
			lines = append(lines, p.line(nil))
		}
	}
	lines = append(lines, panel...)
	lines = append(lines, foot...)
	if height > 0 && len(lines) > height {
		lines = lines[:height]
	}
	f.lines = lines
	return f
}

func containsInt(xs []int, x int) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

type painter struct {
	th       theme.Theme
	ic       theme.Icons
	w        int
	frame    int
	compact  bool
	pulseAlt color.Color // th.PulseShade(), the needs_input pulse's other shade
}

// seg is a run of plain text drawn in one style.
type seg struct {
	text string
	fg   color.Color
	bold bool
	ul   bool // underline (filter matches)
}

func style(fg, bg color.Color, bold bool) lipgloss.Style {
	st := lipgloss.NewStyle().Bold(bold)
	if fg != nil {
		st = st.Foreground(fg)
	}
	if bg != nil {
		st = st.Background(bg)
	}
	return st
}

// line joins segs, truncating whatever does not fit, and pads the result
// to exactly p.w cells on background bg (nil = terminal default).
func (p painter) line(bg color.Color, segs ...seg) string {
	var b strings.Builder
	used := 0
	for _, s := range segs {
		t := truncate(s.text, p.w-used, p.ic.Ellipsis)
		if t == "" {
			continue
		}
		b.WriteString(paint(t, s.fg, bg, s.bold, s.ul))
		used += textWidth(t)
	}
	if used < p.w {
		pad := strings.Repeat(" ", p.w-used)
		if bg != nil {
			pad = paint(pad, nil, bg, false, false)
		}
		b.WriteString(pad)
	}
	return b.String()
}

// header is the boxed title with the state counters: three lines, or in
// compact mode one line with the title and counters set into the rule:
//
//	╭ adhoc ─────────── ⚡1 ⚠1 ╮
func (p painter) header(s rpc.Snapshot) []string {
	title := seg{text: "adhoc", fg: p.th.Accent, bold: true}
	bd := p.ic.Border
	if p.w < 6 {
		return []string{p.line(nil, title)}
	}
	inner := p.w - 2
	if p.compact {
		inner = p.w - 3 // the rule between title and counters needs a cell
	}
	badge, counts := p.headerChips(s, title, inner)
	muted := func(t string) seg { return seg{text: t, fg: p.th.Muted} }
	if p.compact {
		left := append([]seg{muted(bd.TopLeft), {text: " "}, title}, badge...)
		left = append(left, seg{text: " "})
		right := []seg{muted(bd.TopRight)}
		if len(counts) > 0 {
			right = append(append([]seg{{text: " "}}, counts...), seg{text: " "}, muted(bd.TopRight))
		}
		gap := max(p.w-segsWidth(left)-segsWidth(right), 0)
		return []string{p.line(nil, append(append(left, muted(strings.Repeat(bd.Top, gap))), right...)...)}
	}
	gap := inner - 2 - lipgloss.Width(title.text) - segsWidth(badge) - segsWidth(counts)
	mid := []seg{muted(bd.Left), {text: " "}, title}
	mid = append(mid, badge...)
	if gap > 0 {
		mid = append(mid, seg{text: strings.Repeat(" ", gap)})
	}
	mid = append(mid, counts...)
	mid = append(mid, seg{text: " "}, muted(bd.Right))
	return []string{
		p.line(nil, muted(bd.TopLeft+strings.Repeat(bd.Top, inner)+bd.TopRight)),
		p.line(nil, mid...),
		p.line(nil, muted(bd.BottomLeft+strings.Repeat(bd.Bottom, inner)+bd.BottomRight)),
	}
}

// headerChips returns the restore badge ("restoring n/m", shortened to
// "n/m" when tight) and the counters, dropping counter chips from the
// right until title, badge and counters fit in inner cells.
func (p painter) headerChips(s rpc.Snapshot, title seg, inner int) (badge, counts []seg) {
	counts = p.counts(s)
	if r := s.Restore; r != nil && r.Running && r.Total > 0 {
		n := fmt.Sprintf("%d/%d", r.Done, r.Total)
		badge = []seg{{text: " restoring " + n, fg: p.th.Working}}
		if 2+lipgloss.Width(title.text)+segsWidth(badge)+1 > inner {
			badge = []seg{{text: " " + n, fg: p.th.Working}}
		}
		if 2+lipgloss.Width(title.text)+segsWidth(badge)+1 > inner {
			badge = nil
		}
	}
	for len(counts) > 0 && 2+lipgloss.Width(title.text)+segsWidth(badge)+1+segsWidth(counts)+1 > inner {
		counts = counts[:len(counts)-2] // each chip is icon+number
	}
	// v0.9: today's token total, where the room allows ("46M today",
	// else "46M").
	if u := s.UsageToday; u != nil && u.Total() > 0 {
		n := usage.Format(u.Total())
		for _, t := range []string{" " + n + " today", " " + n} {
			chip := []seg{{text: t, fg: p.th.Muted}}
			if 2+lipgloss.Width(title.text)+segsWidth(badge)+segsWidth(chip)+1+segsWidth(counts)+1 <= inner {
				badge = append(badge, chip...)
				break
			}
		}
	}
	return badge, counts
}

// filterLine draws " / query          2/5" and returns the cell column of
// the input's cursor (-1 when not editing).
func (p painter) filterLine(f filterView) (string, int) {
	const lead = 3 // " / "
	count := fmt.Sprintf("%d/%d", f.shown, f.total)
	room := p.w - lead - lipgloss.Width(count) - 2
	if room < 4 {
		count, room = "", p.w-lead
	}
	field := lipgloss.NewStyle().MaxWidth(max(room, 0)).Render(f.input)
	var b strings.Builder
	b.WriteString(" ")
	b.WriteString(paint("/", p.th.Accent, nil, true, false))
	b.WriteString(" ")
	b.WriteString(field)
	used := lead + lipgloss.Width(field)
	if count != "" {
		countCol := p.th.Muted
		if f.shown == 0 {
			countCol = p.th.Error
		}
		b.WriteString(strings.Repeat(" ", max(p.w-used-lipgloss.Width(count)-1, 1)))
		b.WriteString(paint(count, countCol, nil, false, false))
		used = p.w - 1
	}
	b.WriteString(strings.Repeat(" ", max(p.w-used, 0)))
	line := b.String()
	if lipgloss.Width(line) > p.w {
		line = lipgloss.NewStyle().MaxWidth(p.w).Render(line)
	}
	cx := -1
	if f.cursorX >= 0 && lead+f.cursorX < p.w {
		cx = lead + f.cursorX
	}
	return line, cx
}

// strip is the attention strip: one line of chips plus a spacer (none in
// compact mode), or nothing. It also returns each chip's region (y 0).
func (p painter) strip(s rpc.Snapshot) ([]string, []hit) {
	att := attention(s)
	if len(att) == 0 || p.w < 8 {
		return nil, nil
	}
	index := map[string]int{}
	for i, v := range s.Sessions {
		index[v.ID] = i
	}
	var b strings.Builder
	var hits []hit
	b.WriteString(" ")
	used := 1
	for i, v := range att {
		icon, col := p.icon(v)
		if v.State == string(status.Suspended) {
			// An unread result the restore suspended: the chip keeps the
			// row's paused icon (as do the row and the header's idle
			// counts) in the colour of a result waiting there.
			col = p.th.Done
		}
		name := truncate(displayName(v.Name), 12, p.ic.Ellipsis)
		sep, cw := min(i, 1), lipgloss.Width(icon)+lipgloss.Width(name)+3
		reserve := 0 // room for " +N" if later chips will not fit
		if rest := len(att) - i - 1; rest > 0 {
			reserve = len(fmt.Sprintf(" +%d", rest))
		}
		if used+sep+cw+reserve > p.w {
			if more := fmt.Sprintf(" +%d", len(att)-i); used+len(more) <= p.w {
				b.WriteString(paint(more, p.th.Muted, nil, false, false))
				used += len(more)
			}
			break
		}
		b.WriteString(strings.Repeat(" ", sep))
		b.WriteString(paint(" "+icon+" ", col, p.th.SelBg, false, false))
		b.WriteString(paint(name+" ", p.th.Fg, p.th.SelBg, false, false))
		hits = append(hits, hit{x0: used + sep, x1: used + sep + cw, session: index[v.ID], chip: true})
		used += sep + cw
	}
	b.WriteString(strings.Repeat(" ", max(p.w-used, 0)))
	if p.compact {
		return []string{b.String()}, hits
	}
	return []string{b.String(), p.line(nil)}, hits
}

// Status groups of the group-by-status view, in display order.
const (
	groupNeeds = iota
	groupWorking
	groupDone
	groupIdle
	groupExited
)

var groupLabels = [...]string{"NEEDS YOU", "WORKING", "DONE", "IDLE", "EXITED"}

// groupOf files a session under a status group: what needs the user
// (input, a failure) first, then running work, results, idle or paused
// sessions, and finally sessions whose claude is gone.
func groupOf(v rpc.SessionView) int {
	switch status.State(v.State) {
	case status.NeedsInput, status.Error:
		return groupNeeds
	case status.Working, status.Starting, status.Restoring:
		return groupWorking
	case status.Done:
		return groupDone
	case status.Exited:
		return groupExited
	case status.Suspended:
		return groupIdle
	}
	if v.Dead {
		return groupExited
	}
	return groupIdle
}

func (p painter) groupColor(g int) color.Color {
	switch g {
	case groupNeeds:
		return p.th.NeedsInput
	case groupWorking:
		return p.th.Working
	case groupDone:
		return p.th.Done
	case groupIdle:
		return p.th.Idle
	}
	return p.th.Muted
}

// groupHeader draws " NEEDS YOU 2 ──────────".
func (p painter) groupHeader(g, n int) string {
	label := seg{text: " " + groupLabels[g], fg: p.groupColor(g), bold: true}
	count := seg{text: " " + strconv.Itoa(n), fg: p.th.Muted}
	rest := max(p.w-segsWidth([]seg{label, count})-1, 0)
	return p.line(nil, label, count, seg{text: " " + strings.Repeat(p.ic.Border.Top, rest), fg: p.th.Muted})
}

// entry is one block of list lines: a session row or a group header
// (session -1). Only its height is known up front; window draws the
// entries that fit, so a frame costs the same with 10 or 200 sessions.
type entry struct {
	n       int // lines: 2 per row plus its agent tree (1 for an unselected compact row), 1 per header
	session int
	group   int // the header's group
}

// entries lays out the visible sessions in order, with group headers in
// the group-by-status view.
func (p painter) entries(s rpc.Snapshot, order []int, cursor int, o renderOpts) []entry {
	out := make([]entry, 0, len(order)+len(groupLabels))
	last := -1
	for _, i := range order {
		if o.groups {
			if g := groupOf(s.Sessions[i]); g != last {
				out = append(out, entry{n: 1, session: -1, group: g})
				last = g
			}
		}
		n := 2 + p.treeLines(s.Sessions[i])
		if p.compact && i != cursor {
			n = 1
		}
		out = append(out, entry{n: n, session: i})
	}
	return out
}

// draw renders an entry (its n lines).
func (p painter) draw(s rpc.Snapshot, e entry, order []int, cursor int, o renderOpts) []string {
	if e.session < 0 {
		count := 0
		for _, i := range order {
			if groupOf(s.Sessions[i]) == e.group {
				count++
			}
		}
		return []string{p.groupHeader(e.group, count)}
	}
	v := s.Sessions[e.session]
	return p.row(s, v, e.session == cursor, slices.Contains(o.marked, v.ID), o.match[e.session])
}

// window draws the entries that fit in budget lines (0 = all) keeping the
// cursor's entry visible, adding "n above · m below" when some do not fit.
// rowAt maps every returned line to its session (-1 for none).
func (p painter) window(es []entry, cursor, budget int, draw func(entry) []string) (lines []string, rowAt []int) {
	total := 0
	ci := 0
	for i, e := range es {
		total += e.n
		if e.session == cursor {
			ci = i
		}
	}
	emit := func(from, to int) {
		for _, e := range es[from:to] {
			for _, l := range draw(e) {
				lines = append(lines, l)
				rowAt = append(rowAt, e.session)
			}
		}
	}
	if budget <= 0 || total <= budget {
		emit(0, len(es))
		return lines, rowAt
	}
	avail := max(budget-1, 1) // the last line says what is hidden
	span := func(from, to int) int {
		n := 0
		for _, e := range es[from:to] {
			n += e.n
		}
		return n
	}
	start := 0
	for start < ci && span(start, ci+1) > avail {
		start++
	}
	end, used := start, 0
	for end < len(es) && used+es[end].n <= avail {
		used += es[end].n
		end++
	}
	end = max(end, min(ci+1, len(es))) // a cursor row taller than avail is cut below
	for start > 0 && used+es[start-1].n <= avail {
		start--
		used += es[start].n
	}
	emit(start, end)
	if len(lines) > avail {
		lines, rowAt = lines[:avail], rowAt[:avail]
	}
	sessions := func(part []entry) int {
		n := 0
		for _, e := range part {
			if e.session >= 0 {
				n++
			}
		}
		return n
	}
	if budget > 1 {
		txt := fmt.Sprintf("   %d above %s %d below", sessions(es[:start]), p.ic.Dot, sessions(es[end:]))
		lines = append(lines, p.line(nil, seg{text: txt, fg: p.th.Muted}))
		rowAt = append(rowAt, -1)
	}
	return lines, rowAt
}

func (p painter) center(segs ...seg) string {
	pad := max((p.w-segsWidth(segs))/2, 0)
	return p.line(nil, append([]seg{{text: strings.Repeat(" ", pad)}}, segs...)...)
}

func (p painter) empty(s rpc.Snapshot, budget int) []string {
	key := "n"
	if k := keyhint.Global(s.Keys, "new"); s.Focus == rpc.FocusSlot && k != "" {
		key = k
	}
	out := []string{
		p.line(nil),
		p.center(seg{text: "no sessions yet", fg: p.th.Muted}),
		p.center(seg{text: "press ", fg: p.th.Muted}, seg{text: key, fg: p.th.Accent, bold: true}, seg{text: " to start one", fg: p.th.Muted}),
	}
	if budget > 0 && len(out) > budget {
		out = out[len(out)-budget:]
	}
	return out
}

// noMatch is the list when the filter matches no session.
func (p painter) noMatch(budget int, noun string) []string {
	out := []string{
		p.line(nil),
		p.center(seg{text: "no " + noun + " matches", fg: p.th.Muted}),
		p.center(seg{text: "esc", fg: p.th.Accent, bold: true}, seg{text: " clears the filter", fg: p.th.Muted}),
	}
	if budget > 0 && len(out) > budget {
		out = out[len(out)-budget:]
	}
	return out
}

// displayName is a session name as drawn (and filtered): control and
// escape characters removed, one line, Hangul composed (fuzzy.NFC), so
// filter match positions index its runes.
func displayName(name string) string { return fuzzy.NFC(cleanLine(name)) }

// highlight splits text into segs, drawing the runes at positions pos in
// hl (bold, underlined) and the rest like base. Positions at or past keep
// runes (cut off by truncation) are ignored.
func highlight(text string, pos []int, keep int, base seg, hl color.Color) []seg {
	if len(pos) == 0 {
		base.text = text
		return []seg{base}
	}
	on := map[int]bool{}
	for _, i := range pos {
		if i < keep {
			on[i] = true
		}
	}
	var out []seg
	var run strings.Builder
	cur := false
	flush := func() {
		if run.Len() == 0 {
			return
		}
		s := base
		s.text = run.String()
		if cur {
			s.fg, s.bold, s.ul = hl, true, true
		}
		out = append(out, s)
		run.Reset()
	}
	i := 0
	for _, r := range text {
		if m := on[i]; m != cur {
			flush()
			cur = m
		}
		run.WriteRune(r)
		i++
	}
	flush()
	return out
}

// row draws one session as two lines (one in compact mode unless it is
// the selected row), then its agent tree (p.tree, not in compact mode):
//
//	▌1 ⠹ api-refactor ▦ ▪ ↯2    12m
//	▌    ~/src/api ⎇ main* ↑1 · Bash
//	▌  ├ ⠹ implementer        2m
//	▌  └ ✓ reviewer
//
// The grid glyph marks a session marked for the grid view (accent) or
// tiled in it now (muted).
func (p painter) row(s rpc.Snapshot, v rpc.SessionView, selected, marked bool, match []int) []string {
	var bg color.Color
	bar := " "
	if selected {
		bg, bar = p.th.SelBg, p.ic.Bar
	}
	barCol := p.th.Accent
	if s.Focus == rpc.FocusSlot {
		barCol = p.th.Muted
	}
	shown := s.Shown != "" && s.Shown == v.ID

	idx := " "
	if v.Index >= 1 && v.Index <= 9 {
		idx = strconv.Itoa(v.Index)
	}
	idxCol := p.th.Muted
	if shown {
		idxCol = p.th.Accent
	}
	icon, iconCol := p.icon(v)
	iw := lipgloss.Width(icon)

	nameCol := p.th.Fg
	if v.State == string(status.Exited) || v.Dead {
		nameCol = p.th.Muted
	}
	el := elapsed(v.Since)
	// fixed cells: bar, idx, space, icon, space, [space elapsed], trailing pad
	flex := p.w - 4 - iw - 1
	if el != "" {
		if flex-1-lipgloss.Width(el) < 4 {
			el = ""
		} else {
			flex -= 1 + lipgloss.Width(el)
		}
	}
	// Chips follow the name: the grid mark, the pin marker, the
	// orchestration marker ("⚙"), then running subagents ("↯3"). Each gives
	// way before the name shrinks below 4 cells.
	var chips []seg
	addChip := func(text string, col color.Color) {
		if text == "" || flex-1-lipgloss.Width(text) < 4 {
			return
		}
		flex -= 1 + lipgloss.Width(text)
		chips = append(chips, seg{text: " "}, seg{text: text, fg: col})
	}
	switch {
	case marked:
		addChip(p.ic.Grid, p.th.Accent)
	case slices.Contains(s.Grid, v.ID):
		addChip(p.ic.Grid, p.th.Muted)
	}
	if v.Pinned {
		addChip(p.ic.Pin, p.th.Accent)
	}
	if v.Orchestrate {
		addChip(p.ic.Orchestrate, p.th.Accent)
	}
	if v.Window != nil {
		addChip(p.windowChip(v.Window))
	}
	if v.Subagents > 0 {
		addChip(p.ic.Subagent+strconv.Itoa(v.Subagents), p.th.Working)
	}
	full := displayName(v.Name)
	name := truncate(full, max(flex, 0), p.ic.Ellipsis)
	keep := utf8.RuneCountInString(name)
	if name != full {
		keep -= utf8.RuneCountInString(p.ic.Ellipsis)
	}
	first := []seg{
		{text: bar, fg: barCol},
		{text: idx, fg: idxCol, bold: shown},
		{text: " "},
		{text: icon, fg: iconCol, bold: v.Unread},
		{text: " "},
	}
	first = append(first, highlight(name, match, keep, seg{fg: nameCol, bold: shown || v.Unread}, p.th.Accent)...)
	first = append(first, chips...)
	if el != "" {
		gap := max(flex-lipgloss.Width(name), 0) + 1
		first = append(first, seg{text: strings.Repeat(" ", gap)}, seg{text: el, fg: p.th.Muted})
	}
	if p.compact && !selected {
		return []string{p.line(bg, first...)}
	}

	indent := 3 + iw
	budget := max(p.w-1-indent-1, 0)
	second := []seg{{text: bar, fg: barCol}, {text: strings.Repeat(" ", indent)}}
	second = append(second, p.subline(v, budget, selected)...)
	return append([]string{p.line(bg, first...), p.line(bg, second...)}, p.tree(v, bg, seg{text: bar, fg: barCol})...)
}

type hint struct{ key, label string }

// pairHint joins two keys for one hint, sharing a common modifier prefix
// ("M-j", "M-k" -> "M-j/k"); either may be "" (unbound).
func pairHint(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	pa, _ := splitHintKey(a)
	pb, rb := splitHintKey(b)
	if pa == pb && pa != "" {
		return a + "/" + rb
	}
	return a + "/" + b
}

// splitHintKey splits "M-j" into its modifier prefix "M-" and "j".
func splitHintKey(k string) (prefix, rest string) {
	i := 0
	for i+2 < len(k) && k[i+1] == '-' && strings.IndexByte("CMS", k[i]) >= 0 {
		i += 2
	}
	return k[:i], k[i:]
}

// footer is a rule and one line of key hints (no rule in compact mode),
// or the last action error. editing shows the filter input's keys, marked
// (sessions marked for the grid) the grid keys.
func (p painter) footer(s rpc.Snapshot, flash string, editing bool, marked int) []string {
	// In priority order: what does not fit is left out, and "?" lists
	// every key. The kill key comes second (v0.10.5: users did not find
	// how to remove a session), so it shows at the default width.
	hints := []hint{{"enter", "show"}, {"x", "kill"}, {"?", "keys"}, {"/", "filter"}, {"n", "new"}, {"p", "pin"},
		{"r", "rename"}, {"o", "group"}, {"J/K", "move"}, {"space", "mark"}, {"w", "grid"}, {"R", "resume"},
		{"g", "git"}, {"l", "events"}, {"q", "back"}}
	if len(visibleTabs(s, rpc.TabSessions)) > 1 {
		// v0.7/v0.8: Tab switches to the next tab (Hosts, Flows).
		hints = slices.Insert(hints, 3, hint{"tab", tabName(nextTab(s, rpc.TabSessions, 1))})
	}
	switch {
	case editing:
		hints = editingHints
	case marked > 0:
		hints = []hint{{"w", fmt.Sprintf("grid of %d", marked)}, {"space", "mark"}, {"esc", "unmark"}}
	case s.Focus == rpc.FocusSlot:
		hints = globalHints(s)
	case len(s.Sessions) == 0:
		// Nothing to show, filter or kill yet.
		// v0.10.5: ^D quit before q back, so it shows at the default width.
		hints = []hint{{"n", "new"}, {"?", "keys"}, {"^D", "quit"}, {"q", "back"}}
		if len(visibleTabs(s, rpc.TabSessions)) > 1 {
			hints = slices.Insert(hints, 1, hint{"tab", tabName(nextTab(s, rpc.TabSessions, 1))})
		}
	}
	return p.footerWith(flash, hints)
}

// editingHints are the keys of the filter input.
var editingHints = []hint{{"enter", "keep"}, {"esc", "clear"}, {"↑↓", "move"}}

// globalHints are the global keys in effect ([keys]) while the slot has
// the focus; unbound ones are left out. The first says how to kill a
// session (the focus key, then x in the sidebar; v0.10.5).
func globalHints(s rpc.Snapshot) []hint {
	var hints []hint
	focus := keyhint.Global(s.Keys, "focus")
	killKey := ""
	if focus != "" {
		killKey = focus + " x"
	}
	for _, h := range []hint{
		{killKey, "kill"}, {keyhint.Global(s.Keys, "palette"), "cmds"},
		{keyhint.Global(s.Keys, "new"), "new"}, {focus, "focus"}, {keyhint.Global(s.Keys, "attention"), "next!"},
		{pairHint(keyhint.Global(s.Keys, "next"), keyhint.Global(s.Keys, "prev")), "switch"},
		{keyhint.Global(s.Keys, "help"), "help"},
	} {
		if h.key != "" {
			hints = append(hints, h)
		}
	}
	return hints
}

// footerWith draws the footer: a rule (none in compact mode) and either
// the flash or the hints that fit, in order.
func (p painter) footerWith(flash string, hints []hint) []string {
	var out []string
	if !p.compact {
		out = append(out, p.line(nil, seg{text: strings.Repeat(p.ic.Border.Top, p.w), fg: p.th.Muted}))
	}
	if flash != "" {
		// Errors are flashed as "! ..."; anything else is information.
		fg := p.th.Accent
		if strings.HasPrefix(flash, "!") {
			fg = p.th.Error
		}
		return append(out, p.line(nil, seg{text: " " + flash, fg: fg}))
	}
	segs := []seg{{text: " "}}
	used := 1
	for _, h := range hints {
		w := lipgloss.Width(h.key) + 1 + lipgloss.Width(h.label)
		sep := 0
		if used > 1 {
			sep = 2
		}
		if used+sep+w > p.w {
			continue
		}
		if sep > 0 {
			segs = append(segs, seg{text: "  "})
		}
		segs = append(segs, seg{text: h.key, fg: p.th.Accent}, seg{text: " " + h.label, fg: p.th.Muted})
		used += sep + w
	}
	return append(out, p.line(nil, segs...))
}
