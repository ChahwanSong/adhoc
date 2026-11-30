package flow

// Regression tests for the v0.8 review findings on stopping and resuming
// a flow: orphaned workers, interrupted merges, resumes after a merge or
// an unresolved conflict, sessions claude never created, the verify
// command, the guard plugin check and the planner's repair round.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/gitx"
	"github.com/ChahwanSong/adhoc/internal/store"
)

// TestKill9OrphanReaped: a runner killed with SIGKILL takes its worker
// claude with it (Pdeathsig); what that worker started in its group (a
// tool's child) is reaped by the next runner before the flow resumes, so
// no orphan edits the task's worktree beside (or after) the resumed
// worker.
func TestKill9OrphanReaped(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("w1", "implementer", KindWrite, "FAKE work write a.txt A\nFAKE work spawn-sleep", nil, "a.txt"),
	}})
	h.newFlow("k9", Options{})
	runner := h.startRunner("k9")
	worker := waitFile(t, filepath.Join(h.fake.dir, "pid-w1.pid"))
	child := waitFile(t, filepath.Join(h.fake.dir, "child-w1.pid"))
	if err := runner.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	runner.Wait()
	waitGone(t, worker) // Pdeathsig: claude does not outlive its runner
	if syscall.Kill(child, 0) != nil {
		t.Fatal("the worker's tool child died with the runner; the test needs an orphan")
	}
	if g := workerGroups(h.engine.Dir, "k9"); len(g) != 1 {
		t.Fatalf("worker groups after the kill = %v, want the orphan's", g)
	}

	touch(t, filepath.Join(h.fake.dir, "no-hang"))
	goneAt := make(chan int64, 1)
	go func() {
		for syscall.Kill(child, 0) == nil {
			time.Sleep(2 * time.Millisecond)
		}
		goneAt <- time.Now().UnixNano()
	}()
	if err := h.engine.RunExclusive(context.Background(), "k9", nil); err != nil {
		t.Fatal(err)
	}
	waitGone(t, child)
	gone := <-goneAt
	h.wantFlowState("k9", FlowDone)
	if g := workerGroups(h.engine.Dir, "k9"); len(g) != 0 {
		t.Errorf("worker groups after the resumed run = %v", g)
	}
	work := stageCalls(h.fake.calls(t), StageWork, "w1")
	if len(work) != 1 || !work[0].Resume {
		t.Fatalf("w1 work calls = %+v, want the resumed one", work)
	}
	if gone > work[0].Start {
		t.Error("the orphan was still alive when the resumed worker started")
	}
	if got := git(t, h.repo, "show", h.flow("k9").Branch+":a.txt"); got != "A" {
		t.Errorf("flow branch a.txt = %q", got)
	}
}

// waitPidFile waits for the fake's pid file of a hanging task stage.
func waitPidFile(t *testing.T, h *harness, task, stage string) int {
	t.Helper()
	return waitFile(t, filepath.Join(h.fake.dir, "pid-"+task+"-"+stage+".pid"))
}

// TestResumeAfterMergeAndInterruptedMerge: the runner stops after both
// write tasks were merged, during their reviews; the flow worktree is
// then left as a merge interrupted midway (MERGE_HEAD, the result
// staged). The resumed run concludes that merge under the right task,
// does not run the finished workers again, and each reviewer sees its own
// task's diff only (not the sibling merged beside it).
func TestResumeAfterMergeAndInterruptedMerge(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("w1", "implementer", KindWrite, "FAKE work write a.txt ALPHA\nFAKE verify hang", nil, "a.txt"),
		ptask("w2", "implementer", KindWrite, "FAKE work sleep 300\nFAKE work write b.txt BRAVO\nFAKE verify hang", nil, "b.txt"),
	}})
	h.newFlow("im", Options{})
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		err, _ := h.run(ctx, "im")
		errc <- err
	}()
	waitPidFile(t, h, "w1", StageVerify)
	waitPidFile(t, h, "w2", StageVerify)
	cancel()
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Fatalf("first run = %v", err)
	}
	for id, tk := range h.tasks("im") {
		if o, _ := DecodeOutcome(tk.ResultJSON); tk.State != TaskRunning || o.Stage != OutcomeWorked || o.Base == "" {
			t.Fatalf("%s after the stop: %s %+v", id, tk.State, o)
		}
	}
	// Recreate a merge interrupted after git updated the index and the
	// files (what a runner killed mid-merge leaves).
	f := h.flow("im")
	git(t, f.Worktree, "reset", "-q", "--hard", "HEAD~1")
	git(t, f.Worktree, "merge", "-q", "--no-ff", "--no-commit", "adhoc/flow-im-w2")
	if op, _ := gitx.InProgress(context.Background(), f.Worktree); op != "merging" {
		t.Fatalf("setup: in progress = %q", op)
	}

	touch(t, filepath.Join(h.fake.dir, "no-hang"))
	if err, _ := h.run(context.Background(), "im"); err != nil {
		t.Fatal(err)
	}
	f = h.wantFlowState("im", FlowDone)
	subjects := strings.Split(git(t, h.repo, "log", "--first-parent", "--format=%s", f.Branch), "\n")
	if want := []string{"flow im: merge w2", "flow im: merge w1", "init"}; !slices.Equal(subjects, want) {
		t.Errorf("flow branch history = %q, want %q", subjects, want)
	}
	calls := h.fake.calls(t)
	for _, id := range []string{"w1", "w2"} {
		if n := len(stageCalls(calls, StageWork, id)); n != 1 {
			t.Errorf("%s worked %d times, want 1 (its work was done and merged)", id, n)
		}
		if tk := h.tasks("im")[id]; tk.Attempt != 1 {
			t.Errorf("%s attempt = %d", id, tk.Attempt)
		}
	}
	rv := func(id string) string {
		c := stageCalls(calls, StageVerify, id)
		if len(c) != 1 {
			t.Fatalf("%s reviews = %d", id, len(c))
		}
		return c[0].Prompt
	}
	if p := rv("w1"); !strings.Contains(p, "+ALPHA") || strings.Contains(p, "BRAVO") || strings.Contains(p, "made no file changes") {
		t.Errorf("w1 reviewer brief:\n%s", p)
	}
	if p := rv("w2"); !strings.Contains(p, "+BRAVO") || strings.Contains(p, "ALPHA") {
		t.Errorf("w2 reviewer brief:\n%s", p)
	}
}

// TestResumeAfterEmptyMerge: git recorded a merge (MERGE_HEAD) but could
// not write the index (another git command held index.lock), so nothing
// of it was applied. The resumed run must not conclude it, which would
// mark the task merged without its changes: it forgets it and merges the
// task again.
func TestResumeAfterEmptyMerge(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("w1", "implementer", KindWrite, "FAKE work write a.txt ALPHA\nFAKE verify hang", nil, "a.txt"),
	}})
	h.newFlow("em", Options{})
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		err, _ := h.run(ctx, "em")
		errc <- err
	}()
	waitPidFile(t, h, "w1", StageVerify)
	cancel()
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Fatalf("first run = %v", err)
	}
	f := h.flow("em")
	git(t, f.Worktree, "reset", "-q", "--hard", "HEAD~1")
	lock := filepath.Join(h.repo, ".git", "worktrees", filepath.Base(f.Worktree), "index.lock")
	touch(t, lock)
	if _, err := gitErr(f.Worktree, "merge", "--no-ff", "--no-edit", "-m", "x", "adhoc/flow-em-w1"); err == nil {
		t.Fatal("setup: the merge with a locked index succeeded")
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if op, _ := gitx.InProgress(context.Background(), f.Worktree); op != "merging" {
		t.Fatalf("setup: in progress = %q", op)
	}

	touch(t, filepath.Join(h.fake.dir, "no-hang"))
	if err, _ := h.run(context.Background(), "em"); err != nil {
		t.Fatal(err)
	}
	f = h.wantFlowState("em", FlowDone)
	if got := git(t, h.repo, "show", f.Branch+":a.txt"); got != "ALPHA" {
		t.Errorf("a.txt on the flow branch = %q, want the task's change", got)
	}
}

// TestInterruptedMergeUnknown: a merge in progress that is no task's
// stops integrate with the way out (merge --abort), instead of failing
// every resume with git's "You have not concluded your merge".
func TestInterruptedMergeUnknown(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("w1", "implementer", KindWrite, "FAKE work write a.txt A\nFAKE verify hang", nil, "a.txt"),
	}})
	h.newFlow("iu", Options{})
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		err, _ := h.run(ctx, "iu")
		errc <- err
	}()
	waitPidFile(t, h, "w1", StageVerify)
	cancel()
	<-errc
	f := h.flow("iu")
	git(t, h.repo, "branch", "stray", "main")
	git(t, h.repo, "worktree", "add", "-q", filepath.Join(t.TempDir(), "stray"), "stray")
	stray := strings.TrimSpace(git(t, h.repo, "worktree", "list", "--porcelain"))
	_ = stray
	strayWT := ""
	for _, l := range strings.Split(git(t, h.repo, "worktree", "list", "--porcelain"), "\n") {
		if p, ok := strings.CutPrefix(l, "worktree "); ok && strings.HasSuffix(p, "/stray") {
			strayWT = p
		}
	}
	writeTestFile(t, filepath.Join(strayWT, "c.txt"), "C\n")
	git(t, strayWT, "add", ".")
	git(t, strayWT, "commit", "-q", "-m", "stray")
	git(t, f.Worktree, "merge", "-q", "--no-ff", "--no-commit", "stray")

	touch(t, filepath.Join(h.fake.dir, "no-hang"))
	if err, _ := h.run(context.Background(), "iu"); err != nil {
		t.Fatal(err)
	}
	f = h.wantFlowState("iu", FlowFailed)
	if !strings.Contains(f.Error, "merge --abort") || !strings.Contains(f.Error, f.Worktree) {
		t.Errorf("error = %q", f.Error)
	}
	if tk := h.tasks("iu")["w1"]; tk.State != TaskRunning {
		t.Errorf("w1 = %s, want running (work done, not verified)", tk.State)
	}
	// Once the user aborts the merge, a resume finishes the flow.
	git(t, f.Worktree, "merge", "--abort")
	if _, err := h.journal().Resume(context.Background(), "iu"); err != nil {
		t.Fatal(err)
	}
	if err, _ := h.run(context.Background(), "iu"); err != nil {
		t.Fatal(err)
	}
	h.wantFlowState("iu", FlowDone)
	if n := len(stageCalls(h.fake.calls(t), StageWork, "w1")); n != 1 {
		t.Errorf("w1 worked %d times", n)
	}
}

// TestResumeAfterUnresolvedConflict: integrate stops on a conflict the
// resolver could not fix (the merge left in progress). A resume runs the
// resolver again for the conflicted task, concludes the merge under that
// task's name, and neither re-runs the cleanly merged sibling nor the
// conflicted task's worker; their review retry is still available.
func TestResumeAfterUnresolvedConflict(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("left", "implementer", KindWrite, "FAKE work write shared.txt left side", nil, "shared.txt"),
		ptask("right", "implementer", KindWrite, "FAKE work sleep 600\nFAKE work write shared.txt right side", nil, "shared.txt"),
	}})
	giveUp := filepath.Join(h.fake.dir, "resolve-give-up")
	touch(t, giveUp)
	h.newFlow("rc", Options{})
	if err, _ := h.run(context.Background(), "rc"); err != nil {
		t.Fatal(err)
	}
	f := h.wantFlowState("rc", FlowFailed)
	if !strings.Contains(f.Error, "merge --abort") {
		t.Errorf("error lacks the way out: %q", f.Error)
	}
	if err := os.Remove(giveUp); err != nil {
		t.Fatal(err)
	}
	if _, err := h.journal().Resume(context.Background(), "rc"); err != nil {
		t.Fatal(err)
	}
	ts := h.tasks("rc")
	if o, _ := DecodeOutcome(ts["right"].ResultJSON); ts["right"].State != TaskRunning || ts["right"].Attempt != 1 || o.Note != "" {
		t.Fatalf("right after Resume = %s attempt %d note %q (back to integrate, note cleared)", ts["right"].State, ts["right"].Attempt, o.Note)
	}
	if err, _ := h.run(context.Background(), "rc"); err != nil {
		t.Fatal(err)
	}
	f = h.wantFlowState("rc", FlowDone)
	calls := h.fake.calls(t)
	res := stageCalls(calls, StageResolve, "")
	if len(res) != 2 || res[0].Task != "right" || res[1].Task != "right" {
		t.Errorf("resolver calls = %d (%+v)", len(res), res)
	}
	subjects := strings.Split(git(t, h.repo, "log", "--first-parent", "--format=%s", f.Branch), "\n")
	if want := []string{"flow rc: merge right", "flow rc: merge left", "init"}; !slices.Equal(subjects, want) {
		t.Errorf("flow branch history = %q, want %q", subjects, want)
	}
	if got := git(t, h.repo, "show", f.Branch+":shared.txt"); !strings.Contains(got, "left side") || !strings.Contains(got, "right side") {
		t.Errorf("shared.txt = %q", got)
	}
	for _, id := range []string{"left", "right"} {
		if n := len(stageCalls(calls, StageWork, id)); n != 1 {
			t.Errorf("%s worked %d times, want 1", id, n)
		}
		if tk := h.tasks("rc")[id]; tk.State != TaskDone || tk.Attempt != 1 {
			t.Errorf("%s = %s attempt %d", id, tk.State, tk.Attempt)
		}
	}
	if p := stageCalls(calls, StageVerify, "right")[0].Prompt; !strings.Contains(p, "+right side") || strings.Contains(p, "made no file changes") {
		t.Errorf("right reviewer brief:\n%s", p)
	}
}

// TestResumeStagedConflictMarkers: a merge left in progress whose
// conflicted file was staged with its markers still in it is not
// concluded by a resume: the flow stops with the way out.
func TestResumeStagedConflictMarkers(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("left", "implementer", KindWrite, "FAKE work write shared.txt left side", nil, "shared.txt"),
		ptask("right", "implementer", KindWrite, "FAKE work sleep 600\nFAKE work write shared.txt right side", nil, "shared.txt"),
	}})
	touch(t, filepath.Join(h.fake.dir, "resolve-give-up"))
	h.newFlow("sm", Options{})
	if err, _ := h.run(context.Background(), "sm"); err != nil {
		t.Fatal(err)
	}
	f := h.wantFlowState("sm", FlowFailed)
	git(t, f.Worktree, "add", "-A")
	if _, err := h.journal().Resume(context.Background(), "sm"); err != nil {
		t.Fatal(err)
	}
	if err, _ := h.run(context.Background(), "sm"); err != nil {
		t.Fatal(err)
	}
	f = h.wantFlowState("sm", FlowFailed)
	if !strings.Contains(f.Error, "conflict markers in shared.txt") || !strings.Contains(f.Error, "merge --abort") {
		t.Errorf("error = %q", f.Error)
	}
	if got := git(t, h.repo, "show", f.Branch+":shared.txt"); strings.Contains(got, "<<<<<<<") {
		t.Errorf("markers were committed: %q", got)
	}
}

// TestResumeOfUncreatedSession: the journal names a session claude never
// stored (the runner stopped while the worker started); its --resume
// fails with "No conversation found", and the task starts over in a fresh
// session with its full brief instead of failing.
func TestResumeOfUncreatedSession(t *testing.T) {
	h := newHarness(t)
	touch(t, filepath.Join(h.fake.dir, "strict-resume"))
	f := h.newFlow("ns", Options{})
	f.State = FlowRunning
	if err := h.store.UpdateFlow(context.Background(), f); err != nil {
		t.Fatal(err)
	}
	ghost := "11111111-1111-4111-8111-111111111111"
	if err := h.store.ReplaceFlowTasks(context.Background(), "ns", []store.FlowTask{
		{ID: "r1", Title: "R", Role: "explorer", Kind: KindRead, Brief: "FAKE work say fresh start", Deps: []string{}, Files: []string{},
			State: TaskRunning, Attempt: 1, SessionUUID: ghost},
	}); err != nil {
		t.Fatal(err)
	}
	if err, _ := h.run(context.Background(), "ns"); err != nil {
		t.Fatal(err)
	}
	h.wantFlowState("ns", FlowDone)
	work := stageCalls(h.fake.calls(t), StageWork, "r1")
	if len(work) != 2 || !work[0].Resume || work[0].Session != ghost || work[1].Resume || work[1].Session == ghost {
		t.Fatalf("work calls = %+v", work)
	}
	if !strings.Contains(work[1].Prompt, "FAKE work say fresh start") {
		t.Errorf("the fresh run lacks the full brief:\n%s", work[1].Prompt)
	}
	tk := h.tasks("ns")["r1"]
	if o, _ := DecodeOutcome(tk.ResultJSON); tk.SessionUUID != work[1].Session || tk.Attempt != 1 || o.Result.Text != "fresh start" {
		t.Errorf("task = session %s attempt %d outcome %+v", tk.SessionUUID, tk.Attempt, o.Result)
	}

	// A review retry whose session was never stored: the fresh start
	// still carries the reviewer's issues.
	h2 := newHarness(t)
	touch(t, filepath.Join(h2.fake.dir, "strict-resume"))
	f2 := h2.newFlow("nr", Options{})
	f2.State = FlowRunning
	if err := h2.store.UpdateFlow(context.Background(), f2); err != nil {
		t.Fatal(err)
	}
	rejected := outcomeJSON(Outcome{Review: &Verdict{Verdict: "fail", Issues: []string{"the usage section lacks an example"}}})
	if err := h2.store.ReplaceFlowTasks(context.Background(), "nr", []store.FlowTask{
		{ID: "r1", Title: "R", Role: "explorer", Kind: KindRead, Brief: "FAKE work say again", Deps: []string{}, Files: []string{},
			State: TaskRunning, Attempt: 2, SessionUUID: ghost, ResultJSON: rejected},
	}); err != nil {
		t.Fatal(err)
	}
	if err, _ := h2.run(context.Background(), "nr"); err != nil {
		t.Fatal(err)
	}
	work = stageCalls(h2.fake.calls(t), StageWork, "r1")
	if len(work) != 2 || !strings.Contains(work[1].Prompt, "the usage section lacks an example") || !strings.Contains(work[1].Prompt, "reviewer rejected") {
		t.Errorf("the fresh retry lacks the reviewer's issues: %d calls\n%s", len(work), work[len(work)-1].Prompt)
	}
}

// TestVerifyCommand: the flow's verify command runs on the merged result;
// reviewers see its outcome, the summary names it, and a failure ends the
// flow failed.
func TestVerifyCommand(t *testing.T) {
	plan := Plan{Tasks: []Task{ptask("w1", "implementer", KindWrite, "FAKE work write a.txt A", nil, "a.txt")}}
	t.Run("pass", func(t *testing.T) {
		h := newHarness(t)
		h.fake.setPlan(t, 0, plan)
		h.newFlow("vp", Options{Verify: "test -f a.txt && echo checked"})
		if err, _ := h.run(context.Background(), "vp"); err != nil {
			t.Fatal(err)
		}
		f := h.wantFlowState("vp", FlowDone)
		if !strings.Contains(f.Summary, "Verify: `test -f a.txt && echo checked` on the result: PASS") {
			t.Errorf("summary:\n%s", f.Summary)
		}
		if p := stageCalls(h.fake.calls(t), StageVerify, "w1")[0].Prompt; !strings.Contains(p, "passed on the merged result") {
			t.Errorf("reviewer brief:\n%s", p)
		}
	})
	t.Run("fail", func(t *testing.T) {
		h := newHarness(t)
		h.fake.setPlan(t, 0, plan)
		h.engine.Verify = "echo boom-output; exit 3" // the config default
		h.newFlow("vf", Options{})
		if err, _ := h.run(context.Background(), "vf"); err != nil {
			t.Fatal(err)
		}
		f := h.wantFlowState("vf", FlowFailed)
		if !strings.Contains(f.Error, "fails on the result (FAIL: exit 3)") || !strings.Contains(f.Summary, "FAIL: exit 3") {
			t.Errorf("error %q summary:\n%s", f.Error, f.Summary)
		}
		if p := stageCalls(h.fake.calls(t), StageVerify, "w1")[0].Prompt; !strings.Contains(p, "FAILED") || !strings.Contains(p, "boom-output") {
			t.Errorf("reviewer brief:\n%s", p)
		}
		// A resume has nothing left to integrate, but the verify result
		// did not survive the first run: the command runs again and the
		// flow stays failed.
		if _, err := h.journal().Resume(context.Background(), "vf"); err != nil {
			t.Fatal(err)
		}
		if err, _ := h.run(context.Background(), "vf"); err != nil {
			t.Fatal(err)
		}
		f = h.wantFlowState("vf", FlowFailed)
		if !strings.Contains(f.Error, "fails on the result (FAIL: exit 3)") || !strings.Contains(f.Summary, "Verify:") {
			t.Errorf("after resume: error %q summary:\n%s", f.Error, f.Summary)
		}
		// Once the command passes, the resumed flow is done.
		h.engine.Verify = "true"
		if _, err := h.journal().Resume(context.Background(), "vf"); err != nil {
			t.Fatal(err)
		}
		if err, _ := h.run(context.Background(), "vf"); err != nil {
			t.Fatal(err)
		}
		if f := h.wantFlowState("vf", FlowDone); !strings.Contains(f.Summary, "PASS") {
			t.Errorf("after the fix: summary:\n%s", f.Summary)
		}
		if n := len(stageCalls(h.fake.calls(t), StageWork, "w1")); n != 1 {
			t.Errorf("w1 worked %d times, want 1", n)
		}
	})
}

// TestRequirePlugin: a worker whose init event lacks adhoc's plugin (the
// guard hook) stops the flow at once.
func TestRequirePlugin(t *testing.T) {
	plan := Plan{Tasks: []Task{ptask("r1", "explorer", KindRead, "x", nil), ptask("r2", "explorer", KindRead, "x", []string{"r1"})}}
	h := newHarness(t)
	h.fake.setPlan(t, 0, plan)
	h.engine.RequirePlugin = "adhoc"
	h.newFlow("pg", Options{})
	err, _ := h.run(context.Background(), "pg")
	if !errors.Is(err, ErrFatal) {
		t.Fatalf("Run = %v, want ErrFatal", err)
	}
	if f := h.wantFlowState("pg", FlowFailed); !strings.Contains(f.Error, "adhoc plugin") {
		t.Errorf("error = %q", f.Error)
	}
	if n := len(stageCalls(h.fake.calls(t), StageWork, "r2")); n != 0 {
		t.Errorf("r2 ran %d times after the guard was found missing", n)
	}

	h2 := newHarness(t)
	h2.fake.setPlan(t, 0, plan)
	h2.engine.RequirePlugin = "adhoc"
	h2.engine.Env = []string{"FLOWFAKE_PLUGINS=other,adhoc"}
	h2.newFlow("pg2", Options{})
	if err, _ := h2.run(context.Background(), "pg2"); err != nil {
		t.Fatal(err)
	}
	h2.wantFlowState("pg2", FlowDone)

	// No init event at all: the check fails closed.
	h3 := newHarness(t)
	h3.fake.setPlan(t, 0, plan)
	h3.engine.RequirePlugin = "adhoc"
	h3.engine.Env = []string{"FLOWFAKE_PLUGINS=adhoc"}
	touch(t, filepath.Join(h3.fake.dir, "no-init"))
	h3.newFlow("pg3", Options{})
	if err, _ := h3.run(context.Background(), "pg3"); !errors.Is(err, ErrFatal) {
		t.Fatalf("Run without init = %v, want ErrFatal", err)
	}
	if f := h3.wantFlowState("pg3", FlowFailed); !strings.Contains(f.Error, "without an init event") {
		t.Errorf("error = %q", f.Error)
	}
	if tk := h3.tasks("pg3")["r1"]; tk.State == TaskDone {
		t.Errorf("r1 = %s: a worker without a confirmed guard was accepted", tk.State)
	}
}

// TestAdoptLeftoverWorktree: a runner that stopped between creating the
// flow worktree and recording it left it behind; the next run adopts it
// instead of making flow-<id>-2.
func TestAdoptLeftoverWorktree(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{ptask("w1", "implementer", KindWrite, "FAKE work write a.txt A", nil, "a.txt")}})
	path, branch, err := gitx.AddWorktree(context.Background(), gitx.Layout{}, h.repo, "flow-ad", "")
	if err != nil {
		t.Fatal(err)
	}
	h.newFlow("ad", Options{})
	if err, _ := h.run(context.Background(), "ad"); err != nil {
		t.Fatal(err)
	}
	f := h.wantFlowState("ad", FlowDone)
	if f.Worktree != path || f.Branch != branch {
		t.Errorf("flow worktree %s on %s, want the leftover %s on %s", f.Worktree, f.Branch, path, branch)
	}
	if _, err := os.Stat(path + "-2"); !os.IsNotExist(err) {
		t.Errorf("a second flow worktree was made: %v", err)
	}
}

// TestPlannerStructuredOutputFailure: claude giving up on the structured
// output (an error result of no known class) gets the repair round too.
func TestPlannerStructuredOutputFailure(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 1, "ERRTEXT Failed to provide valid structured output after 5 attempts")
	h.fake.setPlan(t, 2, Plan{Tasks: []Task{ptask("r1", "explorer", KindRead, "x", nil)}})
	h.newFlow("pso", Options{})
	if err, _ := h.run(context.Background(), "pso"); err != nil {
		t.Fatal(err)
	}
	h.wantFlowState("pso", FlowDone)
	plans := stageCalls(h.fake.calls(t), StagePlan, "")
	if len(plans) != 2 || !strings.Contains(plans[1].Prompt, "valid structured output after 5 attempts") {
		t.Errorf("planner calls = %d; second prompt:\n%s", len(plans), plans[len(plans)-1].Prompt)
	}
}

// TestCleanupKeepsUnmerged: only merged task worktrees are removed.
func TestCleanupKeepsUnmerged(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{ptask("w1", "implementer", KindWrite, "FAKE work write a.txt A", nil, "a.txt")}})
	h.newFlow("ck", Options{})
	if err, _ := h.run(context.Background(), "ck"); err != nil {
		t.Fatal(err)
	}
	f := h.wantFlowState("ck", FlowDone)
	tk := h.tasks("ck")["w1"]
	if _, err := os.Stat(tk.Worktree); !os.IsNotExist(err) {
		t.Errorf("merged task worktree kept: %v", err)
	}
	if !strings.Contains(f.Summary, "git -C "+h.repo+" merge --no-ff adhoc/flow-ck") || !strings.Contains(f.Summary, "adhoc worktree remove "+f.Worktree) {
		t.Errorf("summary lacks the next steps:\n%s", f.Summary)
	}
	// The flow worktree and branch stay for the user.
	if _, err := os.Stat(f.Worktree); err != nil {
		t.Error(err)
	}
}
