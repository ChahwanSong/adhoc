package sidebar

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// TestFlowsTabAlwaysInTabLine: the Flows tab is in the tab line even with
// no flows, so Tab reaches it when the inventory has hosts (Flows has no
// global key) and the empty state tells how to start one; with nothing at
// all, Tab still visits every tab.
func TestFlowsTabAlwaysInTabLine(t *testing.T) {
	m, _ := hostsModel(t, nil, 50, 40)
	lines := checkBox(t, m.View().Content, 50, 40)
	// No "0": an empty Flows tab shows only its label.
	if l := plain(lines[3]); !strings.Contains(l, "Hosts") || !strings.Contains(l, "Flows") || strings.Contains(l, "Flows 0") {
		t.Errorf("sessions tab line without flows = %q", l)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if m.tab != rpc.TabFlows {
		t.Fatalf("Tab Tab with hosts and no flows -> %q, want flows", m.tab)
	}
	out := m.View().Content
	checkBox(t, out, 50, 40)
	if text := plain(out); !strings.Contains(text, "no flows yet") || !strings.Contains(text, "N for a new flow") {
		t.Errorf("empty flows tab:\n%s", text)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if m.tab != rpc.TabSessions {
		t.Errorf("Tab from the empty flows tab -> %q", m.tab)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	if m.tab != rpc.TabFlows {
		t.Errorf("Shift+Tab from sessions -> %q, want flows", m.tab)
	}

	// Nothing at all: the tab line has Sessions and Flows, and Tab visits
	// the empty Hosts, Flows and Reports tabs in order.
	e := newModel(t, nil, 50, 40)
	e.apply(sampleSnapshot())
	el := checkBox(t, e.View().Content, 50, 40)
	if l := plain(el[3]); !strings.Contains(l, "Sessions") || !strings.Contains(l, "Flows") || strings.Contains(l, "Hosts") {
		t.Errorf("bare tab line = %q", l)
	}
	for _, want := range []string{rpc.TabHosts, rpc.TabFlows, rpc.TabReports, rpc.TabSessions} {
		e.Update(tea.KeyPressMsg{Code: tea.KeyTab})
		if e.tab != want {
			t.Fatalf("Tab -> %q, want %q", e.tab, want)
		}
	}
}

// TestFlowSpendLineUnpriced: the Flows tab's detail says when a USD budget
// cannot work because the gateway reports no cost.
func TestFlowSpendLineUnpriced(t *testing.T) {
	v := rpc.FlowView{BudgetUSD: 1, Tokens: 40_000, Unpriced: true}
	if l := flowSpendLine(v); !strings.Contains(l, "USD budget not enforced") {
		t.Errorf("unpriced spend line = %q", l)
	}
	v.Unpriced, v.CostUSD = false, 0.2
	if l := flowSpendLine(v); strings.Contains(l, "not enforced") {
		t.Errorf("priced spend line = %q", l)
	}
}

// TestTabLineFourTabsNoFlows: hosts, one report and no flows. The always
// shown Flows tab (no "0") does not push out the counts at the default 34
// cells, and at the 20-cell minimum all four labels are still drawn, so
// every tab can be clicked.
func TestTabLineFourTabsNoFlows(t *testing.T) {
	s := hostsSnapshot()
	s.Reports = []rpc.ReportView{{Path: "/home/u/reports/a.html", Title: "a", Size: 10, ModTime: t0}}
	for _, c := range []struct {
		w    int
		want string
	}{
		{60, "Sessions 4   Hosts 2/5 · 2 ssh   Flows   Reports 1"},
		{34, "Sess 4  Hosts 2/5  Flows  Rpts 1"},
		{24, "Sess 4 Hosts Flows Rpts"},
		{20, "Ses 4 Hst Flw Rpt"},
	} {
		m := newModel(t, nil, c.w, 40)
		m.apply(s)
		lines := checkBox(t, m.View().Content, c.w, 40)
		l := plain(lines[3])
		if !strings.Contains(l, c.want) || strings.Contains(l, "…") {
			t.Errorf("width %d: tab line = %q, want %q", c.w, l, c.want)
		}
		hits := map[string]bool{}
		for x := 0; x < c.w; x++ {
			if h, ok := m.compose().hitAt(x, 3); ok && h.tab != "" {
				hits[h.tab] = true
			}
		}
		for _, tab := range []string{rpc.TabSessions, rpc.TabHosts, rpc.TabFlows, rpc.TabReports} {
			if !hits[tab] {
				t.Errorf("width %d: no click region for %s", c.w, tab)
			}
		}
	}
}
