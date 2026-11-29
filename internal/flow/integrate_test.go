package flow

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/store"
)

func TestWriteTasksInWorktrees(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("add-a", "implementer", KindWrite, "FAKE work sleep 150\nFAKE work write a.txt alpha", nil, "a.txt"),
		ptask("add-b", "implementer", KindWrite, "FAKE work sleep 150\nFAKE work write docs/b.md beta", nil, "docs/b.md"),
	}})
	h.newFlow("wt1", Options{})
	baseHead := git(t, h.repo, "rev-parse", "HEAD")

	if err, _ := h.run(context.Background(), "wt1"); err != nil {
		t.Fatal(err)
	}
	f := h.wantFlowState("wt1", FlowDone)
	flowWT := filepath.Join(h.repo, ".adhoc", "worktrees", "flow-wt1")
	if f.Branch != "adhoc/flow-wt1" || f.Worktree != flowWT || f.BaseBranch != "main" || f.BaseCommit != baseHead {
		t.Errorf("flow git = branch %q worktree %q base %q@%q", f.Branch, f.Worktree, f.BaseBranch, f.BaseCommit)
	}

	calls := h.fake.calls(t)
	work := stageCalls(calls, StageWork, "")
	if maxOverlap(work) != 2 {
		t.Error("independent write tasks did not run in parallel")
	}
	ts := h.tasks("wt1")
	for _, id := range []string{"add-a", "add-b"} {
		wt := filepath.Join(h.repo, ".adhoc", "worktrees", "flow-wt1-"+id)
		tk := ts[id]
		if tk.State != TaskDone || tk.Worktree != wt || tk.Branch != "adhoc/flow-wt1-"+id {
			t.Errorf("task %s = state %s worktree %q branch %q", id, tk.State, tk.Worktree, tk.Branch)
		}
		c := stageCalls(calls, StageWork, id)
		if len(c) != 1 || c[0].Cwd != wt {
			t.Fatalf("%s work calls = %+v, want one in %s", id, c, wt)
		}
		// Implementer profile: acceptEdits + default allow list.
		i := slices.Index(c[0].Argv, "--permission-mode")
		if c[0].Argv[i+1] != "acceptEdits" || !slices.Contains(c[0].Argv, "Bash(go test *)") {
			t.Errorf("implementer argv = %q", c[0].Argv)
		}
		if !strings.Contains(c[0].Prompt, "Do not commit") || !strings.Contains(c[0].Prompt, "match: Bash(go test *), Bash(go build *)") ||
			!strings.Contains(c[0].Prompt, "denied automatically") {
			t.Errorf("write brief lacks the git rule:\n%s", c[0].Prompt)
		}
		// The work was committed on the task branch and merged; once the
		// flow is done the merged task worktree and branch are removed.
		if subj := git(t, h.repo, "log", "--format=%s", "--grep=^flow wt1: "+id+"$", f.Branch); subj != "flow wt1: "+id {
			t.Errorf("%s commit subject = %q", id, subj)
		}
		if _, err := os.Stat(wt); !os.IsNotExist(err) {
			t.Errorf("%s worktree kept after the flow is done: %v", id, err)
		}
		if _, err := gitErr(h.repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+tk.Branch); err == nil {
			t.Errorf("%s branch kept after the flow is done", id)
		}
		// The reviewer runs in a snapshot of the flow branch next to the
		// flow worktree, removed once the review ended.
		rv := stageCalls(calls, StageVerify, id)
		if snap := SnapshotDir(f, id); len(rv) != 1 || rv[0].Cwd != snap || filepath.Dir(snap) != filepath.Dir(flowWT) {
			t.Fatalf("%s reviews = %+v, want one in its snapshot %s", id, rv, snap)
		}
		if _, err := os.Stat(rv[0].Cwd); !os.IsNotExist(err) {
			t.Errorf("%s review snapshot kept: %v", id, err)
		}
		j := slices.Index(rv[0].Argv, "--json-schema")
		if j < 0 || rv[0].Argv[j+1] != VerdictSchema() || rv[0].Argv[slices.Index(rv[0].Argv, "--permission-mode")+1] != "default" ||
			!strings.Contains(strings.Join(rv[0].Argv, " "), "--disallowedTools Edit Write NotebookEdit Bash") {
			t.Errorf("reviewer argv = %q", rv[0].Argv)
		}
		if !strings.Contains(rv[0].Prompt, "```diff") || !strings.Contains(rv[0].Prompt, "it is done") {
			t.Errorf("review brief lacks the diff or the acceptance criteria:\n%s", rv[0].Prompt)
		}
		o, _ := DecodeOutcome(tk.ResultJSON)
		if o.Review == nil || !o.Review.Passed() || !o.Result.OK {
			t.Errorf("%s outcome = %+v", id, o)
		}
	}
	// The flow branch holds both changes; the base checkout is untouched.
	if got := git(t, h.repo, "show", "adhoc/flow-wt1:a.txt"); got != "alpha" {
		t.Errorf("flow branch a.txt = %q", got)
	}
	if got := git(t, h.repo, "show", "adhoc/flow-wt1:docs/b.md"); got != "beta" {
		t.Errorf("flow branch docs/b.md = %q", got)
	}
	if git(t, h.repo, "rev-parse", "HEAD") != baseHead || git(t, h.repo, "branch", "--show-current") != "main" {
		t.Error("the base checkout moved")
	}
	if s := git(t, h.repo, "status", "--porcelain"); s != "" {
		t.Errorf("base checkout dirty:\n%s", s)
	}
	if !strings.Contains(f.Summary, "branch adhoc/flow-wt1") || !strings.Contains(f.Summary, "into main") {
		t.Errorf("summary:\n%s", f.Summary)
	}
}

func TestIntegrateMergesInOrder(t *testing.T) {
	h := newHarness(t)
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("first", "implementer", KindWrite, "FAKE work sleep 300\nFAKE work write first.txt 1", nil, "first.txt"),
		ptask("second", "implementer", KindWrite, "FAKE work write second.txt 2", []string{"first"}, "second.txt"),
		ptask("side", "implementer", KindWrite, "FAKE work write side.txt s", nil, "side.txt"),
		ptask("check", "explorer", KindRead, "x", []string{"second"}),
	}})
	h.newFlow("ord", Options{})
	if err, _ := h.run(context.Background(), "ord"); err != nil {
		t.Fatal(err)
	}
	f := h.wantFlowState("ord", FlowDone)

	// Merges follow the order the work finished (the ready queue has no
	// level barrier): "side" first, then "first", then "second", which
	// started only once "first" was merged and verified.
	subjects := strings.Split(git(t, h.repo, "log", "--first-parent", "--format=%s", f.Branch), "\n")
	want := []string{"flow ord: merge second", "flow ord: merge first", "flow ord: merge side", "init"}
	if !reflect.DeepEqual(subjects, want) {
		t.Errorf("flow branch history = %q\nwant %q", subjects, want)
	}
	for _, s := range []string{"first", "second", "side"} {
		rev := git(t, h.repo, "log", "--first-parent", "--format=%H", "--grep=merge "+s+"$", f.Branch)
		if parents := strings.Fields(git(t, h.repo, "log", "-1", "--format=%P", rev)); len(parents) != 2 {
			t.Errorf("merge of %s has parents %v (want --no-ff)", s, parents)
		}
	}
	// "second" started from the flow branch with "first" integrated.
	o, _ := DecodeOutcome(h.tasks("ord")["second"].ResultJSON)
	if _, err := gitErr(h.repo, "cat-file", "-e", o.Base+":first.txt"); o.Base == "" || err != nil {
		t.Errorf("second's worktree did not start from the integrated flow branch (base %q)", o.Base)
	}
	// The read task depending on a write task runs in a snapshot of the
	// flow branch and sees the dependency's report.
	c := stageCalls(h.fake.calls(t), StageWork, "check")
	if len(c) != 1 || c[0].Cwd != SnapshotDir(f, "check") || !strings.Contains(c[0].Prompt, "done: second") {
		t.Errorf("check call = %+v", c)
	}
}

func TestIntegrateConflict(t *testing.T) {
	// right finishes after left is merged and verified, so its merge is
	// the one that conflicts.
	plan := Plan{Tasks: []Task{
		ptask("left", "implementer", KindWrite, "FAKE work write shared.txt left side", nil, "shared.txt"),
		ptask("right", "implementer", KindWrite, "FAKE work sleep 600\nFAKE work write shared.txt right side", nil, "shared.txt"),
		ptask("after", "explorer", KindRead, "x", []string{"right"}),
	}}

	t.Run("resolved", func(t *testing.T) {
		h := newHarness(t)
		h.fake.setPlan(t, 0, plan)
		h.newFlow("cf", Options{})
		if err, _ := h.run(context.Background(), "cf"); err != nil {
			t.Fatal(err)
		}
		f := h.wantFlowState("cf", FlowDone)
		res := stageCalls(h.fake.calls(t), StageResolve, "")
		if len(res) != 1 || res[0].Task != "right" || res[0].Cwd != f.Worktree {
			t.Fatalf("resolver calls = %+v", res)
		}
		if !strings.Contains(res[0].Prompt, "shared.txt") || res[0].Argv[slices.Index(res[0].Argv, "--permission-mode")+1] != "acceptEdits" {
			t.Errorf("resolver call = %q", res[0].Argv)
		}
		got := git(t, h.repo, "show", f.Branch+":shared.txt")
		if !strings.Contains(got, "left side") || !strings.Contains(got, "right side") || strings.Contains(got, "<<<<<<<") {
			t.Errorf("resolved shared.txt = %q", got)
		}
		if op := git(t, f.Worktree, "status", "--porcelain"); op != "" {
			t.Errorf("flow worktree dirty after resolving:\n%s", op)
		}
		if n := len(stageCalls(h.fake.calls(t), StageVerify, "right")); n != 1 {
			t.Errorf("%d reviews of the resolved task", n)
		}
	})

	t.Run("unresolved", func(t *testing.T) {
		h := newHarness(t)
		h.fake.setPlan(t, 0, plan)
		touch(t, filepath.Join(h.fake.dir, "resolve-give-up"))
		h.newFlow("cu", Options{})
		if err, _ := h.run(context.Background(), "cu"); err != nil {
			t.Fatal(err)
		}
		f := h.wantFlowState("cu", FlowFailed)
		if !strings.Contains(f.Error, "integrate stopped at task right") || !strings.Contains(f.Error, "adhoc/flow-cu-right") ||
			!strings.Contains(f.Error, "adhoc/flow-cu") || !strings.Contains(f.Error, "shared.txt") {
			t.Errorf("error = %q", f.Error)
		}
		ts := h.tasks("cu")
		// left was merged and verified before right's merge stopped the
		// flow; after, which needs right, never starts.
		if ts["right"].State != TaskFailed || ts["left"].State != TaskDone || ts["after"].State == TaskDone {
			t.Errorf("states left=%s right=%s after=%s", ts["left"].State, ts["right"].State, ts["after"].State)
		}
		for _, b := range []string{"adhoc/flow-cu", "adhoc/flow-cu-left", "adhoc/flow-cu-right"} {
			if _, err := gitErr(h.repo, "rev-parse", "--verify", "--quiet", b); err != nil {
				t.Errorf("branch %s is gone", b)
			}
		}
		if _, err := gitErr(f.Worktree, "rev-parse", "--verify", "--quiet", "MERGE_HEAD"); err != nil {
			t.Error("the unresolved merge was not left in progress for the user")
		}
		calls := h.fake.calls(t)
		if len(stageCalls(calls, StageVerify, "right")) != 0 || len(stageCalls(calls, StageWork, "after")) != 0 {
			t.Error("the flow went on after integrate stopped")
		}
	})
}

func TestRetryOnceOnReviewFail(t *testing.T) {
	t.Run("pass on retry", func(t *testing.T) {
		h := newHarness(t)
		h.fake.setPlan(t, 0, Plan{Tasks: []Task{
			ptask("feat", "implementer", KindWrite, "FAKE work write feat.txt v\nFAKE verify fail-once add a unit test for add()", nil, "feat.txt"),
		}})
		h.newFlow("rv", Options{})
		if err, _ := h.run(context.Background(), "rv"); err != nil {
			t.Fatal(err)
		}
		f := h.wantFlowState("rv", FlowDone)
		calls := h.fake.calls(t)
		work := stageCalls(calls, StageWork, "feat")
		if len(work) != 2 || len(stageCalls(calls, StageVerify, "feat")) != 2 {
			t.Fatalf("work %d, verify %d; want 2 and 2", len(work), len(stageCalls(calls, StageVerify, "feat")))
		}
		if !strings.Contains(work[1].Prompt, "add a unit test for add()") || strings.Contains(work[0].Prompt, "rejected") {
			t.Errorf("retry brief lacks the issues:\n%s", work[1].Prompt)
		}
		if work[0].Cwd != work[1].Cwd || work[0].Session == work[1].Session {
			t.Error("retry did not reuse the worktree in a fresh session")
		}
		tk := h.tasks("rv")["feat"]
		o, _ := DecodeOutcome(tk.ResultJSON)
		if tk.State != TaskDone || tk.Attempt != 2 || o.Review == nil || !o.Review.Passed() {
			t.Errorf("task = %s attempt %d review %+v", tk.State, tk.Attempt, o.Review)
		}
		if !strings.Contains(f.Summary, "attempt 2") {
			t.Errorf("summary:\n%s", f.Summary)
		}
	})

	t.Run("fail twice", func(t *testing.T) {
		h := newHarness(t)
		h.fake.setPlan(t, 0, Plan{Tasks: []Task{
			ptask("feat", "implementer", KindWrite, "FAKE work write feat.txt v\nFAKE verify fail still broken", nil, "feat.txt"),
			ptask("docs", "implementer", KindWrite, "FAKE work write docs.txt d", []string{"feat"}, "docs.txt"),
			ptask("solo", "explorer", KindRead, "x", nil),
		}})
		h.newFlow("rf", Options{})
		if err, _ := h.run(context.Background(), "rf"); err != nil {
			t.Fatal(err)
		}
		f := h.wantFlowState("rf", FlowFailed)
		ts := h.tasks("rf")
		if ts["feat"].State != TaskFailed || ts["docs"].State != TaskBlocked || ts["solo"].State != TaskDone {
			t.Errorf("states feat=%s docs=%s solo=%s", ts["feat"].State, ts["docs"].State, ts["solo"].State)
		}
		calls := h.fake.calls(t)
		if len(stageCalls(calls, StageWork, "feat")) != 2 || len(stageCalls(calls, StageVerify, "feat")) != 2 {
			t.Error("want exactly one retry")
		}
		if len(stageCalls(calls, StageWork, "docs")) != 0 {
			t.Error("a dependent of a failed task ran")
		}
		if !strings.Contains(f.Summary, "still broken") || !strings.Contains(f.Summary, "[blocked] docs") {
			t.Errorf("summary:\n%s", f.Summary)
		}
	})
}

func TestMarkers(t *testing.T) {
	for in, want := range map[string]bool{
		"a\n<<<<<<< HEAD\nb\n=======\nc\n>>>>>>> x\n": true,
		"=======\n":                 true,
		"a ======= b\n":             false,
		"plain\ntext\n":             false,
		"<<<<<<<< not a marker\n":   false,
		"x\r\n=======\r\n":          true,
		"```\n<<<<<<< ours\n```\n":  true,
		"no newline at end =======": false,
	} {
		if got := hasMarkers([]byte(in)); got != want {
			t.Errorf("hasMarkers(%q) = %v", in, got)
		}
	}
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "ok.txt"), "fine\n")
	writeTestFile(t, filepath.Join(dir, "bad.txt"), "<<<<<<< a\n")
	if got := markersLeft(dir, []string{"ok.txt", "bad.txt", "deleted.txt"}); !reflect.DeepEqual(got, []string{"bad.txt"}) {
		t.Errorf("markersLeft = %v", got)
	}
}

func TestParseVerdict(t *testing.T) {
	if v, err := parseVerdict(Result{Structured: []byte(`{"verdict":"fail","issues":["x"]}`)}); err != nil || v.Passed() || v.Issues[0] != "x" {
		t.Errorf("structured = %+v, %v", v, err)
	}
	if v, err := parseVerdict(Result{Text: "```json\n{\"verdict\":\"pass\",\"issues\":[]}\n```"}); err != nil || !v.Passed() {
		t.Errorf("fenced text = %+v, %v", v, err)
	}
	for _, r := range []Result{{}, {Text: "looks good"}, {Structured: []byte(`{"verdict":"maybe"}`)}} {
		if _, err := parseVerdict(r); err == nil {
			t.Errorf("parseVerdict(%+v) accepted", r)
		}
	}
}

func TestMissingFlowWorktreeFailsClearly(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	git(t, h.repo, "branch", "adhoc/flow-mw")
	f := h.newFlow("mw", Options{})
	f.Branch, f.Worktree = "adhoc/flow-mw", filepath.Join(h.repo, ".adhoc", "worktrees", "flow-mw")
	if err := h.store.UpdateFlow(ctx, f); err != nil {
		t.Fatal(err)
	}
	if err := h.store.ReplaceFlowTasks(ctx, "mw", []store.FlowTask{
		{ID: "w", Title: "W", Role: "implementer", Kind: KindWrite, Brief: "x", Files: []string{"x"}, State: TaskPending},
	}); err != nil {
		t.Fatal(err)
	}
	if err, _ := h.run(ctx, "mw"); err != nil {
		t.Fatal(err)
	}
	got := h.wantFlowState("mw", FlowFailed)
	if !strings.Contains(got.Error, "is missing") || !strings.Contains(got.Error, "git worktree add") {
		t.Errorf("error = %q", got.Error)
	}
	if len(h.fake.calls(t)) != 0 {
		t.Error("workers ran without the flow worktree")
	}
	if br := git(t, h.repo, "branch", "--list", "adhoc/flow-mw-*"); br != "" {
		t.Errorf("a second flow branch was created: %s", br)
	}
}

func TestBranchNames(t *testing.T) {
	if got := FlowBranch("ab12cd34"); got != "adhoc/flow-ab12cd34" {
		t.Errorf("FlowBranch = %q", got)
	}
	if got := TaskSlug("ab12cd34", "add-readme-usage"); got != "flow-ab12cd34-add-readme-usage" {
		t.Errorf("TaskSlug = %q", got)
	}
}
