package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/flow"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/store"
)

// TestFlowBudgetAndStallNotifications: a flow that ends budget_exhausted
// is notified with what it spent, a worker the liveness watchdog stopped
// is notified from the runner's update, and the snapshot carries the
// spend, the budget and the liveness counts.
func TestFlowBudgetAndStallNotifications(t *testing.T) {
	e := newEnv(t)
	rec := &noteRecorder{}
	e.beforeRun = func(d *Daemon) {
		rec.install(d)
		d.flowPollActive, d.flowPollIdle = 100*time.Millisecond, 100*time.Millisecond
	}
	st := e.openStore()
	spend := flow.Spend{CostUSD: 1.2, Usage: flow.Usage{Input: 2000}, Calls: 3, Stalls: 1}
	if err := st.CreateFlow(context.Background(), &store.Flow{ID: "fb", Goal: "g", Cwd: e.cwd, State: flow.FlowRunning,
		OptionsJSON: flow.Options{BudgetUSD: 1}.JSON(), SpendJSON: spend.JSON()}); err != nil {
		t.Fatal(err)
	}
	e.addFlowTasks(st, "fb", "a=done", "b=running")
	e.startDaemon()
	waitFor(t, 5*time.Second, "fb in the snapshot", func() bool { _, ok := snapFlow(e.state(), "fb"); return ok })
	v, _ := snapFlow(e.state(), "fb")
	if v.CostUSD != 1.2 || v.Tokens != 2000 || v.BudgetUSD != 1 || v.Stalls != 1 {
		t.Errorf("view = %+v", v)
	}

	e.mustCall(rpc.MethodFlowUpdate, rpc.FlowUpdateParams{FlowID: "fb", TaskID: "b", State: flow.TaskRunning,
		Detail: "work: stalled: no stream-json output for 10m0s; restarting (1/2)", At: time.Now(), Event: flow.EventStalled}, nil)
	waitFor(t, 5*time.Second, "the stall notification", func() bool { return rec.count("task b stalled") == 1 })

	e.setTask(st, "fb", "b", func(t *store.FlowTask) { t.State = flow.TaskSkipped })
	if err := st.SetFlowState(context.Background(), "fb", flow.FlowBudgetExhausted, "budget exhausted"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "the budget notification", func() bool { return rec.count("budget exhausted") == 1 })
	for _, m := range rec.all() {
		if strings.Contains(m, "budget exhausted") && !strings.Contains(m, "$1.20 of $1.00") {
			t.Errorf("budget note = %q", m)
		}
	}
}
