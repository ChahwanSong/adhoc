package config

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLoadFlowBudgetAndLiveness(t *testing.T) {
	d := Default().Flow
	if d.WorkerTimeout != time.Hour || d.StallTimeout != 15*time.Minute || d.StallRetries != 2 || d.PlannerTimeout != 10*time.Minute ||
		d.BudgetUSD != 0 || d.BudgetTokens != 0 || d.WorkerBudgetUSD != 0 {
		t.Errorf("defaults = %+v", d)
	}

	c, err := Load(writeConfig(t, `
[flow]
budget_usd = 2.5
budget_tokens = 3000000
worker_budget_usd = 0.5
worker_timeout = "90m"
stall_timeout = "5m30s"
stall_retries = 0
planner_timeout = "0s"
`))
	if err != nil {
		t.Fatal(err)
	}
	f := c.Flow
	if f.BudgetUSD != 2.5 || f.BudgetTokens != 3_000_000 || f.WorkerBudgetUSD != 0.5 {
		t.Errorf("budgets = %+v", f)
	}
	// stall_retries = 0 (no restart) and a 0 timeout (no limit) are kept.
	if f.WorkerTimeout != 90*time.Minute || f.StallTimeout != 5*time.Minute+30*time.Second || f.StallRetries != 0 || f.PlannerTimeout != 0 {
		t.Errorf("liveness = %+v", f)
	}
	if len(c.Warnings) != 0 {
		t.Errorf("warnings = %v", c.Warnings)
	}

	c, err = Load(writeConfig(t, `
[flow]
budget_usd = -1
budget_tokens = -5
worker_timeout = "-1m"
stall_retries = 9
`))
	if err != nil {
		t.Fatal(err)
	}
	f = c.Flow
	if f.BudgetUSD != 0 || f.BudgetTokens != 0 || f.WorkerTimeout != time.Hour || f.StallRetries != MaxFlowStallRetries {
		t.Errorf("normalized = %+v", f)
	}
	for _, key := range []string{"flow.budget_usd", "flow.budget_tokens", "flow.worker_timeout", "flow.stall_retries"} {
		if !slices.ContainsFunc(c.Warnings, func(w string) bool { return strings.HasPrefix(w, key) }) {
			t.Errorf("no warning for %s: %v", key, c.Warnings)
		}
	}

	if _, err := Load(writeConfig(t, "[flow]\nstall_timeout = \"soon\"\n")); err == nil {
		t.Error("an unparsable duration loaded")
	}
	// Bare integers decode as nanoseconds: such a limit (or any below
	// MinFlowTimeout) would stop every worker at once.
	c, err = Load(writeConfig(t, "[flow]\nworker_timeout = 60\nstall_timeout = \"5s\"\nplanner_timeout = 1\n"))
	if err != nil {
		t.Fatal(err)
	}
	if f := c.Flow; f.WorkerTimeout != d.WorkerTimeout || f.StallTimeout != d.StallTimeout || f.PlannerTimeout != d.PlannerTimeout {
		t.Errorf("tiny limits = %+v, want the defaults", f)
	}
	for _, key := range []string{"flow.worker_timeout 60ns", "flow.planner_timeout 1ns"} {
		if !slices.ContainsFunc(c.Warnings, func(w string) bool { return strings.HasPrefix(w, key) && strings.Contains(w, "nanoseconds") }) {
			t.Errorf("no warning for %s: %v", key, c.Warnings)
		}
	}
	// A written duration warns without the bare-number note (field demo
	// recovery N1).
	if !slices.ContainsFunc(c.Warnings, func(w string) bool {
		return strings.HasPrefix(w, "flow.stall_timeout 5s") && !strings.Contains(w, "nanoseconds")
	}) {
		t.Errorf("stall_timeout 5s warning: %v", c.Warnings)
	}
}
