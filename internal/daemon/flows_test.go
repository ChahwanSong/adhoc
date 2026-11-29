package daemon

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/flow"
	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/store"
	"github.com/ChahwanSong/adhoc/internal/tmux"
)

// flowStubMain stands in for `adhoc flow run <id>` in flow windows: it
// appends "<id>" to <StateDir>/flowstub.log and runs until
// <StateDir>/flowstub-<id>.exit exists, exiting with the code in it.
func flowStubMain(args []string) int {
	if len(args) != 2 || args[0] != "run" {
		return 2
	}
	p, err := paths.Resolve(os.Getenv)
	if err != nil {
		return 1
	}
	f, err := os.OpenFile(filepath.Join(p.StateDir, "flowstub.log"), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err == nil {
		f.WriteString(args[1] + "\n")
		f.Close()
	}
	exit := filepath.Join(p.StateDir, "flowstub-"+args[1]+".exit")
	for {
		if b, err := os.ReadFile(exit); err == nil {
			n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
			return n
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (e *testEnv) flowStubRuns() []string {
	b, _ := os.ReadFile(filepath.Join(e.p.StateDir, "flowstub.log"))
	return strings.Fields(string(b))
}

func (e *testEnv) stopFlowStub(id string, code int) {
	e.t.Helper()
	if err := os.WriteFile(filepath.Join(e.p.StateDir, "flowstub-"+id+".exit"), []byte(strconv.Itoa(code)), 0o600); err != nil {
		e.t.Fatal(err)
	}
}

// flowPane returns flow id's window pane, if any.
func (e *testEnv) flowPane(id string) (tmux.Pane, bool) {
	for _, p := range e.panes() {
		if p.Role == tmux.RoleFlow && p.WindowName == "flow-"+id {
			return p, true
		}
	}
	return tmux.Pane{}, false
}

func (e *testEnv) openStore() *store.Store {
	e.t.Helper()
	st, err := store.Open(e.p.DBFile)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { st.Close() })
	return st
}

func (e *testEnv) addFlow(st *store.Store, id, state string) {
	e.t.Helper()
	if err := st.CreateFlow(context.Background(), &store.Flow{ID: id, Goal: "g", Cwd: e.cwd, State: state}); err != nil {
		e.t.Fatal(err)
	}
}

func TestFlowStartWindow(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	st := e.openStore()
	e.addFlow(st, "fa", flow.FlowPending)

	var res rpc.FlowStartResult
	e.mustCall(rpc.MethodFlowStart, rpc.FlowStartParams{ID: "fa"}, &res)
	if !res.Started || res.Window == "" {
		t.Fatalf("flow.start = %+v", res)
	}
	p, ok := e.flowPane("fa")
	if !ok || p.WindowID != res.Window || p.SID != "" {
		t.Fatalf("flow pane = %+v %v", p, ok)
	}
	waitFor(t, 5*time.Second, "the runner to start", func() bool { return slices.Contains(e.flowStubRuns(), "fa") })
	// The flow window is hidden: the slot still shows the placeholder.
	if shown := e.global(tmux.OptShown); shown == p.ID {
		t.Error("the flow window was put in the slot")
	}

	// A second start leaves the running runner alone.
	var again rpc.FlowStartResult
	e.mustCall(rpc.MethodFlowStart, rpc.FlowStartParams{ID: "fa"}, &again)
	if again.Started || again.Window != res.Window {
		t.Errorf("second flow.start = %+v", again)
	}
	if n := len(e.flowStubRuns()); n != 1 {
		t.Errorf("runner started %d times", n)
	}
	for _, bad := range []string{"nope", "../x", ""} {
		if err := e.call(rpc.MethodFlowStart, rpc.FlowStartParams{ID: bad}, nil); err == nil {
			t.Errorf("flow.start %q succeeded", bad)
		}
	}

	// The runner ends: the status loop reaps its window.
	e.stopFlowStub("fa", 0)
	waitFor(t, 10*time.Second, "the flow window to be reaped", func() bool {
		_, ok := e.flowPane("fa")
		return !ok
	})
	// It can be started again (resume, approve).
	os.Remove(filepath.Join(e.p.StateDir, "flowstub-fa.exit"))
	e.mustCall(rpc.MethodFlowStart, rpc.FlowStartParams{ID: "fa"}, &res)
	if !res.Started {
		t.Errorf("restart = %+v", res)
	}
	waitFor(t, 5*time.Second, "the second runner", func() bool { return len(e.flowStubRuns()) == 2 })
	e.stopFlowStub("fa", 0)
}

func TestFlowRestore(t *testing.T) {
	e := newEnv(t)
	st := e.openStore()
	e.addFlow(st, "r1", flow.FlowRunning)
	e.addFlow(st, "r2", flow.FlowDone)
	e.addFlow(st, "r3", flow.FlowPlanning)
	e.addFlow(st, "r4", flow.FlowRunning)
	e.addFlow(st, "r5", flow.FlowNeedsApproval)
	// r4's runner works outside tmux (its lock is held).
	dir := filepath.Join(e.p.FlowsDir, "r4")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := os.OpenFile(filepath.Join(dir, "runner.lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}

	e.startDaemon()
	waitFor(t, 10*time.Second, "running flows to restart", func() bool {
		runs := e.flowStubRuns()
		return slices.Contains(runs, "r1") && slices.Contains(runs, "r3")
	})
	time.Sleep(300 * time.Millisecond)
	runs := e.flowStubRuns()
	slices.Sort(runs)
	if !slices.Equal(runs, []string{"r1", "r3"}) {
		t.Errorf("restarted flows = %q, want r1 r3", runs)
	}
	for _, id := range []string{"r1", "r3"} {
		if _, ok := e.flowPane(id); !ok {
			t.Errorf("no window for flow %s", id)
		}
	}

	// A daemon restart on the live server adopts the running windows.
	e.stopDaemon()
	e.startDaemon()
	time.Sleep(500 * time.Millisecond)
	if n := len(e.flowStubRuns()); n != 2 {
		t.Errorf("runners after a daemon restart = %d, want the 2 still running", n)
	}
	e.stopFlowStub("r1", 0)
	e.stopFlowStub("r3", 0)
}

func TestPromoteCreatesSession(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	sid := "55555555-5555-4555-8555-555555555555"
	proj := filepath.Join(e.p.ClaudeHome, "projects", "-work")
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, sid+".jsonl"), []byte(`{"type":"user","cwd":"/work"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var res rpc.NewResult
	e.mustCall(rpc.MethodSessionNew, rpc.NewParams{Name: "flow-pf-w", Cwd: e.cwd, Resume: sid}, &res)
	if res.ID == "" || res.ID == sid {
		t.Fatalf("session.new = %+v", res)
	}
	waitFor(t, 5*time.Second, "claude to start", func() bool { return len(e.starts(res.ID)) > 0 })
	start := e.starts(res.ID)[0]
	if i := slices.Index(start.Argv, "--resume"); i < 0 || i+1 >= len(start.Argv) || start.Argv[i+1] != sid {
		t.Errorf("argv = %q, want --resume %s", start.Argv, sid)
	}
	if slices.Contains(start.Argv, "--session-id") {
		t.Errorf("argv = %q starts a new conversation", start.Argv)
	}
	if start.Cwd != e.cwd {
		t.Errorf("cwd = %s, want %s", start.Cwd, e.cwd)
	}
	v, ok := view(e.state(), res.ID)
	if !ok || v.Name != "flow-pf-w" {
		t.Errorf("view = %+v %v", v, ok)
	}

	for name, p := range map[string]rpc.NewParams{
		"twice":         {Name: "again", Cwd: e.cwd, Resume: sid},
		"no transcript": {Name: "x", Cwd: e.cwd, Resume: "66666666-6666-4666-8666-666666666666"},
		"not a uuid":    {Name: "x", Cwd: e.cwd, Resume: "../etc"},
		"worktree":      {Name: "x", Cwd: e.cwd, Resume: sid, Worktree: true},
	} {
		if err := e.call(rpc.MethodSessionNew, p, nil); err == nil {
			t.Errorf("%s: session.new succeeded", name)
		}
	}
}

func TestFlowLiveUpdates(t *testing.T) {
	var l flowLive
	t0 := time.Unix(1000, 0)
	l.update(rpc.FlowUpdateParams{FlowID: "f", State: flow.FlowRunning, Detail: "level 1", At: t0})
	l.update(rpc.FlowUpdateParams{FlowID: "f", TaskID: "a", State: flow.TaskRunning, Detail: "work: Bash", At: t0.Add(time.Second)})
	// A late update does not undo a newer one.
	l.update(rpc.FlowUpdateParams{FlowID: "f", TaskID: "a", State: flow.TaskPending, At: t0})
	l.update(rpc.FlowUpdateParams{FlowID: "f", State: flow.FlowPlanning, At: t0.Add(-time.Second)})
	l.update(rpc.FlowUpdateParams{FlowID: "f", TaskID: "b", State: flow.TaskDone, Detail: strings.Repeat("가", 400), At: t0.Add(2 * time.Second)})
	f, ok := l.get("f")
	if !ok || f.State != flow.FlowRunning || f.Detail != "level 1" || !f.At.Equal(t0.Add(2*time.Second)) {
		t.Fatalf("flow = %+v %v", f, ok)
	}
	if a := f.Tasks["a"]; a.State != flow.TaskRunning || a.Detail != "work: Bash" {
		t.Errorf("task a = %+v", a)
	}
	if b := f.Tasks["b"].Detail; len(b) > maxLiveDetail+len("…") || !strings.HasSuffix(b, "…") {
		t.Errorf("task b detail not clipped: %d bytes", len(b))
	}
	// The copy is detached.
	f.Tasks["a"] = liveTask{State: "x"}
	if g, _ := l.get("f"); g.Tasks["a"].State != flow.TaskRunning {
		t.Error("get returned a shared map")
	}
	for i := range maxLiveFlows + 5 {
		l.update(rpc.FlowUpdateParams{FlowID: "x" + strconv.Itoa(i), State: flow.FlowRunning, At: t0.Add(time.Duration(i+10) * time.Second)})
	}
	if n := len(l.flows); n > maxLiveFlows {
		t.Errorf("%d flows kept, max %d", n, maxLiveFlows)
	}
	if _, ok := l.get("f"); ok {
		t.Error("the oldest flow was not evicted")
	}
}

func TestFlowUpdateRPC(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	at := time.Now()
	e.mustCall(rpc.MethodFlowUpdate, rpc.FlowUpdateParams{FlowID: "fu", TaskID: "a", State: flow.TaskRunning, Detail: "work", At: at}, nil)
	e.mustCall(rpc.MethodFlowUpdate, rpc.FlowUpdateParams{FlowID: "fu", State: flow.FlowDone}, nil)
	f, ok := e.d.flowsLive.get("fu")
	if !ok || f.State != flow.FlowDone || f.Tasks["a"].Detail != "work" || f.At.IsZero() {
		t.Errorf("live = %+v %v", f, ok)
	}
	if err := e.call(rpc.MethodFlowUpdate, rpc.FlowUpdateParams{FlowID: "../x", State: "x"}, nil); err == nil {
		t.Error("flow.update with an invalid id succeeded")
	}
}
