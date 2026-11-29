package sidebar

// This file is the Sessions tab's "Claude BG" section (plan v0.9 Task 3):
// Claude Code's own background sessions (`claude agents --json`, polled
// by the daemon every 30 s), below the session list, folded by default.
// j past the last session enters it; Enter (or Space) on its header
// unfolds it, Enter on a background session attaches it in the slot (an
// adhoc session of kind "bg" running `claude attach <id>`), r asks claude
// again. The section is hidden while it is empty, while claude cannot
// list background sessions, and while the filter is in use.

import (
	"image/color"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// bgSection is the section as rendered: the background sessions, whether
// it is unfolded, and the cursor in it (-1 = elsewhere, 0 = the header,
// i+1 = session i).
type bgSection struct {
	views  []rpc.BGView
	open   bool
	cursor int
}

// bgSection is the section to draw, nil when it is hidden.
func (m *model) bgSection() *bgSection {
	if len(m.snap.BG) == 0 || m.query() != "" {
		return nil
	}
	cur := -1
	if m.bgOn {
		cur = m.bgCursor
	}
	return &bgSection{views: m.snap.BG, open: m.bgOpen, cursor: cur}
}

// fixBG keeps the section cursor valid after a snapshot.
func (m *model) fixBG() {
	if len(m.snap.BG) == 0 {
		m.bgOn, m.bgCursor = false, 0
		return
	}
	if !m.bgOpen {
		m.bgCursor = 0
	}
	m.bgCursor = min(max(m.bgCursor, 0), len(m.snap.BG))
}

// bgSelectedID is the id of the background session under the cursor, ""
// when the cursor is elsewhere or on the header.
func (m *model) bgSelectedID() string {
	if !m.bgOn || m.bgCursor < 1 || m.bgCursor > len(m.snap.BG) {
		return ""
	}
	return m.snap.BG[m.bgCursor-1].ID
}

// followBG keeps the cursor on background session id after a snapshot
// reordered the list (a session started above it, or one ended); when id
// is gone the cursor stays where it was (fixBG clamps it).
func (m *model) followBG(id string) {
	if id == "" {
		return
	}
	for i, v := range m.snap.BG {
		if v.ID == id {
			m.bgCursor = i + 1
			return
		}
	}
}

// stepIntoBG moves the cursor from the last visible session (or an empty
// list) into the section's header; false when there is nothing to enter.
func (m *model) stepIntoBG() bool {
	if m.bgSection() == nil {
		return false
	}
	order, _ := m.visible()
	if len(order) > 0 && m.cursor != order[len(order)-1] {
		return false
	}
	m.bgOn, m.bgCursor = true, 0
	return true
}

// bgStep moves within the section; up from its header goes back to the
// session list.
func (m *model) bgStep(delta int) {
	last := 0
	if m.bgOpen {
		last = len(m.snap.BG)
	}
	next := m.bgCursor + delta
	switch {
	case next < 0:
		m.bgOn = false
		if order, _ := m.visible(); len(order) > 0 {
			m.move(order[len(order)-1])
		}
	default:
		m.bgCursor = min(next, last)
	}
}

// bgKey handles a key while the cursor is in the section. ok is false for
// the keys the Sessions tab handles as usual (tab, filter, focus, help,
// new); session actions do nothing here.
func (m *model) bgKey(k tea.KeyPressMsg) (tea.Cmd, bool) {
	switch keyName(k) {
	case "j", "down":
		m.bgStep(1)
	case "k", "up":
		m.bgStep(-1)
	case "home":
		m.bgOn = false
		return nil, false
	case "enter":
		if m.bgCursor == 0 {
			m.bgOpen = !m.bgOpen
			m.fixBG()
			return nil, true
		}
		return m.attachBG(m.snap.BG[m.bgCursor-1]), true
	case " ", "space":
		m.bgOpen = !m.bgOpen
		m.fixBG()
	case "left", "h":
		m.bgOpen = false
		m.fixBG()
	case "right", "l":
		m.bgOpen = true
	case "r": // also ㄱ
		return tea.Batch(m.call(rpc.MethodBGList, rpc.BGListParams{Refresh: true}),
			m.setFlash("asking claude"+m.icons.Ellipsis)), true
	case "tab", "shift+tab", "/", "esc", "q", "?", "n", "N", "o", "G", "end":
		if keyName(k) == "/" || keyName(k) == "G" || keyName(k) == "end" {
			m.bgOn = false
		}
		return nil, false
	}
	return nil, true
}

// attachBG attaches background session v in the slot.
func (m *model) attachBG(v rpc.BGView) tea.Cmd {
	if !v.Attachable {
		return m.setFlash("! claude reported no usable id for " + cleanLine(v.Name))
	}
	return m.call(rpc.MethodBGAttach, rpc.BGAttachParams{ID: v.ID})
}

// clickBG handles a click on section line i (0 = header): the header
// folds or unfolds; a session is selected, and attached on a double click.
func (m *model) clickBG(i int) tea.Cmd {
	if i == 0 {
		m.bgOn, m.bgCursor = true, 0
		m.bgOpen = !m.bgOpen
		m.fixBG()
		return nil
	}
	if i > len(m.snap.BG) {
		return nil
	}
	key := "b:" + m.snap.BG[i-1].ID
	t := now()
	double := m.clickID == key && t.Sub(m.clickAt) <= doubleClick
	m.bgOn, m.bgCursor = true, i
	if double {
		m.clickID, m.clickAt = "", time.Time{}
		return m.attachBG(m.snap.BG[i-1])
	}
	m.clickID, m.clickAt = key, t
	return nil
}

// --- rendering ---

// bgIcon is a background session's state mark and colour.
func (p painter) bgIcon(v rpc.BGView) (string, color.Color) {
	mark := "●"
	if p.ic.ASCII {
		mark = "o"
	}
	state := strings.ToLower(v.State)
	switch {
	case strings.Contains(state, "work") || strings.EqualFold(v.Status, "busy"):
		return mark, p.th.Working
	case strings.Contains(state, "wait") || v.WaitingFor != "":
		return mark, p.th.NeedsInput
	case strings.Contains(state, "fail") || strings.Contains(state, "error"):
		return mark, p.th.Error
	}
	return mark, p.th.Idle
}

// bgState is the state words of a background session.
func bgState(v rpc.BGView) string {
	st := cleanLine(v.State)
	if st == "" {
		st = cleanLine(v.Status)
	}
	if w := cleanLine(v.WaitingFor); w != "" {
		st += ": " + w
	}
	return st
}

// bgLines draws the section: the header and, unfolded, each background
// session (name and state; its folder below in the full layout). at maps
// every line to its section index (0 = header, i+1 = session i).
func (p painter) bgLines(s rpc.Snapshot, sec *bgSection) (lines []string, at []int) {
	g := p.flowGlyphs()
	barCol := p.th.Accent
	if s.Focus == rpc.FocusSlot {
		barCol = p.th.Muted
	}
	sel := func(i int) (color.Color, string) {
		if sec.cursor == i {
			return p.th.SelBg, p.ic.Bar
		}
		return nil, " "
	}
	mark := g.folded
	if sec.open {
		mark = g.unfolded
	}
	bg, bar := sel(0)
	lines = append(lines, p.line(bg, seg{text: bar, fg: barCol}, seg{text: " " + mark + " ", fg: p.th.Muted},
		seg{text: "Claude BG", fg: p.th.Fg, bold: sec.cursor == 0}, seg{text: " " + strconv.Itoa(len(sec.views)), fg: p.th.Muted}))
	at = append(at, 0)
	if !sec.open {
		return lines, at
	}
	for i, v := range sec.views {
		bg, bar := sel(i + 1)
		icon, iconCol := p.bgIcon(v)
		lead := []seg{{text: bar, fg: barCol}, {text: "   "}, {text: icon, fg: iconCol}, {text: " "}}
		state := bgState(v)
		flex := p.w - segsWidth(lead) - 1
		if state != "" && flex-1-textWidth(state) >= 6 {
			flex -= 1 + textWidth(state)
		} else {
			state = ""
		}
		name := truncate(displayName(v.Name), max(flex, 0), p.ic.Ellipsis)
		if name == "" {
			name = truncate("bg "+cleanLine(v.ID), max(flex, 0), p.ic.Ellipsis)
		}
		first := append(lead, seg{text: name, fg: p.th.Fg})
		if state != "" {
			gap := max(flex-textWidth(name), 0) + 1
			first = append(first, seg{text: strings.Repeat(" ", gap)}, seg{text: state, fg: iconCol})
		}
		lines = append(lines, p.line(bg, first...))
		at = append(at, i+1)
		if p.compact {
			continue
		}
		second := []seg{{text: bar, fg: barCol}, {text: "     "}}
		room := max(p.w-7, 1)
		prefix := ""
		if v.Attached != "" {
			prefix = "attached " + p.ic.Dot + " "
		}
		// The folder keeps its tail (the part that tells folders apart),
		// as in the session rows.
		where := prefix + truncateLeft(shortPath(cleanLine(v.Cwd)), max(room-textWidth(prefix), 1), p.ic.Ellipsis)
		second = append(second, seg{text: truncate(where, room, p.ic.Ellipsis), fg: p.th.Muted})
		lines = append(lines, p.line(bg, second...))
		at = append(at, i+1)
	}
	return lines, at
}

// bgPanel is the detail panel of the selected background session (nil
// for the header).
func (p painter) bgPanel(sec *bgSection, room int) []string {
	room = min(room, panelMaxLines)
	if sec.cursor < 1 || sec.cursor > len(sec.views) || room < 2 || p.w < 8 {
		return nil
	}
	v := sec.views[sec.cursor-1]
	text := func(t string, col color.Color) string {
		return p.line(nil, seg{text: " " + truncate(t, p.w-2, p.ic.Ellipsis), fg: col})
	}
	out := []string{p.rule(" claude bg ")}
	out = append(out, text(displayName(v.Name), p.th.Fg))
	if st := bgState(v); st != "" {
		_, col := p.bgIcon(v)
		out = append(out, text(st, col))
	}
	if v.Cwd != "" {
		out = append(out, text(truncateLeft(shortPath(cleanLine(v.Cwd)), p.w-2, p.ic.Ellipsis), p.th.Muted))
	}
	info := "id " + cleanLine(v.ID)
	if !v.StartedAt.IsZero() {
		info += " " + p.ic.Dot + " " + elapsed(v.StartedAt)
	}
	out = append(out, text(info, p.th.Muted))
	switch {
	case !v.Attachable:
		out = append(out, text("no usable id: cannot attach", p.th.Error))
	case v.Attached != "":
		out = append(out, text("enter shows its attached session", p.th.Accent))
	default:
		out = append(out, text("enter attaches it in the slot", p.th.Accent))
	}
	return out[:min(len(out), room)]
}

// bgHints are the footer hints while the cursor is in the section.
func bgHints(sec *bgSection) []hint {
	if sec.cursor == 0 {
		fold := "unfold"
		if sec.open {
			fold = "fold"
		}
		return []hint{{"enter", fold}, {"r", "refresh"}, {"k", "sessions"}, {"?", "keys"}, {"q", "back"}}
	}
	return []hint{{"enter", "attach"}, {"space", "fold"}, {"r", "refresh"}, {"?", "keys"}, {"q", "back"}}
}
