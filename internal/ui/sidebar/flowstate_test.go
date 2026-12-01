package sidebar

import (
	"testing"

	"github.com/ChahwanSong/adhoc/internal/flow"
	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// TestShownTaskState: a task stored running shows as interrupted once no
// runner holds its flow (field demo flow I6), and a narrow flow row keeps
// a short state word (flow I7).
func TestShownTaskState(t *testing.T) {
	task := rpc.FlowTaskView{ID: "a", State: flow.TaskRunning}
	if got := shownTaskState(rpc.FlowView{State: flow.FlowRunning, Running: true}, task); got != flow.TaskRunning {
		t.Errorf("held by a runner: %q", got)
	}
	if got := shownTaskState(rpc.FlowView{State: flow.FlowCancelled}, task); got != taskInterrupted {
		t.Errorf("cancelled flow: %q", got)
	}
	if got := shownTaskState(rpc.FlowView{State: flow.FlowCancelled}, rpc.FlowTaskView{State: flow.TaskDone}); got != flow.TaskDone {
		t.Errorf("done task: %q", got)
	}
	if got := shortStateWords(flow.FlowBudgetExhausted); got != "budget" {
		t.Errorf("short budget_exhausted = %q", got)
	}
}
