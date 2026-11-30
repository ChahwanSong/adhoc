package flow

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/gitx"
	"github.com/ChahwanSong/adhoc/internal/store"
)

// TestFlowWorktreesExternalLayout (v0.10 D4): with Engine.Layout under a
// root, the flow worktree, the task worktrees and the snapshots all go to
// <root>/<repo key>/, nothing is created inside the repository, and the
// merged task worktrees are cleaned up while the flow worktree stays.
func TestFlowWorktreesExternalLayout(t *testing.T) {
	h := newHarness(t)
	root := filepath.Join(realpath(t, t.TempDir()), "worktrees")
	h.engine.Layout = gitx.Layout{Root: root}
	h.fake.setPlan(t, 0, Plan{Tasks: []Task{
		ptask("add-a", "implementer", KindWrite, "FAKE work write a.txt alpha", nil, "a.txt"),
		ptask("look", "explorer", KindRead, "FAKE work sleep 10", []string{"add-a"}),
	}})
	h.newFlow("ext", Options{})
	if err, _ := h.run(context.Background(), "ext"); err != nil {
		t.Fatal(err)
	}
	f := h.wantFlowState("ext", FlowDone)
	key, err := gitx.RepoKey(context.Background(), h.repo)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, key)
	if f.Worktree != filepath.Join(dir, "flow-ext") || f.Branch != "adhoc/flow-ext" {
		t.Fatalf("flow worktree %q on %q, want under %s", f.Worktree, f.Branch, dir)
	}
	ts := h.tasks("ext")
	if w := ts["add-a"]; w.Worktree != filepath.Join(dir, "flow-ext-add-a") || w.Branch != "adhoc/flow-ext-add-a" {
		t.Errorf("task worktree %q on %q", w.Worktree, w.Branch)
	}
	calls := h.fake.calls(t)
	if c := stageCalls(calls, StageWork, "add-a"); len(c) != 1 || c[0].Cwd != filepath.Join(dir, "flow-ext-add-a") {
		t.Errorf("write worker calls = %+v", c)
	}
	readers := append(stageCalls(calls, StageVerify, "add-a"), stageCalls(calls, StageWork, "look")...)
	if len(readers) != 2 {
		t.Fatalf("reviewer and reader calls = %+v", readers)
	}
	for _, c := range readers {
		if filepath.Dir(c.Cwd) != dir || !strings.HasSuffix(c.Cwd, ".v") {
			t.Errorf("reader ran in %s, want a snapshot in %s", c.Cwd, dir)
		}
	}
	if snap := SnapshotDir(f, "look"); filepath.Dir(snap) != dir {
		t.Errorf("SnapshotDir = %s", snap)
	}
	if got := git(t, f.Worktree, "show", "HEAD:a.txt"); got != "alpha" {
		t.Errorf("flow branch a.txt = %q", got)
	}
	if _, err := os.Lstat(filepath.Join(h.repo, ".adhoc")); err == nil {
		t.Error(".adhoc created inside the repository")
	}
	if ex, _ := os.ReadFile(filepath.Join(h.repo, ".git", "info", "exclude")); strings.Contains(string(ex), ".adhoc") {
		t.Errorf("info/exclude changed:\n%s", ex)
	}
	// Cleanup removed the merged task worktree and the snapshots; the
	// flow worktree (and so the repo directory) stays for review.
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	if strings.Join(names, " ") != gitx.RepoMarker+" flow-ext" {
		t.Errorf("left in %s: %v", dir, names)
	}
	// Promote rebuilds the read task's snapshot next to the flow worktree.
	pr, err := h.journal().PromoteTarget(context.Background(), "ext", "look")
	if err != nil || pr.Cwd != SnapshotDir(f, "look") {
		t.Errorf("PromoteTarget = %+v, %v", pr, err)
	}
	if st, err := os.Stat(pr.Cwd); err != nil || !st.IsDir() {
		t.Errorf("promoted snapshot: %v", err)
	}
}

// TestFlowLegacyWorktreeResume: a flow journaled before v0.10 (its flow
// worktree in <repo>/.adhoc/worktrees) resumed by an engine with a root
// layout keeps the in-repository layout for its new task worktrees and
// snapshots, and still integrates.
func TestFlowLegacyWorktreeResume(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.engine.Layout = gitx.Layout{Root: filepath.Join(t.TempDir(), "worktrees")}
	base := git(t, h.repo, "rev-parse", "HEAD")
	wt, branch, err := gitx.AddWorktree(ctx, gitx.Layout{}, h.repo, "flow-lg", base)
	if err != nil {
		t.Fatal(err)
	}
	f := h.newFlow("lg", Options{})
	f.Worktree, f.Branch, f.BaseCommit, f.BaseBranch = wt, branch, base, "main"
	if err := h.store.UpdateFlow(ctx, f); err != nil {
		t.Fatal(err)
	}
	if err := h.store.ReplaceFlowTasks(ctx, "lg", []store.FlowTask{
		{ID: "w", Title: "W", Role: "implementer", Kind: KindWrite, Brief: "FAKE work write w.txt legacy", Files: []string{"w.txt"}, State: TaskPending},
	}); err != nil {
		t.Fatal(err)
	}
	if err, _ := h.run(ctx, "lg"); err != nil {
		t.Fatal(err)
	}
	got := h.wantFlowState("lg", FlowDone)
	legacy := filepath.Join(h.repo, ".adhoc", "worktrees")
	if got.Worktree != wt {
		t.Errorf("flow worktree moved: %s", got.Worktree)
	}
	if w := h.tasks("lg")["w"]; filepath.Dir(w.Worktree) != legacy {
		t.Errorf("task worktree %s, want in %s", w.Worktree, legacy)
	}
	if c := stageCalls(h.fake.calls(t), StageVerify, "w"); len(c) != 1 || filepath.Dir(c[0].Cwd) != legacy {
		t.Errorf("review calls = %+v", c)
	}
	if s := git(t, wt, "show", "HEAD:w.txt"); s != "legacy" {
		t.Errorf("flow branch w.txt = %q", s)
	}
	if _, err := os.Stat(h.engine.Layout.Root); err == nil {
		t.Error("the root layout was used for a legacy flow")
	}
}
