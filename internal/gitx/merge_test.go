package gitx

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestRevAndCurrentBranch(t *testing.T) {
	repo := newRepo(t)
	ctx := tctx(t)
	head := g(t, repo, "rev-parse", "HEAD")
	if got, err := Rev(ctx, repo, "HEAD"); err != nil || got != head {
		t.Errorf("Rev(HEAD) = %q, %v; want %q", got, err, head)
	}
	if _, err := Rev(ctx, repo, "nope"); err == nil {
		t.Error("Rev(nope) succeeded")
	}
	if b, err := CurrentBranch(ctx, repo); err != nil || b != "main" {
		t.Errorf("CurrentBranch = %q, %v", b, err)
	}
	g(t, repo, "checkout", "-q", "--detach")
	if b, err := CurrentBranch(ctx, repo); err != nil || b != "" {
		t.Errorf("CurrentBranch(detached) = %q, %v", b, err)
	}
	if _, err := CurrentBranch(ctx, t.TempDir()); err == nil {
		t.Error("CurrentBranch outside a repository succeeded")
	}
	if ok, err := BranchExists(ctx, repo, "main"); !ok || err != nil {
		t.Errorf("BranchExists(main) = %v, %v", ok, err)
	}
	if ok, err := BranchExists(ctx, repo, "zz"); ok || err != nil {
		t.Errorf("BranchExists(zz) = %v, %v", ok, err)
	}
}

func TestCommitAll(t *testing.T) {
	repo := newRepo(t)
	ctx := tctx(t)
	if ok, err := CommitAll(ctx, repo, "nothing"); ok || err != nil {
		t.Fatalf("CommitAll(clean) = %v, %v", ok, err)
	}
	write(t, filepath.Join(repo, "new", "c.txt"), "c\n")
	write(t, filepath.Join(repo, "a.txt"), "a2\n")
	if err := os.Remove(filepath.Join(repo, "b.txt")); err != nil {
		t.Fatal(err)
	}
	if ok, err := CommitAll(ctx, repo, "flow: work"); !ok || err != nil {
		t.Fatalf("CommitAll = %v, %v", ok, err)
	}
	if s := g(t, repo, "status", "--porcelain"); s != "" {
		t.Errorf("work tree not clean after CommitAll:\n%s", s)
	}
	if got := g(t, repo, "show", "--name-status", "--format=%s", "HEAD"); !strings.Contains(got, "flow: work") ||
		!strings.Contains(got, "A\tnew/c.txt") || !strings.Contains(got, "M\ta.txt") || !strings.Contains(got, "D\tb.txt") {
		t.Errorf("commit = %s", got)
	}
	if _, err := CommitAll(ctx, repo, " "); err == nil {
		t.Error("empty message accepted")
	}

	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.Mkdir(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	g(t, empty, "init", "-q")
	if ok, err := CommitAll(ctx, empty, "first"); ok || err != nil {
		t.Errorf("CommitAll(unborn, nothing) = %v, %v", ok, err)
	}
	write(t, filepath.Join(empty, "x"), "x\n")
	if ok, err := CommitAll(ctx, empty, "first"); !ok || err != nil {
		t.Errorf("CommitAll(unborn) = %v, %v", ok, err)
	}
}

func TestMergeClean(t *testing.T) {
	repo := newRepo(t)
	ctx := tctx(t)
	g(t, repo, "branch", "feature")
	g(t, repo, "checkout", "-q", "feature")
	commitFile(t, repo, "f.txt", "f\n", "feature work")
	g(t, repo, "checkout", "-q", "main")

	conflicts, err := Merge(ctx, repo, "feature", "merge feature")
	if err != nil || conflicts != nil {
		t.Fatalf("Merge = %v, %v", conflicts, err)
	}
	if parents := strings.Fields(g(t, repo, "log", "-1", "--format=%P")); len(parents) != 2 {
		t.Errorf("merge commit parents = %v, want 2 (--no-ff)", parents)
	}
	if s := g(t, repo, "log", "-1", "--format=%s"); s != "merge feature" {
		t.Errorf("subject = %q", s)
	}
	// Merging again is a no-op.
	head := g(t, repo, "rev-parse", "HEAD")
	if conflicts, err := Merge(ctx, repo, "feature", "again"); err != nil || conflicts != nil {
		t.Fatalf("Merge again = %v, %v", conflicts, err)
	}
	if g(t, repo, "rev-parse", "HEAD") != head {
		t.Error("re-merge made a commit")
	}
	if _, err := Merge(ctx, repo, "--help", "x"); err == nil {
		t.Error("option-like branch accepted")
	}
	if _, err := Merge(ctx, repo, "missing", "x"); err == nil {
		t.Error("merging a missing branch succeeded")
	}
	if err := ConcludeMerge(ctx, repo, "x"); err == nil {
		t.Error("ConcludeMerge without a merge succeeded")
	}
}

func TestMergeConflictKeepsBoth(t *testing.T) {
	repo := newRepo(t)
	ctx := tctx(t)
	g(t, repo, "branch", "other")
	commitFile(t, repo, "a.txt", "main side\n", "main edit")
	g(t, repo, "checkout", "-q", "other")
	commitFile(t, repo, "a.txt", "other side\n", "other edit")
	g(t, repo, "checkout", "-q", "main")
	mainHead := g(t, repo, "rev-parse", "HEAD")
	otherHead := g(t, repo, "rev-parse", "other")

	conflicts, err := Merge(ctx, repo, "other", "merge other")
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if !reflect.DeepEqual(conflicts, []string{"a.txt"}) {
		t.Fatalf("conflicts = %v", conflicts)
	}
	if op, _ := InProgress(ctx, repo); op != "merging" {
		t.Errorf("InProgress = %q, want merging (left for the resolver)", op)
	}
	if g(t, repo, "rev-parse", "other") != otherHead || g(t, repo, "rev-parse", "HEAD") != mainHead {
		t.Error("a branch moved during the conflicted merge")
	}
	if u, _ := UnmergedFiles(ctx, repo); !reflect.DeepEqual(u, []string{"a.txt"}) {
		t.Errorf("UnmergedFiles = %v", u)
	}

	write(t, filepath.Join(repo, "a.txt"), "main side\nother side\n")
	if err := ConcludeMerge(ctx, repo, "merge other (resolved)"); err != nil {
		t.Fatal(err)
	}
	if op, _ := InProgress(ctx, repo); op != "" {
		t.Errorf("InProgress after conclude = %q", op)
	}
	if parents := strings.Fields(g(t, repo, "log", "-1", "--format=%P")); len(parents) != 2 {
		t.Errorf("parents = %v", parents)
	}
	diff, err := DiffRange(ctx, repo, mainHead, "HEAD")
	if err != nil || !strings.Contains(diff, "+other side") || !strings.Contains(diff, "a.txt") {
		t.Errorf("DiffRange = %q, %v", diff, err)
	}
	if _, err := DiffRange(ctx, repo, "-x", "HEAD"); err == nil {
		t.Error("option-like revision accepted")
	}
}
