package sidebar

import (
	"fmt"
	"image/color"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

// now and homeDir are variables so tests can pin elapsed times and "~".
var (
	now     = time.Now
	homeDir = func() string { h, _ := os.UserHomeDir(); return h }()
)

// renderOpts are model-only decorations on top of the snapshot.
type renderOpts struct {
	banner string // line under the header, e.g. "daemon reconnecting…"
	flash  string // replaces the key hints (last action error)
}

// Render draws snapshot s with the cursor on row index cursor (0-based into
// s.Sessions) into a width x height area. frame selects the spinner frame.
// It is pure so tests can call it directly; no line exceeds width cells.
func Render(s rpc.Snapshot, cursor int, width, height int, th theme.Theme, icons theme.Icons, frame int) string {
	return render(s, cursor, width, height, th, icons, frame, renderOpts{})
}

func render(s rpc.Snapshot, cursor, width, height int, th theme.Theme, icons theme.Icons, frame int, o renderOpts) string {
	p := painter{th: th, ic: icons, w: max(width, 1), frame: frame}

	head := p.header(s)
	if o.banner != "" {
		head = append(head, p.line(nil, seg{" " + o.banner, th.Error, true}))
	}
	strip := p.strip(s)
	foot := p.footer(s, o.flash)

	budget := 0 // 0 = unlimited
	if height > 0 {
		budget = height - len(head) - len(strip) - len(foot)
		if budget < 2 {
			foot = nil
			budget = height - len(head) - len(strip)
		}
		if budget < 2 {
			strip = nil
			budget = max(height-len(head), 1)
		}
	}

	// The detail panel only takes space the session list can spare.
	var panel []string
	if cursor >= 0 && cursor < len(s.Sessions) {
		room := panelMaxLines
		if budget > 0 {
			room = min(room, budget-min(listNeed(s), minListLines)-1) // -1: panel rule
		}
		panel = p.panel(s.Sessions[cursor], room)
		budget = max(budget-len(panel), 0)
	}

	lines := append(head, strip...)
	lines = append(lines, p.list(s, cursor, budget)...)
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
	return strings.Join(lines, "\n")
}

type painter struct {
	th    theme.Theme
	ic    theme.Icons
	w     int
	frame int
}

// seg is a run of plain text drawn in one style.
type seg struct {
	text string
	fg   color.Color
	bold bool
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
		b.WriteString(style(s.fg, bg, s.bold).Render(t))
		used += lipgloss.Width(t)
	}
	if used < p.w {
		pad := strings.Repeat(" ", p.w-used)
		if bg != nil {
			pad = style(nil, bg, false).Render(pad)
		}
		b.WriteString(pad)
	}
	return b.String()
}

func (p painter) header(s rpc.Snapshot) []string {
	title := seg{"adhoc", p.th.Accent, true}
	counts := p.counts(s)
	bd := p.ic.Border
	if p.w < 6 {
		return []string{p.line(nil, title)}
	}
	inner := p.w - 2
	// While the daemon restores sessions after a restart: "restoring n/m"
	// after the title, shortened to "n/m" when the row is tight.
	var badge []seg
	if r := s.Restore; r != nil && r.Running && r.Total > 0 {
		n := fmt.Sprintf("%d/%d", r.Done, r.Total)
		badge = []seg{{" restoring " + n, p.th.Working, false}}
		if 2+lipgloss.Width(title.text)+segsWidth(badge)+1 > inner {
			badge = []seg{{" " + n, p.th.Working, false}}
		}
		if 2+lipgloss.Width(title.text)+segsWidth(badge)+1 > inner {
			badge = nil
		}
	}
	// Drop count chips from the right until title, badge and counts fit.
	for len(counts) > 0 && 2+lipgloss.Width(title.text)+segsWidth(badge)+1+segsWidth(counts)+1 > inner {
		counts = counts[:len(counts)-2] // each chip is icon+number
	}
	gap := inner - 2 - lipgloss.Width(title.text) - segsWidth(badge) - segsWidth(counts)
	mid := []seg{{bd.Left, p.th.Muted, false}, {" ", nil, false}, title}
	mid = append(mid, badge...)
	if gap > 0 {
		mid = append(mid, seg{strings.Repeat(" ", gap), nil, false})
	}
	mid = append(mid, counts...)
	mid = append(mid, seg{" ", nil, false}, seg{bd.Right, p.th.Muted, false})
	rule := strings.Repeat(bd.Top, inner)
	return []string{
		p.line(nil, seg{bd.TopLeft + rule + bd.TopRight, p.th.Muted, false}),
		p.line(nil, mid...),
		p.line(nil, seg{bd.BottomLeft + strings.Repeat(bd.Bottom, inner) + bd.BottomRight, p.th.Muted, false}),
	}
}

// counts renders "⚡3 ⚠1 ✓2 ✗1" (only non-zero states). The pairs are
// icon segment + number segment so the header can drop whole chips.
func (p painter) counts(s rpc.Snapshot) []seg {
	var out []seg
	add := func(icon string, col color.Color, n int) {
		if n <= 0 {
			return
		}
		lead := " "
		if len(out) == 0 {
			lead = ""
		}
		out = append(out, seg{lead + icon, col, false}, seg{strconv.Itoa(n), p.th.Fg, true})
	}
	add(p.ic.Busy, p.th.Working, s.Counts[string(status.Working)])
	add(p.ic.NeedsInput, p.pulse(), s.Counts[string(status.NeedsInput)])
	add(p.ic.Done, p.th.Done, s.Counts[string(status.Done)])
	add(p.ic.Error, p.th.Error, s.Counts[string(status.Error)])
	if len(out) == 0 && len(s.Sessions) > 0 {
		// Nothing active: show how many are idle, suspended and exited.
		exited := s.Counts[string(status.Exited)]
		suspended := s.Counts[string(status.Suspended)]
		muted := func(icon string, col color.Color, n int) {
			if n > 0 {
				lead := " "
				if len(out) == 0 {
					lead = ""
				}
				out = append(out, seg{lead + icon, col, false}, seg{strconv.Itoa(n), p.th.Muted, false})
			}
		}
		muted(p.ic.Idle, p.th.Idle, len(s.Sessions)-exited-suspended)
		muted(p.ic.Suspended, p.th.Idle, suspended)
		muted(p.ic.Exited, p.th.Exited, exited)
	}
	return out
}

// pulse alternates the needs_input colour between two shades (~0.5s each
// at the 120ms animation tick).
func (p painter) pulse() color.Color {
	if (p.frame/4)%2 == 1 {
		return lipgloss.Darken(p.th.NeedsInput, 0.35)
	}
	return p.th.NeedsInput
}

// needsAttention mirrors status.Info.Attention for a session view:
// needs_input, or an unread result (done, or suspended by a restore before
// the user saw it).
func needsAttention(v rpc.SessionView) bool {
	switch status.State(v.State) {
	case status.NeedsInput:
		return true
	case status.Done, status.Suspended:
		return v.Unread
	}
	return false
}

// attention returns the sessions that need the user, in M-u order:
// needs_input first, then unread results (done, suspended), oldest Since
// first.
func attention(s rpc.Snapshot) []rpc.SessionView {
	var out []rpc.SessionView
	for _, v := range s.Sessions {
		if needsAttention(v) {
			out = append(out, v)
		}
	}
	rank := func(v rpc.SessionView) int {
		if v.State == string(status.NeedsInput) {
			return 0
		}
		return 1
	}
	sort.SliceStable(out, func(i, j int) bool {
		if ri, rj := rank(out[i]), rank(out[j]); ri != rj {
			return ri < rj
		}
		return out[i].Since.Before(out[j].Since)
	})
	return out
}

// strip is the attention strip: one line of chips plus a spacer, or nothing.
func (p painter) strip(s rpc.Snapshot) []string {
	att := attention(s)
	if len(att) == 0 || p.w < 8 {
		return nil
	}
	var b strings.Builder
	b.WriteString(" ")
	used := 1
	for i, v := range att {
		icon, col := p.icon(v)
		if v.State == string(status.Suspended) {
			// An unread result the restore suspended: the chip shows what
			// waits there, not that claude is paused.
			icon, col = p.ic.Done, p.th.Done
		}
		name := truncate(v.Name, 12, p.ic.Ellipsis)
		sep, cw := min(i, 1), lipgloss.Width(icon)+lipgloss.Width(name)+3
		reserve := 0 // room for " +N" if later chips will not fit
		if rest := len(att) - i - 1; rest > 0 {
			reserve = len(fmt.Sprintf(" +%d", rest))
		}
		if used+sep+cw+reserve > p.w {
			if more := fmt.Sprintf(" +%d", len(att)-i); used+len(more) <= p.w {
				b.WriteString(style(p.th.Muted, nil, false).Render(more))
				used += len(more)
			}
			break
		}
		b.WriteString(strings.Repeat(" ", sep))
		b.WriteString(style(col, p.th.SelBg, false).Render(" " + icon + " "))
		b.WriteString(style(p.th.Fg, p.th.SelBg, false).Render(name + " "))
		used += sep + cw
	}
	b.WriteString(strings.Repeat(" ", max(p.w-used, 0)))
	return []string{b.String(), p.line(nil)}
}

// icon picks the glyph and colour for a session's state.
func (p painter) icon(v rpc.SessionView) (string, color.Color) {
	switch status.State(v.State) {
	case status.Working:
		if n := len(p.ic.Working); n > 0 {
			return p.ic.Working[((p.frame%n)+n)%n], p.th.Working
		}
		return p.ic.Busy, p.th.Working
	case status.NeedsInput:
		return p.ic.NeedsInput, p.pulse()
	case status.Done:
		return p.ic.Done, p.th.Done
	case status.Error:
		return p.ic.Error, p.th.Error
	case status.Exited:
		return p.ic.Exited, p.th.Exited
	case status.Starting, status.Restoring:
		return p.ic.Starting, p.th.Accent
	case status.Suspended:
		return p.ic.Suspended, p.th.Idle
	}
	if v.Dead {
		return p.ic.Exited, p.th.Exited
	}
	return p.ic.Idle, p.th.Idle
}

func (p painter) list(s rpc.Snapshot, cursor, budget int) []string {
	n := len(s.Sessions)
	if n == 0 {
		return p.empty(s, budget)
	}
	cursor = min(max(cursor, 0), n-1)
	vis, more := n, false
	if budget > 0 && 2*n > budget {
		vis, more = max((budget-1)/2, 0), true
	}
	start := 0
	if cursor >= vis {
		start = cursor - vis + 1
	}
	end := min(n, start+vis)

	var out []string
	for i := start; i < end; i++ {
		out = append(out, p.row(s, s.Sessions[i], i == cursor)...)
	}
	if more {
		txt := fmt.Sprintf("   %d above %s %d below", start, p.ic.Dot, n-end)
		out = append(out, p.line(nil, seg{txt, p.th.Muted, false}))
	}
	return out
}

func (p painter) empty(s rpc.Snapshot, budget int) []string {
	key := "n"
	if s.Focus == rpc.FocusSlot {
		key = "M-n"
	}
	center := func(segs ...seg) string {
		pad := max((p.w-segsWidth(segs))/2, 0)
		return p.line(nil, append([]seg{{strings.Repeat(" ", pad), nil, false}}, segs...)...)
	}
	out := []string{
		p.line(nil),
		center(seg{"no sessions yet", p.th.Muted, false}),
		center(seg{"press ", p.th.Muted, false}, seg{key, p.th.Accent, true}, seg{" to start one", p.th.Muted, false}),
	}
	if budget > 0 && len(out) > budget {
		out = out[len(out)-budget:]
	}
	return out
}

// row draws one session as two lines:
//
//	▌1 ⠹ api-refactor          12m
//	▌    ~/src/api · Bash
func (p painter) row(s rpc.Snapshot, v rpc.SessionView, selected bool) []string {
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
	// Running subagents ("↯3") follow the name; the chip gives way before
	// the name shrinks below 4 cells.
	chip := ""
	if v.Subagents > 0 {
		chip = p.ic.Subagent + strconv.Itoa(v.Subagents)
		if flex-1-lipgloss.Width(chip) < 4 {
			chip = ""
		} else {
			flex -= 1 + lipgloss.Width(chip)
		}
	}
	name := truncate(v.Name, max(flex, 0), p.ic.Ellipsis)
	first := []seg{
		{bar, barCol, false},
		{idx, idxCol, shown},
		{" ", nil, false},
		{icon, iconCol, v.Unread},
		{" ", nil, false},
		{name, nameCol, shown || v.Unread},
	}
	if chip != "" {
		first = append(first, seg{" ", nil, false}, seg{chip, p.th.Working, false})
	}
	if el != "" {
		gap := max(flex-lipgloss.Width(name), 0) + 1
		first = append(first, seg{strings.Repeat(" ", gap), nil, false}, seg{el, p.th.Muted, false})
	}

	indent := 3 + iw
	budget := max(p.w-1-indent-1, 0)
	second := []seg{{bar, barCol, false}, {strings.Repeat(" ", indent), nil, false}}
	second = append(second, p.subline(v, budget, selected)...)
	return []string{p.line(bg, first...), p.line(bg, second...)}
}

// subline is the dim second row: shortened cwd and the state detail. The
// detail wins space over the cwd, and the cwd is cut from the left because
// its tail is the informative part.
//
// A suspended row says "suspended" only when the icon cannot (ascii icons)
// or the row is selected: the narrow sidebar needs the width for the cwd,
// which is what tells sessions apart.
func (p painter) subline(v rpc.SessionView, budget int, selected bool) []seg {
	cwd := shortPath(v.Cwd)
	detail := truncate(cleanLine(detailText(v)), 200, p.ic.Ellipsis)
	if v.State == string(status.Suspended) && v.Detail == "" && !p.ic.ASCII && !selected {
		detail = ""
	}
	detailCol := p.th.Muted
	// The cwd keeps up to 10 cells, except when the detail is what the
	// user must read (a prompt or an error): then the detail takes all it
	// needs.
	cwdFloor := min(10, budget/2)
	switch status.State(v.State) {
	case status.Working:
		if detail != "" && detail == v.Tool {
			detailCol = p.th.Working
		}
	case status.NeedsInput:
		detailCol = p.pulse()
		cwdFloor = 0
	case status.Error:
		detailCol = p.th.Error
		cwdFloor = 0
	}
	if detail == "" {
		return []seg{{truncateLeft(cwd, budget, p.ic.Ellipsis), p.th.Muted, false}}
	}
	sep := " " + p.ic.Dot + " "
	sw, dw := lipgloss.Width(sep), lipgloss.Width(detail)
	cw := budget - sw - dw
	if cw < cwdFloor {
		cw = cwdFloor
	}
	if cwd == "" || cw <= 0 {
		return []seg{{truncate(detail, budget, p.ic.Ellipsis), detailCol, false}}
	}
	c := truncateLeft(cwd, cw, p.ic.Ellipsis)
	rest := budget - lipgloss.Width(c) - sw
	return []seg{
		{c, p.th.Muted, false},
		{sep, p.th.Muted, false},
		{truncate(detail, max(rest, 0), p.ic.Ellipsis), detailCol, false},
	}
}

const (
	// panelText is the most LastMessage lines the detail panel shows;
	// panelMaxLines adds its title rule.
	panelText     = 6
	panelMaxLines = panelText + 1
	// minListLines is how many list lines (two per session row) the
	// detail panel always leaves to the session list.
	minListLines = 8
)

// listNeed is how many lines the session list wants without scrolling.
func listNeed(s rpc.Snapshot) int {
	if len(s.Sessions) == 0 {
		return 3 // empty state
	}
	return 2 * len(s.Sessions)
}

// panel is the detail panel for the selected session: a titled rule and
// the session's last assistant message wrapped to the sidebar width, at
// most room lines in total (nothing when room < 2 or there is no message).
func (p painter) panel(v rpc.SessionView, room int) []string {
	room = min(room, panelMaxLines)
	if room < 2 || p.w < 8 {
		return nil
	}
	text := wrap(v.LastMessage, p.w-2, room-1, p.ic.Ellipsis)
	if len(text) == 0 {
		return nil
	}
	label := " last message "
	lead := p.ic.Border.Top + p.ic.Border.Top
	rest := max(p.w-lipgloss.Width(lead)-lipgloss.Width(label), 0)
	out := []string{p.line(nil,
		seg{lead, p.th.Muted, false},
		seg{label, p.th.Accent, false},
		seg{strings.Repeat(p.ic.Border.Top, rest), p.th.Muted, false},
	)}
	for _, l := range text {
		out = append(out, p.line(nil, seg{" " + l, p.th.Fg, false}))
	}
	return out
}

// wrap word-wraps s into at most maxLines lines of at most w display
// cells. Double-width runes (Hangul, CJK) count two cells and are never
// split; words wider than w are broken between characters; zero-width
// runes (combining marks, variation selectors, ZWJ sequences) stay with
// the character before them. Escape sequences and control characters are
// removed, blank lines collapse, and when text is left over the last line
// ends with ell.
func wrap(s string, w, maxLines int, ell string) []string {
	if w <= 0 || maxLines <= 0 {
		return nil
	}
	var lines [][]cell
	full := false
	for para := range strings.SplitSeq(cleanText(s), "\n") {
		words := strings.Fields(para)
		if len(words) == 0 {
			continue
		}
		if len(lines) >= maxLines {
			full = true
			break
		}
		var cur []cell
		curW := 0
		flush := func() {
			lines = append(lines, cur)
			cur, curW = nil, 0
		}
		for _, word := range words {
			cs := cells(word)
			ww := cellsWidth(cs)
			if curW > 0 && curW+1+ww <= w {
				cur = append(cur, cell{" ", 1})
				cur = append(cur, cs...)
				curW += 1 + ww
				continue
			}
			if curW > 0 {
				flush()
			}
			for _, c := range cs { // hard-break words wider than w
				if curW+c.w > w && curW > 0 {
					flush()
				}
				cur = append(cur, c)
				curW += c.w
			}
		}
		if curW > 0 {
			flush()
		}
	}
	if len(lines) > maxLines {
		lines, full = lines[:maxLines], true
	}
	out := make([]string, len(lines))
	for i, l := range lines {
		if full && i == len(lines)-1 {
			l = withEllipsis(l, w, ell)
		}
		out[i] = fitCells(l, w)
	}
	return out
}

// cell is one user-perceived character and its display width.
type cell struct {
	s string
	w int
}

// cells splits s into characters, attaching zero-width runes (and the rune
// after a ZWJ) to the preceding character so a cluster is never split.
func cells(s string) []cell {
	var out []cell
	joined := false
	for _, r := range s {
		rw := lipgloss.Width(string(r))
		if len(out) > 0 && (rw == 0 || joined) {
			last := &out[len(out)-1]
			last.s += string(r)
			last.w = lipgloss.Width(last.s)
		} else {
			out = append(out, cell{string(r), rw})
		}
		joined = r == '‍'
	}
	return out
}

func cellsWidth(cs []cell) int {
	n := 0
	for _, c := range cs {
		n += c.w
	}
	return n
}

// withEllipsis appends ell to l, dropping trailing characters (and
// spaces) until it fits in w cells.
func withEllipsis(l []cell, w int, ell string) []cell {
	ew := lipgloss.Width(ell)
	if ew > w {
		return l
	}
	for len(l) > 0 && (cellsWidth(l)+ew > w || l[len(l)-1].s == " ") {
		l = l[:len(l)-1]
	}
	return append(l, cell{ell, ew})
}

// fitCells joins l, dropping trailing characters while the rendered width
// exceeds w (a safety net for clusters whose combined width differs from
// the per-character estimate).
func fitCells(l []cell, w int) string {
	for {
		var b strings.Builder
		for _, c := range l {
			b.WriteString(c.s)
		}
		if s := b.String(); lipgloss.Width(s) <= w || len(l) == 0 {
			return s
		}
		l = l[:len(l)-1]
	}
}

// cleanText strips ANSI escape sequences and control characters from s
// (keeping newlines; tabs become spaces) so untrusted text such as a
// claude message cannot restyle or move the cursor in the sidebar.
func cleanText(s string) string {
	s = strings.ToValidUTF8(s, "�")
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == '\x1b':
			i += escapeLen(s[i:])
			continue
		case r == '\n' || r == '\t':
			if r == '\t' {
				r = ' '
			}
			b.WriteRune(r)
		case r == '\r' || unicode.IsControl(r) || isBidiControl(r):
			// dropped
		default:
			b.WriteRune(r)
		}
		i += size
	}
	return b.String()
}

// escapeLen is the byte length of the escape sequence at the start of s
// (which begins with ESC): CSI "ESC [ ... final", OSC/DCS/APC/PM/SOS
// "ESC ] ... BEL|ESC \", or a two-byte escape.
func escapeLen(s string) int {
	if len(s) < 2 {
		return len(s)
	}
	switch s[1] {
	case '[':
		for i := 2; i < len(s); i++ {
			if s[i] >= 0x40 && s[i] <= 0x7e {
				return i + 1
			}
		}
		return len(s)
	case ']', 'P', '_', '^', 'X':
		for i := 2; i < len(s); i++ {
			if s[i] == '\a' {
				return i + 1
			}
			if s[i] == '\x1b' && i+1 < len(s) && s[i+1] == '\\' {
				return i + 2
			}
		}
		return len(s)
	}
	_, size := utf8.DecodeRuneInString(s[1:])
	return 1 + size
}

// isBidiControl reports explicit directional formatting characters, which
// could visually reorder the rest of a sidebar line.
func isBidiControl(r rune) bool {
	return (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) || r == 0x200e || r == 0x200f || r == 0x061c
}

// genericPermission are needs_input details that say "permission" without
// naming the tool (sessions-json waitingFor, screen pattern).
var genericPermission = map[string]bool{"": true, "permission": true, "permission prompt": true}

// detailText is the state detail shown on a row's second line:
//
//   - working: the daemon's detail ("background", "compacting") or else
//     the running tool ("Bash")
//   - needs_input: the detail ("permission: Bash", "question", "trust"),
//     naming the tool when the source only said "permission prompt"
//   - other states: the detail as is (the tool of a finished turn is stale)
func detailText(v rpc.SessionView) string {
	switch status.State(v.State) {
	case status.Suspended:
		if v.Detail == "" {
			return "suspended"
		}
	case status.Working:
		if v.Detail != "" {
			return v.Detail
		}
		return v.Tool
	case status.NeedsInput:
		switch {
		case v.Tool == status.ToolAskUserQuestion && (genericPermission[v.Detail] || v.Detail == "input needed"):
			return status.DetailQuestion
		case v.Tool != "" && genericPermission[v.Detail]:
			return "permission: " + v.Tool
		}
	}
	return v.Detail
}

// cleanLine is cleanText folded onto one line.
func cleanLine(s string) string {
	return strings.Join(strings.Fields(cleanText(s)), " ")
}

type hint struct{ key, label string }

func (p painter) footer(s rpc.Snapshot, flash string) []string {
	rule := p.line(nil, seg{strings.Repeat(p.ic.Border.Top, p.w), p.th.Muted, false})
	if flash != "" {
		return []string{rule, p.line(nil, seg{" " + flash, p.th.Error, false})}
	}
	hints := []hint{{"enter", "show"}, {"n", "new"}, {"x", "kill"}, {"r", "rename"}, {"R", "resume"}, {"l", "events"}, {"q", "back"}}
	if s.Focus == rpc.FocusSlot {
		hints = []hint{{"M-s", "focus"}, {"M-n", "new"}, {"M-u", "next!"}, {"M-j/k", "switch"}}
	}
	segs := []seg{{" ", nil, false}}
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
			segs = append(segs, seg{"  ", nil, false})
		}
		segs = append(segs, seg{h.key, p.th.Accent, false}, seg{" " + h.label, p.th.Muted, false})
		used += sep + w
	}
	return []string{rule, p.line(nil, segs...)}
}

func segsWidth(segs []seg) int {
	w := 0
	for _, s := range segs {
		w += lipgloss.Width(s.text)
	}
	return w
}

// elapsed formats the time since t compactly ("now", "12m", "3h", "2d").
func elapsed(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := now().Sub(t)
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d/time.Hour))
	default:
		return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
	}
}

func shortPath(p string) string {
	if homeDir != "" && homeDir != "/" {
		if p == homeDir {
			return "~"
		}
		if strings.HasPrefix(p, homeDir+"/") {
			return "~" + p[len(homeDir):]
		}
	}
	return p
}

// truncate cuts s to at most w display cells (double-width runes count 2),
// ending with ell when something was cut.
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

// truncateLeft is truncate keeping the tail: "…/src/api".
func truncateLeft(s string, w int, ell string) string {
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
	rs := []rune(s)
	used, i := 0, len(rs)
	for i > 0 {
		rw := lipgloss.Width(string(rs[i-1]))
		if used+rw > w-ew {
			break
		}
		used += rw
		i--
	}
	return ell + string(rs[i:])
}
