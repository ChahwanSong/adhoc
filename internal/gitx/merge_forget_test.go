package gitx

import (
	"os"
	"path/filepath"
	"testing"
)

// TestForgetConcludedMerge: the merge state a merge killed right after
// its commit left is cleared without a second commit; a merge that is not
// committed yet, or has other changes, is refused.
func TestForgetConcludedMerge(t *testing.T) {
	repo := newRepo(t)
	ctx := tctx(t)
	g(t, repo, "checkout", "-q", "-b", "feat")
	write(t, filepath.Join(repo, "c.txt"), "c\n")
	g(t, repo, "add", ".")
	g(t, repo, "commit", "-q", "-m", "feat")
	feat := g(t, repo, "rev-parse", "HEAD")
	g(t, repo, "checkout", "-q", "main")
	if err := ForgetConcludedMerge(ctx, repo); err == nil {
		t.Fatal("no merge in progress, but ForgetConcludedMerge succeeded")
	}

	// Not committed yet: refused, the merge stays in progress.
	g(t, repo, "merge", "-q", "--no-ff", "--no-commit", "feat")
	if err := ForgetConcludedMerge(ctx, repo); err == nil {
		t.Fatal("an uncommitted merge was forgotten")
	}
	if op, _ := InProgress(ctx, repo); op != "merging" {
		t.Fatalf("in progress = %q", op)
	}
	g(t, repo, "commit", "-q", "--no-edit")
	merge := g(t, repo, "rev-parse", "HEAD")

	// Committed, state files left behind (what a killed git leaves).
	gitPath := func(name string) string {
		return g(t, repo, "rev-parse", "--path-format=absolute", "--git-path", name)
	}
	write(t, gitPath("MERGE_HEAD"), feat+"\n")
	write(t, gitPath("MERGE_MSG"), "Merge branch 'feat'\n")
	write(t, filepath.Join(repo, "a.txt"), "dirty\n")
	if err := ForgetConcludedMerge(ctx, repo); err == nil {
		t.Fatal("a merge with other changes was forgotten")
	}
	g(t, repo, "checkout", "--", "a.txt")
	if err := ForgetConcludedMerge(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if op, _ := InProgress(ctx, repo); op != "" {
		t.Errorf("in progress after forgetting = %q", op)
	}
	if _, err := os.Stat(gitPath("MERGE_MSG")); !os.IsNotExist(err) {
		t.Errorf("MERGE_MSG left: %v", err)
	}
	if head := g(t, repo, "rev-parse", "HEAD"); head != merge {
		t.Errorf("HEAD moved: %s, want %s", head, merge)
	}
}
