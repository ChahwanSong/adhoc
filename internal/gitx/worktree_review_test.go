package gitx

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// addWT creates an adhoc worktree named slug in repo.
func addWT(t *testing.T, repo, slug string) string {
	t.Helper()
	p, _, err := AddWorktree(tctx(t), Layout{}, repo, slug, "")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// TestRemoveKeepsReflogOnlyCommits: a commit made on a detached HEAD and
// then left is reachable only through the worktree's own HEAD reflog,
// which removal deletes; a safe removal refuses, a forced one keeps it
// under refs/adhoc/removed/.
func TestRemoveKeepsReflogOnlyCommits(t *testing.T) {
	repo := newRepo(t)
	newRemote(t, repo)
	p := addWT(t, repo, "refl")
	g(t, p, "checkout", "-q", "--detach")
	commitFile(t, p, "precious.txt", "precious\n", "precious work")
	lost := g(t, p, "rev-parse", "HEAD")
	g(t, p, "checkout", "-q", "adhoc/refl")

	ue := unsafeErr(t, removeWT(tctx(t), p, false))
	if len(ue.Orphaned) != 1 || !strings.Contains(ue.Orphaned[0], "precious work") || !exists(p) {
		t.Fatalf("Orphaned = %q, exists %v\n%s", ue.Orphaned, exists(p), ue)
	}
	if !strings.Contains(ue.Error(), "HEAD history") {
		t.Errorf("report does not explain the commit:\n%s", ue)
	}
	res, err := RemoveWorktree(tctx(t), p, true)
	if err != nil || exists(p) {
		t.Fatalf("force: %v, exists %v", err, exists(p))
	}
	if len(res.KeptRefs) != 1 || res.KeptRef != res.KeptRefs[0] || g(t, repo, "rev-parse", res.KeptRef) != lost {
		t.Fatalf("kept refs %q (want one at %s)", res.KeptRefs, lost)
	}
}

// TestRemoveKeepsPerWorktreeRefs: refs/worktree/* live in the worktree's
// git directory and go with it.
func TestRemoveKeepsPerWorktreeRefs(t *testing.T) {
	repo := newRepo(t)
	newRemote(t, repo)
	p := addWT(t, repo, "pwr")
	g(t, p, "checkout", "-q", "--detach")
	commitFile(t, p, "keep.txt", "k\n", "kept by refs/worktree")
	c := g(t, p, "rev-parse", "HEAD")
	g(t, p, "update-ref", "refs/worktree/mine", c)
	g(t, p, "checkout", "-q", "adhoc/pwr")
	// Drop the reflog so only the per-worktree ref holds the commit.
	g(t, p, "reflog", "expire", "--expire=now", "--all")

	ue := unsafeErr(t, removeWT(tctx(t), p, false))
	if len(ue.Orphaned) != 1 || !strings.Contains(ue.Orphaned[0], "kept by refs/worktree") {
		t.Fatalf("Orphaned = %q", ue.Orphaned)
	}
	res, err := RemoveWorktree(tctx(t), p, true)
	if err != nil {
		t.Fatal(err)
	}
	if out := g(t, repo, "for-each-ref", "--contains", c, "--format=%(refname)"); !strings.HasPrefix(out, "refs/adhoc/removed/pwr-") || res.KeptRef != out {
		t.Errorf("refs containing the commit after a forced removal: %q (kept %q)", out, res.KeptRefs)
	}
}

// TestRemoveFindsReposInRegenerableDirs: an ignored build/ or dist/ is
// skipped only when no repository or worktree lives inside it.
func TestRemoveFindsReposInRegenerableDirs(t *testing.T) {
	repo := newRepo(t)
	write(t, filepath.Join(repo, ".gitignore"), "build/\ndist/\n")
	g(t, repo, "add", ".gitignore")
	g(t, repo, "commit", "-q", "-m", "ignore build output")
	newRemote(t, repo)

	t.Run("nested repository", func(t *testing.T) {
		p := addWT(t, repo, "nest")
		inner := filepath.Join(p, "build", "lib")
		if err := os.MkdirAll(inner, 0o755); err != nil {
			t.Fatal(err)
		}
		g(t, inner, "init", "-q")
		commitFile(t, inner, "x.txt", "x\n", "local-only commit in nested repo")
		ue := unsafeErr(t, removeWT(tctx(t), p, false))
		if len(ue.Ignored) != 1 || !strings.Contains(ue.Ignored[0], "build/ (holds the git repository build/lib)") {
			t.Fatalf("Ignored = %q", ue.Ignored)
		}
		if !exists(filepath.Join(inner, "x.txt")) {
			t.Fatal("nested repository deleted")
		}
	})
	t.Run("nested linked worktree", func(t *testing.T) {
		p := addWT(t, repo, "nlw")
		inner := filepath.Join(p, "dist", "w")
		g(t, p, "worktree", "add", "-q", "-b", "userwork", inner)
		write(t, filepath.Join(inner, "wip.txt"), "uncommitted wip\n")
		ue := unsafeErr(t, removeWT(tctx(t), p, false))
		if len(ue.Ignored) != 1 || !strings.Contains(ue.Ignored[0], "dist/w") || !exists(filepath.Join(inner, "wip.txt")) {
			t.Fatalf("Ignored = %q, wip exists %v", ue.Ignored, exists(filepath.Join(inner, "wip.txt")))
		}
	})
	t.Run("plain build output", func(t *testing.T) {
		p := addWT(t, repo, "plain")
		write(t, filepath.Join(p, "build", "out", "a.o"), "obj")
		if err := removeWT(tctx(t), p, false); err != nil || exists(p) {
			t.Fatalf("build output only: %v, exists %v", err, exists(p))
		}
	})
}

// TestRemoveListsChangedFiles: the report names the uncommitted entries,
// not only their counts.
func TestRemoveListsChangedFiles(t *testing.T) {
	repo := newRepo(t)
	write(t, filepath.Join(repo, "README.md"), "readme\n")
	g(t, repo, "add", "README.md")
	g(t, repo, "commit", "-q", "-m", "readme")
	p := addWT(t, repo, "ch")
	write(t, filepath.Join(p, "README.md"), "changed\n")
	write(t, filepath.Join(p, "notes.txt"), "mine\n")
	write(t, filepath.Join(p, "한글 폴더", "새 문서.md"), "x\n")
	ue := unsafeErr(t, removeWT(tctx(t), p, false))
	want := []string{"modified: README.md", "untracked: notes.txt", "untracked: 한글 폴더/"}
	if strings.Join(ue.Changed, "|") != strings.Join(want, "|") {
		t.Fatalf("Changed = %q, want %q", ue.Changed, want)
	}
	lines := ue.Lines()
	if len(lines) < 4 || !strings.HasPrefix(lines[0], "- uncommitted changes (1 unstaged, 2 untracked)") || lines[1] != "    modified: README.md" {
		t.Errorf("Lines = %q", lines)
	}
}

// TestRemoveWaitsForProcesses: a process still working in the worktree
// keeps it (even with force) until it exits; RemoveWorktree waits up to
// IdleWait for that.
func TestRemoveWaitsForProcesses(t *testing.T) {
	repo := newRepo(t)
	p := addWT(t, repo, "busy")
	old := IdleWait
	t.Cleanup(func() { IdleWait = old })
	IdleWait = 300 * time.Millisecond

	cmd := exec.Command("sleep", "30")
	cmd.Dir = p
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	start := time.Now()
	_, err := RemoveWorktree(tctx(t), p, true)
	var be *BusyError
	if !errors.As(err, &be) || !errors.Is(err, ErrBusy) || !exists(p) {
		t.Fatalf("force with a process inside: %v, exists %v", err, exists(p))
	}
	if !strings.Contains(err.Error(), "sleep (pid ") || time.Since(start) < IdleWait {
		t.Errorf("busy error %q after %v", err, time.Since(start))
	}

	// A process that exits within IdleWait does not block.
	IdleWait = 5 * time.Second
	short := exec.Command("sh", "-c", "sleep 0.3; echo late > late.txt")
	short.Dir = p
	if err := short.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = short.Wait() }()
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	// The late write lands before the check, so the safe removal sees it.
	ue := unsafeErr(t, removeWT(tctx(t), p, false))
	if ue.Untracked != 1 || !exists(filepath.Join(p, "late.txt")) {
		t.Fatalf("late write: %+v", ue)
	}
}

// TestRemoveMissingWorktree: a worktree directory deleted behind adhoc's
// back has its stale registration removed, so the name is free again.
func TestRemoveMissingWorktree(t *testing.T) {
	repo := newRepo(t)
	p := addWT(t, repo, "gone")
	if err := os.RemoveAll(p); err != nil {
		t.Fatal(err)
	}
	res, err := RemoveWorktree(tctx(t), p, false)
	if err != nil || !res.Gone || res.Unregistered || res.Branch != "adhoc/gone" {
		t.Fatalf("missing worktree: %+v, %v", res, err)
	}
	if out := g(t, repo, "worktree", "list"); strings.Contains(out, "gone") {
		t.Errorf("still registered:\n%s", out)
	}
	if g(t, repo, "branch", "--list", "adhoc/gone") == "" {
		t.Error("branch deleted")
	}
	// Removing it again is a no-op; a path outside .adhoc/worktrees is an
	// error.
	if res, err := RemoveWorktree(tctx(t), p, false); err != nil || !res.Gone || !res.Unregistered {
		t.Errorf("second removal: %+v, %v", res, err)
	}
	if _, err := RemoveWorktree(tctx(t), filepath.Join(repo, "nope"), true); err == nil {
		t.Error("removed a missing non-adhoc path")
	}
}

// TestDiscardWorktree: a worktree whose session never started goes away
// with its branch; one with anything in it is only removed safely.
func TestDiscardWorktree(t *testing.T) {
	repo := newRepo(t)
	newRemote(t, repo)
	p := addWT(t, repo, "fresh")
	oid := g(t, p, "rev-parse", "HEAD")
	if err := DiscardWorktree(tctx(t), p, oid); err != nil || exists(p) {
		t.Fatalf("discard: %v, exists %v", err, exists(p))
	}
	if b := g(t, repo, "branch", "--list", "adhoc/fresh"); b != "" {
		t.Errorf("branch kept: %q", b)
	}
	p = addWT(t, repo, "used")
	write(t, filepath.Join(p, "new.txt"), "x")
	if err := DiscardWorktree(tctx(t), p, g(t, p, "rev-parse", "HEAD")); !errors.Is(err, ErrUnsafeRemove) || !exists(p) {
		t.Fatalf("discard of a used worktree: %v, exists %v", err, exists(p))
	}
	if g(t, repo, "branch", "--list", "adhoc/used") == "" {
		t.Error("branch of a used worktree deleted")
	}
}
