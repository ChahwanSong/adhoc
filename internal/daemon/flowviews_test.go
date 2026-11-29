package daemon

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/flow"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/store"
)

// addFlowTasks gives flow id the tasks named in states ("a=running").
func (e *testEnv) addFlowTasks(st *store.Store, id string, states ...string) {
	e.t.Helper()
	var tasks []store.FlowTask
	for i, s := range states {
		name, state, _ := strings.Cut(s, "=")
		tasks = append(tasks, store.FlowTask{ID: name, Seq: i, Title: "do " + name, Role: "implementer", Kind: "write",
			State: state, Files: []string{name + ".go"}})
	}
	if err := st.ReplaceFlowTasks(context.Background(), id, tasks); err != nil {
		e.t.Fatal(err)
	}
}

func (e *testEnv) setTask(st *store.Store, flowID, id string, mod func(*store.FlowTask)) {
	e.t.Helper()
	t, err := st.GetFlowTask(context.Background(), flowID, id)
	if err != nil {
		e.t.Fatal(err)
	}
	mod(t)
	if err := st.PutFlowTask(context.Background(), t); err != nil {
		e.t.Fatal(err)
	}
}

func snapFlow(s rpc.Snapshot, id string) (rpc.FlowView, bool) {
	i := slices.IndexFunc(s.Flows, func(v rpc.FlowView) bool { return v.ID == id })
	if i < 0 {
		return rpc.FlowView{}, false
	}
	return s.Flows[i], true
}

func flowTask(v rpc.FlowView, id string) rpc.FlowTaskView {
	for _, t := range v.Tasks {
		if t.ID == id {
			return t
		}
	}
	return rpc.FlowTaskView{}
}

// TestFlowUpdateIngest: the journal's flows reach the snapshot (counts,
// tasks, approval rules); a runner's flow.update adds the live activity
// of a running task and the flow's stage at once; a task state change
// reported live makes the daemon read the journal again right away; the
// journal keeps the state when a live update is stale.
func TestFlowUpdateIngest(t *testing.T) {
	e := newEnv(t)
	e.beforeRun = func(d *Daemon) { d.flowPollActive, d.flowPollIdle = time.Hour, time.Hour }
	st := e.openStore()
	// Pending, not running: restoreFlows would start (and poke) a running one.
	e.addFlow(st, "fi", flow.FlowPending)
	e.addFlowTasks(st, "fi", "scan=done", "edit=running", "test=pending", "rm=needs_approval")
	e.setTask(st, "fi", "edit", func(t *store.FlowTask) { t.StartedAt = time.Now().Add(-time.Minute); t.SessionUUID = "u-1" })
	o := flow.Outcome{Result: flow.Result{Denials: []flow.Denial{{Tool: "Bash", Input: "rm -rf build"}}}}
	b, _ := json.Marshal(o)
	e.setTask(st, "fi", "rm", func(t *store.FlowTask) { t.ResultJSON = string(b) })
	e.addFlow(st, "old", flow.FlowDone)
	e.startDaemon()

	waitFor(t, 5*time.Second, "the journal's flows in the snapshot", func() bool {
		v, ok := snapFlow(e.state(), "fi")
		return ok && len(v.Tasks) == 4
	})
	time.Sleep(2 * flowPollGap) // no journal read is pending from here on
	s := e.state()
	v, _ := snapFlow(s, "fi")
	if v.State != flow.FlowPending || v.Done != 1 || v.Total != 4 || v.Goal != "g" || v.Running {
		t.Errorf("flow view = %+v", v)
	}
	if _, ok := snapFlow(s, "old"); !ok || len(s.Flows) != 2 {
		t.Errorf("flows = %+v", s.Flows)
	}
	if s.Flows[0].ID != "old" && s.Flows[1].ID != "old" {
		t.Error("finished flow missing")
	}
	if ed := flowTask(v, "edit"); ed.State != flow.TaskRunning || !ed.Session || ed.Role != "implementer" {
		t.Errorf("edit = %+v", ed)
	}
	if rm := flowTask(v, "rm"); !slices.Equal(rm.Approve, []string{"Bash(rm -rf build)"}) || rm.NeedsRule ||
		!strings.Contains(rm.Detail, "denied Bash: rm -rf build") {
		t.Errorf("rm = %+v", rm)
	}

	// Live activity: published without a journal read (polls are an hour
	// apart in this test).
	now := time.Now()
	e.mustCall(rpc.MethodFlowUpdate, rpc.FlowUpdateParams{FlowID: "fi", State: flow.FlowRunning, Detail: "level 2", At: now}, nil)
	e.mustCall(rpc.MethodFlowUpdate, rpc.FlowUpdateParams{FlowID: "fi", TaskID: "edit", State: flow.TaskRunning, Detail: "tool Edit", At: now}, nil)
	waitFor(t, 5*time.Second, "the live activity", func() bool {
		v, _ := snapFlow(e.state(), "fi")
		return v.Detail == "level 2" && flowTask(v, "edit").Detail == "tool Edit"
	})
	// An older activity does not replace it.
	e.mustCall(rpc.MethodFlowUpdate, rpc.FlowUpdateParams{FlowID: "fi", TaskID: "edit", State: flow.TaskRunning, Detail: "tool Read", At: now.Add(-time.Second)}, nil)

	// The runner finishes the task: it writes the journal, then reports
	// the new state, which makes the daemon read the journal now.
	e.setTask(st, "fi", "edit", func(t *store.FlowTask) {
		t.State = flow.TaskDone
		t.ResultJSON = `{"result":{"ok":true,"text":"edited a.go"}}`
	})
	e.mustCall(rpc.MethodFlowUpdate, rpc.FlowUpdateParams{FlowID: "fi", TaskID: "edit", State: flow.TaskDone, Detail: "done", At: time.Now()}, nil)
	waitFor(t, 5*time.Second, "the journal read after a live state change", func() bool {
		v, _ := snapFlow(e.state(), "fi")
		return v.Done == 2 && flowTask(v, "edit").State == flow.TaskDone
	})
	v, _ = snapFlow(e.state(), "fi")
	if ed := flowTask(v, "edit"); ed.Detail != "edited a.go" {
		t.Errorf("done task detail = %q, want the journal's result", ed.Detail)
	}

	// A live state the journal does not have (stale, e.g. sent before an
	// approval reset the task) never overrides the journal's.
	e.mustCall(rpc.MethodFlowUpdate, rpc.FlowUpdateParams{FlowID: "fi", TaskID: "test", State: flow.TaskFailed, Detail: "boom", At: time.Now()}, nil)
	time.Sleep(400 * time.Millisecond)
	v, _ = snapFlow(e.state(), "fi")
	if ts := flowTask(v, "test"); ts.State != flow.TaskPending || ts.Detail == "boom" {
		t.Errorf("stale live state shown: %+v", ts)
	}
}

// TestFlowNotifications: a flow reaching done, failed or needs_approval is
// notified once per transition, whether the journal or its runner (live)
// reports it first; flows already finished at startup and cancelled flows
// are not notified.
func TestFlowNotifications(t *testing.T) {
	e := newEnv(t)
	rec := &noteRecorder{}
	e.beforeRun = func(d *Daemon) {
		rec.install(d)
		d.flowPollActive, d.flowPollIdle = 100*time.Millisecond, 100*time.Millisecond
	}
	st := e.openStore()
	e.addFlow(st, "pre", flow.FlowDone)
	e.addFlow(st, "pre2", flow.FlowNeedsApproval)
	e.addFlow(st, "fa", flow.FlowRunning)
	e.addFlow(st, "fb", flow.FlowRunning)
	e.addFlow(st, "fc", flow.FlowRunning)
	e.addFlowTasks(st, "fa", "one=done", "two=running")
	e.addFlowTasks(st, "fb", "x=running")
	e.startDaemon()
	waitFor(t, 5*time.Second, "the flows in the snapshot", func() bool { return len(e.state().Flows) == 5 })

	// The journal reports fa done.
	e.setTask(st, "fa", "two", func(t *store.FlowTask) { t.State = flow.TaskDone })
	if err := st.SetFlowState(context.Background(), "fa", flow.FlowDone, ""); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "the done notification", func() bool { return rec.count("adhoc flow fa") == 1 })
	if m := rec.all(); !strings.Contains(m[0], "done: 2/2 tasks") || !strings.Contains(m[0], ": g") {
		t.Errorf("done note = %q", m[0])
	}

	// The runner reports fb waiting for approval before the journal read.
	e.mustCall(rpc.MethodFlowUpdate, rpc.FlowUpdateParams{FlowID: "fb", State: flow.FlowNeedsApproval, Detail: "1 task waits for approval", At: time.Now()}, nil)
	waitFor(t, 5*time.Second, "the needs_approval notification", func() bool { return rec.count("adhoc flow fb") == 1 })
	b, _ := json.Marshal(flow.Outcome{Result: flow.Result{Denials: []flow.Denial{{Tool: "Bash", Input: "rm x"}}}})
	e.setTask(st, "fb", "x", func(t *store.FlowTask) { t.State = flow.TaskNeedsApproval; t.ResultJSON = string(b) })
	if err := st.SetFlowState(context.Background(), "fb", flow.FlowNeedsApproval, ""); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "the journal to show fb waiting", func() bool {
		v, _ := snapFlow(e.state(), "fb")
		return v.State == flow.FlowNeedsApproval
	})

	// Failed (journal) and cancelled (not notified).
	if err := st.SetFlowState(context.Background(), "fc", flow.FlowFailed, "task two failed: \x1b[31mboom"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "the failed notification", func() bool { return rec.count("adhoc flow fc") == 1 })

	// A flow created while the daemon runs and cancelled is not notified.
	e.addFlow(st, "fd", flow.FlowRunning)
	waitFor(t, 5*time.Second, "fd in the snapshot", func() bool { _, ok := snapFlow(e.state(), "fd"); return ok })
	if err := st.SetFlowState(context.Background(), "fd", flow.FlowCancelled, "cancelled"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "fd cancelled in the snapshot", func() bool {
		v, _ := snapFlow(e.state(), "fd")
		return v.State == flow.FlowCancelled
	})
	time.Sleep(300 * time.Millisecond)
	for _, id := range []string{"pre:", "pre2:", "fd:"} {
		if n := rec.count("adhoc flow " + id); n != 0 {
			t.Errorf("flow %s notified %d times: %q", id, n, rec.all())
		}
	}
	if n := rec.count("adhoc flow fa"); n != 1 {
		t.Errorf("fa notified %d times", n)
	}
	if n := rec.count("adhoc flow fb"); n != 1 {
		t.Errorf("fb notified %d times (live, then the journal)", n)
	}
	for _, m := range rec.all() {
		if strings.Contains(m, "\x1b") {
			t.Errorf("note with an escape: %q", m)
		}
	}
}

// TestFlowObserve: the transition rules of flow notifications.
func TestFlowObserve(t *testing.T) {
	t0 := time.Unix(5000, 0)
	fv := newFlowViews(t0)
	view := func(id, state string, created time.Time) rpc.FlowView {
		return rpc.FlowView{ID: id, State: state, Created: created}
	}
	// First read: nothing already finished is notified.
	_, notes := fv.set([]rpc.FlowView{view("a", flow.FlowDone, t0.Add(-time.Hour)), view("b", flow.FlowRunning, t0.Add(-time.Hour))})
	if len(notes) != 0 {
		t.Fatalf("first read notified %+v", notes)
	}
	// b finishes; c appears already failed (created after the start).
	changed, notes := fv.set([]rpc.FlowView{view("a", flow.FlowDone, t0.Add(-time.Hour)), view("b", flow.FlowDone, t0.Add(-time.Hour)),
		view("c", flow.FlowFailed, t0.Add(time.Minute)), view("old", flow.FlowFailed, t0.Add(-time.Minute))})
	if !changed || len(notes) != 2 || notes[0].ID != "b" || notes[1].ID != "c" {
		t.Fatalf("second read: changed %v, notes %+v", changed, notes)
	}
	if changed, notes := fv.set(fv.get()); changed || len(notes) != 0 {
		t.Errorf("same read: changed %v, notes %+v", changed, notes)
	}
	// Live: b resumed and waiting again; a live report of an unknown flow
	// notifies; repeating a state does not; cancelled never does.
	if fv.observe("b", flow.FlowRunning) {
		t.Error("running notified")
	}
	if !fv.observe("b", flow.FlowNeedsApproval) {
		t.Error("needs_approval after running not notified")
	}
	if fv.observe("b", flow.FlowNeedsApproval) {
		t.Error("repeated state notified")
	}
	if !fv.observe("new", flow.FlowDone) {
		t.Error("a live done of a flow not read yet not notified")
	}
	if fv.observe("b", flow.FlowCancelled) {
		t.Error("cancelled notified")
	}
}

// TestFlowSnapshotOverlay: live activity shows only on running tasks of
// unfinished flows, and never changes the cached journal views.
func TestFlowSnapshotOverlay(t *testing.T) {
	d := &Daemon{flows: newFlowViews(time.Unix(0, 0))}
	t0 := time.Unix(1000, 0)
	d.flows.set([]rpc.FlowView{
		{ID: "f", State: flow.FlowRunning, Created: t0, Tasks: []rpc.FlowTaskView{
			{ID: "a", State: flow.TaskRunning, Detail: "", Started: t0},
			{ID: "b", State: flow.TaskDone, Detail: "result"},
		}},
		{ID: "g", State: flow.FlowDone, Created: t0},
	})
	d.flowsLive.update(rpc.FlowUpdateParams{FlowID: "f", State: flow.FlowRunning, Detail: "integrate", At: t0.Add(time.Second)})
	d.flowsLive.update(rpc.FlowUpdateParams{FlowID: "f", TaskID: "a", State: flow.TaskRunning, Detail: "tool Bash", At: t0.Add(time.Second)})
	d.flowsLive.update(rpc.FlowUpdateParams{FlowID: "f", TaskID: "b", State: flow.TaskRunning, Detail: "stale", At: t0.Add(time.Second)})
	d.flowsLive.update(rpc.FlowUpdateParams{FlowID: "g", State: flow.FlowRunning, Detail: "stage", At: t0.Add(time.Second)})
	out := d.flowSnapshot()
	if out[0].Detail != "integrate" || out[0].Tasks[0].Detail != "tool Bash" || out[0].Tasks[1].Detail != "result" ||
		out[0].Tasks[1].State != flow.TaskDone {
		t.Errorf("overlay = %+v", out[0])
	}
	if out[1].Detail != "" || out[1].State != flow.FlowDone {
		t.Errorf("finished flow overlaid: %+v", out[1])
	}
	if c := d.flows.get(); c[0].Detail != "" || c[0].Tasks[0].Detail != "" {
		t.Errorf("cached views modified: %+v", c[0])
	}
}
