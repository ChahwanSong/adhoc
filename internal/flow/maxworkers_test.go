package flow

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/store"
)

// TestOldJournalMaxParRuns: a flow recorded before max-par became max
// workers (options JSON {"maxPar":1}) still runs with that cap: with one
// slot the tasks start in plan order (p3 before p4), which more slots
// would not give. New options keep writing "maxPar".
func TestOldJournalMaxParRuns(t *testing.T) {
	if !strings.Contains(Options{MaxWorkers: 2}.JSON(), `"maxPar":2`) {
		t.Errorf("Options JSON = %s, want the maxPar key", Options{MaxWorkers: 2}.JSON())
	}
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("p1", "explorer", KindRead, "FAKE work sleep 50", nil),
		ptask("p2", "explorer", KindRead, "x", nil),
		ptask("p3", "explorer", KindRead, "x", []string{"p1"}),
		ptask("p4", "explorer", KindRead, "x", nil),
	}})
	f := &store.Flow{ID: "oldmp", Goal: "demo goal", Cwd: h.repo, State: FlowPending, OptionsJSON: `{"maxPar":1}`}
	if err := h.store.CreateFlow(context.Background(), f); err != nil {
		t.Fatal(err)
	}
	if err, _ := h.run(context.Background(), "oldmp"); err != nil {
		t.Fatal(err)
	}
	h.wantFlowState("oldmp", FlowDone)
	var got []string
	for _, c := range stageCalls(h.fake.calls(t), StageWork, "") {
		got = append(got, c.Task)
	}
	if want := []string{"p1", "p2", "p3", "p4"}; !slices.Equal(got, want) {
		t.Errorf("start order = %v, want %v (one worker slot)", got, want)
	}
}
