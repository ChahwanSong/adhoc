//go:build e2e

package e2e

// v0.8 scenarios (plan Task 5): a flow started with `adhoc flow new` runs
// in the daemon's hidden flow window against fakeclaude's headless mode
// (-p: planner, workers, reviewer), shows its progress in the sidebar's
// Flows tab, merges its write task on the flow branch, and survives the
// inner tmux server being killed mid-flow (the daemon's restore starts
// the runner again, which skips done tasks and resumes the running one).
// Every repository is a temp one under the harness; nothing is pushed.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/tmux"
)

// flowCall is one headless fakeclaude call ($FAKECLAUDE_LOG.flow, see
// cmd/fakeclaude Headless). Calls killed by a signal are not logged.
type flowCall struct {
	Flow    string   `json:"flow"`
	Task    string   `json:"task"`
	Stage   string   `json:"stage"`
	Session string   `json:"session"`
	Resume  bool     `json:"resume"`
	Mode    string   `json:"mode"`
	Allowed []string `json:"allowed"`
	Cwd     string   `json:"cwd"`
	Exit    int      `json:"exit"`
	Start   int64    `json:"start"`
	End     int64    `json:"end"`
}

func (h *Harness) flowCalls(flowID string) []flowCall {
	h.t.Helper()
	f, err := os.Open(h.FakeLog + ".flow")
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		h.t.Fatal(err)
	}
	defer f.Close()
	var out []flowCall
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		var c flowCall
		if err := json.Unmarshal(sc.Bytes(), &c); err != nil {
			h.t.Fatalf("flow log line %q: %v", sc.Text(), err)
		}
		if c.Flow == flowID {
			out = append(out, c)
		}
	}
	return out
}

func callsOf(cs []flowCall, stage, task string) []flowCall {
	var out []flowCall
	for _, c := range cs {
		if c.Stage == stage && (task == "" || c.Task == task) {
			out = append(out, c)
		}
	}
	return out
}

// flowShow is the part of `adhoc flow show --json` the tests read.
type flowShow struct {
	ID       string `json:"id"`
	State    string `json:"state"`
	Error    string `json:"error"`
	Done     int    `json:"done"`
	Total    int    `json:"total"`
	Branch   string `json:"branch"`
	Worktree string `json:"worktree"`
	Summary  string `json:"summary"`
	Tasks    []struct {
		ID          string `json:"id"`
		Kind        string `json:"kind"`
		State       string `json:"state"`
		Attempt     int    `json:"attempt"`
		SessionUUID string `json:"sessionUuid"`
		Detail      string `json:"detail"`
		Result      string `json:"result"`
		Review      *struct {
			Verdict string `json:"verdict"`
		} `json:"review"`
	} `json:"tasks"`
}

func (f flowShow) task(id string) (state string, attempt int, session string) {
	for _, t := range f.Tasks {
		if t.ID == id {
			return t.State, t.Attempt, t.SessionUUID
		}
	}
	return "", 0, ""
}

// showFlow reads the journal through `adhoc flow show --json`, which works
// with or without a daemon.
func (h *Harness) showFlow(id string) (flowShow, error) {
	out, err := h.CLI("flow", "show", id, "--json")
	if err != nil {
		return flowShow{}, err
	}
	var f flowShow
	if err := json.Unmarshal([]byte(out), &f); err != nil {
		return flowShow{}, fmt.Errorf("flow show --json: %v: %q", err, out)
	}
	return f, nil
}

// waitFlow polls the journal until pred holds and returns that view.
func (h *Harness) waitFlow(id string, d time.Duration, what string, pred func(flowShow) bool) flowShow {
	h.t.Helper()
	var f flowShow
	var err error
	deadline := time.Now().Add(d)
	for {
		f, err = h.showFlow(id)
		if err == nil && pred(f) {
			return f
		}
		if err == nil && (f.State == "failed" || f.State == "needs_approval") {
			h.t.Fatalf("flow %s ended %s while waiting for %s: %s\n%s", id, f.State, what, f.Error, f.Summary)
		}
		if time.Now().After(deadline) {
			js, _ := json.MarshalIndent(f, "", "  ")
			h.t.Fatalf("timed out after %s waiting for %s (last error %v)\nflow: %s\nsidebar:\n%s", d, what, err, js, h.Screen())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// newFlow writes the plan the fake planner returns, starts a flow in repo
// via the CLI and returns its id.
func newFlow(h *Harness, repo, goal string, plan any) string {
	h.t.Helper()
	data, err := json.Marshal(plan)
	if err != nil {
		h.t.Fatal(err)
	}
	planFile := filepath.Join(h.Root, "plan-"+randHex(h.t)+".json")
	h.writeFile(planFile, string(data))
	out := h.MustCLI("flow", "new", goal+"\nFAKE plan file "+planFile, "--cwd", repo)
	var id string
	if _, err := fmt.Sscanf(out, "flow %s created", &id); err != nil || id == "" {
		h.t.Fatalf("flow new output %q: %v", out, err)
	}
	return id
}

type planTask struct {
	ID         string   `json:"id"`
	Title      string   `json:"title"`
	Role       string   `json:"role"`
	Kind       string   `json:"kind"`
	Deps       []string `json:"deps"`
	Brief      string   `json:"brief"`
	Acceptance string   `json:"acceptance"`
	Files      []string `json:"files"`
}

type testPlan struct {
	Tasks []planTask `json:"tasks"`
	Notes string     `json:"notes"`
}

// flowRow returns the sidebar's flow row for goal (its two lines in the
// full layout) or "" when the Flows tab does not show it.
func flowRow(sidebar, goal string) string {
	lines := strings.Split(sidebar, "\n")
	for i, l := range lines {
		if strings.Contains(l, goal) && i+1 < len(lines) {
			return l + "\n" + lines[i+1]
		}
	}
	return ""
}

// TestFlowEndToEnd: `adhoc flow new` plans three tasks (two read tasks in
// parallel, then a write task depending on both); the Flows tab follows
// the flow to done, the write task's change is merged on the flow branch
// and reviewed, and the base branch is untouched.
func TestFlowEndToEnd(t *testing.T) {
	h := New(t)
	gitIdentity(h)
	repo := newGitRepo(h, "proj")
	base := gitH(h, repo, "rev-parse", "HEAD")

	h.MustCLI("focus", "flows")
	plan := testPlan{Notes: "fake plan", Tasks: []planTask{
		{ID: "scan-code", Title: "Scan the code", Role: "explorer", Kind: "read", Deps: []string{},
			Brief: "Read main.go.\nFAKE work sleep 1500\nFAKE work say main.go declares package main", Files: []string{}},
		{ID: "scan-docs", Title: "Scan the docs", Role: "researcher", Kind: "read", Deps: []string{},
			Brief: "Look for docs.\nFAKE work sleep 1500\nFAKE work say there are no docs yet", Files: []string{}},
		{ID: "add-hello", Title: "Add hello.txt", Role: "implementer", Kind: "write", Deps: []string{"scan-code", "scan-docs"},
			Brief: "Create hello.txt.\nFAKE work sleep 1500\nFAKE work write hello.txt hello from the flow", Acceptance: "hello.txt exists",
			Files: []string{"hello.txt"}},
	}}
	const goal = "Add a hello file"
	id := newFlow(h, repo, goal, plan)

	// The Flows tab shows the flow while it runs, with its tasks unfolded.
	running := h.WaitSidebar("the running flow with its tasks", 20*time.Second, func(s string) bool {
		row := flowRow(s, goal)
		return strings.Contains(row, "running") && strings.Contains(s, "scan-code") && strings.Contains(s, "add-hello")
	})
	if !strings.Contains(flowRow(running, goal), "/3") {
		t.Fatalf("flow row without a progress count:\n%s", running)
	}
	h.WaitSidebar("flow progress 2/3 (read tasks done)", 30*time.Second, func(s string) bool {
		return strings.Contains(flowRow(s, goal), "2/3")
	})
	done := h.WaitSidebar("the flow done 3/3", 60*time.Second, func(s string) bool {
		row := flowRow(s, goal)
		return strings.Contains(row, "3/3") && strings.Contains(row, "done")
	})
	t.Logf("sidebar:\n%s", done)

	f := h.waitFlow(id, 10*time.Second, "the journal to say done", func(f flowShow) bool { return f.State == "done" })
	if f.Done != 3 || f.Total != 3 {
		t.Fatalf("flow progress %d/%d", f.Done, f.Total)
	}
	for _, tk := range f.Tasks {
		if tk.State != "done" || tk.Attempt != 1 {
			t.Fatalf("task %s: %s attempt %d (%s)", tk.ID, tk.State, tk.Attempt, tk.Detail)
		}
		switch {
		case tk.Kind == "write" && (tk.Review == nil || tk.Review.Verdict != "pass"):
			t.Fatalf("write task %s review %+v", tk.ID, tk.Review)
		case tk.Kind == "read" && tk.Review != nil:
			t.Fatalf("read task %s was reviewed", tk.ID)
		}
	}
	if f.Tasks[0].ID != "scan-code" || f.Tasks[0].Result != "main.go declares package main" {
		t.Fatalf("first task %s, result %q", f.Tasks[0].ID, f.Tasks[0].Result)
	}
	if f.Branch != "adhoc/flow-"+id {
		t.Fatalf("flow branch %q", f.Branch)
	}

	// The daemon snapshot agrees.
	h.WaitState(func(s rpc.Snapshot) bool {
		for _, v := range s.Flows {
			if v.ID == id {
				return v.State == "done" && v.Done == 3 && !v.Running
			}
		}
		return false
	}, 15*time.Second)

	// Calls: one planner, three workers, one reviewer (the write task).
	calls := h.flowCalls(id)
	if n := len(callsOf(calls, "plan", "")); n != 1 {
		t.Fatalf("%d planner calls", n)
	}
	for _, task := range []string{"scan-code", "scan-docs", "add-hello"} {
		if n := len(callsOf(calls, "work", task)); n != 1 {
			t.Fatalf("%d work calls for %s", n, task)
		}
	}
	rev := callsOf(calls, "verify", "")
	if len(rev) != 1 || rev[0].Task != "add-hello" || rev[0].Mode != "default" || !slices.Equal(rev[0].Allowed, []string{"Read", "Grep", "Glob"}) {
		t.Fatalf("reviewer calls %+v", rev)
	}
	// The read tasks ran at the same time, in the base checkout, read-only;
	// the write task in its own worktree after both, with the editing role's
	// permissions.
	a, b := callsOf(calls, "work", "scan-code")[0], callsOf(calls, "work", "scan-docs")[0]
	if a.Start >= b.End || b.Start >= a.End {
		t.Fatalf("read tasks did not overlap: %+v %+v", a, b)
	}
	for _, c := range []flowCall{a, b} {
		if c.Cwd != repo || c.Mode != "default" {
			t.Fatalf("read task %s ran in %s with mode %s", c.Task, c.Cwd, c.Mode)
		}
	}
	w := callsOf(calls, "work", "add-hello")[0]
	if w.Start < max(a.End, b.End) {
		t.Fatalf("write task started before its dependencies ended")
	}
	wantWT := filepath.Join(repo, ".adhoc", "worktrees", "flow-"+id+"-add-hello")
	if w.Cwd != wantWT || w.Mode != "acceptEdits" || !slices.Contains(w.Allowed, "Bash(go test *)") {
		t.Fatalf("write task call %+v (want cwd %s)", w, wantWT)
	}

	// The change is merged (--no-ff) on the flow branch; main is untouched
	// and so is the base checkout.
	if got := gitH(h, repo, "show", f.Branch+":hello.txt"); got != "hello from the flow" {
		t.Fatalf("hello.txt on %s = %q", f.Branch, got)
	}
	subjects := gitH(h, repo, "log", "--format=%s", base+".."+f.Branch)
	merges := gitH(h, repo, "log", "--merges", "--format=%s", base+".."+f.Branch)
	if !strings.Contains(subjects, "flow "+id+": add-hello") || !strings.Contains(merges, "merge add-hello") {
		t.Fatalf("flow branch history:\n%s\nmerges:\n%s", subjects, merges)
	}
	if got := gitH(h, repo, "rev-parse", "main"); got != base {
		t.Fatalf("main moved: %s -> %s", base, got)
	}
	if exists(filepath.Join(repo, "hello.txt")) {
		t.Fatal("the write task changed the base checkout")
	}
	if !strings.Contains(f.Summary, "done") {
		t.Fatalf("summary:\n%s", f.Summary)
	}

	// The runner's hidden window is gone once the flow is over.
	h.WaitFor("the flow window to be reaped", 15*time.Second, func() bool {
		_, ok := h.RolePane(tmux.RoleFlow)
		return !ok
	})
}

// TestFlowSurvivesKill: the inner tmux server dies while the write task's
// worker runs (a reboot); after the relaunch the daemon restarts the
// runner, the done read task is not run again, the write task resumes its
// own claude session in its worktree, and the flow finishes.
func TestFlowSurvivesKill(t *testing.T) {
	h := New(t)
	gitIdentity(h)
	repo := newGitRepo(h, "proj")

	plan := testPlan{Tasks: []planTask{
		{ID: "scan", Title: "Scan the code", Role: "explorer", Kind: "read", Deps: []string{},
			Brief: "Read main.go.\nFAKE work say scanned", Files: []string{}},
		{ID: "add-hello", Title: "Add hello.txt", Role: "implementer", Kind: "write", Deps: []string{"scan"},
			Brief: "Create hello.txt.\nFAKE work sleep-once 60000\nFAKE work write hello.txt survived", Acceptance: "hello.txt exists",
			Files: []string{"hello.txt"}},
		{ID: "check", Title: "Check hello.txt", Role: "reviewer", Kind: "read", Deps: []string{"add-hello"},
			Brief: "Read hello.txt.\nFAKE work say looks fine", Files: []string{}},
	}}
	const goal = "Add hello and survive"
	id := newFlow(h, repo, goal, plan)

	// Wait until the write task's worker is up (its transcript exists),
	// then kill everything.
	f := h.waitFlow(id, 30*time.Second, "add-hello to run", func(f flowShow) bool {
		st, _, sid := f.task("add-hello")
		if st != "running" || sid == "" {
			return false
		}
		m, _ := filepath.Glob(filepath.Join(h.ClaudeHome, "projects", "*", sid+".jsonl"))
		return len(m) == 1
	})
	_, _, sid := f.task("add-hello")
	if st, _, _ := f.task("scan"); st != "done" {
		t.Fatalf("scan is %s before the kill", st)
	}
	time.Sleep(300 * time.Millisecond)
	h.KillInner()

	// The journal keeps the flow running, with the write task's session.
	f, err := h.showFlow(id)
	if err != nil {
		t.Fatal(err)
	}
	if st, _, s := f.task("add-hello"); f.State != "running" || st != "running" || s != sid {
		t.Fatalf("after the kill: flow %s, add-hello %s (session %s, want %s)", f.State, st, s, sid)
	}
	if f.Worktree == "" || !exists(f.Worktree) {
		t.Fatalf("flow worktree %q missing after the kill", f.Worktree)
	}

	// Relaunch: the daemon's restore starts the runner again.
	h.Reattach()
	h.MustCLI("focus", "flows")
	h.WaitSidebar("the resumed flow done 3/3", 60*time.Second, func(s string) bool {
		row := flowRow(s, goal)
		return strings.Contains(row, "3/3") && strings.Contains(row, "done")
	})
	f = h.waitFlow(id, 10*time.Second, "the journal to say done", func(f flowShow) bool { return f.State == "done" })
	if st, att, s := f.task("add-hello"); st != "done" || att != 1 || s != sid {
		t.Fatalf("add-hello %s attempt %d session %s (want done, 1, %s)", st, att, s, sid)
	}

	calls := h.flowCalls(id)
	if n := len(callsOf(calls, "plan", "")); n != 1 {
		t.Fatalf("%d planner calls (the plan must not be redone)", n)
	}
	if n := len(callsOf(calls, "work", "scan")); n != 1 {
		t.Fatalf("the done task scan ran %d times", n)
	}
	// The killed worker never logged (SIGTERM); the one that finished is
	// the resume of the same session, in the same worktree.
	work := callsOf(calls, "work", "add-hello")
	wantWT := filepath.Join(repo, ".adhoc", "worktrees", "flow-"+id+"-add-hello")
	if len(work) != 1 || !work[0].Resume || work[0].Session != sid || work[0].Cwd != wantWT {
		t.Fatalf("add-hello work calls %+v (want one resume of %s in %s)", work, sid, wantWT)
	}
	var fresh, resumed int
	for _, s := range h.Starts() {
		if !slices.Contains(s.Argv, "-p") || !slices.Contains(s.Argv, sid) {
			continue
		}
		switch {
		case slices.Contains(s.Argv, "--session-id"):
			fresh++
		case slices.Contains(s.Argv, "--resume"):
			resumed++
		}
	}
	if fresh != 1 || resumed != 1 {
		t.Fatalf("worker starts for session %s: %d fresh, %d resumed (want 1 and 1)", sid, fresh, resumed)
	}
	if n := len(callsOf(calls, "work", "check")); n != 1 {
		t.Fatalf("check ran %d times", n)
	}
	if got := gitH(h, repo, "show", f.Branch+":hello.txt"); got != "survived" {
		t.Fatalf("hello.txt on %s = %q", f.Branch, got)
	}
}
