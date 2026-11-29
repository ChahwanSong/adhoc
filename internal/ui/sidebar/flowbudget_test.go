package sidebar

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// TestRenderFlowBudget: a flow stopped by its budget shows its state
// icon, what it spent against the budget on its row (when there is room)
// and in the panel, with its liveness events.
func TestRenderFlowBudget(t *testing.T) {
	m := newModel(t, nil, 60, 40)
	s := sampleSnapshot()
	s.Flows = []rpc.FlowView{{ID: "b1", Goal: "spend it", Cwd: "/home/u", State: "budget_exhausted", Done: 1, Total: 2,
		Error: "budget exhausted: spent $1.20 of the $1.00 budget", Created: t0.Add(-2 * time.Minute), Updated: t0,
		CostUSD: 1.2, Tokens: 182_400, BudgetUSD: 1, Stalls: 1, Timeouts: 2,
		Tasks: []rpc.FlowTaskView{{ID: "a", Role: "explorer", State: "done"}, {ID: "b", Role: "explorer", State: "skipped"}}}}
	m.apply(s)
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if m.tab != rpc.TabFlows {
		t.Fatalf("tab = %q", m.tab)
	}
	lines := checkBox(t, m.View().Content, 60, 40)
	if l := lineWith(t, lines, "spend it"); !strings.Contains(l, "$ spend it") {
		t.Errorf("flow row = %q", l)
	}
	if l := lineWith(t, lines, "1/2"); !strings.Contains(l, "budget exhausted") || !strings.Contains(l, "$1.20/$1.00") {
		t.Errorf("progress line = %q", l)
	}
	if l := lineWith(t, lines, "spent $1.20"); !strings.Contains(l, "spent $1.20 of $1.00, 182.4k tokens · 1 stalled") {
		t.Errorf("panel spend line = %q", l)
	}
	if l := lineWith(t, lines, "stalled"); !strings.Contains(l, "2 timed") {
		t.Errorf("panel spend line (wrapped) = %q", l)
	}
	for _, c := range []struct {
		v    rpc.FlowView
		want string
	}{
		{rpc.FlowView{BudgetTokens: 500_000, Tokens: 1200}, "1.2k/500k"},
		{rpc.FlowView{CostUSD: 0.05}, "$0.0500"},
		{rpc.FlowView{Tokens: 999}, "999 tok"},
		{rpc.FlowView{}, ""},
	} {
		if got := flowSpendChip(c.v); got != c.want {
			t.Errorf("flowSpendChip(%+v) = %q, want %q", c.v, got, c.want)
		}
	}
}
