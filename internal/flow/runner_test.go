package flow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/store"
)

func TestRunReadOnlyParallel(t *testing.T) {
	h := newHarness(t)
	var tasks []Task
	for _, id := range []string{"r1", "r2", "r3", "r4", "r5"} {
		tasks = append(tasks, ptask(id, "explorer", KindRead, "look around\nFAKE work sleep 300", nil))
	}
	h.fake.setPlan(t, 0, Plan{Tasks: tasks, Notes: "n"})
	h.newFlow("par1", Options{MaxPar: 2, Model: "haiku"})

	err, ups := h.run(context.Background(), "par1")
	if err != nil {
		t.Fatal(err)
	}
	f := h.wantFlowState("par1", FlowDone)
	if f.Notes != "n" || !strings.Contains(f.Summary, "Tasks: 5/5 done") || !strings.Contains(f.Summary, "Cost of this run: $0.0070") {
		t.Errorf("notes %q, summary:\n%s", f.Notes, f.Summary)
	}
	if f.Branch != "" || f.Worktree != "" {
		t.Errorf("a read-only flow made a flow branch: %q %q", f.Branch, f.Worktree)
	}

	calls := h.fake.calls(t)
	work := stageCalls(calls, StageWork, "")
	if len(work) != 5 {
		t.Fatalf("%d work calls, want 5", len(work))
	}
	if got := maxOverlap(work); got != 2 {
		t.Errorf("max concurrent workers = %d, want exactly max-par 2", got)
	}
	for _, c := range work {
		if c.Cwd != h.repo {
			t.Errorf("%s ran in %s, want the base checkout %s", c.Task, c.Cwd, h.repo)
		}
		if c.Flow != "par1" || c.BG != "1" || !c.StdinNull {
			t.Errorf("%s: env flow=%q bg=%q stdinNull=%v", c.Task, c.Flow, c.BG, c.StdinNull)
		}
		// Read-only by flags, not by plan mode; no MCP servers.
		want := []string{"-p", "--output-format", "stream-json", "--verbose", "--include-hook-events",
			"--session-id", c.Session, "--permission-mode", "default", "--permission-prompts", "none",
			"--setting-sources", "user", "--strict-mcp-config",
			"--allowedTools", "Read", "Grep", "Glob", "--disallowedTools", "Edit", "Write", "NotebookEdit", "Bash",
			"Edit(.claude/**)", "Write(.claude/**)", "Edit(.mcp.json)", "Write(.mcp.json)",
			"--model", "haiku", "--", c.Prompt}
		if !reflect.DeepEqual(c.Argv, want) {
			t.Errorf("worker argv =\n%q\nwant\n%q", c.Argv, want)
		}
		if !strings.Contains(c.Prompt, "read-only task") || !strings.Contains(c.Prompt, "no editing tools and no shell") || !strings.Contains(c.Prompt, "demo goal") {
			t.Errorf("brief misses goal or read-only rule:\n%s", c.Prompt)
		}
	}
	plans := stageCalls(calls, StagePlan, "")
	if len(plans) != 1 {
		t.Fatalf("%d planner calls", len(plans))
	}
	wantPlan := []string{"-p", "--output-format", "json", "--json-schema", PlanSchema(), "--no-session-persistence",
		"--permission-mode", "default", "--permission-prompts", "none", "--setting-sources", "user", "--strict-mcp-config",
		"--allowedTools", "Read", "Grep", "Glob", "--disallowedTools", "Edit", "Write", "NotebookEdit", "Bash",
		"Edit(.claude/**)", "Write(.claude/**)", "Edit(.mcp.json)", "Write(.mcp.json)",
		"--model", "haiku", "--", plans[0].Prompt}
	if !reflect.DeepEqual(plans[0].Argv, wantPlan) {
		t.Errorf("planner argv = %q", plans[0].Argv)
	}
	if !strings.Contains(plans[0].Prompt, "demo goal") || plans[0].Task != "" {
		t.Errorf("planner prompt/task: %q %q", plans[0].Prompt, plans[0].Task)
	}

	ts := h.tasks("par1")
	for id, tk := range ts {
		o, err := DecodeOutcome(tk.ResultJSON)
		if tk.State != TaskDone || tk.Attempt != 1 || tk.SessionUUID == "" || err != nil || !o.Result.OK || o.Result.Text != "done: "+id {
			t.Errorf("task %s = %+v (%v)", id, tk, err)
		}
		if tk.StartedAt.IsZero() || tk.EndedAt.Before(tk.StartedAt) {
			t.Errorf("task %s times %v..%v", id, tk.StartedAt, tk.EndedAt)
		}
	}
	// Updates: planning, running, every task done, final done.
	var states []string
	for _, u := range ups {
		if u.TaskID == "" {
			states = append(states, u.State)
		}
		if u.FlowID != "par1" || u.At.IsZero() {
			t.Errorf("update %+v", u)
		}
	}
	if !slices.Contains(states, FlowPlanning) || states[len(states)-1] != FlowDone {
		t.Errorf("flow updates = %v", states)
	}
	// Every worker's stream is logged.
	logs, _ := filepath.Glob(filepath.Join(h.engine.Dir, "par1", "logs", "*.jsonl"))
	if len(logs) != 6 {
		t.Errorf("%d log files, want 6 (planner + 5 workers)", len(logs))
	}
}

func TestGlobalSlotsAcrossFlows(t *testing.T) {
	h := newHarness(t)
	h.engine.GlobalSlots = 1
	h.engine.SlotDir = filepath.Join(t.TempDir(), "slots")
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("a", "explorer", KindRead, "FAKE work sleep 150", nil),
		ptask("b", "explorer", KindRead, "FAKE work sleep 150", nil),
	}})
	h.newFlow("g1", Options{})
	h.newFlow("g2", Options{})
	errs := make(chan error, 2)
	for _, id := range []string{"g1", "g2"} {
		go func() {
			err, _ := h.run(context.Background(), id)
			errs <- err
		}()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	h.wantFlowState("g1", FlowDone)
	h.wantFlowState("g2", FlowDone)
	if got := maxOverlap(h.fake.calls(t)); got != 1 {
		t.Errorf("max concurrent claude processes = %d, want 1 (global slots)", got)
	}
}

func TestFileSlotsShared(t *testing.T) {
	dir := t.TempDir()
	a, b := &fileSlots{dir: dir, n: 1}, &fileSlots{dir: dir, n: 1}
	rel, err := a.acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*slotPoll)
	defer cancel()
	if _, err := b.acquire(ctx); err == nil {
		t.Fatal("second holder got the only slot")
	}
	rel()
	rel() // idempotent
	rel2, err := b.acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	rel2()
}

// A waiter that has just started waiting retries within milliseconds,
// not after a full slotPoll: a slot freed while a worker forks stays
// locked only until the child execs.
func TestFileSlotsQuickRetry(t *testing.T) {
	s := &fileSlots{dir: t.TempDir(), n: 1}
	var waits []time.Duration
	for range 5 {
		rel, err := s.acquire(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		got := make(chan time.Time, 1)
		go func() {
			rel2, err := s.acquire(context.Background())
			if err != nil {
				t.Error(err)
			}
			got <- time.Now()
			rel2()
		}()
		time.Sleep(10 * time.Millisecond)
		freed := time.Now()
		rel()
		waits = append(waits, (<-got).Sub(freed))
	}
	slices.Sort(waits)
	if med := waits[len(waits)/2]; med > slotPoll/4 {
		t.Errorf("median wait after the release = %s (all %v), want a retry well under slotPoll %s", med, waits, slotPoll)
	}
}

// Runner b waits for the only slot, which runner a holds; a frees it and
// at once asks again (its next task). b, queued first, gets the slot: a
// runner cannot keep the slots from another flow by asking again faster.
func TestFileSlotsFIFOAcrossRunners(t *testing.T) {
	dir := t.TempDir()
	a, b := &fileSlots{dir: dir, n: 1}, &fileSlots{dir: dir, n: 1}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for round := range 3 {
		relA, err := a.acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		bGot := make(chan func(), 1)
		go func() {
			rel, err := b.acquire(ctx)
			if err != nil {
				t.Error(err)
				rel = func() {}
			}
			bGot <- rel
		}()
		time.Sleep(3 * slotPoll) // b is queued and polls slowly by now
		relA()
		aGot := make(chan func(), 1)
		go func() {
			rel, err := a.acquire(ctx)
			if err != nil {
				t.Error(err)
				rel = func() {}
			}
			aGot <- rel
		}()
		select {
		case relB := <-bGot:
			select {
			case <-aGot:
				t.Fatalf("round %d: a and b both hold the only slot", round)
			default:
			}
			relB()
		case rel := <-aGot:
			rel()
			<-bGot
			t.Fatalf("round %d: a took the slot again ahead of the waiting b", round)
		case <-ctx.Done():
			t.Fatal("timed out")
		}
		(<-aGot)()
	}
	if left, _ := filepath.Glob(filepath.Join(dir, waitPrefix+"*")); len(left) != 0 {
		t.Errorf("waiter files left: %v", left)
	}
}

// Both slots are freed at once while runner b waits; runner a's next two
// tasks ask at that moment. b, queued first, still gets one of them.
func TestFileSlotsFIFOManyFreed(t *testing.T) {
	dir := t.TempDir()
	const n = 2
	a, b := &fileSlots{dir: dir, n: n}, &fileSlots{dir: dir, n: n}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var held []func()
	for range n {
		rel, err := a.acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, rel)
	}
	bGot := make(chan func(), 1)
	go func() {
		rel, err := b.acquire(ctx)
		if err != nil {
			t.Error(err)
			rel = func() {}
		}
		bGot <- rel
	}()
	time.Sleep(3 * slotPoll) // b is queued and polls slowly by now
	aGot := make(chan func(), n)
	for _, rel := range held {
		rel()
	}
	for range n {
		go func() {
			rel, err := a.acquire(ctx)
			if err != nil {
				t.Error(err)
				rel = func() {}
			}
			aGot <- rel
		}()
	}
	var relB func()
	select {
	case relB = <-bGot:
	case <-ctx.Done():
		t.Fatal("b never got a slot")
	}
	select {
	case <-aGot:
	case <-ctx.Done():
		t.Fatal("a got neither slot")
	}
	select {
	case <-aGot:
		t.Fatal("a got both freed slots and b one too")
	case <-time.After(3 * slotPoll):
	}
	relB()
	(<-aGot)()
}

// The file of a waiter whose process died (unlocked) does not hold up the
// queue and is removed.
func TestFileSlotsDeadWaiter(t *testing.T) {
	dir := t.TempDir()
	dead := filepath.Join(dir, fmt.Sprintf("%s%020d-1-1.lock", waitPrefix, 1))
	if err := os.WriteFile(dead, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s := &fileSlots{dir: dir, n: 1}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rel, err := s.acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rel()
	if _, err := os.Stat(dead); err == nil {
		t.Error("the dead waiter's file is still there")
	}
}

func TestInPlaceSequential(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("w1", "implementer", KindWrite, "FAKE work sleep 150\nFAKE work write one.txt 1", nil, "one.txt"),
		ptask("w2", "implementer", KindWrite, "FAKE work sleep 150\nFAKE work write two.txt 2", nil, "two.txt"),
		ptask("w3", "tester", KindWrite, "FAKE work sleep 150\nFAKE work write three.txt 3", nil, "three.txt"),
		ptask("look", "explorer", KindRead, "FAKE work sleep 100", nil),
	}})
	h.newFlow("inp", Options{InPlace: true})
	if err, _ := h.run(context.Background(), "inp"); err != nil {
		t.Fatal(err)
	}
	f := h.wantFlowState("inp", FlowDone)
	calls := h.fake.calls(t)
	var writes []call
	for _, c := range stageCalls(calls, StageWork, "") {
		if c.Task != "look" {
			writes = append(writes, c)
		}
		if c.Cwd != h.repo {
			t.Errorf("%s ran in %s, want the base checkout", c.Task, c.Cwd)
		}
	}
	if len(writes) != 3 || maxOverlap(writes) != 1 {
		t.Errorf("in-place write tasks overlap (%d calls, max %d)", len(writes), maxOverlap(writes))
	}
	if maxOverlap(stageCalls(calls, StageWork, "")) < 2 {
		t.Error("the read task did not run alongside the write tasks")
	}
	for _, c := range stageCalls(calls, StageVerify, "") {
		if c.Cwd != h.repo {
			t.Errorf("reviewer of %s ran in %s", c.Task, c.Cwd)
		}
	}
	if n := len(stageCalls(calls, StageVerify, "")); n != 3 {
		t.Errorf("%d reviews, want 3", n)
	}
	for _, name := range []string{"one.txt", "two.txt", "three.txt"} {
		if _, err := os.Stat(filepath.Join(h.repo, name)); err != nil {
			t.Errorf("%s not written in place: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(h.repo, ".adhoc")); err == nil {
		t.Error("in-place flow created .adhoc/worktrees")
	}
	if br := git(t, h.repo, "branch", "--list", "adhoc/*"); br != "" {
		t.Errorf("in-place flow created branches: %s", br)
	}
	if n := git(t, h.repo, "rev-list", "--count", "HEAD"); n != "1" {
		t.Errorf("in-place flow committed (%s commits)", n)
	}
	if !strings.Contains(f.Summary, "uncommitted") {
		t.Errorf("summary:\n%s", f.Summary)
	}
}

// TestNotARepoRefusesWrites: write tasks never edit a directory in place
// unless the flow asked for it (--in-place).
func TestNotARepoRefusesWrites(t *testing.T) {
	h := newHarness(t)
	plain := t.TempDir()
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{ptask("w", "implementer", KindWrite, "FAKE work write x.txt x", nil, "x.txt")}})
	for id, inPlace := range map[string]bool{"plain": false, "plainip": true} {
		f := &store.Flow{ID: id, Goal: "g", Cwd: plain, OptionsJSON: Options{InPlace: inPlace}.JSON()}
		if err := h.store.CreateFlow(context.Background(), f); err != nil {
			t.Fatal(err)
		}
	}
	if err, _ := h.run(context.Background(), "plain"); err != nil {
		t.Fatal(err)
	}
	f := h.wantFlowState("plain", FlowFailed)
	if !strings.Contains(f.Error, "not inside a git work tree") || !strings.Contains(f.Error, "--in-place") {
		t.Errorf("error = %q", f.Error)
	}
	if _, err := os.Stat(filepath.Join(plain, "x.txt")); !os.IsNotExist(err) {
		t.Errorf("a write task edited the directory without --in-place: %v", err)
	}
	if err, _ := h.run(context.Background(), "plainip"); err != nil {
		t.Fatal(err)
	}
	h.wantFlowState("plainip", FlowDone)
	if _, err := os.Stat(filepath.Join(plain, "x.txt")); err != nil {
		t.Error(err)
	}
	// A repository without commits is refused the same way.
	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.MkdirAll(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, empty, "init", "-q")
	f2 := &store.Flow{ID: "nocommit", Goal: "g", Cwd: empty, OptionsJSON: "{}"}
	if err := h.store.CreateFlow(context.Background(), f2); err != nil {
		t.Fatal(err)
	}
	if err, _ := h.run(context.Background(), "nocommit"); err != nil {
		t.Fatal(err)
	}
	if f := h.wantFlowState("nocommit", FlowFailed); !strings.Contains(f.Error, "no commits") {
		t.Errorf("error = %q", f.Error)
	}
}

func TestPlannerRepair(t *testing.T) {
	cyclic := Plan{Tasks: []Task{
		ptask("a", "explorer", KindRead, "x", []string{"b"}),
		ptask("b", "explorer", KindRead, "x", []string{"a"}),
	}}
	valid := Plan{Tasks: []Task{ptask("a", "adhoc:explorer", KindRead, "x", nil)}}

	t.Run("repaired", func(t *testing.T) {
		h := newHarness(t)
		h.fake.setPlan(t, 1, cyclic)
		h.fake.setPlan(t, 2, valid)
		h.newFlow("rep", Options{})
		if err, _ := h.run(context.Background(), "rep"); err != nil {
			t.Fatal(err)
		}
		h.wantFlowState("rep", FlowDone)
		plans := stageCalls(h.fake.calls(t), StagePlan, "")
		if len(plans) != 2 {
			t.Fatalf("%d planner calls, want 2", len(plans))
		}
		if !strings.Contains(plans[1].Prompt, "dependency cycle") || !strings.Contains(plans[1].Prompt, "Previous plan") {
			t.Errorf("repair prompt lacks the validation errors:\n%s", plans[1].Prompt)
		}
		if r := h.tasks("rep")["a"].Role; r != "explorer" {
			t.Errorf("role stored as %q, want the bare name", r)
		}
	})

	for name, plans := range map[string][]any{
		"invalid twice": {cyclic, cyclic},
		"not json":      {"I think you should...", "still no json"},
		"too many": {func() Plan {
			var p Plan
			for i := range MaxTasks + 1 {
				p.Tasks = append(p.Tasks, ptask("t"+strconv.Itoa(i), "explorer", KindRead, "x", nil))
			}
			return p
		}(), Plan{Tasks: []Task{ptask("a", "wizard", KindRead, "x", nil)}}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.fake.setPlan(t, 1, plans[0])
			h.fake.setPlan(t, 2, plans[1])
			h.newFlow("bad", Options{})
			if err, _ := h.run(context.Background(), "bad"); err != nil {
				t.Fatalf("Run = %v, want nil with a failed flow", err)
			}
			f := h.wantFlowState("bad", FlowFailed)
			if !strings.Contains(f.Error, "after one repair attempt") {
				t.Errorf("error = %q", f.Error)
			}
			calls := h.fake.calls(t)
			if len(calls) != 2 || len(stageCalls(calls, StagePlan, "")) != 2 {
				t.Errorf("calls = %d (want 2 planner calls and no workers)", len(calls))
			}
			if len(h.tasks("bad")) != 0 {
				t.Error("an invalid plan reached the journal")
			}
		})
	}
}

// TestPlannerDenied: a planner result that carries a permission denial
// (its read-only profile denies tools it may try) still yields its plan;
// without a plan it gets the repair round, never the approval hint.
func TestPlannerDenied(t *testing.T) {
	valid := Plan{Tasks: []Task{ptask("a", "explorer", KindRead, "x", nil)}}
	t.Run("plan despite a denial", func(t *testing.T) {
		h := newHarness(t)
		h.fake.setPlan(t, 0, valid)
		touch(t, filepath.Join(h.fake.dir, "planner-deny"))
		h.newFlow("pd", Options{})
		if err, _ := h.run(context.Background(), "pd"); err != nil {
			t.Fatal(err)
		}
		h.wantFlowState("pd", FlowDone)
		if n := len(stageCalls(h.fake.calls(t), StagePlan, "")); n != 1 {
			t.Errorf("%d planner calls, want 1", n)
		}
	})
	t.Run("no plan", func(t *testing.T) {
		h := newHarness(t)
		h.fake.setPlan(t, 1, "NOPLAN")
		h.fake.setPlan(t, 2, valid)
		touch(t, filepath.Join(h.fake.dir, "planner-deny"))
		h.newFlow("pn", Options{})
		if err, _ := h.run(context.Background(), "pn"); err != nil {
			t.Fatal(err)
		}
		h.wantFlowState("pn", FlowDone)
		plans := stageCalls(h.fake.calls(t), StagePlan, "")
		if len(plans) != 2 || !strings.Contains(plans[1].Prompt, "returned no plan") || strings.Contains(plans[1].Prompt, "approve it") {
			t.Errorf("%d planner calls; repair prompt:\n%s", len(plans), plans[len(plans)-1].Prompt)
		}
	})
}

func TestPlannerGatewayErrors(t *testing.T) {
	t.Run("auth", func(t *testing.T) {
		h := newHarness(t)
		h.fake.setPlan(t, 0, "ERROR 401")
		h.newFlow("pa", Options{})
		err, _ := h.run(context.Background(), "pa")
		if !errors.Is(err, ErrFatal) {
			t.Fatalf("Run = %v, want ErrFatal", err)
		}
		f := h.wantFlowState("pa", FlowFailed)
		if !strings.Contains(f.Error, "adhoc doctor --probe") {
			t.Errorf("error lacks the hint: %q", f.Error)
		}
	})
	t.Run("rate limited then ok", func(t *testing.T) {
		h := newHarness(t)
		h.fake.setPlan(t, 1, "ERROR 429")
		h.fake.setPlan(t, 2, "ERROR 529")
		h.fake.setPlan(t, 3, Plan{Tasks: []Task{ptask("a", "explorer", KindRead, "x", nil)}})
		h.newFlow("pr", Options{})
		if err, _ := h.run(context.Background(), "pr"); err != nil {
			t.Fatal(err)
		}
		h.wantFlowState("pr", FlowDone)
		if !reflect.DeepEqual(h.backoff, []int{1, 2}) {
			t.Errorf("backoff calls = %v", h.backoff)
		}
	})
}

func TestRateLimitRetry(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{ptask("a", "explorer", KindRead, "FAKE work error-once 429", nil)}})
	h.newFlow("rl", Options{})
	if err, _ := h.run(context.Background(), "rl"); err != nil {
		t.Fatal(err)
	}
	h.wantFlowState("rl", FlowDone)
	work := stageCalls(h.fake.calls(t), StageWork, "a")
	if len(work) != 2 || work[0].Session == work[1].Session {
		t.Fatalf("work calls = %+v, want 2 in fresh sessions", work)
	}
	if tk := h.tasks("rl")["a"]; tk.Attempt != 1 || tk.SessionUUID != work[1].Session {
		t.Errorf("task = attempt %d session %s (want 1, %s)", tk.Attempt, tk.SessionUUID, work[1].Session)
	}
	if !reflect.DeepEqual(h.backoff, []int{1}) {
		t.Errorf("backoff = %v", h.backoff)
	}

	// Always overloaded: 1 + 3 retries, then failed.
	h2 := newHarness(t)
	h2.fake.setPlan(t, 0, Plan{Tasks: []Task{ptask("a", "explorer", KindRead, "FAKE work error 529", nil)}})
	h2.newFlow("ov", Options{})
	if err, _ := h2.run(context.Background(), "ov"); err != nil {
		t.Fatal(err)
	}
	h2.wantFlowState("ov", FlowFailed)
	if n := len(stageCalls(h2.fake.calls(t), StageWork, "a")); n != 4 {
		t.Errorf("%d attempts, want 4 (max 3 retries)", n)
	}
}

func TestFatalErrorStopsFlow(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("bad", "explorer", KindRead, "FAKE work sleep 100\nFAKE work error 404", nil),
		ptask("slow", "explorer", KindRead, "FAKE work sleep 20000", nil),
		ptask("later", "explorer", KindRead, "x", []string{"slow"}),
	}})
	h.newFlow("fa", Options{})
	start := time.Now()
	err, _ := h.run(context.Background(), "fa")
	if !errors.Is(err, ErrFatal) {
		t.Fatalf("Run = %v, want ErrFatal", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Error("the slow worker was not stopped")
	}
	f := h.wantFlowState("fa", FlowFailed)
	if !strings.Contains(f.Error, "adhoc doctor --probe") || !strings.Contains(f.Error, "model") {
		t.Errorf("error = %q", f.Error)
	}
	ts := h.tasks("fa")
	if ts["bad"].State != TaskFailed || ts["slow"].State != TaskPending || ts["later"].State != TaskPending {
		t.Errorf("states bad=%s slow=%s later=%s", ts["bad"].State, ts["slow"].State, ts["later"].State)
	}
	if n := len(stageCalls(h.fake.calls(t), StageWork, "later")); n != 0 {
		t.Error("a task started after the fatal error")
	}
}

func TestDeniedNeedsApproval(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("clean", "implementer", KindWrite, "FAKE work deny rm -rf build", nil, "x.txt"),
		ptask("after", "explorer", KindRead, "x", []string{"clean"}),
		ptask("other", "explorer", KindRead, "x", nil),
	}})
	h.newFlow("den", Options{})
	if err, _ := h.run(context.Background(), "den"); err != nil {
		t.Fatal(err)
	}
	f := h.wantFlowState("den", FlowNeedsApproval)
	ts := h.tasks("den")
	if ts["clean"].State != TaskNeedsApproval || ts["after"].State != TaskBlocked || ts["other"].State != TaskDone {
		t.Fatalf("states clean=%s after=%s other=%s", ts["clean"].State, ts["after"].State, ts["other"].State)
	}
	o, _ := DecodeOutcome(ts["clean"].ResultJSON)
	if len(o.Result.Denials) != 1 || o.Result.Denials[0] != (Denial{Tool: "Bash", Input: "rm -rf build"}) {
		t.Errorf("denials = %+v", o.Result.Denials)
	}
	if !strings.Contains(f.Error, "approval") {
		t.Errorf("error = %q", f.Error)
	}
	if n := len(stageCalls(h.fake.calls(t), StageVerify, "")); n != 0 {
		t.Error("a task needing approval was reviewed")
	}
}

func TestCancelKillsProcessGroup(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{ptask("hang", "explorer", KindRead, "FAKE work spawn-sleep", nil)}})
	h.newFlow("can", Options{})
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		err, _ := h.run(ctx, "can")
		errc <- err
	}()
	childFile := filepath.Join(h.fake.dir, "child-hang.pid")
	pidFile := filepath.Join(h.fake.dir, "pid-hang.pid")
	deadline := time.Now().Add(20 * time.Second)
	for {
		if _, err := os.Stat(pidFile); err == nil {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("worker never started")
		}
		time.Sleep(20 * time.Millisecond)
	}
	child, _ := strconv.Atoi(strings.TrimSpace(readFile(t, childFile)))
	worker, _ := strconv.Atoi(strings.TrimSpace(readFile(t, pidFile)))
	cancel()
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v, want context.Canceled", err)
	}
	for _, pid := range []int{worker, child} {
		waitGone(t, pid)
	}
	// The journal keeps the task running with its session for a resume.
	tk := h.tasks("can")["hang"]
	if tk.State != TaskRunning || tk.SessionUUID == "" {
		t.Errorf("after cancel: %s %q", tk.State, tk.SessionUUID)
	}
	if st := h.flow("can").State; st != FlowRunning {
		t.Errorf("flow state after cancel = %s", st)
	}
}

// waitGone waits until pid has exited (or is a zombie awaiting reaping).
func waitGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if syscall.Kill(pid, 0) != nil {
			return
		}
		if b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); err == nil {
			if f := strings.Fields(string(b[strings.LastIndexByte(string(b), ')')+1:])); len(f) > 0 && f[0] == "Z" {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	syscall.Kill(pid, syscall.SIGKILL)
	t.Errorf("process %d survived the cancel", pid)
}

func TestResumeRunningTask(t *testing.T) {
	h := newHarness(t)
	h.newFlow("res", Options{})
	ctx := context.Background()
	err := h.store.ReplaceFlowTasks(ctx, "res", []store.FlowTask{
		{ID: "a", Seq: 0, Title: "A", Role: "explorer", Kind: KindRead, Brief: "a", State: TaskDone, Attempt: 1, SessionUUID: "11111111-1111-4111-8111-111111111111"},
		{ID: "b", Seq: 1, Title: "B", Role: "explorer", Kind: KindRead, Brief: "b", Deps: []string{"a"}, State: TaskRunning, Attempt: 1, SessionUUID: "22222222-2222-4222-8222-222222222222"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err, _ := h.run(ctx, "res"); err != nil {
		t.Fatal(err)
	}
	h.wantFlowState("res", FlowDone)
	calls := h.fake.calls(t)
	if len(stageCalls(calls, StagePlan, "")) != 0 || len(stageCalls(calls, StageWork, "a")) != 0 {
		t.Error("a planned flow was re-planned or a done task re-run")
	}
	b := stageCalls(calls, StageWork, "b")
	if len(b) != 1 || !b[0].Resume || b[0].Session != "22222222-2222-4222-8222-222222222222" || !strings.Contains(b[0].Prompt, "시스템 재시작") {
		t.Fatalf("resume call = %+v", b)
	}
	if !slices.Contains(b[0].Argv, "--resume") || slices.Contains(b[0].Argv, "--session-id") {
		t.Errorf("argv = %q", b[0].Argv)
	}
	if tk := h.tasks("res")["b"]; tk.Attempt != 1 || tk.State != TaskDone {
		t.Errorf("b = attempt %d state %s", tk.Attempt, tk.State)
	}
}

func TestRolesAndRemoteOps(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("deploy", "remote-ops", KindRead, "x", nil),
		ptask("check", "explorer", KindRead, "x", []string{"deploy"}),
		ptask("build", "tester", KindRead, "x", nil),
	}})
	// explorer is configured, tester falls back to the default profile.
	h.engine.Roles = map[string]config.Role{"explorer": {Mode: "plan"}}
	h.newFlow("ro", Options{Allow: []string{"Bash(ls *)"}})
	if err, _ := h.run(context.Background(), "ro"); err != nil {
		t.Fatal(err)
	}
	h.wantFlowState("ro", FlowDone)
	ts := h.tasks("ro")
	if ts["deploy"].State != TaskSkipped || ts["check"].State != TaskDone {
		t.Errorf("deploy=%s check=%s", ts["deploy"].State, ts["check"].State)
	}
	calls := h.fake.calls(t)
	if len(stageCalls(calls, StageWork, "deploy")) != 0 {
		t.Error("remote-ops task ran without --allow-remote")
	}
	b := stageCalls(calls, StageWork, "build")[0]
	i := slices.Index(b.Argv, "--allowedTools")
	j := slices.Index(b.Argv, "--disallowedTools")
	k := slices.Index(b.Argv, "--")
	if i < 0 || j < i || k < j {
		t.Fatalf("tester argv = %q", b.Argv)
	}
	want := []string{"Bash(go test *)", "Bash(go build *)", "Bash(make *)", "Bash(npm test *)", "Bash(pytest *)",
		"Bash(git status)", "Bash(git status *)", "Bash(git diff)", "Bash(git diff *)", "Bash(ls *)"}
	if got := b.Argv[i+1 : j]; !reflect.DeepEqual(got, want) {
		t.Errorf("allowedTools = %q", got)
	}
	// A read task of an editing role runs read-only: no editing tools,
	// and acceptEdits becomes default.
	if got := b.Argv[j+1 : k]; !reflect.DeepEqual(got, append([]string{"Edit", "Write", "NotebookEdit"}, configDeny...)) {
		t.Errorf("disallowedTools = %q", got)
	}
	if k := slices.Index(b.Argv, "--permission-mode"); b.Argv[k+1] != "default" {
		t.Errorf("tester read task mode = %s", b.Argv[k+1])
	}
	c := stageCalls(calls, StageWork, "check")[0]
	if k := slices.Index(c.Argv, "--allowedTools"); k < 0 || c.Argv[k+1] != "Bash(ls *)" || c.Argv[k+2] != "--disallowedTools" {
		t.Errorf("explorer argv = %q (approved rules only)", c.Argv)
	}

	// --allow-remote runs it; --yolo does not reach a read task (it runs in
	// the user's checkout): its shell commands still need allow rules.
	h2 := newHarness(t)
	h2.fake.setPlan(t, 0, Plan{Tasks: []Task{ptask("deploy", "remote-ops", KindRead, "x", nil)}})
	h2.newFlow("ro2", Options{AllowRemote: true, Yolo: true})
	if err, _ := h2.run(context.Background(), "ro2"); err != nil {
		t.Fatal(err)
	}
	d := stageCalls(h2.fake.calls(t), StageWork, "deploy")
	if len(d) != 1 || d[0].Argv[slices.Index(d[0].Argv, "--permission-mode")+1] != "default" ||
		!strings.Contains(strings.Join(d[0].Argv, " "), "--disallowedTools Edit Write NotebookEdit Edit(.claude/**)") {
		t.Errorf("remote-ops read task with --allow-remote --yolo (default mode, read-only): %+v", d)
	}
}

func TestReport(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{ptask("a", "explorer", KindRead, "x", nil)}})
	h.newFlow("rp", Options{Report: true})
	if err, _ := h.run(context.Background(), "rp"); err != nil {
		t.Fatal(err)
	}
	f := h.wantFlowState("rp", FlowDone)
	path := filepath.Join(h.engine.Dir, "rp", "report", ReportFile)
	if !strings.Contains(f.Summary, "Report: "+path) {
		t.Errorf("summary:\n%s", f.Summary)
	}
	rep := stageCalls(h.fake.calls(t), StageSynthesize, "")
	if len(rep) != 1 || rep[0].Cwd != realpath(t, filepath.Dir(path)) || !strings.Contains(rep[0].Prompt, "Tasks: 1/1 done") {
		t.Errorf("reporter call = %+v", rep)
	}
	if k := slices.Index(rep[0].Argv, "--permission-mode"); rep[0].Argv[k+1] != "acceptEdits" {
		t.Errorf("reporter mode = %s", rep[0].Argv[k+1])
	}
}

func TestOptionsJSON(t *testing.T) {
	o := Options{MaxPar: 3, InPlace: true, Model: "haiku", Allow: []string{"Bash(x)"}}
	got, err := ParseOptions(o.JSON())
	if err != nil || !reflect.DeepEqual(got, o) {
		t.Errorf("round trip = %+v, %v", got, err)
	}
	if got, err := ParseOptions(""); err != nil || !reflect.DeepEqual(got, Options{}) {
		t.Errorf("empty = %+v, %v", got, err)
	}
	if _, err := ParseOptions("{"); err == nil {
		t.Error("bad JSON accepted")
	}
	if _, err := DecodeOutcome("{"); err == nil {
		t.Error("bad outcome accepted")
	}
}

// A read task is done as soon as its worker succeeds, not when its whole
// level ends: a runner stopped while a sibling still runs does not run
// the finished task again on resume.
func TestReadTaskDoneBeforeLevelEnds(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("quick", "explorer", KindRead, "look", nil),
		ptask("hang", "explorer", KindRead, "FAKE work spawn-sleep", nil),
	}})
	h.newFlow("rdone", Options{})
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		err, _ := h.run(ctx, "rdone")
		errc <- err
	}()
	quick := func() string {
		if tk := h.tasks("rdone")["quick"]; tk != nil {
			return tk.State
		}
		return "unplanned"
	}
	deadline := time.Now().Add(20 * time.Second)
	for quick() != TaskDone || countPidFiles(h.fake.dir) == 0 {
		if time.Now().After(deadline) {
			cancel()
			<-errc
			t.Fatalf("quick = %s while hang runs", quick())
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v", err)
	}
	if err := os.WriteFile(filepath.Join(h.fake.dir, "no-hang"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	before := len(stageCalls(h.fake.calls(t), StageWork, "quick"))
	if err, _ := h.run(context.Background(), "rdone"); err != nil {
		t.Fatal(err)
	}
	h.wantFlowState("rdone", FlowDone)
	if n := len(stageCalls(h.fake.calls(t), StageWork, "quick")); n != before {
		t.Errorf("the done read task ran again on resume (%d -> %d calls)", before, n)
	}
	if hang := stageCalls(h.fake.calls(t), StageWork, "hang"); len(hang) == 0 || !hang[len(hang)-1].Resume {
		t.Errorf("hang was not resumed: %+v", hang)
	}
}
