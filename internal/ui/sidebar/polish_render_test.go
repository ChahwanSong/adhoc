package sidebar

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// TestPolishRendering covers the v0.9 review's layout fixes at the
// default 34-cell width: the token split keeps the cache writes, a long
// session name leaves room for a report's size, the report URL reads as
// origin plus "y copies", Hosts rows keep a right margin, the tab line
// keeps counts with two tabs, and Claude BG folders keep their tail.
func TestPolishRendering(t *testing.T) {
	m := newModel(t, nil, 34, 44)
	s := sampleSnapshot()
	s.Sessions[0].Usage = &rpc.Usage{Input: 420_000, Output: 61_000, CacheRead: 3_800_000, CacheWrite: 250_000}
	m.apply(s)
	lines := checkBox(t, m.View().Content, 34, 44)
	if l := lineWith(t, lines, "in 420k"); !strings.Contains(l, "cache 3.8M/250k") {
		t.Errorf("usage split at 34 cells = %q", l)
	}

	// Reports: a long session name does not push out the size.
	s.Sessions[0].Name = "아주아주긴세션이름입니다-테스트"
	s.Reports = []rpc.ReportView{{Path: "/home/u/src/api/reports/r.html", Title: "R", Size: 136,
		Session: s.Sessions[0].ID, Registered: true, URL: "http://127.0.0.1:7337/home/u/src/api/reports/%EB%B3%B4%EA%B3%A0.html"}}
	s.ReportsURL = "http://127.0.0.1:7337"
	m.apply(s)
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab}) // Flows (always in the tab line)
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if m.tab != rpc.TabReports {
		t.Fatalf("tab = %q", m.tab)
	}
	lines = checkBox(t, m.View().Content, 34, 44)
	if l := lineWith(t, lines, "136B"); !strings.Contains(l, "아주") {
		t.Errorf("report detail line = %q (want the session cut, the size kept)", l)
	}
	if l := lineWith(t, lines, "y copy"); !strings.Contains(l, "http://127.0.0.1:7337/…") || strings.Contains(l, "%EB") {
		t.Errorf("report URL line = %q", l)
	}
	// Three tabs fit with their counts at 34 cells (an empty Flows tab
	// has no count).
	if l := plain(lines[3]); !strings.Contains(l, "Sessions 4   Flows   Reports 1") {
		t.Errorf("tab line = %q", l)
	}

	// Hosts rows end one cell before the edge, like the other tabs.
	hm, _ := hostsModel(t, nil, 34, 40)
	hm.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	hl := checkBox(t, hm.View().Content, 34, 40)
	if l := lineWith(t, hl, "gpu2"); !strings.HasSuffix(l, "timeout ") {
		t.Errorf("hosts row = %q (want one trailing cell)", l)
	}

	// Claude BG: a long folder keeps its tail.
	bm := newModel(t, nil, 34, 44)
	bs := sampleSnapshot()
	bs.BG = []rpc.BGView{{ID: "bg-1", Name: "nightly", State: "idle", Attachable: true,
		Cwd: "/home/u/.claude/jobs/1eda59e7/tmp/v09/ux/r/work/결제모듈"}}
	bm.apply(bs)
	press(bm, "G", "j", "enter", "j")
	bl := checkBox(t, bm.View().Content, 34, 44)
	if l := lineWith(t, bl, "결제모듈"); !strings.Contains(l, "…") {
		t.Errorf("bg folder = %q (want the head cut, the tail kept)", l)
	}
}
