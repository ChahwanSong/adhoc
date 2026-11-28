package sidebar

import (
	"fmt"
	"image/color"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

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

	lines := append(head, strip...)
	lines = append(lines, p.list(s, cursor, budget)...)
	if height > 0 {
		for len(lines) < height-len(foot) {
			lines = append(lines, p.line(nil))
		}
	}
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
	// Drop count chips from the right until title and counts fit.
	for len(counts) > 0 && 2+lipgloss.Width(title.text)+1+segsWidth(counts)+1 > inner {
		counts = counts[:len(counts)-2] // each chip is icon+number
	}
	gap := inner - 2 - lipgloss.Width(title.text) - segsWidth(counts)
	mid := []seg{{bd.Left, p.th.Muted, false}, {" ", nil, false}, title}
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
		// Nothing active: show how many are idle and how many exited.
		exited := s.Counts[string(status.Exited)]
		muted := func(icon string, col color.Color, n int) {
			if n > 0 {
				lead := " "
				if len(out) == 0 {
					lead = ""
				}
				out = append(out, seg{lead + icon, col, false}, seg{strconv.Itoa(n), p.th.Muted, false})
			}
		}
		muted(p.ic.Idle, p.th.Idle, len(s.Sessions)-exited)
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

// attention returns the sessions that need the user, in M-u order:
// needs_input first, then unread done, oldest Since first.
func attention(s rpc.Snapshot) []rpc.SessionView {
	var out []rpc.SessionView
	for _, v := range s.Sessions {
		if v.State == string(status.NeedsInput) || (v.State == string(status.Done) && v.Unread) {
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
	name := truncate(v.Name, max(flex, 0), p.ic.Ellipsis)
	first := []seg{
		{bar, barCol, false},
		{idx, idxCol, shown},
		{" ", nil, false},
		{icon, iconCol, v.Unread},
		{" ", nil, false},
		{name, nameCol, shown || v.Unread},
	}
	if el != "" {
		gap := max(flex-lipgloss.Width(name), 0) + 1
		first = append(first, seg{strings.Repeat(" ", gap), nil, false}, seg{el, p.th.Muted, false})
	}

	indent := 3 + iw
	budget := max(p.w-1-indent-1, 0)
	second := []seg{{bar, barCol, false}, {strings.Repeat(" ", indent), nil, false}}
	second = append(second, p.subline(v, budget)...)
	return []string{p.line(bg, first...), p.line(bg, second...)}
}

// subline is the dim second row: shortened cwd and the state detail. The
// detail wins space over the cwd, and the cwd is cut from the left because
// its tail is the informative part.
func (p painter) subline(v rpc.SessionView, budget int) []seg {
	cwd := shortPath(v.Cwd)
	detail := v.Detail
	detailCol := p.th.Muted
	switch status.State(v.State) {
	case status.NeedsInput:
		detailCol = p.pulse()
	case status.Error:
		detailCol = p.th.Error
	}
	if detail == "" {
		return []seg{{truncateLeft(cwd, budget, p.ic.Ellipsis), p.th.Muted, false}}
	}
	sep := " " + p.ic.Dot + " "
	sw, dw := lipgloss.Width(sep), lipgloss.Width(detail)
	cw := budget - sw - dw
	if floor := min(10, budget/2); cw < floor {
		cw = floor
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

type hint struct{ key, label string }

func (p painter) footer(s rpc.Snapshot, flash string) []string {
	rule := p.line(nil, seg{strings.Repeat(p.ic.Border.Top, p.w), p.th.Muted, false})
	if flash != "" {
		return []string{rule, p.line(nil, seg{" " + flash, p.th.Error, false})}
	}
	hints := []hint{{"enter", "show"}, {"n", "new"}, {"x", "kill"}, {"r", "rename"}, {"R", "resume"}, {"q", "back"}}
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
