package gitx

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRemoveMissingKeyDirGone: the user deletes the whole <root>/<key>
// directory (the analogue of git clean deleting .adhoc/worktrees in the
// legacy layout). Its RepoMarker is gone with it: without a repository
// hint the error says how to prune; with one (RemoveWorktreeIn, as flows
// call it) the registration is removed.
func TestRemoveMissingKeyDirGone(t *testing.T) {
	repo := newRepo(t)
	l := extLayout(t)
	p, _, err := AddWorktree(tctx(t), l, repo, "gone", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Dir(p)); err != nil {
		t.Fatal(err)
	}
	if _, err := RemoveWorktree(tctx(t), p, false); err == nil || !strings.Contains(err.Error(), "worktree prune") {
		t.Errorf("without a hint: %v, want the prune advice", err)
	}
	res, err := RemoveWorktreeIn(tctx(t), repo, p, false)
	if err != nil || !res.Gone {
		t.Fatalf("with the repository: %+v, %v", res, err)
	}
	if out := g(t, repo, "worktree", "list"); strings.Contains(out, "gone") {
		t.Errorf("still registered:\n%s", out)
	}

	// Legacy layout, .adhoc/worktrees deleted wholesale: handled by the
	// path's shape.
	repo2 := newRepo(t)
	p2, _, err := AddWorktree(tctx(t), Layout{}, repo2, "gone", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Dir(p2)); err != nil {
		t.Fatal(err)
	}
	if res, err := RemoveWorktree(tctx(t), p2, false); err != nil || !res.Gone {
		t.Errorf("legacy: %+v, %v", res, err)
	}
}

// TestRemoveAfterRepoMove: the repository is moved (and `git worktree
// repair` run). Its key changes, but its root-layout worktree is still
// recognised through the RepoMarker (which named the old place) and git's
// worktree list, and is removed; the marker is updated meanwhile. An
// unrelated repository's worktree in that directory is still refused.
func TestRemoveAfterRepoMove(t *testing.T) {
	repo := newRepo(t)
	l := extLayout(t)
	p, _, err := AddWorktree(tctx(t), l, repo, "a", "")
	if err != nil {
		t.Fatal(err)
	}
	q, _, err := AddWorktree(tctx(t), l, repo, "b", "")
	if err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(filepath.Dir(repo), "moved-"+filepath.Base(repo))
	if err := os.Rename(repo, moved); err != nil {
		t.Fatal(err)
	}
	g(t, moved, "worktree", "repair", p, q)
	if _, err := RemoveWorktree(tctx(t), p, false); err != nil {
		t.Fatalf("after moving the repository: %v", err)
	}
	if m := readRepoMarker(filepath.Dir(q)); !strings.HasPrefix(m, moved) {
		t.Errorf("marker = %q, want under %s", m, moved)
	}
	if _, err := RemoveWorktree(tctx(t), q, false); err != nil {
		t.Errorf("second worktree after the move: %v", err)
	}

	// A worktree of another repository placed in some key directory whose
	// marker names an existing repository is not adhoc's.
	other := newRepo(t)
	o, _, err := AddWorktree(tctx(t), l, other, "c", "")
	if err != nil {
		t.Fatal(err)
	}
	third := newRepo(t)
	stray := filepath.Join(filepath.Dir(o), "stray")
	g(t, third, "worktree", "add", "-q", "-b", "stray", stray)
	if _, err := RemoveWorktree(tctx(t), stray, false); err == nil || !strings.Contains(err.Error(), "not an adhoc worktree") {
		t.Errorf("stray worktree of another repository: %v", err)
	}
}

// TestSymlinkedRoot: a [worktree] root behind a symlink; the worktree is
// found and removed by the path the user sees.
func TestSymlinkedRoot(t *testing.T) {
	repo := newRepo(t)
	real := filepath.Join(realpath(t, t.TempDir()), "real")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(realpath(t, t.TempDir()), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	l := Layout{Root: filepath.Join(link, "wt")}
	p, _, err := AddWorktree(tctx(t), l, repo, "a", "")
	if err != nil {
		t.Fatal(err)
	}
	seen := filepath.Join(l.Root, filepath.Base(filepath.Dir(p)), "a")
	if path, _, ok, err := FindWorktree(tctx(t), l, repo, "a"); err != nil || !ok || path != p {
		t.Errorf("FindWorktree = %q, %v, %v (want %q)", path, ok, err, p)
	}
	if got, ok := LayoutOf(p); !ok || got.Root != filepath.Join(real, "wt") {
		t.Errorf("LayoutOf(%q) = %+v, %v", p, got, ok)
	}
	if _, err := RemoveWorktree(tctx(t), seen, false); err != nil {
		t.Errorf("remove via the symlinked path %s: %v", seen, err)
	}
	if exists(filepath.Dir(p)) {
		t.Errorf("key dir left: %s", filepath.Dir(p))
	}
}
