package flow

import (
	"strings"
	"testing"
)

// TestSpendTextUnpriced: a flow with a USD budget whose calls reported no
// cost (a gateway without prices for a model such as glm-5.3) says the USD
// budget is not enforced; one priced call, no USD budget or no call at
// all says nothing.
func TestSpendTextUnpriced(t *testing.T) {
	o := Options{BudgetUSD: 1, BudgetTokens: 500_000}
	s := Spend{Usage: Usage{Input: 40_000}, Calls: 3, UnpricedCalls: 3}
	if !s.Unpriced() {
		t.Fatal("Unpriced = false for calls without a cost")
	}
	got := SpendText(o, s)
	if !strings.Contains(got, "$0.00 of $1.00 ("+UnpricedNote+")") || !strings.Contains(got, "40k of 500k tokens") {
		t.Errorf("SpendText = %q", got)
	}
	for name, c := range map[string]struct {
		o Options
		s Spend
	}{
		"priced":      {o, Spend{CostUSD: 0.2, Usage: Usage{Input: 40_000}, PricedTokens: 30_000, UnpricedCalls: 1}},
		"no USD":      {Options{BudgetTokens: 500_000}, s},
		"no call yet": {o, Spend{}},
	} {
		if got := SpendText(c.o, c.s); strings.Contains(got, "not enforced") {
			t.Errorf("%s: SpendText = %q", name, got)
		}
	}
	if v := ViewSpend(0, 40_000, true); !v.Unpriced() || v.Tokens() != 40_000 {
		t.Errorf("ViewSpend = %+v", v)
	}
	if v := ViewSpend(0.1, 40_000, false); v.Unpriced() {
		t.Errorf("ViewSpend priced = %+v", v)
	}
}
