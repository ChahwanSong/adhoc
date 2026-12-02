package flow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/store"
)

// runnerMain is `adhoc flow run` for TestCancelStopsWorkers: the test
// binary runs one flow with RunExclusive until it ends or gets SIGTERM.
func runnerMain() int {
	st, err := store.Open(os.Getenv("FLOWRUNNER_DB"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer st.Close()
	e := &Engine{Store: st, Claude: os.Getenv("FLOWRUNNER_CLAUDE"), Dir: os.Getenv("FLOWRUNNER_DIR"),
		MaxWorkers: 4, GlobalSlots: 64, KillGrace: 300 * time.Millisecond}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if err := e.RunExclusive(ctx, os.Getenv("FLOWRUNNER_ID"), nil); err != nil {
		fmt.Fprintln(os.Stderr, "runner:", err)
		return 3
	}
	return 0
}

func (h *harness) journal() *Journal { return &Journal{Store: h.store, Dir: h.engine.Dir} }

// waitTask polls the journal until cond holds for task id of flow.
func (h *harness) waitTask(flow, id string, what string, cond func(t *store.FlowTask) bool) *store.FlowTask {
	h.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		if t, ok := h.tasks(flow)[id]; ok && cond(t) {
			return t
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestJournalResume(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("w1", "implementer", KindWrite, "FAKE work write a.txt A", nil, "a.txt"),
		ptask("r1", "explorer", KindRead, "x", nil),
		ptask("r2", "explorer", KindRead, "FAKE work crash-once", nil),
		ptask("w2", "implementer", KindWrite, "FAKE work write b.txt B\nFAKE work sleep 60000", []string{"w1"}, "b.txt"),
	}})
	h.newFlow("jr", Options{})

	// First run: the "reboot" kills it while w2 works.
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		err, _ := h.run(ctx, "jr")
		errc <- err
	}()
	w2 := h.waitTask("jr", "w2", "w2 to work", func(t *store.FlowTask) bool {
		if t.State != TaskRunning || t.Worktree == "" {
			return false
		}
		_, err := os.Stat(filepath.Join(t.Worktree, "b.txt"))
		return err == nil
	})
	cancel()
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Fatalf("first run = %v", err)
	}
	ts := h.tasks("jr")
	if ts["w1"].State != TaskDone || ts["r1"].State != TaskDone || ts["r2"].State != TaskFailed || ts["w2"].State != TaskRunning {
		t.Fatalf("after the kill: w1=%s r1=%s r2=%s w2=%s", ts["w1"].State, ts["r1"].State, ts["r2"].State, ts["w2"].State)
	}
	if st := h.flow("jr").State; st != FlowRunning {
		t.Fatalf("flow state after the kill = %s", st)
	}

	j := h.journal()
	f, err := j.Resume(context.Background(), "jr")
	if err != nil {
		t.Fatal(err)
	}
	ts = h.tasks("jr")
	if f.State != FlowPending || ts["r2"].State != TaskPending || ts["r2"].Attempt != 0 || ts["w2"].State != TaskRunning || ts["w1"].State != TaskDone {
		t.Fatalf("after Resume: flow=%s r2=%s/%d w2=%s w1=%s", f.State, ts["r2"].State, ts["r2"].Attempt, ts["w2"].State, ts["w1"].State)
	}

	if err, _ := h.run(context.Background(), "jr"); err != nil {
		t.Fatal(err)
	}
	h.wantFlowState("jr", FlowDone)
	calls := h.fake.calls(t)
	if n := len(stageCalls(calls, StageWork, "w1")); n != 1 {
		t.Errorf("w1 ran %d times, want 1 (done tasks are skipped)", n)
	}
	if n := len(stageCalls(calls, StageWork, "r1")); n != 1 {
		t.Errorf("r1 ran %d times, want 1", n)
	}
	r2 := stageCalls(calls, StageWork, "r2")
	if len(r2) != 2 || r2[1].Resume || r2[1].Session == r2[0].Session {
		t.Errorf("r2 calls = %+v, want a fresh second run", r2)
	}
	// The killed first worker logged nothing (the fake logs on exit).
	w2calls := stageCalls(calls, StageWork, "w2")
	if len(w2calls) != 1 {
		t.Fatalf("w2 logged %d runs, want the resumed one", len(w2calls))
	}
	res := w2calls[0]
	if !res.Resume || res.Session != w2.SessionUUID {
		t.Errorf("w2 second run: resume=%v session=%s, want --resume %s", res.Resume, res.Session, w2.SessionUUID)
	}
	if res.Cwd != w2.Worktree {
		t.Errorf("w2 resumed in %s, want its worktree %s reused", res.Cwd, w2.Worktree)
	}
	if !strings.Contains(res.Prompt, "시스템 재시작") || strings.Contains(res.Prompt, "FAKE") {
		t.Errorf("resume prompt = %q", res.Prompt)
	}
	if tk := h.tasks("jr")["w2"]; tk.Attempt != 1 || tk.Worktree != w2.Worktree {
		t.Errorf("w2 attempt %d worktree %s", tk.Attempt, tk.Worktree)
	}
	// The interrupted work (b.txt, written before the kill) was committed
	// and merged like any other.
	fl := h.flow("jr")
	for _, name := range []string{"a.txt", "b.txt"} {
		if _, err := os.Stat(filepath.Join(fl.Worktree, name)); err != nil {
			t.Errorf("flow worktree lacks %s: %v", name, err)
		}
	}
	// w2 reused its worktree (no flow-jr-w2-2), which the done flow then
	// removed with the others.
	for _, l := range strings.Split(git(t, h.repo, "worktree", "list", "--porcelain"), "\n") {
		if strings.HasPrefix(l, "worktree ") && strings.Contains(l, "flow-jr-w") {
			t.Errorf("task worktree left after the flow is done: %s", l)
		}
	}

	// A done flow is not resumed.
	if _, err := j.Resume(context.Background(), "jr"); !errors.Is(err, ErrNotResumable) {
		t.Errorf("Resume(done) = %v", err)
	}
}

func TestNeedsApproval(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("clean", "implementer", KindWrite, "FAKE work write x.txt X\nFAKE work deny rm -rf build", nil, "x.txt"),
		ptask("after", "explorer", KindRead, "x", []string{"clean"}),
		ptask("other", "explorer", KindRead, "x", nil),
	}})
	h.newFlow("na", Options{})
	if err, _ := h.run(context.Background(), "na"); err != nil {
		t.Fatal(err)
	}
	h.wantFlowState("na", FlowNeedsApproval)
	clean := h.tasks("na")["clean"]
	ctx := context.Background()
	j := h.journal()

	if _, err := j.Approve(ctx, "na", "other", nil); err == nil {
		t.Error("approving a done task succeeded")
	}
	res, err := j.Approve(ctx, "na", "clean", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.Rules, []string{"Bash(rm -rf build)"}) || !res.Start {
		t.Fatalf("Approve = %+v", res)
	}
	f := h.flow("na")
	opts, _ := ParseOptions(f.OptionsJSON)
	// The rule is approved for the task's role only.
	if f.State != FlowPending || len(opts.Allow) != 0 || !slices.Equal(opts.RoleAllow["implementer"], []string{"Bash(rm -rf build)"}) {
		t.Fatalf("flow after approve: %s allow %q role allow %q", f.State, opts.Allow, opts.RoleAllow)
	}
	ts := h.tasks("na")
	if ts["clean"].State != TaskPending || ts["after"].State != TaskPending || ts["other"].State != TaskDone {
		t.Fatalf("after approve: clean=%s after=%s other=%s", ts["clean"].State, ts["after"].State, ts["other"].State)
	}
	// Approving twice adds the rule once.
	if _, err := j.Approve(ctx, "na", "clean", nil); err == nil {
		t.Error("approving a pending task succeeded")
	}

	if err := h.engine.RunExclusive(ctx, "na", nil); err != nil {
		t.Fatal(err)
	}
	h.wantFlowState("na", FlowDone)
	calls := h.fake.calls(t)
	cw := stageCalls(calls, StageWork, "clean")
	if len(cw) != 2 {
		t.Fatalf("clean ran %d times, want 2", len(cw))
	}
	again := cw[1]
	if !again.Resume || again.Session != clean.SessionUUID {
		t.Errorf("approved run: resume=%v session=%s, want --resume %s", again.Resume, again.Session, clean.SessionUUID)
	}
	if i := slices.Index(again.Argv, "--allowedTools"); i < 0 || !slices.Contains(again.Argv[i:], "Bash(rm -rf build)") {
		t.Errorf("approved run argv lacks the rule: %q", again.Argv)
	}
	if !strings.Contains(again.Prompt, "approved") || !strings.Contains(again.Prompt, "Bash(rm -rf build)") {
		t.Errorf("approved prompt = %q", again.Prompt)
	}
	if n := len(stageCalls(calls, StageWork, "other")); n != 1 {
		t.Errorf("other ran %d times; only the approved task re-runs", n)
	}
	if n := len(stageCalls(calls, StageWork, "after")); n != 1 {
		t.Errorf("after ran %d times, want 1", n)
	}
	if n := len(stageCalls(calls, StageVerify, "clean")); n != 1 {
		t.Errorf("clean reviewed %d times, want 1", n)
	}
	tk := h.tasks("na")["clean"]
	if tk.Attempt != 1 {
		t.Errorf("clean attempt = %d; an approval is no new attempt", tk.Attempt)
	}
	if o, _ := DecodeOutcome(tk.ResultJSON); len(o.Approved) != 0 || !o.Result.OK {
		t.Errorf("clean outcome after the run = %+v", o)
	}
	// The rule was approved for the implementer role: the explorer that
	// runs next does not get it.
	for _, c := range stageCalls(calls, StageWork, "after") {
		if slices.Contains(c.Argv, "Bash(rm -rf build)") {
			t.Errorf("after (explorer) got the implementer's approved rule: %q", c.Argv)
		}
	}
	if _, err := os.Stat(filepath.Join(h.flow("na").Worktree, "x.txt")); err != nil {
		t.Errorf("the approved task's work was not integrated: %v", err)
	}
	// The second run appended its logs instead of overwriting the first's.
	logs, _ := filepath.Glob(filepath.Join(LogDir(h.engine.Dir, "na"), "*.jsonl"))
	if len(logs) != len(calls) {
		t.Errorf("%d logs for %d claude calls: %q", len(logs), len(calls), logs)
	}
	seqs := map[string]bool{}
	for _, l := range logs {
		seq, _, _ := strings.Cut(filepath.Base(l), "-")
		if seqs[seq] {
			t.Errorf("log number %s used twice: %q", seq, logs)
		}
		seqs[seq] = true
	}
}

func TestApproveWhileRunning(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("den", "explorer", KindRead, "FAKE work deny curl example.invalid", nil),
		ptask("slow", "explorer", KindRead, "FAKE work sleep 1500", nil),
	}})
	h.newFlow("aw", Options{})
	ctx := context.Background()
	errc := make(chan error, 1)
	go func() { errc <- h.engine.RunExclusive(ctx, "aw", nil) }()
	h.waitTask("aw", "den", "den to wait for approval", func(t *store.FlowTask) bool { return t.State == TaskNeedsApproval })
	j := h.journal()
	if !j.RunnerActive("aw") {
		t.Fatal("RunnerActive = false during the run")
	}
	res, err := j.Approve(ctx, "aw", "den", []string{"Bash(curl *)"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Start {
		t.Error("Approve asked for a new runner while one is active")
	}
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	h.wantFlowState("aw", FlowDone)
	if j.RunnerActive("aw") {
		t.Error("RunnerActive after the runner returned")
	}
	den := stageCalls(h.fake.calls(t), StageWork, "den")
	if len(den) != 2 || !den[1].Resume || !slices.Contains(den[1].Argv, "Bash(curl *)") {
		t.Errorf("den calls = %+v", den)
	}
}

func TestRunExclusive(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{ptask("a", "explorer", KindRead, "x", nil)}})
	h.newFlow("ex", Options{})
	ctx := context.Background()
	j := h.journal()
	lock, err := j.acquireRunner(ctx, "ex")
	if err != nil {
		t.Fatal(err)
	}
	if pid, ok := j.runnerPID("ex"); ok || pid != 0 {
		t.Errorf("runnerPID of our own process = %d %v, want none", pid, ok)
	}
	sctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	if err := h.engine.RunExclusive(sctx, "ex", nil); err == nil {
		t.Error("a second runner ran")
	}
	cancel()
	lock.release()
	if err := h.engine.RunExclusive(ctx, "ex", nil); err != nil {
		t.Fatal(err)
	}
	h.wantFlowState("ex", FlowDone)
	if err := h.engine.RunExclusive(ctx, "ex", nil); !errors.Is(err, ErrNotResumable) {
		t.Errorf("RunExclusive(done) = %v", err)
	}
	if err := (&Engine{Store: h.store}).RunExclusive(ctx, "ex", nil); err == nil {
		t.Error("RunExclusive without Dir succeeded")
	}
	if j.RunnerActive("../x") || j.RunnerActive("nope") {
		t.Error("RunnerActive of an invalid or unknown flow")
	}
}

// startRunner starts the test binary as `adhoc flow run id`.
func (h *harness) startRunner(id string) *exec.Cmd {
	h.t.Helper()
	exe, err := os.Executable()
	if err != nil {
		h.t.Fatal(err)
	}
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), "FLOWRUNNER_MODE=1", "FLOWRUNNER_DB="+h.dbPath, "FLOWRUNNER_DIR="+h.engine.Dir,
		"FLOWRUNNER_CLAUDE="+h.fake.claude, "FLOWRUNNER_ID="+id, "GORACE=atexit_sleep_ms=0")
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	})
	return cmd
}

func waitFile(t *testing.T, p string) int {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		if b, err := os.ReadFile(p); err == nil {
			if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
				return n
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", p)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestCancelStopsWorkers(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("h1", "explorer", KindRead, "FAKE work spawn-sleep", nil),
		ptask("h2", "explorer", KindRead, "FAKE work spawn-sleep", nil),
	}})
	h.newFlow("cx", Options{})
	runner := h.startRunner("cx")
	var pids []int
	for _, task := range []string{"h1", "h2"} {
		pids = append(pids, waitFile(t, filepath.Join(h.fake.dir, "pid-"+task+".pid")),
			waitFile(t, filepath.Join(h.fake.dir, "child-"+task+".pid")))
	}
	j := h.journal()
	if !j.RunnerActive("cx") {
		t.Fatal("the runner holds no lock")
	}
	if pid, ok := j.runnerPID("cx"); !ok || pid != runner.Process.Pid {
		t.Fatalf("runnerPID = %d %v, want %d", pid, ok, runner.Process.Pid)
	}
	exited := make(chan error, 1)
	go func() { exited <- runner.Wait() }()

	res, err := j.Cancel(context.Background(), "cx", 500*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if !res.RunnerStopped || res.State != FlowCancelled {
		t.Errorf("Cancel = %+v", res)
	}
	select {
	case <-exited:
	case <-time.After(10 * time.Second):
		t.Fatal("the runner did not exit")
	}
	for _, pid := range pids {
		waitGone(t, pid)
	}
	f := h.flow("cx")
	if f.State != FlowCancelled || !strings.Contains(f.Error, "cancelled") {
		t.Errorf("flow after cancel: %s %q", f.State, f.Error)
	}
	for id, tk := range h.tasks("cx") {
		if tk.State != TaskRunning || tk.SessionUUID == "" {
			t.Errorf("task %s after cancel: %s %q (want running with its session, for a resume)", id, tk.State, tk.SessionUUID)
		}
	}
	// A cancelled flow is not run again by accident, but resumes.
	if err := h.engine.RunExclusive(context.Background(), "cx", nil); !errors.Is(err, ErrNotResumable) {
		t.Errorf("RunExclusive(cancelled) = %v", err)
	}
	if _, err := j.Resume(context.Background(), "cx"); err != nil {
		t.Errorf("Resume(cancelled) = %v", err)
	}
}

// startGroup starts sh -c script in a process group of its own with env.
func startGroup(t *testing.T, script string, env ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("sh", "-c", script)
	cmd.Env = append(os.Environ(), env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-done
	})
	return cmd
}

func TestCancelKillsOrphanedWorkers(t *testing.T) {
	h := newHarness(t)
	f := h.newFlow("cy", Options{})
	f.State = FlowRunning
	if err := h.store.UpdateFlow(context.Background(), f); err != nil {
		t.Fatal(err)
	}
	// A worker left behind by a runner that was SIGKILLed; it ignores
	// SIGTERM, so only the SIGKILL after the grace ends it.
	scope := EnvFlowScope + "=" + flowScope(h.engine.Dir)
	orphan := startGroup(t, `trap "" TERM; while :; do sleep 0.05; done`, EnvFlow+"=cy", scope)
	// Another flow's worker is left alone.
	other := startGroup(t, `exec sleep 60`, EnvFlow+"=cz", scope)
	// So is a worker of a flow with the same id run by another adhoc
	// instance (another flow data directory, e.g. a second ADHOC_HOME or a
	// concurrent test run): it must never be stopped from here.
	foreign := startGroup(t, `exec sleep 60`, EnvFlow+"=cy", EnvFlowScope+"="+flowScope(t.TempDir()))
	time.Sleep(100 * time.Millisecond)
	if g := workerGroups(h.engine.Dir, "cy"); !slices.Equal(g, []int{orphan.Process.Pid}) {
		t.Fatalf("workerGroups = %v, want [%d]", g, orphan.Process.Pid)
	}
	t.Cleanup(func() {
		if syscall.Kill(foreign.Process.Pid, 0) != nil {
			t.Errorf("another instance's worker with the same flow id was killed")
		}
	})
	start := time.Now()
	res, err := h.journal().Cancel(context.Background(), "cy", 300*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if res.RunnerStopped || res.Groups != 1 || res.State != FlowCancelled {
		t.Errorf("Cancel = %+v", res)
	}
	if time.Since(start) < 300*time.Millisecond {
		t.Error("SIGKILL came before the grace")
	}
	if groupAlive(orphan.Process.Pid) {
		t.Error("the orphaned worker survived")
	}
	if !groupAlive(other.Process.Pid) {
		t.Error("another flow's worker was killed")
	}
	if st := h.flow("cy").State; st != FlowCancelled {
		t.Errorf("state = %s", st)
	}
	h.wantFlowState("cy", FlowCancelled)
	// A done flow cannot be cancelled.
	f = h.flow("cy")
	f.State = FlowDone
	h.store.UpdateFlow(context.Background(), f)
	if _, err := h.journal().Cancel(context.Background(), "cy", time.Millisecond); err == nil {
		t.Error("cancelled a done flow")
	}
}

func TestPromoteTarget(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	f := h.newFlow("pr", Options{})
	f.Worktree = t.TempDir()
	if err := h.store.UpdateFlow(ctx, f); err != nil {
		t.Fatal(err)
	}
	sid := "33333333-3333-4333-8333-333333333333"
	wwt := t.TempDir()
	err := h.store.ReplaceFlowTasks(ctx, "pr", []store.FlowTask{
		{ID: "w", Title: "W", Role: "implementer", Kind: KindWrite, State: TaskDone, SessionUUID: sid, Worktree: wwt},
		{ID: "gone", Seq: 4, Title: "G", Role: "implementer", Kind: KindWrite, State: TaskDone, SessionUUID: sid, Worktree: filepath.Join(wwt, "removed")},
		{ID: "r", Seq: 1, Title: "R", Role: "reviewer", Kind: KindRead, Deps: []string{"w"}, State: TaskFailed, SessionUUID: sid},
		{ID: "plain", Seq: 2, Title: "P", Role: "explorer", Kind: KindRead, State: TaskRunning, SessionUUID: sid},
		{ID: "new", Seq: 3, Title: "N", Role: "explorer", Kind: KindRead, State: TaskPending},
	})
	if err != nil {
		t.Fatal(err)
	}
	j := h.journal()
	// r depends on a write task: it ran in its snapshot of the flow branch.
	if err := os.MkdirAll(SnapshotDir(f, "r"), 0o755); err != nil {
		t.Fatal(err)
	}
	for task, want := range map[string]string{"w": wwt, "r": SnapshotDir(f, "r"), "plain": h.repo} {
		p, err := j.PromoteTarget(ctx, "pr", task)
		if err != nil {
			t.Fatalf("%s: %v", task, err)
		}
		if p.Cwd != want || p.SessionUUID != sid || p.Name != "flow-pr-"+task {
			t.Errorf("%s: %+v, want cwd %s", task, p, want)
		}
	}
	if _, err := j.PromoteTarget(ctx, "pr", "new"); err == nil {
		t.Error("promoted a task that never ran")
	}
	// A done flow removed the task's worktree: claude would not find the
	// session anywhere else.
	if _, err := j.PromoteTarget(ctx, "pr", "gone"); err == nil || !strings.Contains(err.Error(), "no longer exists") {
		t.Errorf("promote with a removed worktree: %v", err)
	}
	if _, err := j.PromoteTarget(ctx, "pr", "nope"); err == nil {
		t.Error("promoted an unknown task")
	}
	lock, err := j.acquireRunner(ctx, "pr")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.release()
	if _, err := j.PromoteTarget(ctx, "pr", "plain"); err == nil {
		t.Error("promoted a task whose worker is running")
	}
}

func TestApprovalRules(t *testing.T) {
	rules, skipped := ApprovalRules([]Denial{
		{Tool: "Bash", Input: "rm -rf build"},
		{Tool: "Bash", Input: " rm -rf build "},
		{Tool: "Write", Input: "/etc/x"},         // an edit outside the worker's directory: never automatic
		{Tool: "Edit", Input: "/home/u/.bashrc"}, // the same
		{Tool: "Bash", Input: "rm *.o"},          // '*' is a wildcard in a rule: Bash(rm *.o) allows rm -rf ~ x.o
		{Tool: "WebFetch", Input: "https://pkg.go.dev/fmt?x=1"},
		{Tool: "mcp__srv__tool", Input: "{}"},
		{Tool: "Bash", Input: "echo a\necho b"},
		{Tool: "Bash"},
		{Tool: "bad name"},
		// A read outside the directory gets a rule for that path only,
		// never a bare Read/Grep/Glob that would read ~/.ssh.
		{Tool: "Read", Input: "/etc/hosts"},
		{Tool: "Grep", Input: "/usr/share/doc/"},
		{Tool: "Glob", Input: "/home/u/**/*.go"}, // a pattern: no automatic rule
		{Tool: "Read", Input: "notes.txt"},       // relative: no automatic rule
	})
	if want := []string{"Bash(rm -rf build)", "WebFetch(domain:pkg.go.dev)", "mcp__srv__tool", "Read(//etc/hosts)", "Read(//usr/share/doc/**)"}; !slices.Equal(rules, want) {
		t.Errorf("rules = %q, want %q", rules, want)
	}
	if len(skipped) != 8 {
		t.Errorf("skipped = %+v", skipped)
	}
	for _, bad := range []string{"", " ", "Bash(a\nb)", "--yolo"} {
		if checkRule(bad) == nil {
			t.Errorf("checkRule(%q) = nil", bad)
		}
	}
}

// TestApproveGuardDenied: a command the guard denies in flows cannot be
// approved (the task would come straight back to needs_approval).
func TestApproveGuardDenied(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.newFlow("ag", Options{})
	out := outcomeJSON(Outcome{Result: Result{Class: ClassDenied, Denials: []Denial{{Tool: "Bash", Input: "git push origin main"}}}})
	if err := h.store.ReplaceFlowTasks(ctx, "ag", []store.FlowTask{
		{ID: "p", Title: "P", Role: "git-steward", Kind: KindWrite, State: TaskNeedsApproval, ResultJSON: out},
	}); err != nil {
		t.Fatal(err)
	}
	_, err := h.journal().Approve(ctx, "ag", "p", nil)
	if err == nil || !strings.Contains(err.Error(), "guard denies") {
		t.Fatalf("Approve = %v", err)
	}
	if _, err := h.journal().Approve(ctx, "ag", "p", []string{"Bash(rm -rf ~)"}); err == nil {
		t.Error("an explicit rule for a guard-denied command was approved")
	}
	// A wildcard rule whose fixed words the guard denies is refused too
	// (field demo flow I5); one the guard allows for some matches is not
	// judged by its wildcard.
	if _, err := h.journal().Approve(ctx, "ag", "p", []string{"Bash(git push *)"}); err == nil || !strings.Contains(err.Error(), "guard denies") {
		t.Errorf("Approve(Bash(git push *)) = %v", err)
	}
	if err := guardDenies("Bash(rm -rf *)", h.repo); err != nil {
		t.Errorf("guardDenies(Bash(rm -rf *)) = %v", err)
	}
	if tk := h.tasks("ag")["p"]; tk.State != TaskNeedsApproval {
		t.Errorf("task = %s", tk.State)
	}

	// The guard judges paths against the task's own directory, as the
	// hook does at run time: an absolute path inside its worktree is fine.
	wt := filepath.Join(h.repo, ".adhoc", "worktrees", "flow-ag-q")
	in := outcomeJSON(Outcome{Result: Result{Class: ClassDenied, Denials: []Denial{{Tool: "Bash", Input: "rm " + wt + "/tmp.txt"}}}})
	if err := h.store.ReplaceFlowTasks(ctx, "ag", []store.FlowTask{
		{ID: "q", Title: "Q", Role: "implementer", Kind: KindWrite, State: TaskNeedsApproval, Worktree: wt, ResultJSON: in},
	}); err != nil {
		t.Fatal(err)
	}
	if res, err := h.journal().Approve(ctx, "ag", "q", nil); err != nil || len(res.Rules) != 1 {
		t.Errorf("Approve(rm inside the worktree) = %+v, %v", res, err)
	}
}

func TestApproveErrors(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.newFlow("ae", Options{})
	out := outcomeJSON(Outcome{Result: Result{Class: ClassDenied, Denials: []Denial{{Tool: "Bash", Input: "a\nb"}}}})
	err := h.store.ReplaceFlowTasks(ctx, "ae", []store.FlowTask{
		{ID: "multi", Title: "M", Role: "implementer", Kind: KindRead, State: TaskNeedsApproval, SessionUUID: "s", ResultJSON: out},
		{ID: "none", Seq: 1, Title: "N", Role: "implementer", Kind: KindRead, State: TaskNeedsApproval, SessionUUID: "s"},
	})
	if err != nil {
		t.Fatal(err)
	}
	j := h.journal()
	if _, err := j.Approve(ctx, "ae", "multi", nil); err == nil || !strings.Contains(err.Error(), "--rule") {
		t.Errorf("Approve(multi-line) = %v", err)
	}
	if _, err := j.Approve(ctx, "ae", "none", nil); err == nil {
		t.Error("Approve without denials or rules succeeded")
	}
	if _, err := j.Approve(ctx, "ae", "none", []string{"Bash(x\ny)"}); err == nil {
		t.Error("Approve with a control character succeeded")
	}
	res, err := j.Approve(ctx, "ae", "multi", []string{"Bash(echo *)"})
	if err != nil || !slices.Equal(res.Rules, []string{"Bash(echo *)"}) {
		t.Errorf("Approve(explicit) = %+v, %v", res, err)
	}
	if _, err := j.Approve(ctx, "../x", "multi", nil); err == nil {
		t.Error("Approve on an invalid flow id succeeded")
	}
}

func TestCreateAndHelpers(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	j := h.journal()
	f, err := j.Create(ctx, "  do it  ", h.repo, Options{MaxWorkers: 2})
	if err != nil {
		t.Fatal(err)
	}
	if !ValidID(f.ID) || len(f.ID) != 8 || f.Goal != "do it" || f.State != FlowPending {
		t.Errorf("Create = %+v", f)
	}
	if o, _ := ParseOptions(h.flow(f.ID).OptionsJSON); o.MaxWorkers != 2 {
		t.Errorf("options = %+v", o)
	}
	for _, c := range []struct{ goal, cwd string }{{"", h.repo}, {"x", "rel"}, {"x", filepath.Join(h.repo, "missing")}} {
		if _, err := j.Create(ctx, c.goal, c.cwd, Options{}); err == nil {
			t.Errorf("Create(%q, %q) succeeded", c.goal, c.cwd)
		}
	}
	for _, s := range []string{FlowDone, FlowFailed, FlowNeedsApproval, FlowCancelled} {
		if !Final(s) {
			t.Errorf("Final(%s) = false", s)
		}
	}
	if Final(FlowRunning) || Final(FlowPending) {
		t.Error("Final(running/pending)")
	}
	done, total := Progress([]*store.FlowTask{{State: TaskDone}, {State: TaskSkipped}, {State: TaskFailed}})
	if done != 2 || total != 3 {
		t.Errorf("Progress = %d/%d", done, total)
	}
	if ValidID("a/b") || ValidID("") || !ValidID("abc-1") {
		t.Error("ValidID")
	}
	if LogDir("/d", "x") != "/d/x/logs" {
		t.Error("LogDir")
	}
}
