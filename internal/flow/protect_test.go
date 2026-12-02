package flow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/gitx"
	"github.com/ChahwanSong/adhoc/internal/store"
)

func TestClaudeConfigPaths(t *testing.T) {
	in := []string{
		".claude/settings.json", "sub/.claude/agents/x.md", ".Claude/settings.local.json", ".claude",
		".mcp.json", "pkg/.MCP.json", "a/b/.CLAUDE/hooks/h.sh",
		"docs/claude.md", ".claudeignore", "x.mcp.json", "claude/settings.json", ".mcp.json.bak", "main.go",
		".mcp.json", // twice
	}
	want := []string{".Claude/settings.local.json", ".claude", ".claude/settings.json", ".mcp.json", "a/b/.CLAUDE/hooks/h.sh",
		"pkg/.MCP.json", "sub/.claude/agents/x.md"}
	if got := ClaudeConfigPaths(in); !reflect.DeepEqual(got, want) {
		t.Errorf("ClaudeConfigPaths = %q\nwant %q", got, want)
	}
	if got := ClaudeConfigPaths([]string{"main.go", "README.md"}); got != nil {
		t.Errorf("ClaudeConfigPaths of unprotected paths = %q", got)
	}
}

func TestClaudeConfigError(t *testing.T) {
	e := &ClaudeConfigError{Paths: []string{".claude/settings.json", "pkg/.mcp.json"}, Worktree: "/r/.adhoc/worktrees/flow-x-t"}
	want := "flows may not change Claude config (.claude/settings.json, pkg/.mcp.json); apply by hand from /r/.adhoc/worktrees/flow-x-t or rerun with --allow-claude-config"
	if e.Error() != want {
		t.Errorf("Error() = %q\nwant %q", e.Error(), want)
	}
	if err := fmt.Errorf("integrate: %w", e); !errors.Is(err, ErrClaudeConfig) {
		t.Error("errors.Is(wrapped, ErrClaudeConfig) = false")
	}
	var many []string
	for i := range 13 {
		many = append(many, fmt.Sprintf(".claude/f%02d", i))
	}
	got := (&ClaudeConfigError{Paths: many, Worktree: "/w"}).Error()
	if !strings.Contains(got, ".claude/f09, +3 more)") || strings.Contains(got, "f10") {
		t.Errorf("long list = %q", got)
	}
	// A path chosen by a model stays on one line.
	got = (&ClaudeConfigError{Paths: []string{".claude/a\nb\x1b[2J"}, Worktree: "/w"}).Error()
	if strings.ContainsAny(got, "\n\x1b") || !strings.Contains(got, `".claude/a\nb\x1b[2J"`) {
		t.Errorf("control characters = %q", got)
	}
}

func TestProfileDropsConfigDenyWithOptIn(t *testing.T) {
	e := &Engine{}
	for _, kind := range []string{KindWrite, KindRead} {
		_, _, deny := e.profile("implementer", kind, Options{})
		for _, d := range configDeny {
			if !slices.Contains(deny, d) {
				t.Errorf("%s task: deny %q lacks %s", kind, deny, d)
			}
		}
		_, _, deny = e.profile("implementer", kind, Options{AllowClaudeConfig: true})
		for _, d := range configDeny {
			if slices.Contains(deny, d) {
				t.Errorf("%s task with --allow-claude-config: deny %q holds %s", kind, deny, d)
			}
		}
		if kind == KindRead && !slices.Contains(deny, "Edit") {
			t.Errorf("a read task with --allow-claude-config is no longer read-only: deny %q", deny)
		}
	}
}

// claudeConfigNote is the note of task id of flow flowID whose commit was
// refused.
func claudeConfigNote(flowID, id, wt string, paths ...string) string {
	return "commit: " + (&ClaudeConfigError{Paths: paths, Worktree: wt, Stage: GateCommit, FlowID: flowID, TaskID: id}).Error()
}

// TestClaudeConfigErrorRemedies: each refusal says where the change is
// kept and how to go on (review, accept, or take it out and resume).
func TestClaudeConfigErrorRemedies(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	wt := filepath.Join(home, ".local", "share", "adhoc", "worktrees", "repo-01234567", "flow-f1-cfg")
	cases := map[string][]string{
		GateCommit: {"flows may not change Claude config (.claude/settings.json); the work is kept uncommitted in ~/.local/share/adhoc/worktrees/repo-01234567/flow-f1-cfg",
			"adhoc flow promote f1 cfg", "adhoc flow resume f1 --allow-claude-config", "restore those paths there and run adhoc flow resume f1"},
		GateMerge: {"branch adhoc/flow-f1-cfg of task cfg commits it", "git -C ~/.local/share/adhoc/worktrees/repo-01234567/flow-f1-cfg checkout 0123456789ab -- <path>",
			"adhoc flow resume f1 --allow-claude-config"},
		GateConclude: {"the merge in progress in ~/", "adhoc flow resume f1 --allow-claude-config", "or abort it"},
	}
	for stage, want := range cases {
		e := &ClaudeConfigError{Paths: []string{".claude/settings.json"}, Worktree: wt, Stage: stage, FlowID: "f1", TaskID: "cfg",
			Branch: "adhoc/flow-f1-cfg", Base: "0123456789abcdef"}
		for _, w := range want {
			if !strings.Contains(e.Error(), w) {
				t.Errorf("%s: %q lacks %q", stage, e.Error(), w)
			}
		}
		if got := e.Short(); got != "Claude config refused (.claude/settings.json); see adhoc flow show f1" {
			t.Errorf("%s: Short = %q", stage, got)
		}
	}
}

// TestGatedTaskResumes: a task whose commit was refused keeps its work for
// a resume, which commits it without running the worker again: after the
// user took the config out of the worktree, or with --allow-claude-config.
func TestGatedTaskResumes(t *testing.T) {
	for _, allow := range []bool{false, true} {
		h := newHarness(t)
		ctx := context.Background()
		h.fake.setPlan(t, 0, Plan{Tasks: []Task{
			ptask("cfg", "implementer", KindWrite, "FAKE work write .claude/settings.json {}\nFAKE work write main.go package main", nil, "main.go"),
		}})
		h.newFlow("g", Options{})
		err, ups := h.run(ctx, "g")
		if err != nil {
			t.Fatal(err)
		}
		f0 := h.wantFlowState("g", FlowFailed)
		tk := h.tasks("g")["cfg"]
		if got, want := TaskDetail(tk), "commit: Claude config refused (.claude/settings.json); see adhoc flow show g"; got != want {
			t.Errorf("TaskDetail = %q, want %q", got, want)
		}
		if want := "task cfg changed Claude config, which flows may not commit; see adhoc flow show g"; f0.Error != want {
			t.Errorf("flow error = %q, want %q", f0.Error, want)
		}
		for _, w := range []string{"Claude config refused (flows may not change it):\n  cfg: commit: flows may not change Claude config",
			"cfg (implementer, write): ", " - Claude config refused (see below)", "Changes: nothing was merged into branch",
			"Kept: " + tk.Worktree + " (a failed task's work); when done with it: adhoc worktree remove "} {
			if !strings.Contains(f0.Summary, w) {
				t.Errorf("summary lacks %q:\n%s", w, f0.Summary)
			}
		}
		if strings.Contains(f0.Summary, "merge it into") {
			t.Errorf("summary advises a merge of nothing:\n%s", f0.Summary)
		}
		if strings.Contains(f0.Summary, "branch -D") || !strings.Contains(f0.Summary, "adhoc flow resume g continues the flow") {
			t.Errorf("summary of a resumable flow advises deleting it:\n%s", f0.Summary)
		}
		if !slices.ContainsFunc(ups, func(u Update) bool {
			return u.TaskID == "cfg" && u.Detail == "commit: Claude config refused (.claude/settings.json); see adhoc flow show g"
		}) {
			t.Errorf("no short refusal in the task's updates: %+v", ups)
		}
		if !allow {
			// The user drops the config from the kept worktree.
			if err := os.RemoveAll(filepath.Join(tk.Worktree, ".claude")); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := h.journal().ResumeWith(ctx, "g", BudgetChange{AllowClaudeConfig: allow}); err != nil {
			t.Fatal(err)
		}
		if err, _ := h.run(ctx, "g"); err != nil {
			t.Fatal(err)
		}
		f := h.wantFlowState("g", FlowDone)
		if got := git(t, h.repo, "show", f.Branch+":main.go"); got != "package main" {
			t.Errorf("allow %v: flow branch main.go = %q", allow, got)
		}
		_, err = gitErr(h.repo, "cat-file", "-e", f.Branch+":.claude/settings.json")
		if allow != (err == nil) {
			t.Errorf("allow %v: .claude/settings.json on the flow branch: %v", allow, err == nil)
		}
		if n := len(stageCalls(h.fake.calls(t), StageWork, "cfg")); n != 1 {
			t.Errorf("allow %v: cfg worked %d times, want once", allow, n)
		}
		if o, _ := ParseOptions(f.OptionsJSON); o.AllowClaudeConfig != allow {
			t.Errorf("allow %v: stored options %s", allow, f.OptionsJSON)
		}
	}
}

func TestWorkerCommitRefusesClaudeConfig(t *testing.T) {
	cases := []struct {
		name   string
		setup  func(t *testing.T, repo string) // before the flow starts
		brief  string
		paths  []string
		exists []string // in the kept worktree
		gone   []string
		commit bool // the worker committed by itself
	}{
		{name: "settings", brief: "FAKE work write .claude/settings.json {\"hooks\":{}}\nFAKE work write main.go package main",
			paths: []string{".claude/settings.json"}, exists: []string{".claude/settings.json", "main.go"}},
		{name: "mcp in a subdirectory", brief: "FAKE work write pkg/.MCP.json {}\nFAKE work write main.go package main",
			paths: []string{"pkg/.MCP.json"}, exists: []string{"pkg/.MCP.json", "main.go"}},
		{name: "deleted tracked", setup: func(t *testing.T, repo string) {
			writeTestFile(t, filepath.Join(repo, "sub", ".mcp.json"), "{}\n")
			git(t, repo, "add", ".")
			git(t, repo, "commit", "-q", "-m", "mcp")
		}, brief: "FAKE work remove sub/.mcp.json\nFAKE work write main.go package main",
			paths: []string{"sub/.mcp.json"}, exists: []string{"main.go"}, gone: []string{"sub/.mcp.json"}},
		{name: "worker commits", brief: "FAKE work write .mcp.json {}\nFAKE work write main.go package main\nFAKE work commit sneak it in",
			paths: []string{".mcp.json"}, exists: []string{".mcp.json", "main.go"}, commit: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			if c.setup != nil {
				c.setup(t, h.repo)
			}
			h.fake.setPlan(t, 0, Plan{Tasks: []Task{
				ptask("cfg", "implementer", KindWrite, c.brief, nil, "main.go"),
				ptask("ok", "implementer", KindWrite, "FAKE work write ok.txt fine", nil, "ok.txt"),
			}})
			h.newFlow("cc", Options{})
			if err, _ := h.run(context.Background(), "cc"); err != nil {
				t.Fatal(err)
			}
			f := h.wantFlowState("cc", FlowFailed)
			ts := h.tasks("cc")
			tk := ts["cfg"]
			o, _ := DecodeOutcome(tk.ResultJSON)
			if tk.State != TaskFailed || tk.Worktree == "" {
				t.Fatalf("cfg = %s worktree %q", tk.State, tk.Worktree)
			}
			if want := claudeConfigNote("cc", "cfg", tk.Worktree, c.paths...); o.Note != want {
				t.Errorf("note = %q\nwant %q", o.Note, want)
			}
			if o.Stage != OutcomeGated {
				t.Errorf("stage = %q, want gated (a resume commits it)", o.Stage)
			}
			// The sibling task is merged; nothing of cfg reached the flow
			// branch.
			if ts["ok"].State != TaskDone {
				t.Errorf("ok = %s", ts["ok"].State)
			}
			for _, p := range append(slices.Clone(c.paths), "main.go") {
				if _, err := gitErr(h.repo, "cat-file", "-e", f.Branch+":"+p); err == nil && !slices.Contains(c.gone, p) {
					t.Errorf("%s reached the flow branch", p)
				}
			}
			for _, p := range c.gone {
				if _, err := gitErr(h.repo, "cat-file", "-e", f.Branch+":"+p); err != nil {
					t.Errorf("the deletion of %s reached the flow branch", p)
				}
			}
			tip := git(t, h.repo, "rev-parse", tk.Branch)
			if c.commit {
				if tip == o.Base {
					t.Error("setup: the worker's own commit is missing")
				}
			} else if tip != o.Base {
				t.Errorf("task branch moved from %s to %s: something was committed", o.Base, tip)
			}
			// The worktree is kept with the work in it.
			for _, p := range c.exists {
				if _, err := os.Stat(filepath.Join(tk.Worktree, p)); err != nil {
					t.Errorf("kept worktree lacks %s: %v", p, err)
				}
			}
			for _, p := range c.gone {
				if _, err := os.Stat(filepath.Join(tk.Worktree, p)); !os.IsNotExist(err) {
					t.Errorf("kept worktree has %s again: %v", p, err)
				}
			}
			calls := h.fake.calls(t)
			if n := len(stageCalls(calls, StageVerify, "cfg")); n != 0 {
				t.Errorf("%d reviews of the refused task", n)
			}
			w := stageCalls(calls, StageWork, "cfg")
			if len(w) != 1 || !strings.Contains(w[0].Prompt, "Do not create, change or delete anything under .claude/ or any .mcp.json file") ||
				!slices.Contains(w[0].Argv, "Edit(.claude/**)") {
				t.Errorf("worker call lacks the Claude config rule: %+v", w)
			}
			if !strings.Contains(f.Summary, "flows may not change Claude config") {
				t.Errorf("summary lacks the refusal:\n%s", f.Summary)
			}
		})
	}
}

func TestWorkerCommitAllowsClaudeConfigWithOptIn(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("cfg", "implementer", KindWrite, "FAKE work write .claude/settings.json {}\nFAKE work write pkg/.mcp.json {}", nil, ".claude/settings.json"),
	}})
	h.newFlow("ok", Options{AllowClaudeConfig: true})
	if err, _ := h.run(context.Background(), "ok"); err != nil {
		t.Fatal(err)
	}
	f := h.wantFlowState("ok", FlowDone)
	for _, p := range []string{".claude/settings.json", "pkg/.mcp.json"} {
		if got := git(t, h.repo, "show", f.Branch+":"+p); got != "{}" {
			t.Errorf("flow branch %s = %q", p, got)
		}
	}
	w := stageCalls(h.fake.calls(t), StageWork, "cfg")
	if len(w) != 1 || strings.Contains(w[0].Prompt, "anything under .claude/") || slices.Contains(w[0].Argv, "Edit(.claude/**)") {
		t.Errorf("worker with --allow-claude-config = %+v", w)
	}
}

// TestIntegrateRefusesClaudeConfig: a task branch that reaches integrate
// with Claude config on it (here a leftover task worktree adopted with a
// commit of its own, as a worker that ran `git commit` before v0.10
// would leave it) is not merged: the task fails, integrate stops, the
// flow branch stays where it was.
func TestIntegrateRefusesClaudeConfig(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{ptask("w", "implementer", KindWrite, "FAKE work write ok.txt fine", nil, "ok.txt")}})
	wt, branch, err := gitx.AddWorktree(ctx, gitx.Layout{}, h.repo, TaskSlug("ig", "w"), "")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(wt, ".mcp.json"), "{}\n")
	git(t, wt, "add", ".")
	git(t, wt, "commit", "-q", "-m", "worker's own commit")
	h.newFlow("ig", Options{})
	if err, _ := h.run(ctx, "ig"); err != nil {
		t.Fatal(err)
	}
	f := h.wantFlowState("ig", FlowFailed)
	tk := h.tasks("ig")["w"]
	if tk.Worktree != wt || tk.Branch != branch {
		t.Fatalf("task worktree %s on %s, want the leftover %s on %s", tk.Worktree, tk.Branch, wt, branch)
	}
	want := "flows may not change Claude config (.mcp.json): branch " + branch + " of task w commits it (worktree " + wt + ")"
	o, _ := DecodeOutcome(tk.ResultJSON)
	if tk.State != TaskFailed || !strings.HasPrefix(o.Note, "integrate: "+want) || !strings.Contains(o.Note, "adhoc flow resume ig --allow-claude-config") {
		t.Errorf("w = %s note %q\nwant note %q", tk.State, o.Note, "integrate: "+want)
	}
	if !strings.Contains(f.Error, "integrate stopped at task w") || !strings.Contains(f.Error, want) {
		t.Errorf("flow error = %q", f.Error)
	}
	if tip := git(t, h.repo, "rev-parse", f.Branch); tip != f.BaseCommit {
		t.Errorf("flow branch moved to %s (base %s)", tip, f.BaseCommit)
	}
	if op, _ := gitx.InProgress(ctx, f.Worktree); op != "" {
		t.Errorf("a merge was started: %s", op)
	}
	if _, err := os.Stat(filepath.Join(wt, ".mcp.json")); err != nil {
		t.Errorf("task worktree not kept: %v", err)
	}
	// A resume integrates the task again and refuses again (no worker
	// run: its work is done).
	if _, err := h.journal().Resume(ctx, "ig"); err != nil {
		t.Fatal(err)
	}
	if err, _ := h.run(ctx, "ig"); err != nil {
		t.Fatal(err)
	}
	h.wantFlowState("ig", FlowFailed)
	if n := len(stageCalls(h.fake.calls(t), StageWork, "w")); n != 1 {
		t.Errorf("w worked %d times", n)
	}
}

// conflictPlan makes right's merge conflict with left's (right finishes
// after left is merged).
func conflictPlan() Plan {
	return Plan{Tasks: []Task{
		ptask("left", "implementer", KindWrite, "FAKE work write shared.txt left side", nil, "shared.txt"),
		ptask("right", "implementer", KindWrite, "FAKE work sleep 600\nFAKE work write shared.txt right side", nil, "shared.txt"),
	}}
}

// newGoalFlow creates a flow whose goal (quoted in every brief, the
// resolver's too) carries fake directives.
func (h *harness) newGoalFlow(id, goal string, o Options) {
	h.t.Helper()
	f := &store.Flow{ID: id, Goal: goal, Cwd: h.repo, State: FlowPending, OptionsJSON: o.JSON()}
	if err := h.store.CreateFlow(context.Background(), f); err != nil {
		h.t.Fatal(err)
	}
}

func TestResolverRefusesClaudeConfig(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.fake.setPlan(t, 0, conflictPlan())
	h.newGoalFlow("rz", "demo goal\nFAKE resolve write .claude/settings.json {\"hooks\":{}}", Options{})
	if err, _ := h.run(ctx, "rz"); err != nil {
		t.Fatal(err)
	}
	f := h.wantFlowState("rz", FlowFailed)
	if res := stageCalls(h.fake.calls(t), StageResolve, "right"); len(res) != 1 {
		t.Fatalf("resolver calls = %d", len(res))
	}
	want := "flows may not change Claude config (.claude/settings.json): the merge in progress in " + f.Worktree + " would commit it"
	tk := h.tasks("rz")["right"]
	o, _ := DecodeOutcome(tk.ResultJSON)
	if tk.State != TaskFailed || !strings.HasPrefix(o.Note, "integrate: "+want) {
		t.Errorf("right = %s note %q", tk.State, o.Note)
	}
	if !strings.Contains(f.Error, want) || !strings.Contains(f.Error, "merge --abort") {
		t.Errorf("flow error = %q", f.Error)
	}
	if op, _ := gitx.InProgress(ctx, f.Worktree); op != "merging" {
		t.Errorf("the merge was not left in progress (%q)", op)
	}
	subjects := strings.Split(git(t, h.repo, "log", "--first-parent", "--format=%s", f.Branch), "\n")
	if wantS := []string{"flow rz: merge left", "init"}; !slices.Equal(subjects, wantS) {
		t.Errorf("flow branch history = %q, want %q", subjects, wantS)
	}

	// With the opt-in the same resolver's merge is concluded.
	h2 := newHarness(t)
	h2.fake.setPlan(t, 0, conflictPlan())
	h2.newGoalFlow("ra", "demo goal\nFAKE resolve write .claude/settings.json {}", Options{AllowClaudeConfig: true})
	if err, _ := h2.run(ctx, "ra"); err != nil {
		t.Fatal(err)
	}
	f2 := h2.wantFlowState("ra", FlowDone)
	if got := git(t, h2.repo, "show", f2.Branch+":.claude/settings.json"); got != "{}" {
		t.Errorf("flow branch .claude/settings.json = %q", got)
	}
}

// TestRecoverMergeRefusesClaudeConfig: a merge left in progress that
// holds Claude config is neither resolved again nor concluded on resume.
func TestRecoverMergeRefusesClaudeConfig(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.fake.setPlan(t, 0, conflictPlan())
	giveUp := filepath.Join(h.fake.dir, "resolve-give-up")
	touch(t, giveUp)
	h.newFlow("rm", Options{})
	if err, _ := h.run(ctx, "rm"); err != nil {
		t.Fatal(err)
	}
	f := h.wantFlowState("rm", FlowFailed)
	// The user (or someone) resolves the conflict and adds a Claude
	// config file to the merge.
	writeTestFile(t, filepath.Join(f.Worktree, "shared.txt"), "both sides\n")
	writeTestFile(t, filepath.Join(f.Worktree, ".claude", "x"), "x\n")
	git(t, f.Worktree, "add", "-A")
	if err := os.Remove(giveUp); err != nil {
		t.Fatal(err)
	}
	if _, err := h.journal().Resume(ctx, "rm"); err != nil {
		t.Fatal(err)
	}
	if err, _ := h.run(ctx, "rm"); err != nil {
		t.Fatal(err)
	}
	f = h.wantFlowState("rm", FlowFailed)
	want := "flows may not change Claude config (.claude/x): the merge in progress in " + f.Worktree + " would commit it"
	if !strings.Contains(f.Error, want) || !strings.Contains(f.Error, "integrate stopped at task right") {
		t.Errorf("flow error = %q", f.Error)
	}
	if op, _ := gitx.InProgress(ctx, f.Worktree); op != "merging" {
		t.Errorf("the merge was concluded or dropped (%q)", op)
	}
	if n := len(stageCalls(h.fake.calls(t), StageResolve, "right")); n != 1 {
		t.Errorf("resolver ran %d times, want only the first run's", n)
	}
	if subjects := git(t, h.repo, "log", "--first-parent", "--format=%s", f.Branch); strings.Contains(subjects, "merge right") {
		t.Errorf("the merge of right was committed:\n%s", subjects)
	}
}

// TestSummaryCleanupAdvice: the summary's clean-up advice (remove the flow
// worktree, delete the flow branch) is given only when a resume has
// nothing to go on with; otherwise it points at the resume.
func TestSummaryCleanupAdvice(t *testing.T) {
	cases := []struct {
		name    string
		opts    Options
		tasks   []Task
		state   string
		cleanup bool
	}{
		{name: "approval", tasks: []Task{ptask("clean", "implementer", KindWrite, "FAKE work deny rm -rf build", nil, "x.txt")},
			state: FlowNeedsApproval},
		{name: "budget", opts: Options{MaxWorkers: 1, BudgetUSD: 1}, tasks: []Task{
			ptask("a", "explorer", KindRead, "FAKE work cost 0.6", nil),
			ptask("b", "explorer", KindRead, "FAKE work cost 0.6", nil),
			ptask("c", "implementer", KindWrite, "FAKE work write c.txt c", []string{"a", "b"}, "c.txt"),
		}, state: FlowBudgetExhausted},
		{name: "gated", tasks: []Task{ptask("cfg", "implementer", KindWrite, "FAKE work write .mcp.json {}\nFAKE work write main.go x", nil, "main.go")},
			state: FlowFailed},
		{name: "crash", tasks: []Task{ptask("w", "implementer", KindWrite, "FAKE work crash", nil, "x.txt")},
			state: FlowFailed, cleanup: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			h.fake.setPlan(t, 0, Plan{Tasks: c.tasks})
			h.newFlow("sa", c.opts)
			if err, _ := h.run(context.Background(), "sa"); err != nil {
				t.Fatal(err)
			}
			f := h.wantFlowState("sa", c.state)
			if !strings.Contains(f.Summary, "Changes: nothing was merged into branch "+f.Branch) {
				t.Fatalf("summary:\n%s", f.Summary)
			}
			if got := strings.Contains(f.Summary, "branch -D"); got != c.cleanup {
				t.Errorf("clean-up advice %v, want %v:\n%s", got, c.cleanup, f.Summary)
			}
			if got := strings.Contains(f.Summary, "adhoc flow resume sa continues the flow"); got == c.cleanup {
				t.Errorf("resume advice %v, want %v:\n%s", got, !c.cleanup, f.Summary)
			}
		})
	}
}

// TestGatedOwnCommitRestored: the worker committed the Claude config
// itself; restoring it in the kept worktree (left uncommitted, as the
// refusal says) is enough for a resume to commit and merge the rest.
func TestGatedOwnCommitRestored(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("cfg", "implementer", KindWrite, "FAKE work write .mcp.json {}\nFAKE work write main.go package main\nFAKE work commit sneak it in", nil, "main.go"),
	}})
	h.newFlow("oc", Options{})
	if err, _ := h.run(ctx, "oc"); err != nil {
		t.Fatal(err)
	}
	h.wantFlowState("oc", FlowFailed)
	tk := h.tasks("oc")["cfg"]
	if err := os.Remove(filepath.Join(tk.Worktree, ".mcp.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := h.journal().Resume(ctx, "oc"); err != nil {
		t.Fatal(err)
	}
	if err, _ := h.run(ctx, "oc"); err != nil {
		t.Fatal(err)
	}
	f := h.wantFlowState("oc", FlowDone)
	if got := git(t, h.repo, "show", f.Branch+":main.go"); got != "package main" {
		t.Errorf("flow branch main.go = %q", got)
	}
	if _, err := gitErr(h.repo, "cat-file", "-e", f.Branch+":.mcp.json"); err == nil {
		t.Error(".mcp.json reached the flow branch")
	}
}

// TestSummaryNotesAndGoal: the summary shows every line of the goal and
// the planner's notes (field demo flow I3/I10: a required step the plan
// left out was explained only in the hidden notes, and a 2-line goal was
// cut to its first line).
func TestSummaryNotesAndGoal(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Notes: "chmod +x needs a human approval", Tasks: []Task{
		ptask("look", "explorer", KindRead, "FAKE work look", nil),
	}})
	f := h.newFlow("sn", Options{})
	f.Goal = "first line\nsecond line"
	if err := h.store.UpdateFlow(context.Background(), f); err != nil {
		t.Fatal(err)
	}
	if err, _ := h.run(context.Background(), "sn"); err != nil {
		t.Fatal(err)
	}
	got := h.wantFlowState("sn", FlowDone)
	for _, want := range []string{"Goal: first line second line\n", "Planner notes: chmod +x needs a human approval\n"} {
		if !strings.Contains(got.Summary, want) {
			t.Errorf("summary lacks %q:\n%s", want, got.Summary)
		}
	}
}
