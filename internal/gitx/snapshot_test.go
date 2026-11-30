package gitx

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestSnapshotIsolatedFromMerge: a snapshot shows its commit, has an index
// of its own (an index.lock in the source worktree does not block it), is
// replaced by a later forced AddSnapshot of the same name at another
// commit, and a forced RemoveSnapshot discards it with any file in it but
// refuses a worktree with a branch.
func TestSnapshotIsolatedFromMerge(t *testing.T) {
	ctx := tctx(t)
	repo := newRepo(t)
	first := g(t, repo, "rev-parse", "HEAD")
	commitFile(t, repo, "c.txt", "c\n", "add c")
	second := g(t, repo, "rev-parse", "HEAD")

	p, kept, err := AddSnapshot(ctx, Layout{}, repo, "snap.v", first, true)
	if err != nil || kept != "" {
		t.Fatalf("AddSnapshot = %q, %v", kept, err)
	}
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(realpath(t, repo), ".adhoc", "worktrees", "snap.v"); realpath(t, p) != want {
		t.Errorf("path = %s, want %s", p, want)
	}
	if exists(filepath.Join(p, "c.txt")) {
		t.Error("the snapshot of the first commit has c.txt")
	}
	// The main worktree's index is locked (a merge, a status refresh): the
	// snapshot's own git commands do not care.
	lock := filepath.Join(repo, ".git", "index.lock")
	write(t, lock, "")
	g(t, p, "status")
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}

	write(t, filepath.Join(p, "junk.txt"), "x\n")
	p2, kept, err := AddSnapshot(ctx, Layout{}, repo, "snap.v", second, true)
	if err != nil || kept != "" {
		t.Fatalf("AddSnapshot = %q, %v", kept, err)
	}
	if p2 != p || !exists(filepath.Join(p, "c.txt")) || exists(filepath.Join(p, "junk.txt")) {
		t.Errorf("the replaced snapshot: path %s, c.txt %v, junk.txt %v", p2, exists(filepath.Join(p, "c.txt")), exists(filepath.Join(p, "junk.txt")))
	}
	if got := g(t, p, "rev-parse", "HEAD"); got != second {
		t.Errorf("snapshot HEAD = %s, want %s", got, second)
	}

	write(t, filepath.Join(p, "junk.txt"), "x\n")
	if err := RemoveSnapshot(ctx, p, true); err != nil {
		t.Fatal(err)
	}
	if exists(p) || strings.Contains(g(t, repo, "worktree", "list"), "snap.v") {
		t.Error("the snapshot is still there")
	}
	if err := RemoveSnapshot(ctx, p, false); err != nil {
		t.Errorf("removing a removed snapshot: %v", err)
	}

	wt, _, err := AddWorktree(ctx, Layout{}, repo, "real", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := RemoveSnapshot(ctx, wt, true); err == nil || !exists(wt) {
		t.Errorf("RemoveSnapshot of a worktree with a branch = %v (exists %v)", err, exists(wt))
	}
}

// TestSnapshotKeepsTouched: without force, an untouched snapshot is
// removed and replaced, but one with an edited file, an untracked file or
// a commit made on its detached HEAD is refused (ErrSnapshotTouched) and
// AddSnapshot moves it aside with everything in it instead of wiping it.
func TestSnapshotKeepsTouched(t *testing.T) {
	ctx := tctx(t)
	repo := newRepo(t)
	base := g(t, repo, "rev-parse", "HEAD")

	// Untouched (an ignored file does not count): removed.
	p, _, err := AddSnapshot(ctx, Layout{}, repo, "snap.v", base, false)
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(p, ".adhoc", "x"), "ignored\n")
	if err := RemoveSnapshot(ctx, p, false); err != nil {
		t.Fatalf("removing an untouched snapshot: %v", err)
	}
	if exists(p) {
		t.Fatal("the untouched snapshot is still there")
	}

	touch := map[string]func(p string){
		"edit":      func(p string) { write(t, filepath.Join(p, "a.txt"), "edited\n") },
		"untracked": func(p string) { write(t, filepath.Join(p, "new.txt"), "new\n") },
		"commit": func(p string) {
			write(t, filepath.Join(p, "a.txt"), "committed\n")
			g(t, p, "commit", "-q", "-am", "detached work")
		},
	}
	for name, f := range touch {
		t.Run(name, func(t *testing.T) {
			p, _, err := AddSnapshot(ctx, Layout{}, repo, "snap-"+name+".v", base, false)
			if err != nil {
				t.Fatal(err)
			}
			f(p)
			head := g(t, p, "rev-parse", "HEAD")
			if err := RemoveSnapshot(ctx, p, false); !errors.Is(err, ErrSnapshotTouched) || !exists(p) {
				t.Fatalf("RemoveSnapshot of a touched snapshot = %v (exists %v)", err, exists(p))
			}
			p2, kept, err := AddSnapshot(ctx, Layout{}, repo, "snap-"+name+".v", base, false)
			if err != nil {
				t.Fatal(err)
			}
			if want := p + ".kept1"; kept != want {
				t.Fatalf("kept = %q, want %q", kept, want)
			}
			if got := g(t, kept, "rev-parse", "HEAD"); got != head {
				t.Errorf("the kept snapshot's HEAD = %s, want %s", got, head)
			}
			if g(t, kept, "status", "--porcelain") == "" && head == base {
				t.Error("the kept snapshot lost its changes")
			}
			if p2 != p || g(t, p, "rev-parse", "HEAD") != base || g(t, p, "status", "--porcelain") != "" {
				t.Errorf("the new snapshot %s is not a clean view of %s", p2, base)
			}
		})
	}
}

// TestMergeRetriesLockedIndex: a merge that finds the index locked by
// another git command waits for the lock instead of failing.
func TestMergeRetriesLockedIndex(t *testing.T) {
	ctx := tctx(t)
	repo := newRepo(t)
	g(t, repo, "checkout", "-q", "-b", "topic")
	commitFile(t, repo, "t.txt", "t\n", "topic")
	g(t, repo, "checkout", "-q", "main")
	lock := filepath.Join(repo, ".git", "index.lock")
	write(t, lock, "")
	go func() {
		time.Sleep(300 * time.Millisecond)
		os.Remove(lock)
	}()
	conflicts, err := Merge(ctx, repo, "topic", "merge topic")
	if err != nil || len(conflicts) > 0 {
		t.Fatalf("Merge = %v, %v", conflicts, err)
	}
	if !exists(filepath.Join(repo, "t.txt")) {
		t.Error("not merged")
	}
}

// TestMergeGivesUpOnHeldLock: a merge that finds the index locked on every
// try fails with an error naming the lock and leaves no merge in progress
// (git may record MERGE_HEAD before it fails to write the index: a user
// concluding that would record the branch as merged without its changes).
func TestMergeGivesUpOnHeldLock(t *testing.T) {
	saved := lockRetry
	lockRetry = []time.Duration{10 * time.Millisecond, 10 * time.Millisecond}
	t.Cleanup(func() { lockRetry = saved })
	ctx := tctx(t)
	repo := newRepo(t)
	g(t, repo, "checkout", "-q", "-b", "topic")
	commitFile(t, repo, "t.txt", "t\n", "topic")
	g(t, repo, "checkout", "-q", "main")
	head := g(t, repo, "rev-parse", "HEAD")
	lock := filepath.Join(repo, ".git", "index.lock")
	write(t, lock, "")
	conflicts, err := Merge(ctx, repo, "topic", "merge topic")
	if err == nil || len(conflicts) > 0 {
		t.Fatalf("Merge = %v, %v; want an error", conflicts, err)
	}
	if !strings.Contains(err.Error(), "index.lock") || !strings.Contains(err.Error(), "stale") {
		t.Errorf("error does not name the held lock: %v", err)
	}
	if op, err := InProgress(ctx, repo); err != nil || op != "" {
		t.Errorf("in progress after giving up = %q, %v; want none", op, err)
	}
	if got := g(t, repo, "rev-parse", "HEAD"); got != head {
		t.Errorf("HEAD moved: %s, want %s", got, head)
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if conflicts, err := Merge(ctx, repo, "topic", "merge topic"); err != nil || len(conflicts) > 0 {
		t.Fatalf("Merge after the lock went = %v, %v", conflicts, err)
	}
	if !exists(filepath.Join(repo, "t.txt")) {
		t.Error("not merged")
	}
}
