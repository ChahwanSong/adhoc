package sidebar

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

func reportsSnapshot() rpc.Snapshot {
	s := sampleSnapshot()
	s.Reports = []rpc.ReportView{
		{Path: "/home/u/src/api/reports/2026-11-29-gpu.html", Title: "분기 GPU 사용률 보고서", Size: 12_800,
			ModTime: t0.Add(-2 * time.Minute), Session: "aaaaaaaa-1", Registered: true},
		{Path: "/home/u/reports/evil.html", Title: "evil\x1b[2J title\x1b]0;pwn\a", Size: 900,
			ModTime: t0.Add(-3 * time.Hour)},
		{Path: "/home/u/reports/old/notitle.html", Size: 3 << 20, ModTime: t0.Add(-50 * time.Hour)},
	}
	return s
}

// TestRenderReportsTab: the Reports tab lists the reports newest first
// with their title, age, session, size and folder; titles are cleaned of
// escape sequences; the panel describes the selection (path, session,
// URL while the server runs); every line fits, with four tabs in a
// narrow sidebar, ascii icons and the compact layout; no reports shows
// how to get some.
func TestRenderReportsTab(t *testing.T) {
	m := newModel(t, nil, 40, 40)
	m.apply(reportsSnapshot())
	lines := checkBox(t, m.View().Content, 40, 40)
	if l := plain(lines[3]); !strings.Contains(l, "Sessions") || !strings.Contains(l, "Reports") {
		t.Errorf("sessions tab line = %q", l)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab}) // the empty Flows tab first
	if m.tab != rpc.TabFlows {
		t.Fatalf("Tab with reports only -> %q, want flows", m.tab)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if m.tab != rpc.TabReports {
		t.Fatalf("Tab Tab with reports only -> %q, want reports", m.tab)
	}
	out := m.View().Content
	lines = checkBox(t, out, 40, 40)
	text := plain(out)
	if l := plain(lines[3]); !strings.Contains(l, "Reports 3") {
		t.Errorf("reports tab line = %q", l)
	}
	if strings.Contains(out, "\x1b[2J") || strings.Contains(out, "\x1b]0;pwn") {
		t.Error("report title drawn with its escape sequences")
	}
	first := lineWith(t, lines, "분기 GPU")
	if !strings.HasPrefix(strings.TrimSpace(first), "▌") || !strings.HasSuffix(strings.TrimRight(first, " "), "2m") {
		t.Errorf("newest report row = %q (want selected, age 2m)", first)
	}
	if l := lineWith(t, lines, "api-refactor · 12K"); !strings.Contains(l, "~/src/api/rep") {
		t.Errorf("report detail line = %q", l)
	}
	if l := lineWith(t, lines, "evil"); !strings.Contains(l, "evil title") || !strings.Contains(l, "3h") {
		t.Errorf("cleaned title row = %q", l)
	}
	if l := lineWith(t, lines, "notitle"); !strings.Contains(l, "2d") {
		t.Errorf("untitled report row = %q (want its file name, age 2d)", l)
	}
	if l := lineWith(t, lines, "3.0M"); !strings.Contains(l, "~/reports/old") {
		t.Errorf("size line = %q", l)
	}
	for _, want := range []string{"written by api-refactor", "~/src/api/reports/2026-11-29-gpu.html", "enter open", "s serve"} {
		if !strings.Contains(text, want) {
			t.Errorf("reports tab lacks %q:\n%s", want, text)
		}
	}

	// The server runs: its URL under the tab line, the report's in the
	// panel, and the footer offers to stop it.
	s := reportsSnapshot()
	s.ReportsURL = "http://127.0.0.1:7337"
	s.Reports[0].URL = "http://127.0.0.1:7337/home/u/src/api/reports/2026-11-29-gpu.html"
	m.apply(s)
	text = plain(m.View().Content)
	for _, want := range []string{"· http://127.0.0.1:7337", "…", "stop server"} {
		if !strings.Contains(text, want) {
			t.Errorf("serving reports tab lacks %q:\n%s", want, text)
		}
	}

	// Four tabs: the default 34-cell sidebar keeps every count with short
	// labels and one-cell gaps, a narrower one keeps only the active
	// tab's count; nothing is wider than the sidebar.
	s.Hosts = []rpc.HostView{{Name: "gpu1", Group: "lab"}}
	s.Flows = []rpc.FlowView{{ID: "f1", Goal: "x", State: "done"}}
	m.apply(s)
	m.width = 34
	lines = checkBox(t, m.View().Content, 34, 40)
	if l := plain(lines[3]); !strings.Contains(l, "Sess 4 Hosts 0/1 Flows 1 Rpts 3") {
		t.Errorf("34-cell four-tab line = %q", l)
	}
	m.width = 30
	lines = checkBox(t, m.View().Content, 30, 40)
	if l := plain(lines[3]); !strings.Contains(l, "Sess  Hosts  Flows  Rpts 3") {
		t.Errorf("narrow four-tab line = %q", l)
	}
	m.width = 34
	// A click on a tab label switches to it.
	if h, ok := m.compose().hitAt(3, 3); !ok || h.tab != rpc.TabSessions {
		t.Errorf("hit at the Sessions label = %+v, %v", h, ok)
	}

	// ASCII icons and the compact layout.
	m.icons = theme.IconSet("ascii")
	lines = checkBox(t, m.View().Content, 34, 40)
	if l := lineWith(t, lines, "evil"); !strings.Contains(l, "* evil") {
		t.Errorf("ascii report row = %q", l)
	}
	m.icons = theme.IconSet("unicode")
	m.width, m.height = 40, 14
	lines = checkBox(t, m.View().Content, 40, 14)
	if l := lineWith(t, lines, "evil"); strings.Contains(l, "900B") {
		t.Errorf("compact unselected row has a detail line: %q", l)
	}

	// No reports: the empty state.
	e := newModel(t, nil, 36, 30)
	e.apply(sampleSnapshot())
	e.setTab(rpc.TabReports)
	out = e.View().Content
	checkBox(t, out, 36, 30)
	if text := plain(out); !strings.Contains(text, "no reports yet") || !strings.Contains(text, "[reports] dirs") || strings.Contains(text, "~/reports") {
		t.Errorf("empty reports tab:\n%s", text)
	}
}

// TestReportsTabKeys: Enter opens the selected report through the daemon,
// s toggles the server, y copies a served URL (and says when the server
// is off), r rescans, '/' filters by title, path or session, M-e (a
// daemon focus request) opens the tab.
func TestReportsTabKeys(t *testing.T) {
	c, h := paramsDaemon(t)
	m := newModel(t, c, 40, 40)
	s := reportsSnapshot()
	m.apply(s)
	m.setTab(rpc.TabReports)

	press(m, "j")
	if v, _ := m.selectedReport(); v.Path != "/home/u/reports/evil.html" {
		t.Fatalf("j selected %q", v.Path)
	}
	run(press(m, "enter"))
	got := h.taken()
	if len(got) != 1 || got[0].method != rpc.MethodReportsOpen || !strings.Contains(got[0].params, `"/home/u/reports/evil.html"`) {
		t.Errorf("enter called %+v", got)
	}
	run(press(m, "s"))
	if got := h.taken(); len(got) != 1 || got[0].method != rpc.MethodReportsServe {
		t.Errorf("s called %+v", got)
	}
	press(m, "y")
	if !strings.Contains(m.flash, "server is off") {
		t.Errorf("y without a server flashed %q", m.flash)
	}
	const tok = "0123456789abcdef0123456789abcdef"
	s.ReportsURL = "http://127.0.0.1:7337/" + tok
	s.Reports[1].URL = "http://127.0.0.1:7337/" + tok + "/home/u/reports/evil.html"
	m.apply(s)
	// The URL (with the server's capability token) is copied, never shown.
	if cmd := press(m, "y"); cmd == nil || !strings.Contains(m.flash, "URL copied: http://127.0.0.1:7337/") || strings.Contains(m.flash, tok) {
		t.Errorf("y flashed %q", m.flash)
	}
	run(press(m, "r"))
	if got := h.taken(); len(got) != 1 || got[0].method != rpc.MethodReportsList {
		t.Errorf("r called %+v", got)
	}
	// Hangul jamo act like their keys: ㄴ is s.
	run(press(m, "ㄴ"))
	if got := h.taken(); len(got) != 1 || got[0].method != rpc.MethodReportsServe {
		t.Errorf("ㄴ called %+v", got)
	}

	// The filter matches the session's name too.
	press(m, "/")
	typeText(m, "api")
	if rows := m.reportRows(); len(rows) != 1 || m.snap.Reports[rows[0].report].Session != "aaaaaaaa-1" {
		t.Errorf("filter 'api' rows = %+v", rows)
	}
	press(m, "esc")

	// The daemon's focus request (M-e) switches tabs.
	f := newModel(t, nil, 40, 40)
	fs := reportsSnapshot()
	f.apply(fs)
	fs.Tab, fs.TabSeq = rpc.TabReports, 1
	f.apply(fs)
	if f.tab != rpc.TabReports {
		t.Errorf("focus request -> tab %q", f.tab)
	}
}

// TestBGSection: Claude's background sessions show as a folded "Claude BG"
// section under the session list; j past the last session enters it,
// Enter unfolds it, Enter on a session attaches it (bg.attach), one
// without a usable id is refused, r refreshes, k goes back; the panel
// describes the selected background session.
func TestBGSection(t *testing.T) {
	c, h := paramsDaemon(t)
	m := newModel(t, c, 40, 44)
	s := sampleSnapshot()
	s.BG = []rpc.BGView{
		{ID: "bg-1", Name: "nightly-scan", State: "working", Cwd: "/home/u/scan", Attachable: true, StartedAt: t0.Add(-time.Hour)},
		{ID: "bad id", Name: "weird\x1b[2J", State: "idle", Cwd: "/home/u"},
	}
	m.apply(s)
	out := m.View().Content
	lines := checkBox(t, out, 40, 44)
	if l := lineWith(t, lines, "Claude BG"); !strings.Contains(l, "▸ Claude BG 2") {
		t.Errorf("folded section header = %q", l)
	}
	if strings.Contains(plain(out), "nightly-scan") {
		t.Error("folded section shows its sessions")
	}
	press(m, "G")
	press(m, "j")
	if !m.bgOn || m.bgCursor != 0 {
		t.Fatalf("j past the last session: bgOn %v cursor %d", m.bgOn, m.bgCursor)
	}
	press(m, "enter")
	out = m.View().Content
	lines = checkBox(t, out, 40, 44)
	if l := lineWith(t, lines, "nightly-scan"); !strings.Contains(l, "working") {
		t.Errorf("bg row = %q", l)
	}
	if strings.Contains(out, "\x1b[2J") {
		t.Error("bg name drawn with its escape sequence")
	}
	if l := lineWith(t, lines, "Claude BG"); !strings.Contains(l, "▾ Claude BG 2") || !strings.HasPrefix(strings.TrimSpace(l), "▌") {
		t.Errorf("unfolded selected header = %q", l)
	}
	press(m, "j")
	text := plain(m.View().Content)
	for _, want := range []string{"claude bg", "id bg-1 · 1h", "enter attaches it in the slot", "enter attach"} {
		if !strings.Contains(text, want) {
			t.Errorf("bg panel lacks %q:\n%s", want, text)
		}
	}
	run(press(m, "enter"))
	if got := h.taken(); len(got) != 1 || got[0].method != rpc.MethodBGAttach || !strings.Contains(got[0].params, `"bg-1"`) {
		t.Errorf("enter on a bg session called %+v", got)
	}
	press(m, "j", "enter")
	if !strings.Contains(m.flash, "no usable id") {
		t.Errorf("unattachable flash = %q", m.flash)
	}
	h.taken()
	run(press(m, "r"))
	if got := h.taken(); len(got) != 1 || got[0].method != rpc.MethodBGList || !strings.Contains(got[0].params, `"refresh":true`) {
		t.Errorf("r called %+v", got)
	}
	// Session keys do nothing in the section; k climbs back to the list.
	press(m, "x")
	press(m, "k", "k", "k")
	if m.bgOn {
		t.Fatal("k from the header did not leave the section")
	}
	if v, ok := m.selected(); !ok || v.Name != "notes" {
		t.Errorf("back in the list on %q", v.Name)
	}
	// No background sessions: no section.
	s.BG = nil
	m.apply(s)
	if strings.Contains(plain(m.View().Content), "Claude BG") {
		t.Error("empty section drawn")
	}
}

// TestUsageView: the detail panel shows the selected session's tokens and
// the header today's total.
func TestUsageView(t *testing.T) {
	m := newModel(t, nil, 40, 40)
	s := sampleSnapshot()
	s.Sessions[0].Usage = &rpc.Usage{Input: 1200, Output: 300, CacheRead: 5_000_000, CacheWrite: 800}
	s.Sessions[0].LastMessage = "done with the refactor"
	s.UsageToday = &rpc.Usage{Input: 40_000_000, Output: 6_000_000}
	m.apply(s)
	lines := checkBox(t, m.View().Content, 40, 40)
	if l := lineWith(t, lines, "today"); !strings.Contains(l, "46M today") {
		t.Errorf("header = %q", l)
	}
	if l := lineWith(t, lines, "tokens"); !strings.Contains(l, "tokens 5.0M") {
		t.Errorf("usage rule = %q", l)
	}
	if l := lineWith(t, lines, "in 1.2k"); !strings.Contains(l, "in 1.2k · out 300 · cache 5.0M/800") {
		t.Errorf("usage split = %q", l)
	}
	if l := lineWith(t, lines, "done with"); l == "" {
		t.Error("last message dropped")
	}
	// A narrow header keeps the counters and shortens the chip.
	m.width = 24
	checkBox(t, m.View().Content, 24, 40)
}

func TestFmtSize(t *testing.T) {
	for n, want := range map[int64]string{0: "0B", 812: "812B", 1536: "1.5K", 12_800: "12K", 3 << 20: "3.0M", 40 << 20: "40M"} {
		if got := fmtSize(n); got != want {
			t.Errorf("fmtSize(%d) = %q, want %q", n, got, want)
		}
	}
}
