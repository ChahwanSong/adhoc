package flow

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/store"
)

// starts reads $FLOWFAKE_DIR/starts.jsonl: every fake call as it started,
// also those a signal stopped.
func (f *fake) starts(t *testing.T) []call {
	t.Helper()
	fh, err := os.Open(filepath.Join(f.dir, "starts.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	var out []call
	sc := bufio.NewScanner(fh)
	for sc.Scan() {
		var c call
		if err := json.Unmarshal(sc.Bytes(), &c); err != nil {
			t.Fatalf("starts.jsonl: %v", err)
		}
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b call) int { return int(a.Start - b.Start) })
	return out
}

func (h *harness) spend(id string) Spend {
	h.t.Helper()
	return DecodeSpend(h.flow(id).SpendJSON)
}

func (h *harness) outcome(id, task string) Outcome {
	h.t.Helper()
	o, err := DecodeOutcome(h.tasks(id)[task].ResultJSON)
	if err != nil {
		h.t.Fatal(err)
	}
	return o
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// events returns the updates marked with event kind.
func events(ups []Update, kind string) []Update {
	var out []Update
	for _, u := range ups {
		if u.Event == kind {
			out = append(out, u)
		}
	}
	return out
}

func TestFlowBudgetStopsNewWorkers(t *testing.T) {
	t.Run("usd", func(t *testing.T) {
		h := newHarness(t)
		h.fake.setPlan(t, 0, Plan{Tasks: []Task{
			ptask("a", "explorer", KindRead, "FAKE work cost 0.6", nil),
			ptask("b", "explorer", KindRead, "FAKE work cost 0.6", nil),
			ptask("c", "explorer", KindRead, "FAKE work cost 0.6", nil),
			ptask("d", "explorer", KindRead, "FAKE work cost 0.6", []string{"c"}),
		}})
		h.newFlow("bu", Options{MaxWorkers: 1, BudgetUSD: 1})
		err, ups := h.run(context.Background(), "bu")
		if err != nil {
			t.Fatal(err)
		}
		f := h.wantFlowState("bu", FlowBudgetExhausted)
		if !strings.Contains(f.Error, "budget exhausted") || !strings.Contains(f.Error, "of the $1.00 budget") {
			t.Errorf("error = %q", f.Error)
		}
		// Planner $0.002 + a $0.6 stays below $1; b gets --max-budget-usd
		// 0.398 (what is left) and stops there, keeping its session, so c
		// and d never start.
		work := stageCalls(h.fake.calls(t), StageWork, "")
		if len(work) != 2 || work[0].Task != "a" || work[1].Task != "b" {
			t.Fatalf("work calls = %+v, want a then b", work)
		}
		if !near(work[0].MaxBudget, 0.998) || !near(work[1].MaxBudget, 0.398) {
			t.Errorf("--max-budget-usd = %v, %v; want what was left: 0.998, 0.398", work[0].MaxBudget, work[1].MaxBudget)
		}
		ts := h.tasks("bu")
		if ts["a"].State != TaskDone {
			t.Errorf("a = %s, want done", ts["a"].State)
		}
		if ts["b"].State != TaskRunning || ts["b"].SessionUUID == "" {
			t.Errorf("b = %s (session %q), want running with its session for a resume", ts["b"].State, ts["b"].SessionUUID)
		}
		for _, id := range []string{"c", "d"} {
			if o := h.outcome("bu", id); ts[id].State != TaskSkipped || o.Skip != SkipBudget {
				t.Errorf("%s = %s skip %q, want skipped for the budget", id, ts[id].State, o.Skip)
			}
		}
		// b overshoots its cap by one "turn" (the fake's 1%).
		s := h.spend("bu")
		if !near(s.CostUSD, 1.00398) || s.Calls != 3 {
			t.Errorf("spend = %+v, want $1.00398 in 3 calls", s)
		}
		if len(events(ups, EventBudget)) != 1 {
			t.Errorf("budget events = %v", events(ups, EventBudget))
		}
		if !strings.Contains(f.Summary, "Spent: $1.00 of $1.00") {
			t.Errorf("summary:\n%s", f.Summary)
		}
		// b was stopped with the run: not "[running]" (field demo flow N4).
		if !strings.Contains(f.Summary, "[interrupted] b ") || strings.Contains(f.Summary, "[running]") {
			t.Errorf("stopped task in the summary:\n%s", f.Summary)
		}
	})

	t.Run("tokens without cost", func(t *testing.T) {
		// A gateway that reports no cost: the token budget still holds.
		h := newHarness(t)
		h.fake.setPlan(t, 0, Plan{Tasks: []Task{
			ptask("a", "explorer", KindRead, "FAKE work cost 0\nFAKE work tokens 1000", nil),
			ptask("b", "explorer", KindRead, "FAKE work cost 0\nFAKE work tokens 1000", nil),
			ptask("c", "explorer", KindRead, "FAKE work cost 0\nFAKE work tokens 1000", nil),
		}})
		h.newFlow("bt", Options{MaxWorkers: 1, BudgetTokens: 1500})
		if err, _ := h.run(context.Background(), "bt"); err != nil {
			t.Fatal(err)
		}
		h.wantFlowState("bt", FlowBudgetExhausted)
		if n := len(stageCalls(h.fake.calls(t), StageWork, "")); n != 2 {
			t.Errorf("%d work calls, want 2", n)
		}
		if s := h.spend("bt"); s.Tokens() != 2050 {
			t.Errorf("tokens = %d, want 2050 (planner 50 + 2 × 1000)", s.Tokens())
		}
		if h.tasks("bt")["c"].State != TaskSkipped {
			t.Errorf("c = %s, want skipped", h.tasks("bt")["c"].State)
		}
	})

	t.Run("hard stops running workers on live tokens", func(t *testing.T) {
		// The worker's assistant message reports 5000 tokens while it is
		// still working: the ceiling is reached mid-run and BudgetHard
		// stops it; the task keeps its session for a resume.
		h := newHarness(t)
		h.fake.setPlan(t, 0, Plan{Tasks: []Task{
			ptask("slow", "explorer", KindRead, "FAKE work assistant-tokens 5000\nFAKE work sleep 20000", nil),
			ptask("next", "explorer", KindRead, "x", []string{"slow"}),
		}})
		h.newFlow("bh", Options{BudgetTokens: 1000, BudgetHard: true})
		start := time.Now()
		if err, _ := h.run(context.Background(), "bh"); err != nil {
			t.Fatal(err)
		}
		if d := time.Since(start); d > 10*time.Second {
			t.Errorf("the run took %s: the worker was not stopped", d)
		}
		h.wantFlowState("bh", FlowBudgetExhausted)
		ts := h.tasks("bh")
		if ts["slow"].State != TaskRunning || ts["slow"].SessionUUID == "" {
			t.Errorf("slow = %s (session %q), want running with its session", ts["slow"].State, ts["slow"].SessionUUID)
		}
		if ts["next"].State != TaskSkipped {
			t.Errorf("next = %s, want skipped", ts["next"].State)
		}
		if s := h.spend("bh"); s.Tokens() < 5000 {
			t.Errorf("tokens = %d: the stopped worker's assistant usage was not counted", s.Tokens())
		}
	})
}

func TestFlowBudgetResumeAfterRaise(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("a", "explorer", KindRead, "FAKE work cost 0.6", nil),
		ptask("b", "explorer", KindRead, "FAKE work cost 0.6", nil),
		ptask("c", "explorer", KindRead, "FAKE work cost 0.6", nil),
	}})
	h.newFlow("br", Options{MaxWorkers: 1, BudgetUSD: 1})
	if err, _ := h.run(context.Background(), "br"); err != nil {
		t.Fatal(err)
	}
	h.wantFlowState("br", FlowBudgetExhausted)

	ctx := context.Background()
	j := h.journal()
	if _, err := j.Resume(ctx, "br"); !errors.Is(err, ErrBudgetExhausted) {
		t.Fatalf("Resume without a higher budget = %v, want ErrBudgetExhausted", err)
	}
	low := 1.002
	if _, err := j.ResumeWith(ctx, "br", BudgetChange{USD: &low}); !errors.Is(err, ErrBudgetExhausted) {
		t.Fatalf("ResumeWith($1.002) = %v, want ErrBudgetExhausted ($1.00398 spent)", err)
	}
	if o, _ := ParseOptions(h.flow("br").OptionsJSON); o.BudgetUSD != 1 {
		t.Errorf("a refused resume changed the budget to %v", o.BudgetUSD)
	}
	high := 5.0
	f, err := j.ResumeWith(ctx, "br", BudgetChange{USD: &high})
	if err != nil {
		t.Fatal(err)
	}
	if o, _ := ParseOptions(f.OptionsJSON); f.State != FlowPending || o.BudgetUSD != 5 {
		t.Fatalf("after ResumeWith: state %s, budget %v", f.State, o.BudgetUSD)
	}
	if c := h.tasks("br")["c"]; c.State != TaskPending || h.outcome("br", "c").Skip != "" {
		t.Fatalf("c after resume = %s %s, want pending without the budget skip", c.State, c.ResultJSON)
	}
	if err, _ := h.run(ctx, "br"); err != nil {
		t.Fatal(err)
	}
	h.wantFlowState("br", FlowDone)
	work := stageCalls(h.fake.calls(t), StageWork, "")
	var ids []string
	for _, c := range work {
		ids = append(ids, c.Task)
	}
	// b stopped at what was left of the budget: it resumes its session.
	if !slices.Equal(ids, []string{"a", "b", "b", "c"}) || !work[2].Resume || work[2].Session != work[1].Session {
		t.Errorf("work calls = %v, want a, b, b resumed, c", ids)
	}
	if s := h.spend("br"); !near(s.CostUSD, 1.60498) || s.Calls != 5 {
		t.Errorf("spend = %+v, want $1.60498 over both runs", s)
	}

	t.Run("hard-stopped worker resumes its session", func(t *testing.T) {
		h := newHarness(t)
		h.fake.setPlan(t, 0, Plan{Tasks: []Task{
			ptask("slow", "explorer", KindRead, "FAKE work assistant-tokens 5000\nFAKE work sleep 20000", nil),
		}})
		h.newFlow("bhr", Options{BudgetTokens: 1000, BudgetHard: true})
		if err, _ := h.run(context.Background(), "bhr"); err != nil {
			t.Fatal(err)
		}
		h.wantFlowState("bhr", FlowBudgetExhausted)
		sid := h.tasks("bhr")["slow"].SessionUUID
		none := int64(0)
		if _, err := h.journal().ResumeWith(context.Background(), "bhr", BudgetChange{Tokens: &none}); err != nil {
			t.Fatal(err)
		}
		if err, _ := h.run(context.Background(), "bhr"); err != nil {
			t.Fatal(err)
		}
		h.wantFlowState("bhr", FlowDone)
		st := stageCalls(h.fake.starts(t), StageWork, "slow")
		if len(st) != 2 || st[1].Session != sid || !st[1].Resume {
			t.Errorf("work starts = %+v, want the second to resume session %s", st, sid)
		}
	})
}

func TestSpendCountsResumedSessionOnce(t *testing.T) {
	// claude reports a session's cost cumulatively: an approved task that
	// resumes its session must add only what the resume cost.
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("t", "implementer", KindRead, "FAKE work cost 0.3\nFAKE work deny make lint", nil),
	}})
	h.newFlow("sc", Options{})
	if err, _ := h.run(context.Background(), "sc"); err != nil {
		t.Fatal(err)
	}
	h.wantFlowState("sc", FlowNeedsApproval)
	if _, err := h.journal().Approve(context.Background(), "sc", "t", nil); err != nil {
		t.Fatal(err)
	}
	if err, _ := h.run(context.Background(), "sc"); err != nil {
		t.Fatal(err)
	}
	h.wantFlowState("sc", FlowDone)
	// Planner 0.002, the first run 0.3, the approved resume 0.001 (its
	// result reports 0.301 for the session).
	if s := h.spend("sc"); !near(s.CostUSD, 0.303) {
		t.Errorf("spent $%v, want $0.303", s.CostUSD)
	}
}

func TestWorkerStallRestartsThenFails(t *testing.T) {
	stallEngine := func(h *harness) {
		h.engine.StallTimeout = 300 * time.Millisecond
		h.engine.StallRetries = 2
	}
	t.Run("fails after the restarts", func(t *testing.T) {
		h := newHarness(t)
		stallEngine(h)
		// Every run of the session hangs: a resume replays its first prompt.
		if err := os.WriteFile(filepath.Join(h.fake.dir, "resume-replays"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		h.fake.setPlan(t, 0, Plan{Tasks: []Task{
			ptask("hang", "explorer", KindRead, "FAKE work hang-silent", nil),
			ptask("after", "explorer", KindRead, "x", []string{"hang"}),
			ptask("other", "explorer", KindRead, "x", nil),
		}})
		h.newFlow("st", Options{})
		start := time.Now()
		err, ups := h.run(context.Background(), "st")
		if err != nil {
			t.Fatal(err)
		}
		if d := time.Since(start); d > 20*time.Second {
			t.Errorf("took %s", d)
		}
		h.wantFlowState("st", FlowFailed)
		st := stageCalls(h.fake.starts(t), StageWork, "hang")
		if len(st) != 3 {
			t.Fatalf("%d work starts of hang, want 3 (the run and 2 restarts): %+v", len(st), st)
		}
		for i, c := range st[1:] {
			if !c.Resume || c.Session != st[0].Session {
				t.Errorf("restart %d = %+v, want a resume of session %s", i+1, c, st[0].Session)
			}
		}
		ts := h.tasks("st")
		if ts["hang"].State != TaskFailed || ts["hang"].Attempt != 1 {
			t.Errorf("hang = %s attempt %d, want failed at attempt 1 (restarts are no review attempts)", ts["hang"].State, ts["hang"].Attempt)
		}
		if d := TaskDetail(ts["hang"]); !strings.HasPrefix(d, "stalled: no stream-json output for 300ms; restarted 2 times") {
			t.Errorf("hang detail = %q", d)
		}
		if ts["after"].State != TaskBlocked || ts["other"].State != TaskDone {
			t.Errorf("after = %s, other = %s; want blocked and done", ts["after"].State, ts["other"].State)
		}
		if ev := events(ups, EventStalled); len(ev) != 3 || ev[0].TaskID != "hang" || !strings.Contains(ev[0].Detail, "restarting (1/2)") ||
			!strings.Contains(ev[2].Detail, "giving up") {
			t.Errorf("stall events = %+v", ev)
		}
		if s := h.spend("st"); s.Stalls != 3 || len(s.Events) != 3 || s.Events[0].Restart != 1 || s.Events[2].Restart != 0 {
			t.Errorf("spend = %+v", s)
		}
	})

	t.Run("recovers on a restart", func(t *testing.T) {
		h := newHarness(t)
		stallEngine(h)
		h.fake.setPlan(t, 0, Plan{Tasks: []Task{
			ptask("w", "implementer", KindWrite, "FAKE work write out.txt hello\nFAKE work hang-silent-once", nil, "out.txt"),
		}})
		h.newFlow("sr", Options{})
		if err, _ := h.run(context.Background(), "sr"); err != nil {
			t.Fatal(err)
		}
		f := h.wantFlowState("sr", FlowDone)
		st := stageCalls(h.fake.starts(t), StageWork, "w")
		if len(st) != 2 || !st[1].Resume || st[1].Session != st[0].Session {
			t.Fatalf("work starts = %+v, want the run and one resume", st)
		}
		if a := h.tasks("sr")["w"].Attempt; a != 1 {
			t.Errorf("attempt = %d, want 1", a)
		}
		if got := readFile(t, filepath.Join(f.Worktree, "out.txt")); got != "hello\n" {
			t.Errorf("out.txt = %q", got)
		}
	})
}

func TestWorkerTimeout(t *testing.T) {
	h := newHarness(t)
	// The worker keeps printing, so it never stalls, but runs too long.
	h.engine.WorkerTimeout = 500 * time.Millisecond
	h.engine.StallTimeout = 300 * time.Millisecond
	h.engine.StallRetries = 1
	if err := os.WriteFile(filepath.Join(h.fake.dir, "resume-replays"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{ptask("busy", "explorer", KindRead, "FAKE work tick 20", nil)}})
	h.newFlow("to", Options{})
	err, ups := h.run(context.Background(), "to")
	if err != nil {
		t.Fatal(err)
	}
	h.wantFlowState("to", FlowFailed)
	if st := stageCalls(h.fake.starts(t), StageWork, "busy"); len(st) != 2 || !st[1].Resume {
		t.Fatalf("work starts = %+v, want the run and one resume", st)
	}
	if d := TaskDetail(h.tasks("to")["busy"]); !strings.HasPrefix(d, "timeout: ran longer than 500ms; restarted 1 times") {
		t.Errorf("detail = %q", d)
	}
	if len(events(ups, EventTimeout)) != 2 || len(events(ups, EventStalled)) != 0 {
		t.Errorf("events: %d timeouts, %d stalls", len(events(ups, EventTimeout)), len(events(ups, EventStalled)))
	}
	if s := h.spend("to"); s.Timeouts != 2 || s.Stalls != 0 {
		t.Errorf("spend = %+v", s)
	}
}

func TestPlannerTimeout(t *testing.T) {
	h := newHarness(t)
	h.engine.PlannerTimeout = 300 * time.Millisecond
	if err := os.WriteFile(filepath.Join(h.fake.dir, "planner-sleep-ms"), []byte("10000"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{ptask("a", "explorer", KindRead, "x", nil)}})
	h.newFlow("pt", Options{})
	start := time.Now()
	if err, _ := h.run(context.Background(), "pt"); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %s: the planner was not stopped", d)
	}
	f := h.wantFlowState("pt", FlowFailed)
	if !strings.Contains(f.Error, "did not finish within 300ms") || !strings.Contains(f.Error, "planner_timeout") {
		t.Errorf("error = %q", f.Error)
	}
	if len(h.tasks("pt")) != 0 || len(stageCalls(h.fake.starts(t), StageWork, "")) != 0 {
		t.Error("a worker ran after the planner timed out")
	}
	if s := h.spend("pt"); s.Timeouts != 1 || len(s.Events) != 1 || s.Events[0].Stage != StagePlan {
		t.Errorf("spend = %+v", s)
	}
}

func TestWorkerBudgetFlagPassed(t *testing.T) {
	plan := Plan{Tasks: []Task{
		ptask("look", "explorer", KindRead, "x", nil),
		ptask("edit", "implementer", KindWrite, "FAKE work write a.txt 1", nil, "a.txt"),
	}}
	flagOf := func(c call) string {
		if i := slices.Index(c.Argv, "--max-budget-usd"); i >= 0 && i+1 < len(c.Argv) {
			return c.Argv[i+1]
		}
		return ""
	}
	t.Run("set", func(t *testing.T) {
		h := newHarness(t)
		h.engine.WorkerBudgetUSD = 0.25
		h.fake.setPlan(t, 0, plan)
		h.newFlow("wb", Options{})
		if err, _ := h.run(context.Background(), "wb"); err != nil {
			t.Fatal(err)
		}
		h.wantFlowState("wb", FlowDone)
		stages := map[string]bool{}
		for _, c := range h.fake.calls(t) {
			if c.Stage == StagePlan {
				if flagOf(c) != "" {
					t.Errorf("the planner got --max-budget-usd %s", flagOf(c))
				}
				continue
			}
			stages[c.Stage] = true
			if got := flagOf(c); got != "0.25" {
				t.Errorf("%s/%s: --max-budget-usd = %q, want 0.25", c.Task, c.Stage, got)
			}
			// Before "--": the brief stays the last argument.
			if i, d := slices.Index(c.Argv, "--max-budget-usd"), slices.Index(c.Argv, "--"); i > d {
				t.Errorf("%s/%s: the flag comes after --", c.Task, c.Stage)
			}
		}
		if !stages[StageWork] || !stages[StageVerify] {
			t.Errorf("stages seen: %v", stages)
		}
	})
	t.Run("unset", func(t *testing.T) {
		h := newHarness(t)
		h.fake.setPlan(t, 0, plan)
		h.newFlow("wn", Options{})
		if err, _ := h.run(context.Background(), "wn"); err != nil {
			t.Fatal(err)
		}
		for _, c := range h.fake.calls(t) {
			if flagOf(c) != "" {
				t.Errorf("%s/%s got --max-budget-usd", c.Task, c.Stage)
			}
		}
	})
}

func TestStreamUsage(t *testing.T) {
	// The result's usage is the run's; the assistant messages' usage
	// (one per API call, repeated per content block) is summed only for a
	// run stopped before its result.
	assistant := func(id string, n int) string {
		return `{"type":"assistant","message":{"id":"` + id + `","content":[{"type":"text","text":"x"}],"usage":{"input_tokens":` +
			strconv.Itoa(n) + `,"cache_read_input_tokens":100}}}` + "\n"
	}
	partial := `{"type":"system","subtype":"init","session_id":"s1"}` + "\n" + assistant("m1", 10) + assistant("m1", 10) + assistant("m2", 5)
	var seen []string
	res, err := ParseStream(strings.NewReader(partial), func(ev StreamEvent) {
		if ev.MessageID != "" && ev.Usage != nil {
			seen = append(seen, ev.MessageID)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	res = res.WithExit(-1, "")
	if want := (Usage{Input: 15, CacheRead: 200}); res.Usage != want || res.SessionID != "s1" {
		t.Errorf("stopped run: usage %+v session %q, want %+v", res.Usage, res.SessionID, want)
	}
	if !slices.Equal(seen, []string{"m1", "m1", "m2"}) {
		t.Errorf("assistant events with usage = %v", seen)
	}
	full := partial + `{"type":"result","subtype":"success","is_error":false,"session_id":"s1","total_cost_usd":0.25,` +
		`"usage":{"input_tokens":2,"output_tokens":3,"cache_read_input_tokens":11837,"cache_creation_input_tokens":16655}}` + "\n"
	res, _ = ParseStream(strings.NewReader(full), nil)
	res = res.WithExit(0, "")
	if want := (Usage{Input: 2, Output: 3, CacheRead: 11837, CacheCreation: 16655}); res.Usage != want || res.CostUSD != 0.25 || res.Usage.Tokens() != 28497 {
		t.Errorf("finished run: usage %+v cost %v", res.Usage, res.CostUSD)
	}
	// Classify (the planner's json output) reads the usage too.
	if r := Classify(0, []byte(`{"type":"result","subtype":"success","usage":{"input_tokens":7}}`), ""); r.Usage.Input != 7 {
		t.Errorf("Classify usage = %+v", r.Usage)
	}
}

func TestSpendJournalRoundTrip(t *testing.T) {
	h := newHarness(t)
	f := h.newFlow("rt", Options{})
	s := Spend{CostUSD: 0.5, Usage: Usage{Input: 3}, Calls: 2, Sessions: map[string]float64{"s": 0.5},
		Stalls: 1, Events: []LiveEvent{{At: time.Unix(100, 0).UTC(), Task: "a", Stage: StageWork, Kind: EventStalled, Restart: 1}}}
	f.SpendJSON = s.JSON()
	f.State = FlowRunning
	if err := h.store.UpdateFlowProgress(context.Background(), f); err != nil {
		t.Fatal(err)
	}
	got := h.spend("rt")
	if got.CostUSD != 0.5 || got.Calls != 2 || got.Sessions["s"] != 0.5 || len(got.Events) != 1 || !got.Events[0].At.Equal(s.Events[0].At) {
		t.Errorf("spend = %+v", got)
	}
	if DecodeSpend("not json").Calls != 0 || DecodeSpend("").CostUSD != 0 {
		t.Error("DecodeSpend of junk is not zero")
	}
}

func TestBudgetFormatting(t *testing.T) {
	for _, c := range []struct {
		n    int64
		want string
	}{{0, "0"}, {950, "950"}, {1000, "1k"}, {182_400, "182.4k"}, {3_200_000, "3.2M"}} {
		if got := FormatTokens(c.n); got != c.want {
			t.Errorf("FormatTokens(%d) = %q, want %q", c.n, got, c.want)
		}
	}
	o := Options{BudgetUSD: 1, BudgetTokens: 500_000}
	s := Spend{CostUSD: 0.412, Usage: Usage{Input: 100_000, CacheRead: 82_400}}
	if got := SpendText(o, s); got != "$0.4120 of $1.00, 182.4k of 500k tokens" {
		t.Errorf("SpendText = %q", got)
	}
	if got := BudgetReached(o, s, 0, 0); got != "" {
		t.Errorf("BudgetReached = %q, want none", got)
	}
	if got := BudgetReached(o, s, 400_000, 0); !strings.Contains(got, "582.4k of the 500k token budget") {
		t.Errorf("BudgetReached with live tokens = %q", got)
	}
	if got := BudgetReached(Options{}, Spend{CostUSD: 100}, 0, 0); got != "" {
		t.Errorf("no budget: %q", got)
	}
}

// TestReserveBudget: the calls in flight hold their caps, so the caps of
// concurrent calls never add up past the ceiling; a call that finds all
// of it reserved waits for a release instead of stopping the flow; a
// per-worker cap below the share is used as is.
func TestReserveBudget(t *testing.T) {
	r := &run{e: &Engine{}, parent: context.Background(), opts: Options{BudgetUSD: 1}, maxWorkers: 2,
		tasks: map[string]*store.FlowTask{"a": {State: TaskPending}, "b": {State: TaskPending}, "c": {State: TaskPending}}}
	ctx := context.Background()
	g1, err := r.reserveBudget(ctx, 0)
	if err != nil || !near(g1.usd, 0.5) || !g1.flowCap || !g1.share {
		t.Fatalf("first grant = %+v, %v; want half the budget, a share", g1, err)
	}
	g2, err := r.reserveBudget(ctx, 0)
	// All that is unreserved, still a share: g1's unspent part comes back.
	if err != nil || !near(g2.usd, 0.5) || !g2.share {
		t.Fatalf("second grant = %+v, %v; want the other half, a share", g2, err)
	}

	// All reserved: the next call waits until one ends.
	got := make(chan budgetGrant, 1)
	go func() {
		g, err := r.reserveBudget(ctx, 0)
		if err != nil {
			t.Error(err)
		}
		got <- g
	}()
	select {
	case g := <-got:
		t.Fatalf("granted %+v while all was reserved", g)
	case <-time.After(100 * time.Millisecond):
	}
	r.mu.Lock()
	r.spend.CostUSD += 0.1 // g1's call spent $0.10 of its $0.50
	r.release(g1)
	r.mu.Unlock()
	var g3 budgetGrant
	select {
	case g3 = <-got:
		if !near(g3.usd, 0.4) {
			t.Errorf("grant after the release = %+v, want the $0.40 left unreserved", g3)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still waiting after a release")
	}
	// Alone (one task left, no call in flight), a call's grant is all
	// that is left: no share.
	r.mu.Lock()
	r.tasks["b"].State, r.tasks["c"].State = TaskDone, TaskDone
	r.spend.CostUSD += 0.5
	r.release(g2)
	r.spend.CostUSD += 0.1
	r.release(g3)
	r.mu.Unlock()
	// (Rounded up to the next 1/10000 of a dollar.)
	if g, err := r.reserveBudget(ctx, 0); err != nil || math.Abs(g.usd-0.3) > 1e-4 || g.share {
		t.Errorf("grant of a call alone = %+v, %v; want the $0.30 left, no share", g, err)
	}

	// A waiting call gives up when its context ends.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := r.reserveBudget(cctx, 0); !errors.Is(err, context.Canceled) {
		t.Errorf("reserve with all reserved and a cancelled context = %v", err)
	}

	// A per-worker cap below the share.
	r2 := &run{e: &Engine{}, parent: context.Background(), opts: Options{BudgetUSD: 1}, maxWorkers: 4}
	if g, err := r2.reserveBudget(ctx, 0.2); err != nil || g.usd != 0.2 || g.flowCap || g.held != 0.2 {
		t.Errorf("grant with a $0.20 worker cap = %+v, %v", g, err)
	}
}
