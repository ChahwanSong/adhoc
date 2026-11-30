package gitx

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func wtPath(repo, name string) string {
	return filepath.Join(repo, ".adhoc", "worktrees", name)
}

func removeWT(ctx context.Context, path string, force bool) error {
	_, err := RemoveWorktree(ctx, path, force)
	return err
}

// unsafeErr asserts err is an *UnsafeRemoveError and returns it.
func unsafeErr(t *testing.T, err error) *UnsafeRemoveError {
	t.Helper()
	var ue *UnsafeRemoveError
	if !errors.As(err, &ue) {
		t.Fatalf("err = %v, want *UnsafeRemoveError", err)
	}
	return ue
}

// TestRemoveFreshWorktreeLocalOnly: a fresh worktree has no work of its
// own, even in a repository without a remote or on a base branch with
// unpushed commits; removing it is safe.
func TestRemoveFreshWorktreeLocalOnly(t *testing.T) {
	t.Run("no remote", func(t *testing.T) {
		repo := newRepo(t)
		path, _, err := AddWorktree(tctx(t), Layout{}, repo, "x", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := removeWT(tctx(t), path, false); err != nil {
			t.Fatalf("fresh worktree of a local-only repo: %v", err)
		}
	})
	t.Run("base ahead of origin", func(t *testing.T) {
		repo := newRepo(t)
		newRemote(t, repo)
		commitFile(t, repo, "c.txt", "c\n", "local main work")
		path, _, err := AddWorktree(tctx(t), Layout{}, repo, "x", "")
		if err != nil {
			t.Fatal(err)
		}
		if u, _ := Unpushed(tctx(t), path); len(u) != 0 {
			t.Errorf("Unpushed of a fresh worktree = %q", u)
		}
		if err := removeWT(tctx(t), path, false); err != nil {
			t.Fatalf("fresh worktree of an unpushed main: %v", err)
		}
	})
	t.Run("own commit still blocks", func(t *testing.T) {
		repo := newRepo(t)
		path, _, err := AddWorktree(tctx(t), Layout{}, repo, "x", "")
		if err != nil {
			t.Fatal(err)
		}
		commitFile(t, path, "w.txt", "w\n", "worktree work")
		ue := unsafeErr(t, removeWT(tctx(t), path, false))
		if len(ue.Unpushed) != 1 || !strings.HasSuffix(ue.Unpushed[0], " worktree work") {
			t.Errorf("Unpushed = %q", ue.Unpushed)
		}
	})
}

// TestRemoveProtectsHiddenFiles: ignored files, untracked files hidden by
// status.showUntrackedFiles=no and edits to assume-unchanged or
// skip-worktree files all block a safe removal; regenerable directories do
// not.
func TestRemoveProtectsHiddenFiles(t *testing.T) {
	repo := newRepo(t)
	commitFile(t, repo, ".gitignore", ".env\nCLAUDE.local.md\nnode_modules/\n", "ignore")
	newRemote(t, repo)
	g(t, repo, "push", "-q")

	t.Run("ignored", func(t *testing.T) {
		path, _, err := AddWorktree(tctx(t), Layout{}, repo, "ign", "")
		if err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(path, "node_modules", "x", "i.js"), "x")
		if err := removeWT(tctx(t), path, false); err != nil {
			t.Fatalf("regenerable node_modules blocked removal: %v", err)
		}
		path, _, err = AddWorktree(tctx(t), Layout{}, repo, "ign", "")
		if err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(path, ".env"), "SECRET=1\n")
		write(t, filepath.Join(path, "CLAUDE.local.md"), "notes\n")
		ue := unsafeErr(t, removeWT(tctx(t), path, false))
		if strings.Join(ue.Ignored, ",") != ".env,CLAUDE.local.md" {
			t.Errorf("Ignored = %q", ue.Ignored)
		}
		if !strings.Contains(ue.Error(), "ignored file(s) deleted with the worktree") {
			t.Errorf("message: %s", ue)
		}
		if !exists(filepath.Join(path, ".env")) {
			t.Error(".env deleted by a refused removal")
		}
	})
	t.Run("showUntrackedFiles=no", func(t *testing.T) {
		g(t, repo, "config", "status.showUntrackedFiles", "no")
		defer g(t, repo, "config", "--unset", "status.showUntrackedFiles")
		path, _, err := AddWorktree(tctx(t), Layout{}, repo, "hid", "")
		if err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(path, "precious-notes.md"), "mine\n")
		ue := unsafeErr(t, removeWT(tctx(t), path, false))
		if ue.Untracked != 1 {
			t.Errorf("Untracked = %d, want 1", ue.Untracked)
		}
		if !exists(filepath.Join(path, "precious-notes.md")) {
			t.Error("untracked file deleted")
		}
	})
	for _, flag := range []string{"--assume-unchanged", "--skip-worktree"} {
		t.Run(flag, func(t *testing.T) {
			path, _, err := AddWorktree(tctx(t), Layout{}, repo, "flag", "")
			if err != nil {
				t.Fatal(err)
			}
			g(t, path, "update-index", flag, "a.txt")
			if err := removeWT(tctx(t), path, false); err != nil {
				t.Fatalf("unmodified flagged file blocked removal: %v", err)
			}
			path, _, err = AddWorktree(tctx(t), Layout{}, repo, "flag", "")
			if err != nil {
				t.Fatal(err)
			}
			g(t, path, "update-index", flag, "a.txt")
			write(t, filepath.Join(path, "a.txt"), "local edit\n")
			if st := mustStatus(t, path); st.Dirty() {
				t.Fatalf("precondition: status shows the edit: %+v", st)
			}
			ue := unsafeErr(t, removeWT(tctx(t), path, false))
			if len(ue.Hidden) != 1 || ue.Hidden[0] != "a.txt" {
				t.Errorf("Hidden = %q", ue.Hidden)
			}
		})
	}
}

// TestRemoveSubmodules: a clean submodule does not block a safe removal
// (git itself refuses without --force), but its uncommitted changes and
// local-only commits do.
func TestRemoveSubmodules(t *testing.T) {
	sub := newRepo(t)
	repo := newRepo(t)
	g(t, repo, "submodule", "add", "-q", sub, "sub")
	g(t, repo, "commit", "-q", "-m", "add sub")
	newRemote(t, repo)
	g(t, repo, "push", "-q")

	path, _, err := AddWorktree(tctx(t), Layout{}, repo, "s", "")
	if err != nil {
		t.Fatal(err)
	}
	g(t, path, "submodule", "update", "-q", "--init")
	if err := removeWT(tctx(t), path, false); err != nil {
		t.Fatalf("clean submodule: %v", err)
	}
	if exists(path) {
		t.Fatal("worktree still there")
	}

	path, _, err = AddWorktree(tctx(t), Layout{}, repo, "s", "")
	if err != nil {
		t.Fatal(err)
	}
	g(t, path, "submodule", "update", "-q", "--init")
	inner := filepath.Join(path, "sub")
	g(t, inner, "switch", "-q", "-c", "subwork")
	commitFile(t, inner, "s.txt", "s\n", "submodule work")
	ue := unsafeErr(t, removeWT(tctx(t), path, false))
	found := false
	for _, s := range ue.Submodules {
		found = found || strings.Contains(s, "submodule work")
	}
	if !found {
		t.Errorf("Submodules = %q, want the local commit", ue.Submodules)
	}
	if !exists(inner) {
		t.Error("refused removal deleted the submodule")
	}
}

// TestRemoveDetachedForceKeepsRef: forcing the removal of a worktree whose
// detached HEAD has local-only commits keeps them reachable.
func TestRemoveDetachedForceKeepsRef(t *testing.T) {
	repo := newRepo(t)
	path, _, err := AddWorktree(tctx(t), Layout{}, repo, "d", "")
	if err != nil {
		t.Fatal(err)
	}
	g(t, path, "switch", "-q", "--detach")
	commitFile(t, path, "d.txt", "d\n", "detached work")
	head := g(t, path, "rev-parse", "HEAD")
	ue := unsafeErr(t, removeWT(tctx(t), path, false))
	if !ue.Detached || len(ue.Unpushed) != 1 || !strings.Contains(ue.Error(), "refs/adhoc/removed/") {
		t.Errorf("UnsafeRemoveError = %+v\n%s", ue, ue)
	}
	res, err := RemoveWorktree(tctx(t), path, true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(res.KeptRef, "refs/adhoc/removed/d-") {
		t.Fatalf("KeptRef = %q", res.KeptRef)
	}
	if got := g(t, repo, "rev-parse", res.KeptRef); got != head {
		t.Errorf("%s = %s, want %s", res.KeptRef, got, head)
	}
}

// TestWorktreeRefConflicts: a branch named "adhoc" is reported clearly; a
// branch under adhoc/<slug>/ makes AddWorktree pick a suffix.
func TestWorktreeRefConflicts(t *testing.T) {
	repo := newRepo(t)
	g(t, repo, "branch", "adhoc")
	if _, _, err := AddWorktree(tctx(t), Layout{}, repo, "x", ""); err == nil || !strings.Contains(err.Error(), `a branch named "adhoc" exists`) {
		t.Errorf("err = %v, want the adhoc branch explanation", err)
	}
	g(t, repo, "branch", "-m", "adhoc", "old-adhoc")
	g(t, repo, "branch", "adhoc/x/sub")
	path, branch, err := AddWorktree(tctx(t), Layout{}, repo, "x", "")
	if err != nil {
		t.Fatal(err)
	}
	if branch != "adhoc/x-2" || path != wtPath(repo, "x-2") {
		t.Errorf("AddWorktree = %q, %q; want the -2 suffix", path, branch)
	}
}

// TestExcludeConcurrent: concurrent AddWorktree calls (here from
// goroutines; the flock covers processes) add the exclude entry once.
func TestExcludeConcurrent(t *testing.T) {
	for round := range 5 {
		repo := newRepo(t)
		exclude := filepath.Join(repo, ".git", "info", "exclude")
		var wg sync.WaitGroup
		for i := range 4 {
			wg.Go(func() {
				if err := ensureExclude(tctx(t), repo); err != nil {
					t.Errorf("round %d worker %d: %v", round, i, err)
				}
			})
		}
		wg.Wait()
		data, _ := os.ReadFile(exclude)
		if n := strings.Count(string(data), "/.adhoc/"); n != 1 {
			t.Fatalf("round %d: /.adhoc/ appears %d times:\n%s", round, n, data)
		}
	}
}

// TestWorktreeBareLayout: with a bare repository and linked worktrees,
// adhoc worktrees go under the session's work tree and can be removed.
func TestWorktreeBareLayout(t *testing.T) {
	src := newRepo(t)
	bare := filepath.Join(t.TempDir(), "repo.git")
	g(t, src, "clone", "-q", "--bare", src, bare)
	mainWT := filepath.Join(t.TempDir(), "main-wt")
	g(t, bare, "worktree", "add", "-q", mainWT, "main")
	path, branch, err := AddWorktree(tctx(t), Layout{}, mainWT, "x", "")
	if err != nil {
		t.Fatal(err)
	}
	if path != wtPath(realpath(t, mainWT), "x") || branch != "adhoc/x" {
		t.Errorf("AddWorktree = %q, %q", path, branch)
	}
	if err := removeWT(tctx(t), path, false); err != nil {
		t.Fatalf("remove: %v", err)
	}
}

func TestSlugify(t *testing.T) {
	for in, want := range map[string]string{
		"feat":                  "feat",
		"Fix login bug!":        "Fix-login-bug",
		"  api / v2  ":          "api-v2",
		"한글":                    "",
		"한글 api":                "api",
		"a..b":                  "a.b",
		"-x-":                   "x",
		"x.lock":                "x",
		strings.Repeat("a", 50): strings.Repeat("a", 40),
	} {
		if got := Slugify(in); got != want {
			t.Errorf("Slugify(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestWorktreeAdd(t *testing.T) {
	repo := newRepo(t)
	head := g(t, repo, "rev-parse", "HEAD")
	path, branch, err := AddWorktree(tctx(t), Layout{}, repo, "feat", "")
	if err != nil {
		t.Fatal(err)
	}
	if path != wtPath(repo, "feat") || branch != "adhoc/feat" {
		t.Fatalf("AddWorktree = %q, %q", path, branch)
	}
	st := mustStatus(t, path)
	if st.Branch != "adhoc/feat" || st.Head != head || st.Dirty() || st.Upstream != "" {
		t.Errorf("worktree status = %+v", st)
	}
	if st.Repo != realpath(t, path) {
		t.Errorf("worktree Repo = %q", st.Repo)
	}
	if got := g(t, repo, "branch", "--show-current"); got != "main" {
		t.Errorf("base checkout moved to %q", got)
	}

	// From inside the linked worktree, new worktrees still go under the
	// main work tree.
	p2, b2, err := AddWorktree(tctx(t), Layout{}, path, "nested", "")
	if err != nil {
		t.Fatal(err)
	}
	if p2 != wtPath(repo, "nested") || b2 != "adhoc/nested" {
		t.Errorf("AddWorktree from a worktree = %q, %q", p2, b2)
	}
}

func TestWorktreeAddCollisions(t *testing.T) {
	t.Run("branch exists", func(t *testing.T) {
		repo := newRepo(t)
		g(t, repo, "branch", "adhoc/feat")
		path, branch, err := AddWorktree(tctx(t), Layout{}, repo, "feat", "")
		if err != nil {
			t.Fatal(err)
		}
		if path != wtPath(repo, "feat-2") || branch != "adhoc/feat-2" {
			t.Errorf("got %q, %q; want the -2 suffix", path, branch)
		}
		if exists(wtPath(repo, "feat")) {
			t.Error("created the colliding path")
		}
	})
	t.Run("path exists", func(t *testing.T) {
		repo := newRepo(t)
		keep := filepath.Join(wtPath(repo, "bar"), "keep.txt")
		write(t, keep, "mine\n")
		path, branch, err := AddWorktree(tctx(t), Layout{}, repo, "bar", "")
		if err != nil {
			t.Fatal(err)
		}
		if path != wtPath(repo, "bar-2") || branch != "adhoc/bar-2" {
			t.Errorf("got %q, %q; want the -2 suffix", path, branch)
		}
		if data, err := os.ReadFile(keep); err != nil || string(data) != "mine\n" {
			t.Errorf("existing directory touched: %q, %v", data, err)
		}
	})
	t.Run("same slug twice", func(t *testing.T) {
		repo := newRepo(t)
		for i, want := range []string{"x", "x-2", "x-3"} {
			path, branch, err := AddWorktree(tctx(t), Layout{}, repo, "x", "")
			if err != nil {
				t.Fatal(err)
			}
			if path != wtPath(repo, want) || branch != "adhoc/"+want {
				t.Errorf("call %d: %q, %q; want %s", i, path, branch, want)
			}
		}
	})
	t.Run("stale registered worktree", func(t *testing.T) {
		repo := newRepo(t)
		path, _, err := AddWorktree(tctx(t), Layout{}, repo, "st", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(path); err != nil { // user deleted it by hand
			t.Fatal(err)
		}
		g(t, repo, "branch", "-m", "adhoc/st", "adhoc/st-renamed")
		p2, b2, err := AddWorktree(tctx(t), Layout{}, repo, "st", "")
		if err != nil {
			t.Fatal(err)
		}
		if p2 != wtPath(repo, "st-2") || b2 != "adhoc/st-2" {
			t.Errorf("got %q, %q; want st-2", p2, b2)
		}
	})
	t.Run("uncommitted changes in base checkout", func(t *testing.T) {
		repo := newRepo(t)
		write(t, filepath.Join(repo, "a.txt"), "staged\n")
		g(t, repo, "add", "a.txt")
		write(t, filepath.Join(repo, "b.txt"), "unstaged\n")
		write(t, filepath.Join(repo, "untracked.txt"), "u\n")
		before := mustStatus(t, repo)

		path, _, err := AddWorktree(tctx(t), Layout{}, repo, "wip", "")
		if err != nil {
			t.Fatal(err)
		}
		after := mustStatus(t, repo)
		if after != before {
			t.Errorf("base status changed:\n before %+v\n after  %+v", before, after)
		}
		for name, want := range map[string]string{"a.txt": "staged\n", "b.txt": "unstaged\n", "untracked.txt": "u\n"} {
			if data, _ := os.ReadFile(filepath.Join(repo, name)); string(data) != want {
				t.Errorf("base %s = %q, want %q", name, data, want)
			}
		}
		if st := mustStatus(t, path); st.Dirty() {
			t.Errorf("new worktree is dirty: %+v", st)
		}
		if data, _ := os.ReadFile(filepath.Join(path, "a.txt")); string(data) != "a\n" {
			t.Errorf("worktree a.txt = %q, want the committed content", data)
		}
	})
	t.Run("base ref", func(t *testing.T) {
		repo := newRepo(t)
		first := g(t, repo, "rev-parse", "HEAD")
		commitFile(t, repo, "c.txt", "c\n", "second")
		path, _, err := AddWorktree(tctx(t), Layout{}, repo, "old", "HEAD~1")
		if err != nil {
			t.Fatal(err)
		}
		if st := mustStatus(t, path); st.Head != first {
			t.Errorf("worktree at %s, want %s", st.Head, first)
		}
		if _, _, err := AddWorktree(tctx(t), Layout{}, repo, "bad", "no-such-ref"); err == nil {
			t.Error("unknown base accepted")
		}
		if _, _, err := AddWorktree(tctx(t), Layout{}, repo, "bad", "--orphan"); err == nil {
			t.Error("option-like base accepted")
		}
		if exists(wtPath(repo, "bad")) {
			t.Error("failed add left a directory")
		}
	})
	t.Run("invalid slug", func(t *testing.T) {
		repo := newRepo(t)
		for _, slug := range []string{"", "../x", "a/b", "-x", "a b", "x.lock", "x.", "a..b", ".hidden", "한글"} {
			if _, _, err := AddWorktree(tctx(t), Layout{}, repo, slug, ""); err == nil {
				t.Errorf("slug %q accepted", slug)
			}
		}
	})
	t.Run("no commits", func(t *testing.T) {
		repo := t.TempDir()
		g(t, repo, "init", "-q")
		if _, _, err := AddWorktree(tctx(t), Layout{}, repo, "x", ""); err == nil || !strings.Contains(err.Error(), "no commits") {
			t.Errorf("err = %v, want a no-commits error", err)
		}
	})
	t.Run("not a repo", func(t *testing.T) {
		if _, _, err := AddWorktree(tctx(t), Layout{}, t.TempDir(), "x", ""); !errors.Is(err, ErrNotRepo) {
			t.Errorf("err = %v, want ErrNotRepo", err)
		}
	})
}

func TestExcludeEntryAdded(t *testing.T) {
	repo := newRepo(t)
	exclude := filepath.Join(repo, ".git", "info", "exclude")
	write(t, exclude, "*.log") // existing content without a final newline

	path, _, err := AddWorktree(tctx(t), Layout{}, repo, "one", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := AddWorktree(tctx(t), Layout{}, path, "two", ""); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(exclude)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if lines[0] != "*.log" {
		t.Errorf("existing entry mangled: %q", data)
	}
	if n := strings.Count(string(data), "\n/.adhoc/\n"); n != 1 {
		t.Errorf("exclude has %d /.adhoc/ entries, want 1:\n%s", n, data)
	}
	if exists(filepath.Join(repo, ".gitignore")) {
		t.Error("created a tracked .gitignore")
	}
	if st := mustStatus(t, repo); st.Dirty() {
		t.Errorf("main checkout dirty after adding worktrees: %+v", st)
	}

	t.Run("existing equivalent entry", func(t *testing.T) {
		repo := newRepo(t)
		exclude := filepath.Join(repo, ".git", "info", "exclude")
		write(t, exclude, ".adhoc/\n")
		if _, _, err := AddWorktree(tctx(t), Layout{}, repo, "x", ""); err != nil {
			t.Fatal(err)
		}
		if data, _ := os.ReadFile(exclude); string(data) != ".adhoc/\n" {
			t.Errorf("exclude rewritten: %q", data)
		}
	})
	t.Run("missing info dir", func(t *testing.T) {
		repo := newRepo(t)
		if err := os.RemoveAll(filepath.Join(repo, ".git", "info")); err != nil {
			t.Fatal(err)
		}
		if _, _, err := AddWorktree(tctx(t), Layout{}, repo, "x", ""); err != nil {
			t.Fatal(err)
		}
		if st := mustStatus(t, repo); st.Untracked != 0 {
			t.Errorf("worktree dir shows as untracked: %+v", st)
		}
	})
}

func TestRemoveRefusesUnpushed(t *testing.T) {
	repo := newRepo(t)
	newRemote(t, repo)
	path, branch, err := AddWorktree(tctx(t), Layout{}, repo, "work", "")
	if err != nil {
		t.Fatal(err)
	}

	// A fresh worktree of a pushed main is safe to remove.
	if err := removeWT(tctx(t), path, false); err != nil {
		t.Fatalf("removing a clean pushed worktree: %v", err)
	}
	if exists(path) {
		t.Fatal("worktree still there")
	}

	path, branch, err = AddWorktree(tctx(t), Layout{}, repo, "work", "")
	if err != nil {
		t.Fatal(err)
	}
	if branch != "adhoc/work-2" { // the kept adhoc/work branch is taken
		t.Errorf("branch = %q, want adhoc/work-2", branch)
	}
	commitFile(t, path, "w1.txt", "1\n", "first change")
	commitFile(t, path, "w2.txt", "2\n", "second change")
	unpushed, err := Unpushed(tctx(t), path)
	if err != nil {
		t.Fatal(err)
	}
	if len(unpushed) != 2 || !strings.HasSuffix(unpushed[0], " second change") || !strings.HasSuffix(unpushed[1], " first change") {
		t.Fatalf("Unpushed = %q", unpushed)
	}

	err = removeWT(tctx(t), path, false)
	var ue *UnsafeRemoveError
	if !errors.Is(err, ErrUnsafeRemove) || !errors.As(err, &ue) {
		t.Fatalf("err = %v, want *UnsafeRemoveError", err)
	}
	if len(ue.Unpushed) != 2 || ue.Branch != branch || ue.Untracked != 0 {
		t.Errorf("UnsafeRemoveError = %+v", ue)
	}
	for _, want := range []string{"2 commit(s) only on branch adhoc/work-2 (kept, not lost)", unpushed[0], unpushed[1], "branch adhoc/work-2 is kept"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message lacks %q:\n%s", want, err)
		}
	}
	if !exists(path) {
		t.Fatal("refused removal deleted the worktree")
	}

	// Uncommitted changes, untracked files included, also block.
	write(t, filepath.Join(path, "scratch.txt"), "s\n")
	err = removeWT(tctx(t), path, false)
	if !errors.As(err, &ue) || ue.Untracked != 1 || !strings.Contains(err.Error(), "1 untracked") {
		t.Errorf("err = %v, want untracked refusal", err)
	}

	// Pushing makes the commits safe; the untracked file still blocks.
	if err := Push(tctx(t), path, ""); err != nil {
		t.Fatal(err)
	}
	if u, _ := Unpushed(tctx(t), path); len(u) != 0 {
		t.Errorf("Unpushed after push = %q", u)
	}
	err = removeWT(tctx(t), path, false)
	if !errors.As(err, &ue) || len(ue.Unpushed) != 0 || ue.Untracked != 1 {
		t.Errorf("err = %v, want untracked-only refusal", err)
	}
	if err := os.Remove(filepath.Join(path, "scratch.txt")); err != nil {
		t.Fatal(err)
	}
	if err := removeWT(tctx(t), path, false); err != nil {
		t.Fatalf("clean pushed worktree: %v", err)
	}
	if got := g(t, repo, "branch", "--list", branch); !strings.Contains(got, branch) {
		t.Errorf("branch %s deleted", branch)
	}

	t.Run("force", func(t *testing.T) {
		path, branch, err := AddWorktree(tctx(t), Layout{}, repo, "doomed", "")
		if err != nil {
			t.Fatal(err)
		}
		commitFile(t, path, "d.txt", "d\n", "unpushed")
		write(t, filepath.Join(path, "d.txt"), "dirty\n")
		write(t, filepath.Join(path, "u.txt"), "u\n")
		if err := removeWT(tctx(t), path, true); err != nil {
			t.Fatal(err)
		}
		if exists(path) {
			t.Error("forced removal left the directory")
		}
		if g(t, repo, "branch", "--list", branch) == "" {
			t.Errorf("branch %s deleted by forced removal", branch)
		}
	})
	t.Run("refuses non-adhoc paths", func(t *testing.T) {
		if err := removeWT(tctx(t), repo, true); err == nil || !strings.Contains(err.Error(), "main worktree") {
			t.Errorf("main worktree: err = %v", err)
		}
		other := filepath.Join(t.TempDir(), "elsewhere")
		g(t, repo, "worktree", "add", "-q", "-b", "elsewhere", other)
		if err := removeWT(tctx(t), other, true); err == nil || !strings.Contains(err.Error(), "not an adhoc worktree") {
			t.Errorf("foreign worktree: err = %v", err)
		}
		if !exists(other) {
			t.Error("foreign worktree removed")
		}
		path, _, err := AddWorktree(tctx(t), Layout{}, repo, "sub", "")
		if err != nil {
			t.Fatal(err)
		}
		subdir := filepath.Join(path, "inner")
		if err := os.Mkdir(subdir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := removeWT(tctx(t), subdir, true); err == nil || !strings.Contains(err.Error(), "not the top") {
			t.Errorf("subdirectory: err = %v", err)
		}
		if err := removeWT(tctx(t), filepath.Join(repo, "nope"), true); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("missing path: err = %v", err)
		}
	})
}
