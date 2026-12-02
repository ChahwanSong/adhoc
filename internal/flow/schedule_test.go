package flow

// Tests of the ready-queue scheduler (schedule.go): no level barrier,
// merges serialized in finish order, and resumes at any point.

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/store"
)

// lastCall is the last completed call of task in stage.
func lastCall(t *testing.T, cs []call, stage, task string) call {
	t.Helper()
	c := stageCalls(cs, stage, task)
	if len(c) == 0 {
		t.Fatalf("no %s call for %s", stage, task)
	}
	return c[len(c)-1]
}

// mergeOrder is the order the tasks were merged into flow branch, oldest
// first, from its first-parent history.
func mergeOrder(t *testing.T, repo, flowID, branch string) []string {
	t.Helper()
	var out []string
	prefix := "flow " + flowID + ": merge "
	for _, s := range strings.Split(git(t, repo, "log", "--first-parent", "--reverse", "--format=%s", branch), "\n") {
		if id, ok := strings.CutPrefix(s, prefix); ok {
			out = append(out, id)
		}
	}
	return out
}

// seqOrder is the merge order the journal recorded: the write tasks by
// Outcome.MergeSeq.
func seqOrder(t *testing.T, ts map[string]*store.FlowTask) []string {
	t.Helper()
	type ent struct {
		id  string
		seq int
	}
	var es []ent
	seen := map[int]string{}
	for id, tk := range ts {
		if tk.Kind != KindWrite {
			continue
		}
		o, _ := DecodeOutcome(tk.ResultJSON)
		if o.MergeSeq == 0 {
			t.Errorf("%s has no merge sequence number", id)
			continue
		}
		if other, dup := seen[o.MergeSeq]; dup {
			t.Errorf("%s and %s share merge #%d", id, other, o.MergeSeq)
		}
		seen[o.MergeSeq] = id
		es = append(es, ent{id, o.MergeSeq})
	}
	sort.Slice(es, func(i, j int) bool { return es[i].seq < es[j].seq })
	var out []string
	for _, e := range es {
		out = append(out, e.id)
	}
	return out
}

// TestReadyQueueUnevenDAG: c depends only on a; b is slow and
// independent. c starts once a is merged and verified, and is merged and
// verified itself before b's worker ends (a level barrier would hold c
// until b is done).
func TestReadyQueueUnevenDAG(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("a", "implementer", KindWrite, "FAKE work sleep 100\nFAKE work write a.txt A", nil, "a.txt"),
		ptask("b", "implementer", KindWrite, "FAKE work sleep 2500\nFAKE work write b.txt B", nil, "b.txt"),
		ptask("c", "implementer", KindWrite, "FAKE work write c.txt C", []string{"a"}, "c.txt"),
		ptask("r", "explorer", KindRead, "x", []string{"c"}),
	}})
	h.newFlow("uneven", Options{})
	if err, _ := h.run(context.Background(), "uneven"); err != nil {
		t.Fatal(err)
	}
	f := h.wantFlowState("uneven", FlowDone)
	cs := h.fake.calls(t)
	aReview, bWork := lastCall(t, cs, StageVerify, "a"), lastCall(t, cs, StageWork, "b")
	cWork, cReview := lastCall(t, cs, StageWork, "c"), lastCall(t, cs, StageVerify, "c")
	rWork := lastCall(t, cs, StageWork, "r")
	if cWork.Start < aReview.End {
		t.Errorf("c started %v before a was verified", time.Duration(aReview.End-cWork.Start))
	}
	if cWork.Start > bWork.End || cReview.End > bWork.End {
		t.Errorf("c (work %d..%d, review end %d) waited for b (work end %d)", cWork.Start, cWork.End, cReview.End, bWork.End)
	}
	if rWork.End > bWork.End {
		t.Error("r, which needs only c, waited for b")
	}
	ts := h.tasks("uneven")
	if !ts["c"].EndedAt.Before(ts["b"].EndedAt) || !ts["c"].StartedAt.After(ts["a"].EndedAt.Add(-time.Millisecond)) {
		t.Errorf("journal times: a end %v, c %v..%v, b end %v", ts["a"].EndedAt, ts["c"].StartedAt, ts["c"].EndedAt, ts["b"].EndedAt)
	}
	if got, want := mergeOrder(t, h.repo, "uneven", f.Branch), []string{"a", "c", "b"}; !slices.Equal(got, want) {
		t.Errorf("merge order = %v, want %v", got, want)
	}
	if got := seqOrder(t, ts); !slices.Equal(got, []string{"a", "c", "b"}) {
		t.Errorf("recorded merge order = %v", got)
	}
	// c's worktree started from the flow branch with a merged (b not yet).
	o, _ := DecodeOutcome(ts["c"].ResultJSON)
	if _, err := gitErr(h.repo, "cat-file", "-e", o.Base+":a.txt"); err != nil {
		t.Errorf("c's base %s lacks a.txt", o.Base)
	}
	if _, err := gitErr(h.repo, "cat-file", "-e", o.Base+":b.txt"); err == nil {
		t.Errorf("c's base %s already has b.txt", o.Base)
	}
}

// TestReadyQueueSlotsInPlanOrder: with one worker slot, ready tasks start
// in plan order whatever order they became ready in, and a dependent
// starts as soon as its dependency is done.
func TestReadyQueueSlotsInPlanOrder(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("p1", "explorer", KindRead, "FAKE work sleep 50", nil),
		ptask("p2", "explorer", KindRead, "x", nil),
		ptask("p3", "explorer", KindRead, "x", []string{"p1"}),
		ptask("p4", "explorer", KindRead, "x", nil),
	}})
	h.newFlow("po", Options{MaxWorkers: 1})
	if err, _ := h.run(context.Background(), "po"); err != nil {
		t.Fatal(err)
	}
	h.wantFlowState("po", FlowDone)
	var got []string
	for _, c := range stageCalls(h.fake.calls(t), StageWork, "") {
		got = append(got, c.Task)
	}
	// p3 becomes ready only when p1 is done, after p4, but it comes
	// before p4 in the plan, so it gets the slot first.
	if want := []string{"p1", "p2", "p3", "p4"}; !slices.Equal(got, want) {
		t.Errorf("start order = %v, want %v", got, want)
	}
}

// TestMergesSerializedDeterministic: parallel writers finish in a
// different order in each of 20 runs (delays from a fixed seed). Each
// run merges them one at a time in the order they finished, records that
// order in the journal, and runs the verify command between merges (once
// the merge queue is empty) on the last merge, the final one included;
// the flow branch's content is the same every time.
func TestMergesSerializedDeterministic(t *testing.T) {
	const (
		writers = 4
		runs    = 20
		stepMS  = 120
	)
	rng := rand.New(rand.NewPCG(8, 2026))
	h := newHarness(t)
	verifyLog := filepath.Join(t.TempDir(), "verify.log")
	h.engine.Verify = "git log -1 --format=%s >> " + shq(verifyLog)
	var tree string
	for run := range runs {
		id := fmt.Sprintf("ser%02d", run)
		delays := rng.Perm(writers)
		var tasks []Task
		for i := range writers {
			name := fmt.Sprintf("w%d", i)
			tasks = append(tasks, ptask(name, "implementer", KindWrite,
				fmt.Sprintf("FAKE work sleep %d\nFAKE work write %s.txt content of %s", delays[i]*stepMS, name, name), nil, name+".txt"))
		}
		h.fake.setPlan(t, 0, Plan{Tasks: tasks})
		if err := os.Remove(verifyLog); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		callsBefore := len(h.fake.calls(t))
		h.newFlow(id, Options{})
		if err, _ := h.run(context.Background(), id); err != nil {
			t.Fatal(err)
		}
		f := h.wantFlowState(id, FlowDone)

		// Finish order: by the end of each writer's (only) work call.
		work := stageCalls(h.fake.calls(t)[callsBefore:], StageWork, "")
		if len(work) != writers {
			t.Fatalf("run %d: %d work calls", run, len(work))
		}
		sort.Slice(work, func(i, j int) bool { return work[i].End < work[j].End })
		var finished []string
		for _, c := range work {
			finished = append(finished, c.Task)
		}
		merged := mergeOrder(t, h.repo, id, f.Branch)
		recorded := seqOrder(t, h.tasks(id))
		if !slices.Equal(merged, finished) || !slices.Equal(recorded, finished) {
			t.Errorf("run %d (delays %v): finished %v, merged %v, recorded %v", run, delays, finished, merged, recorded)
		}
		var checked []string
		for _, l := range strings.Split(strings.TrimSpace(readFile(t, verifyLog)), "\n") {
			checked = append(checked, strings.TrimPrefix(l, "flow "+id+": merge "))
		}
		if !isSubsequence(checked, merged) || len(checked) == 0 || checked[len(checked)-1] != merged[len(merged)-1] {
			t.Errorf("run %d: the verify command saw %v, merges were %v", run, checked, merged)
		}
		got := git(t, h.repo, "rev-parse", f.Branch+"^{tree}")
		if tree == "" {
			tree = got
		} else if got != tree {
			t.Errorf("run %d: flow branch tree %s, want %s", run, got, tree)
		}
	}
}

// isSubsequence reports whether sub is part of all, in order.
func isSubsequence(sub, all []string) bool {
	i := 0
	for _, x := range all {
		if i < len(sub) && sub[i] == x {
			i++
		}
	}
	return i == len(sub)
}

// TestVerifyBatchesQueuedMerges: four writers finish together. Their
// merges run back to back and the verify command runs once the queue is
// empty, not once per merge; every reviewer gets that result and reviews
// the commit it ran on.
func TestVerifyBatchesQueuedMerges(t *testing.T) {
	h := newHarness(t)
	verifyLog := filepath.Join(t.TempDir(), "verify.log")
	h.engine.Verify = "sleep 0.3; git log -1 --format=%s >> " + shq(verifyLog)
	var tasks []Task
	for i := range 4 {
		name := fmt.Sprintf("w%d", i)
		tasks = append(tasks, ptask(name, "implementer", KindWrite, "FAKE work write "+name+".txt "+name, nil, name+".txt"))
	}
	h.fake.setPlan(t, 0, Plan{Tasks: tasks})
	h.newFlow("vb", Options{})
	if err, _ := h.run(context.Background(), "vb"); err != nil {
		t.Fatal(err)
	}
	f := h.wantFlowState("vb", FlowDone)
	merged := mergeOrder(t, h.repo, "vb", f.Branch)
	lines := strings.Split(strings.TrimSpace(readFile(t, verifyLog)), "\n")
	if len(lines) >= len(merged) || lines[len(lines)-1] != "flow vb: merge "+merged[len(merged)-1] {
		t.Errorf("verify runs %v for merges %v: want fewer runs, the last on the last merge", lines, merged)
	}
	for _, c := range stageCalls(h.fake.calls(t), StageVerify, "") {
		if !strings.Contains(c.Prompt, "verify command `sleep 0.3;") || !strings.Contains(c.Prompt, "passed") {
			t.Errorf("%s's review brief lacks the verify result:\n%s", c.Task, c.Prompt)
		}
	}
}

// killPoint names a moment to stop the runner at.
type killPoint struct {
	name string
	hit  func(u Update) bool
}

func taskState(task, state string) killPoint {
	return killPoint{task + " " + state, func(u Update) bool { return u.TaskID == task && u.State == state }}
}

func taskDetail(task, prefix string) killPoint {
	return killPoint{task + " " + prefix, func(u Update) bool { return u.TaskID == task && strings.HasPrefix(u.Detail, prefix) }}
}

// runUntil runs flow id and cancels it (a runner shutdown: the journal is
// left as it is) at the first update kp matches. It fails the test when
// the flow ends without reaching kp.
func (h *harness) runUntil(id string, kp killPoint) {
	h.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := make(chan Update)
	hit := make(chan bool, 1)
	go func() {
		seen := false
		for u := range ch {
			if !seen && kp.hit(u) {
				seen = true
				cancel()
			}
		}
		hit <- seen
	}()
	err := h.engine.Run(ctx, id, ch)
	close(ch)
	if !<-hit {
		h.t.Fatalf("kill point %q never came (Run = %v)", kp.name, err)
	}
	if !errors.Is(err, context.Canceled) {
		h.t.Fatalf("Run stopped at %q = %v, want context.Canceled", kp.name, err)
	}
	h.checkJournal(id, kp.name)
}

// killRunnerWhen runs flow id in a runner process and kills it with
// SIGKILL once cond holds for the journal.
func (h *harness) killRunnerWhen(id, what string, cond func(ts map[string]*store.FlowTask) bool) {
	h.t.Helper()
	runner := h.startRunner(id)
	deadline := time.Now().Add(20 * time.Second)
	for !cond(h.tasks(id)) {
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := runner.Process.Signal(syscall.SIGKILL); err != nil {
		h.t.Fatal(err)
	}
	runner.Wait()
	h.checkJournal(id, what)
}

// checkJournal checks what must hold whenever a runner stops: no task is
// done before its dependencies, and no two write tasks share a merge
// number.
func (h *harness) checkJournal(id, at string) {
	h.t.Helper()
	ts := h.tasks(id)
	seqs := map[int]string{}
	for tid, tk := range ts {
		if tk.State == TaskDone {
			for _, d := range tk.Deps {
				if ts[d].State != TaskDone {
					h.t.Errorf("after %q: %s is done but its dependency %s is %s", at, tid, d, ts[d].State)
				}
			}
		}
		if o, _ := DecodeOutcome(tk.ResultJSON); o.MergeSeq != 0 {
			if other, dup := seqs[o.MergeSeq]; dup {
				h.t.Errorf("after %q: %s and %s share merge #%d", at, tid, other, o.MergeSeq)
			}
			seqs[o.MergeSeq] = tid
		}
	}
}

// TestReadyQueueResumeMidway stops the runner at several points of an
// uneven DAG (while workers run, mid-merge, during a review, between a
// task's work and its merge; gracefully and with SIGKILL), resumes, and
// checks that no worker ran twice, every write task was merged exactly
// once in its recorded order, and the result is complete.
func TestReadyQueueResumeMidway(t *testing.T) {
	plan := Plan{Tasks: []Task{
		ptask("a", "implementer", KindWrite, "FAKE work sleep 150\nFAKE work write a.txt A", nil, "a.txt"),
		ptask("b", "implementer", KindWrite, "FAKE work sleep 700\nFAKE work write b.txt B", nil, "b.txt"),
		ptask("c", "implementer", KindWrite, "FAKE work sleep 100\nFAKE work write c.txt C", []string{"a"}, "c.txt"),
		ptask("d", "explorer", KindRead, "FAKE work sleep 100", []string{"b", "c"}),
		ptask("e", "explorer", KindRead, "FAKE work sleep 300", nil),
	}}
	type kill struct {
		point killPoint                                // graceful stop at an update
		what  string                                   // or SIGKILL when cond holds
		cond  func(ts map[string]*store.FlowTask) bool // (the journal)
	}
	state := func(task, st string) func(ts map[string]*store.FlowTask) bool {
		return func(ts map[string]*store.FlowTask) bool { return ts[task] != nil && ts[task].State == st }
	}
	queued := func(task string) func(ts map[string]*store.FlowTask) bool {
		return func(ts map[string]*store.FlowTask) bool {
			if ts[task] == nil {
				return false
			}
			o, _ := DecodeOutcome(ts[task].ResultJSON)
			return o.MergeSeq != 0
		}
	}
	for _, tc := range []struct {
		name  string
		kills []kill
	}{
		{"while working", []kill{{point: taskState("a", TaskRunning)}}},
		{"mid-merge", []kill{{point: taskDetail("a", StageIntegrate+": merging")}}},
		{"during review", []kill{{point: taskDetail("a", StageVerify)}}},
		{"queued to merge", []kill{{point: taskDetail("c", StageIntegrate+": queued")}}},
		{"dependent running", []kill{{point: taskState("d", TaskRunning)}}},
		{"several points", []kill{
			{point: taskDetail("a", StageIntegrate+": merging")},
			{point: taskState("c", TaskRunning)},
			{point: taskDetail("b", StageIntegrate+": merging")},
			{point: taskDetail("b", StageVerify)},
		}},
		{"sigkill", []kill{
			{what: "c running", cond: state("c", TaskRunning)},
			// b merges right after it is queued: the runner dies mid-merge
			// or just after git committed it (git, in its own session,
			// outlives the runner, then dies of SIGPIPE before it removes
			// MERGE_HEAD).
			{what: "b queued", cond: queued("b")},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.fake.setPlan(t, 0, plan)
			touch(t, filepath.Join(h.fake.dir, "resume-replays"))
			touch(t, filepath.Join(h.fake.dir, "strict-resume"))
			const id = "mid"
			h.newFlow(id, Options{})
			doneBy := map[string]int64{} // task -> when a stopped runner left it done
			for _, k := range tc.kills {
				if k.cond != nil {
					h.killRunnerWhen(id, k.what, k.cond)
				} else {
					h.runUntil(id, k.point)
				}
				// Run kills its workers; a SIGKILLed runner's die with it.
				deadline := time.Now().Add(3 * time.Second)
				for len(workerGroups(h.engine.Dir, id)) != 0 && time.Now().Before(deadline) {
					time.Sleep(10 * time.Millisecond)
				}
				now := time.Now().UnixNano()
				for tid, tk := range h.tasks(id) {
					if _, ok := doneBy[tid]; !ok && tk.State == TaskDone {
						doneBy[tid] = now
					}
				}
			}
			if err := h.engine.RunExclusive(context.Background(), id, nil); err != nil {
				t.Fatal(err)
			}
			f := h.wantFlowState(id, FlowDone)
			cs := h.fake.calls(t)
			ts := h.tasks(id)
			for _, task := range []string{"a", "b", "c", "d", "e"} {
				// Each task's work is one conversation: the workers that
				// completed all ran in one session, at most one of them
				// started it, and the others resumed it. (A worker the
				// runner stopped never completes, so its call is not
				// logged; a --resume of a session it never stored is
				// refused, and the task starts over in a fresh session.)
				fresh := 0
				sessions := map[string]bool{}
				var all []call
				for _, c := range cs {
					if c.Task != task {
						continue
					}
					all = append(all, c)
					if c.Stage == StageWork && !c.NoSession {
						sessions[c.Session] = true
						if !c.Resume {
							fresh++
						}
					}
					if at, ok := doneBy[task]; ok && c.Start > at {
						t.Errorf("%s ran again (%s) after a stopped run left it done", task, c.Stage)
					}
				}
				if fresh > 1 || len(sessions) != 1 {
					t.Errorf("%s: %d fresh work calls in %d sessions, want at most 1 in 1", task, fresh, len(sessions))
				}
				if overlap := maxOverlap(all); overlap > 1 {
					t.Errorf("%s: %d workers at once", task, overlap)
				}
				if tk := ts[task]; tk.State != TaskDone || tk.Attempt != 1 {
					t.Errorf("%s = %s attempt %d", task, tk.State, tk.Attempt)
				}
			}
			for _, task := range []string{"a", "b", "c"} {
				if n := len(stageCalls(cs, StageVerify, task)); n == 0 {
					t.Errorf("%s was never reviewed", task)
				}
			}
			merged := mergeOrder(t, h.repo, id, f.Branch)
			if got := seqOrder(t, ts); !slices.Equal(merged, got) {
				t.Errorf("merged %v, recorded order %v", merged, got)
			}
			sorted := slices.Sorted(slices.Values(merged))
			if !slices.Equal(sorted, []string{"a", "b", "c"}) {
				t.Errorf("merges = %v, want a, b and c once each\n%s", merged,
					git(t, h.repo, "log", "--graph", "--format=%h %s %ci", "--all"))
			}
			if slices.Index(merged, "c") < slices.Index(merged, "a") {
				t.Errorf("c merged before its dependency a: %v", merged)
			}
			for _, name := range []string{"a", "b", "c"} {
				if got := git(t, h.repo, "show", f.Branch+":"+name+".txt"); got != strings.ToUpper(name) {
					t.Errorf("%s.txt = %q", name, got)
				}
			}
			if op := git(t, f.Worktree, "status", "--porcelain"); op != "" {
				t.Errorf("flow worktree dirty:\n%s", op)
			}
			// d, which needs b and c, saw both merged.
			if d := lastCall(t, cs, StageWork, "d"); !strings.Contains(d.Prompt, "done: b") || !strings.Contains(d.Prompt, "done: c") {
				t.Errorf("d's brief lacks its dependencies' results:\n%s", d.Prompt)
			}
		})
	}
}

// TestResumeNumbersLegacyOutcomes: write tasks a journal left waiting to
// merge without a merge number (written before the merge queue existed)
// are numbered and merged in plan order.
func TestResumeNumbersLegacyOutcomes(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("w1", "implementer", KindWrite, "FAKE work sleep 300\nFAKE work write a.txt A\nFAKE verify hang", nil, "a.txt"),
		ptask("w2", "implementer", KindWrite, "FAKE work write b.txt B\nFAKE verify hang", nil, "b.txt"),
	}})
	h.newFlow("legacy", Options{})
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		err, _ := h.run(ctx, "legacy")
		errc <- err
	}()
	waitPidFile(t, h, "w1", StageVerify)
	waitPidFile(t, h, "w2", StageVerify)
	cancel()
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Fatalf("first run = %v", err)
	}
	f := h.flow("legacy")
	if got := mergeOrder(t, h.repo, "legacy", f.Branch); !slices.Equal(got, []string{"w2", "w1"}) {
		t.Fatalf("first run merged %v, want finish order w2, w1", got)
	}
	// Undo both merges and drop the merge numbers: what a journal from
	// before the merge queue holds for two committed, unmerged tasks.
	git(t, f.Worktree, "reset", "-q", "--hard", f.BaseCommit)
	for _, tk := range h.tasks("legacy") {
		o, _ := DecodeOutcome(tk.ResultJSON)
		o.MergeSeq = 0
		tk.ResultJSON = outcomeJSON(o)
		if err := h.store.PutFlowTask(context.Background(), tk); err != nil {
			t.Fatal(err)
		}
	}
	touch(t, filepath.Join(h.fake.dir, "no-hang"))
	if err, _ := h.run(context.Background(), "legacy"); err != nil {
		t.Fatal(err)
	}
	f = h.wantFlowState("legacy", FlowDone)
	if got := mergeOrder(t, h.repo, "legacy", f.Branch); !slices.Equal(got, []string{"w1", "w2"}) {
		t.Errorf("resumed run merged %v, want plan order w1, w2", got)
	}
	if got := seqOrder(t, h.tasks("legacy")); !slices.Equal(got, []string{"w1", "w2"}) {
		t.Errorf("recorded order %v", got)
	}
	for _, id := range []string{"w1", "w2"} {
		if n := len(stageCalls(h.fake.calls(t), StageWork, id)); n != 1 {
			t.Errorf("%s worked %d times", id, n)
		}
	}
}

// TestRunWaitsForOrphanGit: a git command an earlier runner left running
// in the flow worktree (git runs in its own session, so it outlives a
// runner killed with SIGKILL) ends before the resumed run touches the
// worktree.
func TestRunWaitsForOrphanGit(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("w1", "implementer", KindWrite, "FAKE work write a.txt A\nFAKE verify hang", nil, "a.txt"),
	}})
	h.newFlow("og", Options{})
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		err, _ := h.run(ctx, "og")
		errc <- err
	}()
	waitPidFile(t, h, "w1", StageVerify)
	cancel()
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Fatalf("first run = %v", err)
	}
	touch(t, filepath.Join(h.fake.dir, "no-hang"))

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	orphan := &exec.Cmd{Path: exe, Args: []string{"git", "-C", h.flow("og").Worktree, "merge"},
		Env: append(os.Environ(), "FLOWSLEEP_MS=700")}
	if err := orphan.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan int64, 1)
	go func() {
		orphan.Wait()
		exited <- time.Now().UnixNano()
	}()
	err, ups := h.run(context.Background(), "og")
	if err != nil {
		t.Fatal(err)
	}
	h.wantFlowState("og", FlowDone)
	end := <-exited
	if rv := lastCall(t, h.fake.calls(t), StageVerify, "w1"); rv.Start < end {
		t.Errorf("the resumed review started %v before the orphan git ended", time.Duration(end-rv.Start))
	}
	if !slices.ContainsFunc(ups, func(u Update) bool { return strings.Contains(u.Detail, "waiting for the git commands") }) {
		t.Error("no update says the run waits for git")
	}
}
