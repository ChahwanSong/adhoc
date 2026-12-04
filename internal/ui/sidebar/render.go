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
	"github.com/ChahwanSong/adhoc/internal/usage"
)

// now and homeDir are variables so tests can pin elapsed times and "~".
var (
	now     = time.Now
	homeDir = func() string { h, _ := os.UserHomeDir(); return h }()
)

// counts renders "⚡3 ⚠1 ✓2 ✗1" (only non-zero states), then "⚙2" for
// orchestrated sessions. The pairs are icon segment + number segment so the
// header can drop whole chips (from the right: the orchestration count
// goes first).
func (p painter) counts(s rpc.Snapshot) []seg {
	out := p.stateCounts(s)
	n := 0
	for _, v := range s.Sessions {
		if v.Orchestrate {
			n++
		}
	}
	if n > 0 {
		lead := " "
		if len(out) == 0 {
			lead = ""
		}
		out = append(out, seg{text: lead + p.ic.Orchestrate, fg: p.th.Accent}, seg{text: strconv.Itoa(n), fg: p.th.Muted})
	}
	if w := p.windowCount(s); w != nil {
		if len(out) == 0 {
			w[0].text = strings.TrimPrefix(w[0].text, " ")
		}
		out = append(out, w...)
	}
	return out
}

// stateCounts is the per-state part of counts.
func (p painter) stateCounts(s rpc.Snapshot) []seg {
	var out []seg
	add := func(icon string, col color.Color, n int) {
		if n <= 0 {
			return
		}
		lead := " "
		if len(out) == 0 {
			lead = ""
		}
		out = append(out, seg{text: lead + icon, fg: col}, seg{text: strconv.Itoa(n), fg: p.th.Fg, bold: true})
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
				out = append(out, seg{text: lead + icon, fg: col}, seg{text: strconv.Itoa(n), fg: p.th.Muted})
			}
		}
		muted(p.ic.Idle, p.th.Idle, len(s.Sessions)-exited-suspended)
		muted(p.ic.Suspended, p.th.Idle, suspended)
		muted(p.ic.Exited, p.th.Exited, exited)
	}
	return out
}

// pulse alternates the needs_input colour between two shades (~0.5s each:
// pulseFrames animation frames), both readable on the selection.
func (p painter) pulse() color.Color {
	if (p.frame/pulseFrames)%2 == 1 {
		return p.pulseAlt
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
		if v.Unread {
			// Suspended after it finished, before the user saw the
			// result: keep the done colour (Attention and M-u count it).
			return p.ic.Suspended, p.th.Done
		}
		return p.ic.Suspended, p.th.Idle
	}
	if v.Dead {
		return p.ic.Exited, p.th.Exited
	}
	return p.ic.Idle, p.th.Idle
}

// subline is the dim second row: shortened cwd, the git badge and the
// state detail ("~/src/api ⎇ main* ↑1 · Bash"). The detail wins space over
// the cwd and the badge, and the cwd is cut from the left because its tail
// is the informative part.
//
// A suspended row says "suspended" (or, suspended by the user, "suspended
// — show to resume") only when the icon cannot (ascii icons) or the row is
// selected: the narrow sidebar needs the width for the cwd, which is what
// tells sessions apart.
func (p painter) subline(v rpc.SessionView, budget int, selected bool) []seg {
	cwd := shortPath(v.Cwd)
	detail := truncate(cleanLine(detailText(v)), 200, p.ic.Ellipsis)
	if v.State == string(status.Suspended) && (v.Detail == "" || v.Detail == status.DetailSuspended) && !p.ic.ASCII && !selected {
		detail = ""
	}
	detailCol := p.th.Muted
	// The cwd (and the badge) keep up to 10 (16) cells, except when the
	// detail is what the user must read (a prompt or an error): then the
	// detail takes all it needs.
	cwdFloor := min(10, budget/2)
	if v.Git != nil {
		cwdFloor = min(16, budget*2/3)
	}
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
	case status.Suspended:
		if selected {
			cwdFloor = 0 // the row says how to resume it
		}
	}
	if detail == "" {
		return p.where(cwd, v.Git, budget)
	}
	sep := " " + p.ic.Dot + " "
	sw, dw := lipgloss.Width(sep), lipgloss.Width(detail)
	cw := budget - sw - dw
	if cw < cwdFloor {
		cw = cwdFloor
	}
	left := p.where(cwd, v.Git, cw)
	if len(left) == 0 {
		return []seg{{text: truncate(detail, budget, p.ic.Ellipsis), fg: detailCol}}
	}
	rest := budget - segsWidth(left) - sw
	return append(left,
		seg{text: sep, fg: p.th.Muted},
		seg{text: truncate(detail, max(rest, 0), p.ic.Ellipsis), fg: detailCol},
	)
}

// cwdKeep is how many cells of the cwd's tail the git badge leaves it
// before the badge shortens its branch name.
const cwdKeep = 8

// where fits the cwd and the git badge into w cells ("~/src/api ⎇ main*";
// the cwd alone without a badge). The badge comes first but leaves the cwd
// its last cwdKeep cells while it can; when the badge does not fit even
// alone, only the cwd shows. nil when nothing fits.
func (p painter) where(cwd string, g *rpc.GitView, w int) []seg {
	if w <= 0 {
		return nil
	}
	cwdSeg := func(w int) []seg {
		if cwd == "" {
			return nil
		}
		return []seg{{text: truncateLeft(cwd, w, p.ic.Ellipsis), fg: p.th.Muted}}
	}
	if g == nil {
		return cwdSeg(w)
	}
	if cwd != "" {
		if b := p.gitBadge(g, w-1-min(textWidth(cwd), cwdKeep)); b != nil {
			return append(append(cwdSeg(w-1-segsWidth(b)), seg{text: " "}), b...)
		}
	}
	if b := p.gitBadge(g, w); b != nil {
		return b
	}
	return cwdSeg(w)
}

// gitBadge renders a session's git state in at most maxW cells:
//
//	⎇ main ↑2↓1   clean (done colour), ahead 2 and behind 1 of upstream
//	⎇ main*       uncommitted changes (needs-input colour)
//	⎇ main!       unmerged entries: a merge or rebase stopped (error colour)
//	⎇ (1a2b3c4)   detached HEAD (accent colour)
//	⎇ main?       stale: the last check failed or timed out (muted)
//	⎇ feat ↑3     no upstream yet: 3 commits on no remote (needs-input colour)
//	⎇ feat gone   the upstream branch was deleted on the remote (muted)
//
// The branch name is cut first (to 4 cells), then the commit counts go;
// nil when not even 3 cells of the name fit.
func (p painter) gitBadge(g *rpc.GitView, maxW int) []seg {
	name := cleanLine(g.Branch)
	if g.Detached && name != "" {
		name = "(" + name + ")"
	}
	mark, col, countCol := "", p.th.Done, p.th.Accent
	switch {
	case g.Conflicts > 0:
		mark, col = "!", p.th.Error
	case g.Dirty:
		mark, col = "*", p.th.NeedsInput
	case g.Detached:
		col = p.th.Accent
	}
	if g.Stale {
		mark += "?"
		col, countCol = p.th.Muted, p.th.Muted
	}
	counts := ""
	if g.Ahead > 0 {
		counts += p.ic.Ahead + strconv.Itoa(g.Ahead)
	}
	if g.Behind > 0 {
		counts += p.ic.Behind + strconv.Itoa(g.Behind)
	}
	switch {
	case g.Unpublished > 0 && counts == "":
		// No upstream yet: these commits are on no remote at all.
		counts = p.ic.Ahead + strconv.Itoa(g.Unpublished)
		if !g.Stale {
			countCol = p.th.NeedsInput
		}
	case g.Gone && counts == "":
		counts = "gone"
		countCol = p.th.Muted
	}
	head := p.ic.Branch + " "
	fixed, nameW, countW := textWidth(head)+textWidth(mark), textWidth(name), 0
	if counts != "" {
		countW = 1 + textWidth(counts)
	}
	switch {
	case fixed+nameW+countW <= maxW:
	case fixed+min(nameW, 4)+countW <= maxW:
		name = truncate(name, maxW-fixed-countW, p.ic.Ellipsis)
	case fixed+min(nameW, 3) <= maxW:
		counts = ""
		name = truncate(name, maxW-fixed, p.ic.Ellipsis)
	default:
		return nil
	}
	out := []seg{{text: head + name + mark, fg: col}}
	if counts != "" {
		out = append(out, seg{text: " " + counts, fg: countCol})
	}
	return out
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

// panel is the detail panel for the selected session, at most room lines
// in total: the agents section (agentsPanel) when the session has an agent
// team, then a titled rule and the session's last assistant message
// wrapped to the sidebar width. The agents section leaves the message
// three lines when there is one and the room allows it. Each section is
// left out when fewer than 2 lines remain for it; nil when nothing shows.
func (p painter) panel(v rpc.SessionView, room int) []string {
	limit := panelMaxLines
	if len(v.Agents) > 0 {
		limit = panelAgentsMaxLines
	}
	room = min(room, limit)
	if room < 2 || p.w < 8 {
		return nil
	}
	msgRoom := min(room, panelMaxLines)
	var out []string
	if len(v.Agents) > 0 {
		reserve := 0
		if strings.TrimSpace(v.LastMessage) != "" && room >= 5 {
			reserve = 3
		}
		out = p.agentsPanel(v, room-reserve)
		msgRoom = min(room-len(out), panelMaxLines)
	}
	// v0.9: the session's token usage (2 lines), when it leaves the
	// message its rule and a line, or there is no message.
	hasMsg := strings.TrimSpace(v.LastMessage) != ""
	if u := v.Usage; u != nil && !u.IsZero() && (msgRoom >= 4 || (!hasMsg && msgRoom >= 2)) {
		out = append(out, p.usageLines(*u)...)
		msgRoom -= 2
	}
	if msgRoom < 2 {
		return out
	}
	text := wrap(plainMarkdown(v.LastMessage), p.w-2, msgRoom-1, p.ic.Ellipsis)
	if len(text) == 0 {
		return out
	}
	out = append(out, p.rule(" last message "))
	for _, l := range text {
		out = append(out, p.line(nil, seg{text: " " + l, fg: p.th.Fg}))
	}
	return out
}

// usageLines are the detail panel's token usage: a rule with the total
// and the split ("in 12k · out 3.4k · cache 1.2M/45k": cache reads, then
// cache writes).
func (p painter) usageLines(u rpc.Usage) []string {
	dot := " " + p.ic.Dot + " "
	in, out := usage.Format(u.Input), usage.Format(u.Output)
	cache := usage.Format(u.CacheRead) + "/" + usage.Format(u.CacheWrite)
	split := "in " + in + dot + "out " + out + dot + "cache " + cache
	if textWidth(split) > p.w-2 {
		// Narrower: drop the separators first, keeping the words.
		split = "in " + in + " out " + out + " cache " + cache
	}
	if textWidth(split) > p.w-2 {
		// The default 34-cell sidebar with big numbers: the compact form
		// keeps the cache writes visible instead of cutting them off.
		split = "in " + in + " out " + out + " c " + cache
	}
	return []string{
		p.rule(" tokens " + usage.Format(u.Total()) + " "),
		p.line(nil, seg{text: " " + truncate(split, p.w-2, p.ic.Ellipsis), fg: p.th.Muted}),
	}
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
		rw := runeWidth(r)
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

func segsWidth(segs []seg) int {
	w := 0
	for _, s := range segs {
		w += textWidth(s.text)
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
	if textWidth(s) <= w {
		return s
	}
	ew := textWidth(ell)
	if ew > w {
		ell, ew = "", 0
	}
	var b strings.Builder
	used := 0
	for _, r := range s {
		rw := runeWidth(r)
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
	if textWidth(s) <= w {
		return s
	}
	ew := textWidth(ell)
	if ew > w {
		ell, ew = "", 0
	}
	rs := []rune(s)
	used, i := 0, len(rs)
	for i > 0 {
		rw := runeWidth(rs[i-1])
		if used+rw > w-ew {
			break
		}
		used += rw
		i--
	}
	return ell + string(rs[i:])
}

// mdMarkers are the inline markdown markers plainMarkdown drops.
var mdMarkers = strings.NewReplacer("**", "", "__", "", "`", "")

// plainMarkdown is claude's last message without markdown syntax for the
// detail panel (field demo orch I2: "**검증 근거**" showed its asterisks):
// heading markers, emphasis and code markers go, the words stay.
func plainMarkdown(msg string) string {
	lines := strings.Split(msg, "\n")
	for i, l := range lines {
		t := strings.TrimLeft(l, " ")
		if h := strings.TrimLeft(t, "#"); h != t && (h == "" || h[0] == ' ') {
			l = strings.TrimSpace(h)
		}
		lines[i] = mdMarkers.Replace(l)
	}
	return strings.Join(lines, "\n")
}
