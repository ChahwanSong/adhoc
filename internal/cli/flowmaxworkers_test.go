package cli

import (
	"context"
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/flow"
	"github.com/ChahwanSong/adhoc/internal/store"
)

// TestFlowNewMaxWorkers: --max-workers sets the flow's cap; --max-par,
// its name before v0.10.4, still works; both with different values is a
// usage error; the help says what the cap counts.
func TestFlowNewMaxWorkers(t *testing.T) {
	ta := newTestApp(t)
	st := ta.flowStore(t)
	work := t.TempDir()
	if code := ta.exec("flow", "new", "goal", "--cwd", work, "--max-workers", "3"); code != 0 {
		t.Fatalf("--max-workers: exit %d: %s", code, ta.errb)
	}
	if o := ta.onlyFlowOptions(t, st); o.MaxWorkers != 3 {
		t.Errorf("--max-workers 3 -> %d", o.MaxWorkers)
	}

	ta2 := newTestApp(t)
	st2 := ta2.flowStore(t)
	if code := ta2.exec("flow", "new", "goal", "--cwd", work, "--max-par", "5"); code != 0 {
		t.Fatalf("--max-par: exit %d: %s", code, ta2.errb)
	}
	if o := ta2.onlyFlowOptions(t, st2); o.MaxWorkers != 5 {
		t.Errorf("--max-par 5 -> %d", o.MaxWorkers)
	}
	if code := ta2.exec("flow", "new", "goal", "--cwd", work, "--max-par", "5", "--max-workers", "2"); code != 2 ||
		!strings.Contains(ta2.errb.String(), "--max-workers") {
		t.Errorf("both flags: exit %d, %s", code, ta2.errb)
	}
	if code := ta2.exec("flow", "new", "goal", "--cwd", work, "--max-workers", "-1"); code != 2 {
		t.Errorf("--max-workers -1: exit %d", code)
	}

	if code := ta2.exec("flow", "new", "--help"); code != 0 && code != 2 {
		t.Fatalf("flow new --help: exit %d", code)
	}
	help := ta2.out.String() + ta2.errb.String()
	for _, want := range []string{"-max-workers", "most claude processes this flow runs at once", "CPUs/2", "old name of --max-workers", "glm-5.3"} {
		if !strings.Contains(help, want) {
			t.Errorf("flow new --help lacks %q:\n%s", want, help)
		}
	}
}

// TestFlowShowOldJournalMaxPar: a flow recorded before the rename (its
// options JSON says "maxPar") keeps its cap, and flow show calls it
// "max workers".
func TestFlowShowOldJournalMaxPar(t *testing.T) {
	ta := newTestApp(t)
	st := ta.flowStore(t)
	work := t.TempDir()
	seedFlow(t, st, &store.Flow{ID: "old1", Goal: "old flow", Cwd: work, State: flow.FlowDone,
		OptionsJSON: `{"maxPar":3,"model":"glm-5.3"}`})
	flows, err := st.ListFlows(context.Background())
	if err != nil || len(flows) != 1 {
		t.Fatalf("flows = %v, %v", flows, err)
	}
	if o, err := flow.ParseOptions(flows[0].OptionsJSON); err != nil || o.MaxWorkers != 3 || o.Model != "glm-5.3" {
		t.Errorf("old options -> %+v, %v", o, err)
	}
	if code := ta.exec("flow", "show", "old1"); code != 0 {
		t.Fatalf("show: exit %d %s", code, ta.errb)
	}
	if out := ta.out.String(); !strings.Contains(out, "max workers 3") || strings.Contains(out, "max-par") || !strings.Contains(out, "model glm-5.3") {
		t.Errorf("show of an old flow:\n%s", out)
	}
}

// TestFlowShowUnpricedBudget: a flow with a USD budget whose calls
// reported no cost (a gateway without prices) says the budget is not
// enforced, in flow show and its --json.
func TestFlowShowUnpricedBudget(t *testing.T) {
	ta := newTestApp(t)
	st := ta.flowStore(t)
	seedFlow(t, st, &store.Flow{ID: "gw1", Goal: "gateway flow", Cwd: t.TempDir(), State: flow.FlowDone,
		OptionsJSON: `{"budgetUsd":1,"model":"glm-5.3"}`, SpendJSON: `{"usage":{"input":40000},"calls":2,"unpricedCalls":2}`})
	if code := ta.exec("flow", "show", "gw1"); code != 0 {
		t.Fatalf("show: exit %d %s", code, ta.errb)
	}
	if out := ta.out.String(); !strings.Contains(out, flow.UnpricedNote) {
		t.Errorf("show lacks the unpriced note:\n%s", out)
	}
	if code := ta.exec("flow", "show", "gw1", "--json"); code != 0 || !strings.Contains(ta.out.String(), `"unpriced": true`) {
		t.Errorf("show --json: exit %d %s", code, ta.out)
	}
}
