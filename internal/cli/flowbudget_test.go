package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/flow"
	"github.com/ChahwanSong/adhoc/internal/store"
)

// writeTestConfig writes the test app's config.toml.
func (ta *testApp) writeTestConfig(t *testing.T, text string) {
	t.Helper()
	p, err := ta.paths()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(p.ConfigFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.ConfigFile, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (ta *testApp) onlyFlowOptions(t *testing.T, st *store.Store) flow.Options {
	t.Helper()
	flows, err := st.ListFlows(context.Background())
	if err != nil || len(flows) == 0 {
		t.Fatalf("flows = %v, %v", flows, err)
	}
	o, err := flow.ParseOptions(flows[0].OptionsJSON)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestFlowNewBudget(t *testing.T) {
	ta := newTestApp(t)
	st := ta.flowStore(t)
	work := t.TempDir()
	if code := ta.exec("flow", "new", "goal", "--cwd", work, "--budget-usd", "2.5", "--budget-tokens", "400000", "--budget-hard"); code != 0 {
		t.Fatalf("exit %d: %s", code, ta.errb)
	}
	if o := ta.onlyFlowOptions(t, st); o.BudgetUSD != 2.5 || o.BudgetTokens != 400_000 || !o.BudgetHard {
		t.Errorf("options = %+v", o)
	}

	// The config's defaults apply when no flag is given; a flag (even 0)
	// overrides them.
	ta.writeTestConfig(t, "[flow]\nbudget_usd = 3\nbudget_tokens = 9000\n")
	time.Sleep(2 * time.Millisecond) // a distinct created_at: ListFlows is newest first
	if code := ta.exec("flow", "new", "goal 2", "--cwd", work); code != 0 {
		t.Fatalf("exit %d: %s", code, ta.errb)
	}
	if o := ta.onlyFlowOptions(t, st); o.BudgetUSD != 3 || o.BudgetTokens != 9000 || o.BudgetHard {
		t.Errorf("options from config = %+v", o)
	}
	time.Sleep(2 * time.Millisecond)
	if code := ta.exec("flow", "new", "goal 3", "--cwd", work, "--budget-usd", "0"); code != 0 {
		t.Fatalf("exit %d: %s", code, ta.errb)
	}
	if o := ta.onlyFlowOptions(t, st); o.BudgetUSD != 0 || o.BudgetTokens != 9000 {
		t.Errorf("options with --budget-usd 0 = %+v", o)
	}

	for _, args := range [][]string{{"--budget-usd", "-1"}, {"--budget-tokens", "-5"}, {"--budget-usd", "NaN"}} {
		if code := ta.exec(append([]string{"flow", "new", "x", "--cwd", work}, args...)...); code != 2 {
			t.Errorf("flow new %v: exit %d, want 2", args, code)
		}
	}
}

// TestFlowNewBrokenConfigBudget: a config file that does not load while
// it sets a flow budget creates no flow (it would have no ceiling); an
// unrelated error only warns, and both budget flags make the file's
// budget moot.
func TestFlowNewBrokenConfigBudget(t *testing.T) {
	ta := newTestApp(t)
	st := ta.flowStore(t)
	work := t.TempDir()
	ta.writeTestConfig(t, "[flow]\nbudget_usd = 2\nbudget_tokens = 1e9\n")
	if code := ta.exec("flow", "new", "goal", "--cwd", work); code == 0 || !strings.Contains(ta.errb.String(), "no flow is created") {
		t.Errorf("flow new with an unreadable budget: exit %d, %s", code, ta.errb)
	}
	if flows, _ := st.ListFlows(context.Background()); len(flows) != 0 {
		t.Fatalf("a flow was created: %+v", flows[0])
	}
	if code := ta.exec("flow", "new", "goal", "--cwd", work, "--budget-usd", "1", "--budget-tokens", "5000"); code != 0 {
		t.Fatalf("flow new with both budget flags: exit %d, %s", code, ta.errb)
	}
	if o := ta.onlyFlowOptions(t, st); o.BudgetUSD != 1 || o.BudgetTokens != 5000 {
		t.Errorf("options = %+v", o)
	}

	ta.writeTestConfig(t, "[ui]\ntheme = 7\n")
	time.Sleep(2 * time.Millisecond)
	ta.errb.Reset()
	if code := ta.exec("flow", "new", "goal 2", "--cwd", work, "--budget-hard"); code != 0 {
		t.Fatalf("flow new with an unrelated config error: exit %d, %s", code, ta.errb)
	}
	if e := ta.errb.String(); !strings.Contains(e, "using defaults") || !strings.Contains(e, "--budget-hard has no effect") {
		t.Errorf("warnings = %s", e)
	}
}

func TestFlowResumeBudget(t *testing.T) {
	ta := newTestApp(t)
	st := ta.flowStore(t)
	work := t.TempDir()
	spend := flow.Spend{CostUSD: 1.2, Usage: flow.Usage{Input: 5000}, Calls: 3}
	seedFlow(t, st, &store.Flow{ID: "fb", Goal: "g", Cwd: work, State: flow.FlowBudgetExhausted,
		OptionsJSON: flow.Options{BudgetUSD: 1}.JSON(), SpendJSON: spend.JSON()},
		store.FlowTask{ID: "a", Role: "explorer", Kind: flow.KindRead, State: flow.TaskDone},
		store.FlowTask{ID: "b", Seq: 1, Role: "explorer", Kind: flow.KindRead, State: flow.TaskSkipped,
			ResultJSON: outcome(flow.Outcome{Skip: flow.SkipBudget, Note: "skipped: budget"})},
	)
	if code := ta.exec("flow", "resume", "fb"); code != 1 || !strings.Contains(ta.errb.String(), "--budget-usd") {
		t.Errorf("resume without a higher budget: exit %d, %s", code, ta.errb)
	}
	if calls := ta.d.taken(); len(calls) != 0 {
		t.Errorf("a refused resume started a runner: %q", calls)
	}
	if code := ta.exec("flow", "resume", "fb", "--budget-usd", "-2"); code != 2 {
		t.Errorf("negative budget: exit %d", code)
	}
	if code := ta.exec("flow", "resume", "fb", "--budget-usd", "5"); code != 0 {
		t.Fatalf("resume --budget-usd 5: exit %d, %s", code, ta.errb)
	}
	f, err := st.GetFlow(context.Background(), "fb")
	if err != nil {
		t.Fatal(err)
	}
	o, _ := flow.ParseOptions(f.OptionsJSON)
	if f.State != flow.FlowPending || o.BudgetUSD != 5 {
		t.Errorf("after resume: %s, budget %v", f.State, o.BudgetUSD)
	}
	if b, _ := st.GetFlowTask(context.Background(), "fb", "b"); b.State != flow.TaskPending {
		t.Errorf("b = %s, want pending", b.State)
	}
	if calls := ta.d.taken(); len(calls) != 1 || !strings.HasPrefix(calls[0], "flow.start") {
		t.Errorf("calls = %q", calls)
	}
}

func TestFlowShowSpend(t *testing.T) {
	ta := newTestApp(t)
	st := ta.flowStore(t)
	at := time.Date(2026, 11, 30, 12, 3, 4, 0, time.Local)
	spend := flow.Spend{CostUSD: 0.412, Usage: flow.Usage{Input: 100_000, CacheRead: 82_400}, Calls: 7, Stalls: 2, Timeouts: 1,
		Events: []flow.LiveEvent{
			{At: at, Task: "hang", Stage: flow.StageWork, Kind: flow.EventStalled, Restart: 1, Detail: "work: stalled: no stream-json output for 10m0s; restarting (1/2)"},
			{At: at, Stage: flow.StagePlan, Kind: flow.EventTimeout, Detail: "plan: the planner did not finish \x1b[31mwithin 10m0s"},
		}}
	seedFlow(t, st, &store.Flow{ID: "fs", Goal: "g", Cwd: t.TempDir(), State: flow.FlowRunning,
		OptionsJSON: flow.Options{BudgetUSD: 1, BudgetTokens: 500_000, BudgetHard: true}.JSON(), SpendJSON: spend.JSON()})
	if code := ta.exec("flow", "show", "fs"); code != 0 {
		t.Fatalf("show: exit %d %s", code, ta.errb)
	}
	out := ta.out.String()
	for _, want := range []string{"Spent: $0.4120 of $1.00, 182.4k of 500k tokens (7 claude calls)", "budget-hard",
		"Liveness: 2 stall(s), 1 timeout(s)", "12:03:04 hang work: stalled", "12:03:04 (flow) plan: the planner did not finish"} {
		if !strings.Contains(out, want) {
			t.Errorf("show lacks %q:\n%s", want, out)
		}
	}
	if strings.ContainsRune(out, 0x1b) {
		t.Errorf("show prints control characters: %q", out)
	}
	if code := ta.exec("flow", "show", "fs", "--json"); code != 0 {
		t.Fatalf("show --json: exit %d", code)
	}
	var v flowView
	if err := json.Unmarshal(ta.out.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if s := v.Spend; s.CostUSD != 0.412 || s.Tokens != 182_400 || s.BudgetUSD != 1 || s.BudgetTokens != 500_000 || s.Stalls != 2 || len(s.Events) != 2 {
		t.Errorf("spend = %+v", s)
	}
}
