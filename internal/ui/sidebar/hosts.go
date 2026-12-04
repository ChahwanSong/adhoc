package sidebar

// This file is the sidebar's Hosts tab (spec §6.12, v0.7): the inventory
// grouped by hosts.toml group with a reachability dot per host (green up,
// red down, grey unknown or behind a proxy), its connect latency, a type
// icon (▣ linux, ⇄ switch), a marker for risk = "critical" and the state
// of its SSH window. Enter opens the host's SSH window (or folds a group),
// 'x' runs a quick command on the host or group in a popup (`adhoc
// exec-popup`), '/' filters, Tab returns to the sessions.

import (
	"fmt"
	"image/color"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/tmux"
	"github.com/ChahwanSong/adhoc/internal/ui/fuzzy"
)

// hostGlyphs are the Hosts tab marks in the unicode and ascii icon sets.
type hostGlyphs struct {
	dot, linux, sw, critical, open, idle, folded, unfolded string
}

func (p painter) hostGlyphs() hostGlyphs {
	if p.ic.ASCII {
		return hostGlyphs{dot: "*", linux: "L", sw: "S", critical: "!", open: ">", idle: "-", folded: "+", unfolded: "-"}
	}
	return hostGlyphs{dot: "●", linux: "▣", sw: "⇄", critical: "!", open: "▸", idle: "◦", folded: "▸", unfolded: "▾"}
}

// hostRow is one line of the Hosts list: a group header (host -1) or a
// host (an index into Snapshot.Hosts) with its name match positions.
type hostRow struct {
	group string
	host  int
	match []int
}

func (r hostRow) key(s rpc.Snapshot) string {
	if r.host < 0 {
		return "g:" + r.group
	}
	return "h:" + s.Hosts[r.host].Name
}

// hostRowsOf lists the visible rows: each group's header followed by its
// hosts (none while the group is folded), in snapshot order (group, then
// name). With a query only matching hosts show, folded groups included,
// and only groups with a match get a header.
func hostRowsOf(s rpc.Snapshot, q string, folded map[string]bool) []hostRow {
	rows := make([]hostRow, 0, len(s.Hosts)+8)
	last := "\x00"
	for i, v := range s.Hosts {
		var pos []int
		if q != "" {
			var ok bool
			if pos, ok = matchHost(q, v); !ok {
				continue
			}
		}
		if v.Group != last {
			rows = append(rows, hostRow{group: v.Group, host: -1})
			last = v.Group
		}
		if q == "" && folded[v.Group] {
			continue
		}
		rows = append(rows, hostRow{group: v.Group, host: i, match: pos})
	}
	return rows
}

// matchHost matches the filter term by term like matchSession: each term
// must match the host name (highlighted) or else its group, address,
// type, vendor, tags or notes.
func matchHost(q string, v rpc.HostView) ([]int, bool) {
	name := fuzzy.NFC(cleanLine(v.Name))
	others := []string{v.Group, v.Address, v.Type, v.Vendor, v.Risk, strings.Join(v.Tags, " "), cleanLine(v.Notes)}
	var namePos []int
	for _, term := range strings.Fields(q) {
		if _, pos, ok := fuzzy.Match(term, name); ok {
			namePos = append(namePos, pos...)
			continue
		}
		if !slices.ContainsFunc(others, func(o string) bool {
			_, _, ok := fuzzy.Match(term, o)
			return o != "" && ok
		}) {
			return nil, false
		}
	}
	slices.Sort(namePos)
	return slices.Compact(namePos), true
}

// groupStats counts a group's hosts and those that answered the probe.
func groupStats(s rpc.Snapshot, group string) (up, total int) {
	for _, v := range s.Hosts {
		if v.Group == group {
			total++
			if v.Reach != nil && v.Reach.OK {
				up++
			}
		}
	}
	return up, total
}

func groupDescription(s rpc.Snapshot, group string) string {
	for _, g := range s.HostGroups {
		if g.Name == group {
			return g.Description
		}
	}
	return ""
}

// --- model ---

// hostRows is the current visible rows.
func (m *model) hostRows() []hostRow { return hostRowsOf(m.snap, m.query(), m.folded) }

// hostIndex is the cursor's row in rows (0 when its row is gone).
func (m *model) hostIndex(rows []hostRow) int {
	for i, r := range rows {
		if r.key(m.snap) == m.hostCursor {
			return i
		}
	}
	return 0
}

// selectedHost is the row under the cursor.
func (m *model) selectedHost() (hostRow, bool) {
	rows := m.hostRows()
	if len(rows) == 0 {
		return hostRow{}, false
	}
	return rows[m.hostIndex(rows)], true
}

func (m *model) hostMove(rows []hostRow, i int) {
	if len(rows) == 0 {
		m.hostCursor = ""
		return
	}
	m.hostCursor = rows[min(max(i, 0), len(rows)-1)].key(m.snap)
}

func (m *model) hostStep(delta int) {
	rows := m.hostRows()
	m.hostMove(rows, m.hostIndex(rows)+delta)
}

func (m *model) hostStepTo(end bool) {
	rows := m.hostRows()
	if end {
		m.hostMove(rows, len(rows)-1)
	} else {
		m.hostMove(rows, 0)
	}
}

// firstHostRow puts the cursor on the first host (not its group header),
// for a new filter query.
func (m *model) firstHostRow() {
	rows := m.hostRows()
	for i, r := range rows {
		if r.host >= 0 {
			m.hostMove(rows, i)
			return
		}
	}
	m.hostMove(rows, 0)
}

// setTab switches the sidebar tab; the filter belongs to the tab it was
// typed in, so it is cleared.
func (m *model) setTab(tab string) {
	if tab != rpc.TabHosts && tab != rpc.TabFlows && tab != rpc.TabReports {
		tab = rpc.TabSessions
	}
	if tab == m.tab {
		return
	}
	m.clearFilter()
	m.tab = tab
	switch tab {
	case rpc.TabHosts:
		rows := m.hostRows()
		m.hostMove(rows, m.hostIndex(rows))
	case rpc.TabFlows:
		rows := m.flowRows()
		m.flowMove(rows, m.flowIndex(rows))
	case rpc.TabReports:
		rows := m.reportRows()
		m.reportMove(rows, m.reportIndex(rows))
	}
}

// cycleTab is Tab (dir 1) and Shift+Tab (-1): the next tab of the tab
// line.
func (m *model) cycleTab(dir int) { m.setTab(nextTab(m.snap, m.tab, dir)) }

// visibleTabs are the tabs of the tab line: Sessions and Flows always
// (Flows has no global key, so the tab line is how Tab reaches it even
// before the first flow), Hosts when the inventory has hosts and Reports
// when there are reports (each also while it is the active tab).
func visibleTabs(s rpc.Snapshot, active string) []string {
	tabs := []string{rpc.TabSessions}
	if len(s.Hosts) > 0 || active == rpc.TabHosts {
		tabs = append(tabs, rpc.TabHosts)
	}
	tabs = append(tabs, rpc.TabFlows)
	if len(s.Reports) > 0 || active == rpc.TabReports {
		tabs = append(tabs, rpc.TabReports)
	}
	return tabs
}

// nextTab is the tab dir steps from cur in the tab line. While Hosts,
// Flows and Reports are all empty, Tab also visits the (undrawn) Hosts
// and Reports tabs, which say how to fill them.
func nextTab(s rpc.Snapshot, cur string, dir int) string {
	tabs := visibleTabs(s, cur)
	if len(s.Hosts) == 0 && len(s.Flows) == 0 && len(s.Reports) == 0 {
		tabs = []string{rpc.TabSessions, rpc.TabHosts, rpc.TabFlows, rpc.TabReports}
	}
	i := max(slices.Index(tabs, cur), 0)
	n := len(tabs)
	return tabs[((i+dir)%n+n)%n]
}

// tabName is a tab's footer hint label.
func tabName(tab string) string {
	switch tab {
	case rpc.TabHosts:
		return "hosts"
	case rpc.TabFlows:
		return "flows"
	case rpc.TabReports:
		return "reports"
	}
	return "sessions"
}

// fold folds (on true) or unfolds a group, leaving the cursor on its
// header when one of its hosts was selected.
func (m *model) fold(group string, on bool) {
	if m.folded == nil {
		m.folded = map[string]bool{}
	}
	if on {
		m.folded[group] = true
		if strings.HasPrefix(m.hostCursor, "h:") {
			if r, ok := m.selectedHost(); ok && r.group == group {
				m.hostCursor = "g:" + group
			}
		}
	} else {
		delete(m.folded, group)
	}
}

// hostKey handles a key in the Hosts tab (the filter input aside).
func (m *model) hostKey(k tea.KeyPressMsg) tea.Cmd {
	switch keyName(k) {
	case "j", "down":
		m.hostStep(1)
	case "k", "up":
		m.hostStep(-1)
	case "home":
		m.hostStepTo(false)
	case "G", "end":
		m.hostStepTo(true)
	case "tab":
		m.cycleTab(1)
	case "shift+tab":
		m.cycleTab(-1)
	case "/":
		m.editing = true
		m.filter.CursorEnd()
		return m.filter.Focus()
	case "esc":
		if m.query() != "" {
			m.clearFilter()
			return nil
		}
		return m.call(rpc.MethodUIFocus, rpc.FocusParams{Target: rpc.FocusSlot})
	case "q":
		return m.call(rpc.MethodUIFocus, rpc.FocusParams{Target: rpc.FocusSlot})
	case "?":
		return m.pop.open(popupHelp())
	case "n":
		return m.pop.open(popupNew())
	case "N":
		return m.pop.open(popupFlowNew())
	case "r":
		return tea.Batch(m.call(rpc.MethodHostsRefresh, nil), m.setFlash("probing…"))
	case "enter":
		r, ok := m.selectedHost()
		switch {
		case !ok:
		case r.host < 0:
			m.fold(r.group, !m.folded[r.group])
		default:
			return m.call(rpc.MethodSSHOpen, rpc.SSHParams{Host: m.snap.Hosts[r.host].Name})
		}
	case " ", "space":
		if r, ok := m.selectedHost(); ok {
			m.fold(r.group, !m.folded[r.group])
		}
	case "left", "h":
		if r, ok := m.selectedHost(); ok && m.query() == "" {
			m.fold(r.group, true)
		}
	case "right", "l":
		if r, ok := m.selectedHost(); ok {
			m.fold(r.group, false)
		}
	case "x":
		if r, ok := m.selectedHost(); ok {
			return m.pop.open(popupExec(m.snap, r, m.hostRows(), m.query() != ""))
		}
	case "c":
		if r, ok := m.selectedHost(); ok && r.host >= 0 && m.snap.Hosts[r.host].SSH != "" {
			v := m.snap.Hosts[r.host]
			if v.SSH == rpc.SSHConnected || v.SSH == rpc.SSHConnecting {
				// A live shell (an editor, a job, a half-typed switch
				// config) is lost on close: ask first.
				return m.pop.open(popupCloseSSH(v.Name))
			}
			return m.call(rpc.MethodSSHClose, rpc.SSHParams{Host: v.Name})
		}
	}
	return nil
}

// popupCloseSSH asks before closing a connected SSH window (No is the
// default), then closes it with `adhoc ssh --close`.
func popupCloseSSH(host string) popupSpec {
	return popupSpec{title: " close ssh window ", width: 60, height: 9, steps: [][]string{
		{"form", "confirm", "Close the SSH window to " + host + "? Its remote shell gets SIGHUP."},
		{"ssh", "--close", host},
	}}
}

// popupExec opens the quick-exec popup on a host or a whole group. A
// group with a filter active runs on the group's visible hosts only; the
// open-windows group (not a hosts.toml group) on its hosts, folded or
// not. The popup's heading names what the title names.
func popupExec(s rpc.Snapshot, r hostRow, rows []hostRow, filtered bool) popupSpec {
	args := []string{"exec-popup", "-g", r.group}
	name := "group " + r.group
	if r.host < 0 && (filtered || r.group == rpc.GroupOpenWindows) {
		var names []string
		if filtered {
			for _, x := range rows {
				if x.host >= 0 && x.group == r.group {
					names = append(names, s.Hosts[x.host].Name)
				}
			}
		} else {
			for _, v := range s.Hosts {
				if v.Group == r.group {
					names = append(names, v.Name)
				}
			}
		}
		if len(names) > 0 {
			name = r.group
			if filtered {
				name = fmt.Sprintf("%s (%d shown)", r.group, len(names))
			}
			args = []string{"exec-popup", "-title", name, "-H", strings.Join(names, ",")}
		}
	}
	if r.host >= 0 {
		args = []string{"exec-popup", "-H", s.Hosts[r.host].Name}
		name = s.Hosts[r.host].Name
	}
	return popupSpec{
		title:  tmux.FormatLiteral(" exec " + truncate(cleanLine(name), 40, "…") + " "),
		width:  90,
		height: 80,
		pct:    true,
		steps:  [][]string{args},
	}
}

// clickHost handles a click on Hosts row i: select it, and act on it like
// Enter when it was already clicked within doubleClick.
func (m *model) clickHost(i int) tea.Cmd {
	rows := m.hostRows()
	if i < 0 || i >= len(rows) {
		return nil
	}
	key := rows[i].key(m.snap)
	t := now()
	double := m.clickID == key && t.Sub(m.clickAt) <= doubleClick
	m.hostMove(rows, i)
	if double {
		m.clickID, m.clickAt = "", time.Time{}
		return m.hostKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	}
	m.clickID, m.clickAt = key, t
	return nil
}

// --- rendering ---

// tabLine draws " Sessions 3   Hosts 4/6" with the active tab
// highlighted, and returns the click regions of both labels.
func (p painter) tabLine(s rpc.Snapshot, tab string) (string, []hit) {
	up, total := 0, 0
	for _, v := range s.Hosts {
		if v.Group == rpc.GroupOpenWindows {
			continue // a window's host outside the inventory (never probed)
		}
		total++
		if v.Reach != nil && v.Reach.OK {
			up++
		}
	}
	type part struct {
		tab, label, short, tiny, count string // count "": none drawn
		shortCount                     string // with the short labels, if not count
		alert                          bool   // the count in the needs-input colour
	}
	hostsCount := fmt.Sprintf("%d/%d", up, total)
	hostsShort := hostsCount
	if n := openSSH(s); n > 0 {
		hostsCount += fmt.Sprintf(" %s %d ssh", p.ic.Dot, n)
	}
	var parts []part
	for _, t := range visibleTabs(s, tab) {
		switch t {
		case rpc.TabSessions:
			parts = append(parts, part{tab: t, label: "Sessions", short: "Sess", tiny: "Ses", count: strconv.Itoa(len(s.Sessions))})
		case rpc.TabHosts:
			parts = append(parts, part{tab: t, label: "Hosts", short: "Hosts", tiny: "Hst", count: hostsCount, shortCount: hostsShort})
		case rpc.TabFlows:
			// Flows: how many there are, "!" when one waits for approval.
			// It is drawn even with no flows (so Tab and a click reach its
			// empty state), but then without a "0" that would only crowd
			// out the counts that say something.
			pt := part{tab: t, label: "Flows", short: "Flows", tiny: "Flw"}
			if len(s.Flows) > 0 {
				pt.count = strconv.Itoa(len(s.Flows))
			}
			if flowAlerts(s) > 0 {
				pt.count += "!"
				pt.alert = true
			}
			parts = append(parts, pt)
		case rpc.TabReports:
			parts = append(parts, part{tab: t, label: "Reports", short: "Rpts", tiny: "Rpt", count: reportsCount(s)})
		}
	}
	// Narrow sidebars first use the short labels and tighter gaps, then
	// keep only the active tab's count (and an alert such as Flows' "!"),
	// then drop the counts: the counts matter more than the long labels.
	// The three-letter labels keep all four tabs on the 20-cell minimum.
	const (
		countsAll = iota
		countsActive
		countsNone
	)
	const (
		labelLong = iota
		labelShort
		labelTiny
	)
	showCount := func(mode int, pt part) bool {
		return pt.count != "" && (mode == countsAll || mode == countsActive && (pt.tab == tab || pt.alert))
	}
	countOf := func(pt part, size int) string {
		if size != labelLong && pt.shortCount != "" {
			return pt.shortCount // Hosts' "· 2 ssh" goes first
		}
		return pt.count
	}
	labelOf := func(pt part, size int) string {
		switch size {
		case labelShort:
			return pt.short
		case labelTiny:
			return pt.tiny
		}
		return pt.label
	}
	width := func(mode, size, gap int) int {
		w := 1 + gap*(len(parts)-1)
		for _, pt := range parts {
			w += textWidth(labelOf(pt, size))
			if showCount(mode, pt) {
				w += 1 + textWidth(countOf(pt, size))
			}
		}
		return w
	}
	type layout struct{ mode, size, gap int }
	pick := layout{countsNone, labelTiny, 1}
	for _, l := range []layout{
		{countsAll, labelLong, 3}, {countsAll, labelShort, 2}, {countsAll, labelShort, 1},
		{countsActive, labelLong, 2}, {countsActive, labelShort, 2}, {countsActive, labelShort, 1},
		{countsActive, labelTiny, 1}, {countsNone, labelLong, 2}, {countsNone, labelShort, 1},
	} {
		if width(l.mode, l.size, l.gap) <= p.w {
			pick = l
			break
		}
	}
	gap := pick.gap
	segs := []seg{{text: " "}}
	var hits []hit
	x := 1
	for i, pt := range parts {
		if i > 0 {
			segs = append(segs, seg{text: strings.Repeat(" ", gap)})
			x += gap
		}
		active := pt.tab == tab
		col := p.th.Muted
		if active {
			col = p.th.Accent
		}
		label := labelOf(pt, pick.size)
		w := textWidth(label)
		segs = append(segs, seg{text: label, fg: col, bold: active, ul: active})
		if showCount(pick.mode, pt) {
			countCol := p.th.Muted
			if pt.alert {
				countCol = p.pulse()
			}
			count := countOf(pt, pick.size)
			segs = append(segs, seg{text: " " + count, fg: countCol})
			w += 1 + textWidth(count)
		}
		hits = append(hits, hit{x0: x, x1: x + w, session: -1, tab: pt.tab})
		x += w
	}
	return p.line(nil, segs...), hits
}

// openSSH counts the hosts with an SSH window.
func openSSH(s rpc.Snapshot) int {
	n := 0
	for _, v := range s.Hosts {
		if v.SSH != "" {
			n++
		}
	}
	return n
}

// reachDot is a host's reachability dot and its colour: up (Done green),
// down (Error red), unknown (Muted: not probed yet, or behind a proxy).
func (p painter) reachDot(v rpc.HostView) (string, color.Color) {
	g := p.hostGlyphs()
	switch {
	case v.Reach == nil || v.Reach.Skipped:
		return g.dot, p.th.Muted
	case v.Reach.OK:
		return g.dot, p.th.Done
	}
	return g.dot, p.th.Error
}

// reachText is the short right-hand column: "12ms", "timeout", "proxy".
func reachText(v rpc.HostView) string {
	switch {
	case v.Reach == nil:
		return ""
	case v.Reach.Skipped:
		return "proxy"
	case v.Reach.OK:
		return fmtLatency(v.Reach.Latency)
	case v.Reach.Err != "":
		return truncate(cleanLine(v.Reach.Err), 9, "…")
	}
	return "down"
}

// fmtLatency formats a connect time: "<1ms", "12ms", "1.2s".
func fmtLatency(d time.Duration) string {
	switch {
	case d < time.Millisecond:
		return "<1ms"
	case d < time.Second:
		return strconv.Itoa(int(d/time.Millisecond)) + "ms"
	}
	return fmt.Sprintf("%.1fs", d.Seconds())
}

// hostLine draws one host row:
//
//	▌ ● ▣ gpu1 ! ▸        12ms
//
// The dot is the reachability, the icon the type, "!" a critical host,
// "▸" a connected SSH window ("◦" one waiting to reconnect).
func (p painter) hostLine(s rpc.Snapshot, v rpc.HostView, selected bool, match []int) string {
	g := p.hostGlyphs()
	var bg color.Color
	bar := " "
	if selected {
		bg, bar = p.th.SelBg, p.ic.Bar
	}
	barCol := p.th.Accent
	if s.Focus == rpc.FocusSlot {
		barCol = p.th.Muted
	}
	dot, dotCol := p.reachDot(v)
	icon, iconCol := g.linux, p.th.Muted
	if v.Type == "switch" {
		icon, iconCol = g.sw, p.th.Accent
	}
	shown := s.ShownSSH != "" && s.ShownSSH == v.Name
	right := reachText(v)
	// fixed: bar, space, dot, space, icon, space ... trailing pad
	flex := p.w - 5 - textWidth(dot) - textWidth(icon)
	if right != "" {
		if flex-1-textWidth(right) < 4 {
			right = ""
		} else {
			flex -= 1 + textWidth(right)
		}
	}
	var chips []seg
	addChip := func(text string, col color.Color) {
		if flex-1-textWidth(text) < 4 {
			return
		}
		flex -= 1 + textWidth(text)
		chips = append(chips, seg{text: " "}, seg{text: text, fg: col, bold: true})
	}
	if v.Risk == "critical" {
		addChip(g.critical, p.th.Error)
	}
	if w, ok := hostWindow(s, v.Name); ok {
		addChip(p.windowChip(w))
	}
	switch v.SSH {
	case rpc.SSHConnected:
		addChip(g.open, p.th.Done)
	case rpc.SSHConnecting:
		addChip(g.open, p.th.Muted)
	case rpc.SSHDisconnected:
		addChip(g.idle, p.th.NeedsInput)
	}
	full := fuzzy.NFC(cleanLine(v.Name))
	name := truncate(full, max(flex, 0), p.ic.Ellipsis)
	keep := utf8.RuneCountInString(name)
	if name != full {
		keep -= utf8.RuneCountInString(p.ic.Ellipsis)
	}
	nameCol := p.th.Fg
	if v.Reach != nil && !v.Reach.OK && !v.Reach.Skipped {
		nameCol = p.th.Muted
	}
	segs := []seg{{text: bar, fg: barCol}, {text: " "}, {text: dot, fg: dotCol}, {text: " "}, {text: icon, fg: iconCol}, {text: " "}}
	segs = append(segs, highlight(name, match, keep, seg{fg: nameCol, bold: shown}, p.th.Accent)...)
	segs = append(segs, chips...)
	if right != "" {
		gap := max(flex-textWidth(name), 0) + 1
		rc := p.th.Muted
		if v.Reach != nil && !v.Reach.OK && !v.Reach.Skipped {
			rc = p.th.Error
		}
		segs = append(segs, seg{text: strings.Repeat(" ", gap)}, seg{text: right, fg: rc})
	}
	return p.line(bg, segs...)
}

// groupLine draws a group header: "▾ gpu 2/3 ──────".
func (p painter) groupLine(s rpc.Snapshot, group string, folded, selected bool) string {
	g := p.hostGlyphs()
	var bg color.Color
	bar := " "
	if selected {
		bg, bar = p.th.SelBg, p.ic.Bar
	}
	barCol := p.th.Accent
	if s.Focus == rpc.FocusSlot {
		barCol = p.th.Muted
	}
	mark := g.unfolded
	if folded {
		mark = g.folded
	}
	up, total := groupStats(s, group)
	countCol := p.th.Done
	if up < total {
		countCol = p.th.NeedsInput
	}
	if up == 0 {
		countCol = p.th.Muted
	}
	segs := []seg{{text: bar, fg: barCol}, {text: mark + " ", fg: p.th.Muted},
		{text: truncate(cleanLine(group), max(p.w-12, 4), p.ic.Ellipsis), fg: p.th.Accent, bold: true},
		{text: fmt.Sprintf(" %d/%d", up, total), fg: countCol}}
	if rest := p.w - segsWidth(segs) - 1; rest > 1 {
		segs = append(segs, seg{text: " " + strings.Repeat(p.ic.Border.Top, rest), fg: p.th.Muted})
	}
	return p.line(bg, segs...)
}

// hostPanel is the detail panel of the selected row, at most room lines:
// for a host its address, reachability, tags, notes and SSH window; for a
// group its description and counts.
func (p painter) hostPanel(s rpc.Snapshot, r hostRow, room int) []string {
	room = min(room, panelMaxLines)
	if room < 2 || p.w < 8 {
		return nil
	}
	text := func(t string, col color.Color) string {
		return p.line(nil, seg{text: " " + truncate(t, p.w-2, p.ic.Ellipsis), fg: col})
	}
	var out []string
	if r.host < 0 {
		up, total := groupStats(s, r.group)
		out = append(out, p.rule(" "+truncate(cleanLine(r.group), max(p.w-6, 1), p.ic.Ellipsis)+" "))
		if d := cleanLine(groupDescription(s, r.group)); d != "" {
			for _, l := range wrap(d, p.w-2, 2, p.ic.Ellipsis) {
				out = append(out, text(l, p.th.Fg))
			}
		}
		count := fmt.Sprintf("%d hosts %s %d up", total, p.ic.Dot, up)
		if total == 1 {
			count = fmt.Sprintf("1 host %s %d up", p.ic.Dot, up)
		}
		out = append(out, text(count, p.th.Muted))
		return out[:min(len(out), room)]
	}
	v := s.Hosts[r.host]
	out = append(out, p.rule(" "+truncate(cleanLine(v.Name), max(p.w-6, 1), p.ic.Ellipsis)+" "))
	addr := cleanLine(v.Address)
	if v.User != "" {
		addr = cleanLine(v.User) + "@" + addr
	}
	if v.Port != 0 && v.Port != 22 {
		addr += ":" + strconv.Itoa(v.Port)
	}
	kind := v.Type
	if v.Vendor != "" {
		kind += " " + v.Vendor
	}
	out = append(out, text(addr, p.th.Fg))
	if v.Risk == "critical" {
		out = append(out, p.line(nil, seg{text: " " + truncate(cleanLine(kind), max(p.w-12, 1), p.ic.Ellipsis), fg: p.th.Muted},
			seg{text: " " + p.ic.Dot + " ", fg: p.th.Muted}, seg{text: "critical", fg: p.th.Error, bold: true}))
	} else {
		out = append(out, text(cleanLine(kind), p.th.Muted))
	}
	var reach string
	col := p.th.Muted
	switch {
	case v.Group == rpc.GroupOpenWindows:
		reach = "not in the inventory (hosts.toml / ssh config): not probed"
	case v.Reach == nil:
		reach = "not probed yet"
	case v.Reach.Skipped:
		reach = "via " + cleanLine(v.Proxy) + " (not probed)"
	case v.Reach.OK:
		reach, col = "up "+fmtLatency(v.Reach.Latency), p.th.Done
	default:
		reach, col = "down: "+reachPhrase(v.Reach.Err), p.th.Error
	}
	if v.Reach != nil && !v.Reach.At.IsZero() {
		reach += " " + p.ic.Dot + " " + elapsed(v.Reach.At)
	}
	out = append(out, text(reach, col))
	if v.SSH != "" {
		out = append(out, text("ssh window: "+v.SSH, p.th.Accent))
	}
	for _, w := range hostWindows(s, v.Name) {
		_, col := p.windowChip(w)
		out = append(out, text(p.hostWindowNote(w), col))
	}
	if len(v.Tags) > 0 {
		out = append(out, text("tags: "+cleanLine(strings.Join(v.Tags, ", ")), p.th.Muted))
	}
	if n := cleanLine(v.Notes); n != "" {
		// Notes get every line the panel has left.
		for _, l := range wrap(n, p.w-2, max(room-len(out), 1), p.ic.Ellipsis) {
			out = append(out, text(l, p.th.Muted))
		}
	}
	return out[:min(len(out), room)]
}

// reachPhrase words a probe error class for the detail panel.
func reachPhrase(class string) string {
	switch class {
	case "dns":
		return "DNS lookup failed"
	case "refused":
		return "connection refused (nothing on the ssh port)"
	case "timeout":
		return "no answer (timeout)"
	case "unreachable":
		return "network unreachable"
	}
	return cleanLine(class)
}

// hostsEmpty is the list when the inventory has no hosts: it names the
// files the daemon reads (overrides and isolation included).
func (p painter) hostsEmpty(s rpc.Snapshot, budget int) []string {
	sources := s.HostsSources
	if len(sources) == 0 {
		sources = []string{"~/.ssh/config", "~/.config/adhoc/hosts.toml"}
	}
	out := []string{
		p.line(nil),
		p.center(seg{text: "no hosts", fg: p.th.Muted}),
	}
	for i, f := range sources {
		pre := "add them to "
		if i > 0 {
			pre = "or "
		}
		out = append(out, p.center(seg{text: truncate(pre+cleanLine(f), max(p.w-2, 4), p.ic.Ellipsis), fg: p.th.Muted}))
	}
	if budget > 0 && len(out) > budget {
		out = out[len(out)-budget:]
	}
	return out
}

// hostsErrText puts the cause of an inventory error first: a leading
// file path ("/home/u/.config/adhoc/hosts.toml: host ...") is cut to its
// base name, so a narrow sidebar shows what is wrong.
func hostsErrText(msg string) string {
	msg = cleanLine(msg)
	if strings.HasPrefix(msg, "/") {
		if i := strings.Index(msg, ": "); i > 0 {
			msg = path.Base(msg[:i]) + msg[i:]
		}
	}
	return msg
}

// hostsFooter is the key hints of the Hosts tab.
func (p painter) hostsFooter(s rpc.Snapshot, flash string, editing bool, r hostRow, haveRow bool) []string {
	next := tabName(nextTab(s, rpc.TabHosts, 1))
	hints := []hint{{"enter", "ssh"}, {"x", "exec"}, {"/", "filter"}, {"tab", next}, {"r", "probe"},
		{"c", "close ssh"}, {"?", "keys"}, {"q", "back"}}
	if haveRow && r.host < 0 {
		hints = []hint{{"enter", "fold"}, {"x", "exec group"}, {"/", "filter"}, {"tab", next}, {"r", "probe"},
			{"?", "keys"}, {"q", "back"}}
	}
	switch {
	case editing:
		hints = editingHints
	case s.Focus == rpc.FocusSlot:
		hints = globalHints(s)
	case !haveRow:
		hints = []hint{{"tab", next}, {"r", "reload"}, {"?", "keys"}, {"q", "back"}}
	}
	return p.footerWith(flash, hints)
}

// hostsLayout composes the Hosts tab: header, tab line, filter, the
// inventory error if any, the grouped host list, the detail panel and the
// key hints, in at most height lines (0 = unlimited).
func hostsLayout(s rpc.Snapshot, rows []hostRow, cursor, width, height int, folded map[string]bool, o renderOpts, p painter) frame {
	var f frame
	head := p.header(s)
	tl, tabHits := p.tabLine(s, rpc.TabHosts)
	for _, h := range tabHits {
		h.y = len(head)
		f.hits = append(f.hits, h)
	}
	head = append(head, tl)
	if o.banner != "" {
		head = append(head, p.line(nil, seg{text: " " + o.banner, fg: p.th.Error, bold: true}))
	}
	if o.filter != nil {
		line, cx := p.filterLine(*o.filter)
		head = append(head, line)
		if cx >= 0 {
			f.cursor = tea.NewCursor(cx, len(head)-1)
		}
	}
	if s.HostsErr != "" {
		for _, l := range wrap(hostsErrText(s.HostsErr), max(p.w-3, 4), 2, p.ic.Ellipsis) {
			head = append(head, p.line(nil, seg{text: " ! " + l, fg: p.th.Error}))
		}
	}
	var sel hostRow
	haveRow := cursor >= 0 && cursor < len(rows)
	if haveRow {
		sel = rows[cursor]
	}
	foot := p.hostsFooter(s, o.flash, o.filter != nil && o.filter.cursorX >= 0, sel, haveRow)
	budget := 0
	if height > 0 {
		budget = height - len(head) - len(foot)
		if budget < 2 {
			foot = nil
			budget = max(height-len(head), 1)
		}
	}
	var panel []string
	if !p.compact && haveRow {
		room := panelMaxLines
		if budget > 0 {
			room = min(room, budget-min(len(rows), minListLines)-1)
		}
		panel = p.hostPanel(s, sel, room)
		budget = max(budget-len(panel), 0)
	}
	var list []string
	var rowAt []int
	switch {
	case len(s.Hosts) == 0:
		list = p.hostsEmpty(s, budget)
	case len(rows) == 0:
		list = p.noMatch(budget, "host")
	default:
		entries := make([]entry, len(rows))
		for i := range rows {
			entries[i] = entry{n: 1, session: i}
		}
		list, rowAt = p.window(entries, cursor, budget, func(e entry) []string {
			r := rows[e.session]
			if r.host < 0 {
				return []string{p.groupLine(s, r.group, folded[r.group], e.session == cursor)}
			}
			return []string{p.hostLine(s, s.Hosts[r.host], e.session == cursor, r.match)}
		})
	}
	lines := head
	top := len(lines)
	for i, row := range rowAt {
		if row >= 0 {
			f.hits = append(f.hits, hit{y: top + i, x0: 0, x1: p.w, session: row})
		}
	}
	lines = append(lines, list...)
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
