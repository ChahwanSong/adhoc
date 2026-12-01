package sidebar

// This file is the sidebar's Reports tab (plan v0.9 Task 1): the HTML
// reports of the configured directories, of each session's reports/
// directory and those sessions wrote (Write/Edit), newest first with the
// session, size and age. Enter opens the selected report in the browser
// (the daemon runs wslview / explorer.exe / xdg-open), 's' starts or stops
// the local report server on 127.0.0.1 and shows its URL, 'y' copies the
// report's URL to the clipboard with OSC 52 (tmux forwards it:
// set-clipboard on), 'r' rescans. M-e (a daemon focus request) opens the
// tab from anywhere.

import (
	"context"
	"errors"
	"image/color"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"

	"github.com/ChahwanSong/adhoc/internal/reports"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/ui/fuzzy"
)

// reportsCallTimeout bounds reports.open: the opener itself may take up to
// 5 s on a slow WSL interop.
const reportsCallTimeout = 8 * time.Second

// infoMsg flashes an informational line in the footer.
type infoMsg struct{ text string }

// reportRow is one row of the Reports list: an index into
// Snapshot.Reports and the title's match positions.
type reportRow struct {
	report int
	match  []int
}

// reportTitle is a report's title as drawn (and filtered): one clean line,
// its file name when it has no title.
func reportTitle(v rpc.ReportView) string {
	if t := fuzzy.NFC(cleanLine(v.Title)); t != "" {
		return t
	}
	return fuzzy.NFC(cleanLine(filepath.Base(v.Path)))
}

// reportSession is the name of the session a report belongs to ("" for
// none, or a session that is gone).
func reportSession(s rpc.Snapshot, v rpc.ReportView) string {
	if v.Session == "" {
		return ""
	}
	for _, sv := range s.Sessions {
		if sv.ID == v.Session {
			return displayName(sv.Name)
		}
	}
	return ""
}

// reportRowsOf lists the visible rows. With a query only the reports it
// matches show (term by term: the title, highlighted, else the path or
// the session's name).
func reportRowsOf(s rpc.Snapshot, q string) []reportRow {
	rows := make([]reportRow, 0, len(s.Reports))
	for i, v := range s.Reports {
		var pos []int
		if q != "" {
			var ok bool
			if pos, ok = matchReport(s, q, v); !ok {
				continue
			}
		}
		rows = append(rows, reportRow{report: i, match: pos})
	}
	return rows
}

func matchReport(s rpc.Snapshot, q string, v rpc.ReportView) ([]int, bool) {
	title := reportTitle(v)
	others := []string{shortPath(cleanLine(v.Path)), reportSession(s, v)}
	var titlePos []int
	for _, term := range strings.Fields(q) {
		if _, pos, ok := fuzzy.Match(term, title); ok {
			titlePos = append(titlePos, pos...)
			continue
		}
		if !slices.ContainsFunc(others, func(o string) bool {
			_, _, ok := fuzzy.Match(term, o)
			return o != "" && ok
		}) {
			return nil, false
		}
	}
	slices.Sort(titlePos)
	return slices.Compact(titlePos), true
}

// --- model ---

func (m *model) reportRows() []reportRow { return reportRowsOf(m.snap, m.query()) }

// reportIndex is the cursor's row in rows (the first row when its report
// is gone or filtered out).
func (m *model) reportIndex(rows []reportRow) int {
	for i, r := range rows {
		if m.snap.Reports[r.report].Path == m.reportCursor {
			return i
		}
	}
	return 0
}

// selectedReport is the report under the cursor.
func (m *model) selectedReport() (rpc.ReportView, bool) {
	rows := m.reportRows()
	if len(rows) == 0 {
		return rpc.ReportView{}, false
	}
	return m.snap.Reports[rows[m.reportIndex(rows)].report], true
}

func (m *model) reportMove(rows []reportRow, i int) {
	if len(rows) == 0 {
		m.reportCursor = ""
		return
	}
	m.reportCursor = m.snap.Reports[rows[min(max(i, 0), len(rows)-1)].report].Path
}

func (m *model) reportStep(delta int) {
	rows := m.reportRows()
	m.reportMove(rows, m.reportIndex(rows)+delta)
}

// reportKey handles a key in the Reports tab (the filter input aside).
func (m *model) reportKey(k tea.KeyPressMsg) tea.Cmd {
	switch keyName(k) {
	case "j", "down":
		m.reportStep(1)
	case "k", "up":
		m.reportStep(-1)
	case "home":
		m.reportMove(m.reportRows(), 0)
	case "G", "end":
		rows := m.reportRows()
		m.reportMove(rows, len(rows)-1)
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
	case "enter":
		if v, ok := m.selectedReport(); ok {
			return m.openReport(v)
		}
	case "s": // also ㄴ
		return m.serveReports()
	case "y": // also ㅛ
		v, ok := m.selectedReport()
		switch {
		case !ok:
			return nil
		case v.URL == "":
			return m.setFlash("! the report server is off; s starts it")
		}
		// The URL carries the server's capability token: copied, never shown.
		return tea.Batch(tea.SetClipboard(v.URL), m.setFlash("URL copied: "+serverDisplayURL(v.URL, m.icons.Ellipsis)))
	case "r": // also ㄱ
		return tea.Batch(m.call(rpc.MethodReportsList, nil), m.setFlash("rescanning"+m.icons.Ellipsis))
	}
	return nil
}

// openReport asks the daemon to open v in the browser and flashes what
// happened (with the server URL when it runs).
func (m *model) openReport(v rpc.ReportView) tea.Cmd {
	c := m.client
	name := truncate(reportTitle(v), 30, m.icons.Ellipsis)
	return tea.Batch(m.setFlash("opening "+name+m.icons.Ellipsis), func() tea.Msg {
		if c == nil {
			return actionErrMsg{errors.New("daemon not connected")}
		}
		ctx, cancel := context.WithTimeout(context.Background(), reportsCallTimeout)
		defer cancel()
		var res rpc.ReportsOpenResult
		if err := c.Call(ctx, rpc.MethodReportsOpen, rpc.ReportsOpenParams{Path: v.Path}, &res); err != nil {
			return actionErrMsg{err}
		}
		if res.OpenError != "" {
			// No browser could be started; the daemon served the report
			// instead. Its URL carries the server's capability token, so it
			// goes to the clipboard rather than onto the screen.
			if res.URL != "" {
				return reportURLCopiedMsg{url: res.URL, text: "! " + res.OpenError + "; URL copied (" +
					serverDisplayURL(res.URL, m.icons.Ellipsis) + "), paste it into a browser"}
			}
			return actionErrMsg{errors.New(res.OpenError)}
		}
		return infoMsg{"opened " + name}
	})
}

// reportURLCopiedMsg copies url to the clipboard and flashes text (which
// must not contain the URL itself).
type reportURLCopiedMsg struct{ url, text string }

// serveReports toggles the report server and flashes its URL.
func (m *model) serveReports() tea.Cmd {
	c := m.client
	return func() tea.Msg {
		if c == nil {
			return actionErrMsg{errors.New("daemon not connected")}
		}
		ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
		defer cancel()
		var res rpc.ReportsServeResult
		if err := c.Call(ctx, rpc.MethodReportsServe, rpc.ReportsServeParams{}, &res); err != nil {
			return actionErrMsg{err}
		}
		if res.Running {
			return infoMsg{"serving at " + serverDisplayURL(res.URL, "…") + " (y copies a report's URL)"}
		}
		return infoMsg{"report server stopped"}
	}
}

// clickReport handles a click on Reports row i: select it, open it when
// it was already clicked within doubleClick.
func (m *model) clickReport(i int) tea.Cmd {
	rows := m.reportRows()
	if i < 0 || i >= len(rows) {
		return nil
	}
	key := "r:" + m.snap.Reports[rows[i].report].Path
	t := now()
	double := m.clickID == key && t.Sub(m.clickAt) <= doubleClick
	m.reportMove(rows, i)
	if double {
		m.clickID, m.clickAt = "", time.Time{}
		return m.reportKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	}
	m.clickID, m.clickAt = key, t
	return nil
}

// --- rendering ---

// fmtSize formats a file size compactly: "812B", "12K", "3.4M".
func fmtSize(n int64) string {
	switch {
	case n < 1024:
		return strconv.FormatInt(max(n, 0), 10) + "B"
	case n < 10*1024:
		return strconv.FormatFloat(float64(n)/1024, 'f', 1, 64) + "K"
	case n < 1024*1024:
		return strconv.FormatInt(n/1024, 10) + "K"
	case n < 10*1024*1024:
		return strconv.FormatFloat(float64(n)/(1024*1024), 'f', 1, 64) + "M"
	}
	return strconv.FormatInt(n/(1024*1024), 10) + "M"
}

// reportAge is how long ago v was written.
func reportAge(v rpc.ReportView) string {
	if v.ModTime.IsZero() {
		return ""
	}
	return fmtDur(now().Sub(v.ModTime))
}

// reportLines draws a report row: in the full layout
//
//	▌ ◆ 분기 GPU 사용률 보고서            2m
//	▌   api-refactor · 12K · ~/reports
//
// and in the compact layout the first line only. The mark is accent for a
// report a session wrote, muted for one found by a scan.
func (p painter) reportLines(s rpc.Snapshot, v rpc.ReportView, selected bool, match []int) []string {
	var bg color.Color
	bar := " "
	if selected {
		bg, bar = p.th.SelBg, p.ic.Bar
	}
	barCol := p.th.Accent
	if s.Focus == rpc.FocusSlot {
		barCol = p.th.Muted
	}
	mark, markCol := "◆", p.th.Muted
	if p.ic.ASCII {
		mark = "*"
	}
	if v.Registered {
		markCol = p.th.Accent
	}
	age := reportAge(v)
	lead := []seg{{text: bar, fg: barCol}, {text: " "}, {text: mark, fg: markCol}, {text: " "}}
	flex := p.w - segsWidth(lead) - 1
	if age != "" {
		flex -= 1 + textWidth(age)
	}
	full := reportTitle(v)
	title := truncate(full, max(flex, 0), p.ic.Ellipsis)
	keep := utf8.RuneCountInString(title)
	if title != full {
		keep -= utf8.RuneCountInString(p.ic.Ellipsis)
	}
	first := append(lead, highlight(title, match, keep, seg{fg: p.th.Fg}, p.th.Accent)...)
	if age != "" {
		gap := max(flex-textWidth(title), 0) + 1
		first = append(first, seg{text: strings.Repeat(" ", gap)}, seg{text: age, fg: p.th.Muted})
	}
	if p.compact && !selected {
		return []string{p.line(bg, first...)}
	}
	sep := " " + p.ic.Dot + " "
	second := []seg{{text: bar, fg: barCol}, {text: "   "}}
	rest := p.w - segsWidth(second) - 1
	add := func(text string, col color.Color) {
		if text == "" || rest <= 0 {
			return
		}
		if len(second) > 2 {
			if rest < textWidth(sep)+2 {
				rest = 0
				return
			}
			second = append(second, seg{text: sep, fg: p.th.Muted})
			rest -= textWidth(sep)
		}
		t := truncate(text, rest, p.ic.Ellipsis)
		second = append(second, seg{text: t, fg: col})
		rest -= textWidth(t)
	}
	// The session name gets at most half the room, so a long one does not
	// push out the size and folder.
	if name := reportSession(s, v); name != "" {
		add(truncate(name, max(rest/2, 4), p.ic.Ellipsis), p.th.Accent)
	}
	add(fmtSize(v.Size), p.th.Muted)
	add(shortPath(cleanLine(filepath.Dir(v.Path))), p.th.Muted)
	return []string{p.line(bg, first...), p.line(bg, second...)}
}

// reportPanel is the detail panel of the selected report, at most room
// lines: its title, path, size and age, the session that wrote it and
// its URL while the server runs.
func (p painter) reportPanel(s rpc.Snapshot, v rpc.ReportView, room int) []string {
	room = min(room, panelMaxLines)
	if room < 2 || p.w < 8 {
		return nil
	}
	text := func(t string, col color.Color) string {
		return p.line(nil, seg{text: " " + truncate(t, p.w-2, p.ic.Ellipsis), fg: col})
	}
	out := []string{p.rule(" report ")}
	for _, l := range wrap(reportTitle(v), p.w-2, 2, p.ic.Ellipsis) {
		out = append(out, text(l, p.th.Fg))
	}
	out = append(out, p.line(nil, seg{text: " " + truncateLeft(shortPath(cleanLine(v.Path)), p.w-2, p.ic.Ellipsis), fg: p.th.Muted}))
	info := fmtSize(v.Size)
	if !v.ModTime.IsZero() {
		info += " " + p.ic.Dot + " " + v.ModTime.Local().Format("2006-01-02 15:04")
	}
	out = append(out, text(info, p.th.Muted))
	if name := reportSession(s, v); name != "" {
		verb := "in the reports/ of "
		if v.Registered {
			verb = "written by "
		}
		out = append(out, text(verb+name, p.th.Accent))
	}
	if v.URL != "" {
		out = append(out, text(reportURLText(v.URL), p.th.Done))
	}
	return out[:min(len(out), room)]
}

// reportURLText is how the detail panel shows a report's URL: its tail
// is a percent-encoded path nobody can read or retype (the report's path
// is on the line above), so the server's origin and the key that copies
// the whole URL ("http://127.0.0.1:7337/… · y copy": 32 cells).
func reportURLText(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return serverDisplayURL(raw, "…")
	}
	return cleanLine(u.Scheme+"://"+u.Host) + "/… · y copy"
}

// reportsEmpty is the list when there are no reports.
func (p painter) reportsEmpty(budget int) []string {
	out := []string{
		p.line(nil),
		p.center(seg{text: "no reports yet", fg: p.th.Muted}),
		// The folders come from [reports] dirs (~/reports by default);
		// `adhoc report list` names them (field demo flow I11).
		p.center(seg{text: truncate("HTML in [reports] dirs or a", max(p.w-2, 4), p.ic.Ellipsis), fg: p.th.Muted}),
		p.center(seg{text: truncate("session's reports/ show here", max(p.w-2, 4), p.ic.Ellipsis), fg: p.th.Muted}),
	}
	if budget > 0 && len(out) > budget {
		out = out[len(out)-budget:]
	}
	return out
}

// serverDisplayURL is the report server's URL as shown on screen
// (reports.DisplayURL: no capability token); `y` copies the full URL.
func serverDisplayURL(u, ellipsis string) string { return reports.DisplayURL(u, ellipsis) }

// reportsFooter is the key hints of the Reports tab.
func (p painter) reportsFooter(s rpc.Snapshot, flash string, editing, haveRow bool) []string {
	serve := "serve"
	if s.ReportsURL != "" {
		serve = "stop server"
	}
	next := tabName(nextTab(s, rpc.TabReports, 1))
	hints := []hint{{"enter", "open"}, {"s", serve}, {"y", "copy url"}, {"/", "filter"}, {"tab", next},
		{"r", "rescan"}, {"?", "keys"}, {"q", "back"}}
	switch {
	case editing:
		hints = editingHints
	case s.Focus == rpc.FocusSlot:
		hints = globalHints(s)
	case !haveRow:
		hints = []hint{{"s", serve}, {"tab", next}, {"r", "rescan"}, {"?", "keys"}, {"q", "back"}}
	}
	return p.footerWith(flash, hints)
}

// reportsLayout composes the Reports tab: header, tab line, the server
// URL while it runs, filter, the report list, the detail panel and the
// key hints, in at most height lines (0 = unlimited).
func reportsLayout(s rpc.Snapshot, rows []reportRow, cursor, height int, o renderOpts, p painter) frame {
	var f frame
	head := p.header(s)
	tl, tabHits := p.tabLine(s, rpc.TabReports)
	for _, h := range tabHits {
		h.y = len(head)
		f.hits = append(f.hits, h)
	}
	head = append(head, tl)
	if o.banner != "" {
		head = append(head, p.line(nil, seg{text: " " + o.banner, fg: p.th.Error, bold: true}))
	}
	if s.ReportsURL != "" {
		head = append(head, p.line(nil, seg{text: " " + p.ic.Dot + " ", fg: p.th.Done},
			seg{text: truncate(cleanLine(serverDisplayURL(s.ReportsURL, p.ic.Ellipsis)), max(p.w-4, 1), p.ic.Ellipsis), fg: p.th.Done}))
	}
	if o.filter != nil {
		line, cx := p.filterLine(*o.filter)
		head = append(head, line)
		if cx >= 0 {
			f.cursor = tea.NewCursor(cx, len(head)-1)
		}
	}
	haveRow := cursor >= 0 && cursor < len(rows)
	foot := p.reportsFooter(s, o.flash, o.filter != nil && o.filter.cursorX >= 0, haveRow)
	budget := 0
	if height > 0 {
		budget = height - len(head) - len(foot)
		if budget < 2 {
			foot = nil
			budget = max(height-len(head), 1)
		}
	}
	entries := make([]entry, len(rows))
	need := 0
	for i := range rows {
		n := 2
		if p.compact && i != cursor {
			n = 1
		}
		entries[i] = entry{n: n, session: i}
		need += n
	}
	var panel []string
	if !p.compact && haveRow {
		room := panelMaxLines
		if budget > 0 {
			room = min(room, budget-min(need, minListLines)-1)
		}
		panel = p.reportPanel(s, s.Reports[rows[cursor].report], room)
		budget = max(budget-len(panel), 0)
	}
	var list []string
	var rowAt []int
	switch {
	case len(s.Reports) == 0:
		list = p.reportsEmpty(budget)
	case len(rows) == 0:
		list = p.noMatch(budget, "report")
	default:
		list, rowAt = p.window(entries, cursor, budget, func(e entry) []string {
			r := rows[e.session]
			return p.reportLines(s, s.Reports[r.report], e.session == cursor, r.match)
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

// reportsCount is the tab line's count of the Reports tab.
func reportsCount(s rpc.Snapshot) string {
	n := strconv.Itoa(len(s.Reports))
	if len(s.Reports) >= rpc.MaxSnapshotReports {
		n += "+"
	}
	return n
}
