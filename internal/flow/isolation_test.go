package flow

// Regression tests for the review of the ready-queue scheduler and the
// cost and liveness controls: readers of the integrated work run in
// snapshots (no index.lock collision with a merge, no view of a merge in
// progress), a result printed before the watchdog fires counts, the
// session a restart resumes, the USD ceiling during a run, and the
// commands a stopped worker leaves.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/store"
)

func (f *fake) seen(t *testing.T) []seenEntry {
	t.Helper()
	fh, err := os.Open(filepath.Join(f.dir, "seen.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	var out []seenEntry
	sc := bufio.NewScanner(fh)
	for sc.Scan() {
		var e seenEntry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

// TestReadTaskGitStatusBesideMerges: a read task that depends on a write
// task runs `git status` (which takes the index lock) over and over while
// six other writers are merged. It runs in its own snapshot, so no merge
// fails on index.lock and its own git commands never fail either.
func TestReadTaskGitStatusBesideMerges(t *testing.T) {
	h := newHarness(t)
	h.engine.MaxWorkers = 8
	tasks := []Task{ptask("w0", "implementer", KindWrite, "FAKE work write w0.txt w0", nil, "w0.txt")}
	for i := 1; i <= 6; i++ {
		id := fmt.Sprintf("w%d", i)
		tasks = append(tasks, ptask(id, "implementer", KindWrite,
			fmt.Sprintf("FAKE work sleep %d\nFAKE work write %s.txt %s", 200+150*i, id, id), nil, id+".txt"))
	}
	tasks = append(tasks, ptask("r", "tester", KindRead, "FAKE work status-loop 1500", []string{"w0"}))
	h.fake.setPlan(t, 0, Plan{Tasks: tasks})
	h.newFlow("gs", Options{MaxWorkers: 8})
	if err, _ := h.run(context.Background(), "gs"); err != nil {
		t.Fatal(err)
	}
	f := h.wantFlowState("gs", FlowDone)
	if got := mergeOrder(t, h.repo, "gs", f.Branch); len(got) != 7 {
		t.Errorf("merged %v, want all 7 writers", got)
	}
	cs := h.fake.calls(t)
	r := lastCall(t, cs, StageWork, "r")
	if r.Cwd != SnapshotDir(f, "r") {
		t.Errorf("r ran in %s, want its snapshot %s", r.Cwd, SnapshotDir(f, "r"))
	}
	// The status loop overlapped merges (w1..w6 finish during it).
	overlap := 0
	for _, w := range stageCalls(cs, StageWork, "") {
		if w.Task != "r" && w.Task != "w0" && w.End > r.Start && w.End < r.End {
			overlap++
		}
	}
	if overlap < 3 {
		t.Errorf("only %d writers finished during r's status loop", overlap)
	}
	if b, err := os.ReadFile(filepath.Join(h.fake.dir, "status-errors.jsonl")); err == nil {
		t.Errorf("git status failed in r:\n%s", b)
	}
	if _, err := os.Stat(SnapshotDir(f, "r")); !os.IsNotExist(err) {
		t.Errorf("r's snapshot kept after the flow is done: %v", err)
	}
}

// TestPromotedReadSnapshotKept: read task r is promoted while the flow
// still runs and the person edits a file in its snapshot: the flow's
// cleanup keeps that snapshot with the edit. The untouched snapshot of
// read task u goes, and promoting u after the flow is done makes it again
// at the same path.
func TestPromotedReadSnapshotKept(t *testing.T) {
	h := newHarness(t)
	h.engine.MaxWorkers = 4
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("w", "implementer", KindWrite, "FAKE work write w.txt w", nil, "w.txt"),
		ptask("slow", "implementer", KindWrite, "FAKE work sleep 1500\nFAKE work write s.txt s", nil, "s.txt"),
		ptask("r", "explorer", KindRead, "FAKE work say looked", []string{"w"}),
		ptask("u", "explorer", KindRead, "FAKE work say looked", []string{"w"}),
	}})
	h.newFlow("pr", Options{MaxWorkers: 4})
	ran := make(chan error, 1)
	go func() {
		err, _ := h.run(context.Background(), "pr")
		ran <- err
	}()
	h.waitTask("pr", "r", "r done", func(t *store.FlowTask) bool { return t.State == TaskDone })
	pr, err := h.journal().PromoteTarget(context.Background(), "pr", "r")
	if err != nil {
		t.Fatal(err)
	}
	if pr.Cwd != SnapshotDir(h.flow("pr"), "r") {
		t.Fatalf("promoted r to %s, want its snapshot %s", pr.Cwd, SnapshotDir(h.flow("pr"), "r"))
	}
	notes := filepath.Join(pr.Cwd, "notes.txt")
	if err := os.WriteFile(notes, []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := <-ran; err != nil {
		t.Fatal(err)
	}
	f := h.wantFlowState("pr", FlowDone)
	if b, err := os.ReadFile(notes); err != nil || string(b) != "mine\n" {
		t.Errorf("the edit in the promoted snapshot is gone: %q, %v", b, err)
	}
	ud := SnapshotDir(f, "u")
	if _, err := os.Stat(ud); !os.IsNotExist(err) {
		t.Fatalf("u's untouched snapshot kept after the flow is done: %v", err)
	}
	pu, err := h.journal().PromoteTarget(context.Background(), "pr", "u")
	if err != nil {
		t.Fatalf("promoting u after the flow is done: %v", err)
	}
	if pu.Cwd != ud {
		t.Errorf("promoted u to %s, want %s", pu.Cwd, ud)
	}
	if _, err := os.Stat(filepath.Join(ud, "s.txt")); err != nil {
		t.Errorf("u's snapshot made again is not at the flow branch's tip: %v", err)
	}
}

// TestReadersDoNotSeeMergeInProgress: a and b both write f.txt; b's merge
// conflicts and its resolver works for a while in the flow worktree. a's
// reviewer and the read task r (which depends on a) look at f.txt during
// that time: they see the flow branch as of a's merge, never conflict
// markers, and a passes its review the first time.
func TestReadersDoNotSeeMergeInProgress(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("a", "implementer", KindWrite, "FAKE work write f.txt from a\nFAKE verify sleep 400\nFAKE verify seen f.txt", nil, "f.txt"),
		ptask("b", "implementer", KindWrite, "FAKE work sleep 150\nFAKE work write f.txt from b", nil, "f.txt"),
		ptask("r", "explorer", KindRead, "FAKE work seen f.txt", []string{"a"}),
	}})
	if err := os.WriteFile(filepath.Join(h.fake.dir, "resolve-sleep-ms"), []byte("1500"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.newFlow("rv", Options{})
	if err, _ := h.run(context.Background(), "rv"); err != nil {
		t.Fatal(err)
	}
	f := h.wantFlowState("rv", FlowDone)
	cs := h.fake.calls(t)
	resolve := lastCall(t, cs, StageResolve, "b")
	seen := h.fake.seen(t)
	inWindow := 0
	for _, e := range seen {
		if e.Markers {
			t.Errorf("%s %s saw conflict markers in %s", e.Task, e.Stage, e.Cwd)
		}
		if e.Cwd == f.Worktree {
			t.Errorf("%s %s ran in the flow worktree", e.Task, e.Stage)
		}
		if e.At > resolve.Start && e.At < resolve.End {
			inWindow++
		}
	}
	if len(seen) < 2 || inWindow == 0 {
		t.Errorf("seen = %+v; resolver ran %d..%d: no reader looked while it worked", seen, resolve.Start, resolve.End)
	}
	if a := h.tasks("rv")["a"]; a.Attempt != 1 || len(stageCalls(cs, StageVerify, "a")) != 1 {
		t.Errorf("a: attempt %d, %d reviews; want one of each", a.Attempt, len(stageCalls(cs, StageVerify, "a")))
	}
}

// TestResultBeforeWatchdogCounts: a worker prints its result and then
// lingers (a slow SessionEnd hook) past the stall timeout. Its result
// counts: no restart, no failure, its cost is accounted once.
func TestResultBeforeWatchdogCounts(t *testing.T) {
	for _, retries := range []int{0, 1} {
		t.Run(strconv.Itoa(retries), func(t *testing.T) {
			h := newHarness(t)
			h.engine.StallTimeout = 300 * time.Millisecond
			h.engine.StallRetries = retries
			h.fake.setPlan(t, 0, Plan{Tasks: []Task{
				ptask("w", "explorer", KindRead, "FAKE work cost 0.5\nFAKE work linger 900", nil),
			}})
			h.newFlow("rs", Options{})
			if err, _ := h.run(context.Background(), "rs"); err != nil {
				t.Fatal(err)
			}
			h.wantFlowState("rs", FlowDone)
			if st := stageCalls(h.fake.starts(t), StageWork, "w"); len(st) != 1 {
				t.Errorf("%d work starts, want 1: %+v", len(st), st)
			}
			if s := h.spend("rs"); s.Stalls != 0 || !near(s.CostUSD, 0.502) {
				t.Errorf("spend = %+v, want no stall and $0.502", s)
			}
		})
	}
}

// TestRestartResumesSessionCreatedEarlier: the first run prints init (the
// session exists) and stalls; the first restart stalls before its init
// event. The second restart still resumes the session instead of
// starting the task over.
func TestRestartResumesSessionCreatedEarlier(t *testing.T) {
	h := newHarness(t)
	h.engine.StallTimeout = 300 * time.Millisecond
	h.engine.StallRetries = 2
	if err := os.WriteFile(filepath.Join(h.fake.dir, "resume-replays"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("w", "explorer", KindRead, "FAKE work hang-silent-once\nFAKE work hang-before-init 2", nil),
	}})
	h.newFlow("ss", Options{})
	if err, _ := h.run(context.Background(), "ss"); err != nil {
		t.Fatal(err)
	}
	h.wantFlowState("ss", FlowDone)
	st := stageCalls(h.fake.starts(t), StageWork, "w")
	if len(st) != 3 {
		t.Fatalf("%d work starts, want 3: %+v", len(st), st)
	}
	for i, c := range st[1:] {
		if !c.Resume || c.Session != st[0].Session {
			t.Errorf("restart %d = %+v, want a resume of %s", i+1, c, st[0].Session)
		}
	}
}

// TestUSDBudgetCapsEachRun: with a USD ceiling, every claude call gets
// --max-budget-usd no higher than what is left of it. A worker that would
// spend far more stops at that cap: the flow ends budget_exhausted near
// its ceiling, and the task keeps its session for a resume.
func TestUSDBudgetCapsEachRun(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("big", "explorer", KindRead, "FAKE work cost 5", nil),
	}})
	h.newFlow("cap", Options{BudgetUSD: 1})
	if err, _ := h.run(context.Background(), "cap"); err != nil {
		t.Fatal(err)
	}
	h.wantFlowState("cap", FlowBudgetExhausted)
	w := lastCall(t, h.fake.calls(t), StageWork, "big")
	if w.MaxBudget <= 0 || w.MaxBudget > 0.998+1e-9 {
		t.Errorf("worker --max-budget-usd = %v, want what is left of $1 after the planner's $0.002", w.MaxBudget)
	}
	if p := lastCall(t, h.fake.calls(t), StagePlan, ""); p.MaxBudget != 1 {
		t.Errorf("planner --max-budget-usd = %v, want 1", p.MaxBudget)
	}
	if s := h.spend("cap"); s.CostUSD > 1.02 {
		t.Errorf("spent %v on a $1 budget", s.CostUSD)
	}
	if tk := h.tasks("cap")["big"]; tk.State != TaskRunning || tk.SessionUUID == "" {
		t.Errorf("big = %s (session %q), want running with its session for a resume", tk.State, tk.SessionUUID)
	}
}

// TestUSDBudgetHardStopsRunningWorkers: three workers run in parallel
// under a USD ceiling with BudgetHard and report usage as they go. The
// cost of that usage, estimated from the flow's calls so far, reaches the
// ceiling while they run: they are stopped long before they would end,
// their estimated cost is recorded, and the flow ends budget_exhausted.
func TestUSDBudgetHardStopsRunningWorkers(t *testing.T) {
	h := newHarness(t)
	var tasks []Task
	for _, id := range []string{"a", "b", "c"} {
		// The planner priced 50 tokens at $0.002: 10k tokens cost about $0.40.
		tasks = append(tasks, ptask(id, "explorer", KindRead, "FAKE work assistant-tokens 10000\nFAKE work tick 50\nFAKE work cost 3", nil))
	}
	h.fake.setPlan(t, 0, Plan{Tasks: tasks})
	h.newFlow("hard", Options{MaxWorkers: 3, BudgetUSD: 1, BudgetHard: true})
	start := time.Now()
	if err, _ := h.run(context.Background(), "hard"); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("took %s: the workers were not stopped", d)
	}
	h.wantFlowState("hard", FlowBudgetExhausted)
	s := h.spend("hard")
	if s.EstimatedUSD <= 0 || s.CostUSD > 1.25 {
		t.Errorf("spend = %+v, want an estimate and about $1.2 at most", s)
	}
	for id, tk := range h.tasks("hard") {
		if tk.State != TaskRunning && !(tk.State == TaskSkipped && budgetSkipped(tk)) {
			t.Errorf("%s = %s", id, tk.State)
		}
	}
}

// TestUSDBudgetParallelWorkersReserve: four workers start together under
// a $1 ceiling, each of which would spend $0.90. Each gets only its share
// of what is left (the caps of the calls in flight are reserved), so the
// caps add up to the ceiling at most and the flow spends about $1 (each
// call may pass its cap by one turn), not $3.60.
func TestUSDBudgetParallelWorkersReserve(t *testing.T) {
	h := newHarness(t)
	var tasks []Task
	for _, id := range []string{"a", "b", "c", "d"} {
		tasks = append(tasks, ptask(id, "explorer", KindRead, "FAKE work sleep 300\nFAKE work cost 0.9", nil))
	}
	h.fake.setPlan(t, 0, Plan{Tasks: tasks})
	h.newFlow("par", Options{MaxWorkers: 4, BudgetUSD: 1})
	if err, _ := h.run(context.Background(), "par"); err != nil {
		t.Fatal(err)
	}
	h.wantFlowState("par", FlowBudgetExhausted)
	work := stageCalls(h.fake.calls(t), StageWork, "")
	caps := 0.0
	for _, c := range work {
		if c.MaxBudget <= 0 {
			t.Errorf("%s ran without --max-budget-usd", c.Task)
		}
		caps += c.MaxBudget
	}
	if len(work) != 4 || caps > 0.998+4e-4 {
		t.Errorf("%d work calls with caps adding up to %v; want 4 within the $0.998 left after the planner", len(work), caps)
	}
	// One turn (the fake: 1% of the cap) over at most, per call.
	if s := h.spend("par"); s.CostUSD > 1.02 {
		t.Errorf("spent %v on a $1 budget with 4 parallel workers", s.CostUSD)
	}
}

// TestUSDBudgetShareContinues: a and three cheap tasks start together
// under a $1 ceiling; a needs $0.30, more than its quarter share. When a
// reaches its share the others are done and most of the budget is left,
// so a goes on in its session with a new share instead of exhausting the
// flow.
func TestUSDBudgetShareContinues(t *testing.T) {
	h := newHarness(t)
	// The timing is chosen so the order of the four reservations does not
	// matter (read-task snapshot setup can reorder them under load): b, c
	// and d (1.5 s) are still in flight whenever a reserves its first cap,
	// so a's share is about a quarter of the budget, below its $0.30 cost;
	// a's first call (2.5 s) ends after they finished, so their
	// reservations are back and a's resumed call gets a larger share.
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("a", "explorer", KindRead, "FAKE work sleep 2500\nFAKE work cost 0.3", nil),
		ptask("b", "explorer", KindRead, "FAKE work sleep 1500\nFAKE work say b", nil),
		ptask("c", "explorer", KindRead, "FAKE work sleep 1500\nFAKE work say c", nil),
		ptask("d", "explorer", KindRead, "FAKE work sleep 1500\nFAKE work say d", nil),
	}})
	h.newFlow("share", Options{MaxWorkers: 4, BudgetUSD: 1})
	if err, _ := h.run(context.Background(), "share"); err != nil {
		t.Fatal(err)
	}
	h.wantFlowState("share", FlowDone)
	a := stageCalls(h.fake.calls(t), StageWork, "a")
	if len(a) != 2 || a[0].MaxBudget >= 0.3 || !a[1].Resume || a[1].Session != a[0].Session || a[1].MaxBudget < 0.5 {
		t.Fatalf("a's calls = %+v; want a capped first call, then a resume of its session with a larger cap", a)
	}
	if s := h.spend("share"); s.CostUSD > 0.5 {
		t.Errorf("spent %v", s.CostUSD)
	}
}

// TestStalledWorkerToolCommandReaped: a worker starts a command in a
// session of its own (as claude's Bash tool does) and stalls; claude's
// group is stopped, and before the restart the command is stopped too.
func TestStalledWorkerToolCommandReaped(t *testing.T) {
	h := newHarness(t)
	h.engine.StallTimeout = 400 * time.Millisecond
	h.engine.StallRetries = 1
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("w", "explorer", KindRead, "FAKE work spawn-setsid-hang", nil),
	}})
	h.newFlow("orph", Options{})
	t.Cleanup(func() {
		for _, p := range h.setsidPids(t) {
			syscall.Kill(p, syscall.SIGKILL)
		}
	})
	if err, _ := h.run(context.Background(), "orph"); err != nil {
		t.Fatal(err)
	}
	// The restart resumes the session (its prompt has no directives).
	h.wantFlowState("orph", FlowDone)
	pids := h.setsidPids(t)
	if len(pids) == 0 {
		t.Fatal("the worker started no command")
	}
	deadline := time.Now().Add(5 * time.Second)
	for _, p := range pids {
		for alive(p) && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		if alive(p) {
			t.Errorf("the stalled worker's command %d is still running", p)
		}
	}
}

func (h *harness) setsidPids(t *testing.T) []int {
	b, err := os.ReadFile(filepath.Join(h.fake.dir, "setsid-w.pid"))
	if err != nil {
		return nil
	}
	p, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		return nil
	}
	return []int{p}
}

// alive reports whether pid runs and is no zombie.
func alive(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	st, ok := procStat(pid)
	return !ok || len(st) == 0 || !slices.Contains([]string{"Z", "X"}, st[0])
}
