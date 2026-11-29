package gitx

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStatusClean(t *testing.T) {
	repo := newRepo(t)
	st := mustStatus(t, repo)
	if st.Repo != realpath(t, repo) {
		t.Errorf("Repo = %q, want %q", st.Repo, realpath(t, repo))
	}
	if st.Branch != "main" || st.Detached || st.Upstream != "" {
		t.Errorf("branch fields = %+v", st)
	}
	if want := g(t, repo, "rev-parse", "HEAD"); st.Head != want {
		t.Errorf("Head = %q, want %q", st.Head, want)
	}
	if st.Dirty() || st.Ahead != 0 || st.Behind != 0 {
		t.Errorf("clean repo reported %+v", st)
	}

	// From a subdirectory, Repo is still the top level.
	sub := filepath.Join(repo, "sub", "dir")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := mustStatus(t, sub).Repo; got != realpath(t, repo) {
		t.Errorf("Repo from subdir = %q", got)
	}
}

func TestStatusDirty(t *testing.T) {
	repo := newRepo(t)
	write(t, filepath.Join(repo, "a.txt"), "a2\n")  // staged modification
	write(t, filepath.Join(repo, "new.txt"), "n\n") // staged addition
	g(t, repo, "add", "a.txt", "new.txt")
	write(t, filepath.Join(repo, "a.txt"), "a3\n") // and unstaged on top
	write(t, filepath.Join(repo, "b.txt"), "b2\n") // unstaged only
	write(t, filepath.Join(repo, "u1.txt"), "u\n")
	write(t, filepath.Join(repo, "dir", "u2.txt"), "u\n") // untracked dir counts once

	st := mustStatus(t, repo)
	if st.Staged != 2 || st.Unstaged != 2 || st.Untracked != 2 || st.Conflicts != 0 {
		t.Errorf("counts = staged %d unstaged %d untracked %d conflicts %d, want 2 2 2 0",
			st.Staged, st.Unstaged, st.Untracked, st.Conflicts)
	}
	if !st.Dirty() {
		t.Error("Dirty() = false")
	}

	t.Run("conflicts", func(t *testing.T) {
		repo := newRepo(t)
		g(t, repo, "checkout", "-q", "-b", "other")
		commitFile(t, repo, "a.txt", "other\n", "other")
		g(t, repo, "checkout", "-q", "main")
		commitFile(t, repo, "a.txt", "mine\n", "mine")
		ctx := tctx(t)
		_, _ = run(ctx, repo, opts{}, "merge", "--no-edit", "other") // conflicts: exits 1
		st := mustStatus(t, repo)
		if st.Conflicts != 1 || st.Staged != 0 || st.Unstaged != 0 {
			t.Errorf("conflict counts = %+v, want 1 conflict only", st)
		}
	})
}

func TestStatusAheadBehind(t *testing.T) {
	a := newRepo(t)
	bare := newRemote(t, a)
	b := filepath.Join(t.TempDir(), "b")
	g(t, a, "clone", "-q", bare, b)

	commitFile(t, a, "from-a.txt", "a\n", "from a")
	g(t, a, "push", "-q")
	commitFile(t, b, "from-b1.txt", "b\n", "from b 1")
	commitFile(t, b, "from-b2.txt", "b\n", "from b 2")
	g(t, b, "fetch", "-q")

	st := mustStatus(t, b)
	if st.Upstream != "origin/main" || st.Ahead != 2 || st.Behind != 1 {
		t.Errorf("upstream %q ahead %d behind %d, want origin/main 2 1", st.Upstream, st.Ahead, st.Behind)
	}
	if st.Dirty() {
		t.Errorf("unexpected dirty %+v", st)
	}
	if st := mustStatus(t, a); st.Ahead != 0 || st.Behind != 0 || st.Upstream != "origin/main" {
		t.Errorf("pushed repo: %+v", st)
	}
}

// TestStatusNoUpstreamAndGone: a branch without an upstream counts its
// commits on no remote branch (Unpublished; 0 in a local-only repository),
// and an upstream whose remote branch is gone is flagged.
func TestStatusNoUpstreamAndGone(t *testing.T) {
	repo := newRepo(t)
	if st := mustStatus(t, repo); st.Unpublished != 0 || st.Gone {
		t.Errorf("local-only repo: %+v", st)
	}
	newRemote(t, repo)
	g(t, repo, "switch", "-q", "-c", "feat")
	commitFile(t, repo, "f.txt", "f\n", "feat work")
	st := mustStatus(t, repo)
	if st.Upstream != "" || st.Ahead != 0 || st.Unpublished != 1 || st.Gone {
		t.Errorf("no upstream: %+v, want Unpublished 1", st)
	}
	g(t, repo, "push", "-q", "-u", "origin", "feat")
	if st := mustStatus(t, repo); st.Unpublished != 0 || st.Upstream != "origin/feat" || st.Gone {
		t.Errorf("pushed: %+v", st)
	}
	g(t, repo, "push", "-q", "origin", "--delete", "feat")
	st = mustStatus(t, repo)
	if !st.Gone || st.Upstream != "origin/feat" || st.Ahead != 0 {
		t.Errorf("upstream deleted: %+v, want Gone", st)
	}
}

func TestStatusEdgeCases(t *testing.T) {
	t.Run("not a repo", func(t *testing.T) {
		dir := t.TempDir()
		if _, err := GetStatus(tctx(t), dir); !errors.Is(err, ErrNotRepo) {
			t.Errorf("GetStatus err = %v, want ErrNotRepo", err)
		}
		if _, err := Root(tctx(t), dir); !errors.Is(err, ErrNotRepo) {
			t.Errorf("Root err = %v, want ErrNotRepo", err)
		}
	})
	t.Run("missing dir", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "gone")
		if _, err := GetStatus(tctx(t), dir); !errors.Is(err, ErrNotRepo) {
			t.Errorf("err = %v, want ErrNotRepo", err)
		}
	})
	t.Run("bare repo", func(t *testing.T) {
		bare := filepath.Join(t.TempDir(), "x.git")
		g(t, t.TempDir(), "init", "-q", "--bare", bare)
		if _, err := GetStatus(tctx(t), bare); !errors.Is(err, ErrNotRepo) {
			t.Errorf("err = %v, want ErrNotRepo", err)
		}
	})
	t.Run("inside .git", func(t *testing.T) {
		repo := newRepo(t)
		if _, err := GetStatus(tctx(t), filepath.Join(repo, ".git")); !errors.Is(err, ErrNotRepo) {
			t.Errorf("err = %v, want ErrNotRepo", err)
		}
	})
	t.Run("detached", func(t *testing.T) {
		repo := newRepo(t)
		g(t, repo, "checkout", "-q", "--detach")
		st := mustStatus(t, repo)
		if !st.Detached || st.Branch != "" || st.Head != g(t, repo, "rev-parse", "HEAD") {
			t.Errorf("detached status = %+v", st)
		}
	})
	t.Run("empty repo", func(t *testing.T) {
		repo := t.TempDir()
		g(t, repo, "init", "-q")
		write(t, filepath.Join(repo, "x"), "x\n")
		st := mustStatus(t, repo)
		if st.Branch != "main" || st.Head != "" || st.Detached || st.Untracked != 1 {
			t.Errorf("empty repo status = %+v", st)
		}
		if out, err := Log(tctx(t), repo, 10); err != nil || out != "" {
			t.Errorf("Log = %q, %v; want empty", out, err)
		}
		if u, err := Unpushed(tctx(t), repo); err != nil || len(u) != 0 {
			t.Errorf("Unpushed = %v, %v; want none", u, err)
		}
	})
	t.Run("submodule", func(t *testing.T) {
		lib := newRepo(t)
		super := newRepo(t)
		g(t, super, "submodule", "add", "-q", lib, "lib")
		g(t, super, "commit", "-q", "-m", "add lib")
		if st := mustStatus(t, super); st.Dirty() {
			t.Fatalf("super after commit: %+v", st)
		}
		sub := filepath.Join(super, "lib")
		st := mustStatus(t, sub)
		if st.Repo != realpath(t, sub) || st.Branch != "main" {
			t.Errorf("inside submodule: %+v", st)
		}
		write(t, filepath.Join(sub, "a.txt"), "changed\n")
		if st := mustStatus(t, sub); st.Unstaged != 1 {
			t.Errorf("submodule unstaged = %d, want 1", st.Unstaged)
		}
		if st := mustStatus(t, super); st.Unstaged != 1 || st.Untracked != 0 {
			t.Errorf("super with dirty submodule: %+v, want 1 unstaged", st)
		}
	})
	t.Run("deadline", func(t *testing.T) {
		repo := newRepo(t)
		c, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
		defer cancel()
		<-c.Done()
		start := time.Now()
		_, err := GetStatus(c, repo)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err = %v, want DeadlineExceeded", err)
		}
		if d := time.Since(start); d > time.Second {
			t.Errorf("expired GetStatus took %v", d)
		}
	})
	t.Run("GIT_DIR in environment is ignored", func(t *testing.T) {
		repo := newRepo(t)
		other := newRepo(t)
		t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
		t.Setenv("GIT_WORK_TREE", other)
		write(t, filepath.Join(repo, "dirty.txt"), "x\n")
		st := mustStatus(t, repo)
		if st.Repo != realpath(t, repo) || st.Untracked != 1 {
			t.Errorf("status followed GIT_DIR: %+v", st)
		}
	})
}

func TestStatusQuotePath(t *testing.T) {
	repo := newRepo(t)
	commitFile(t, repo, "한글 파일.txt", "하나\n", "한글 커밋")
	write(t, filepath.Join(repo, "한글 파일.txt"), "둘\n")
	write(t, filepath.Join(repo, "공백 있는 dir", "새 파일.txt"), "x\n")
	g(t, repo, "mv", "a.txt", "이름 바꿈.txt")

	st := mustStatus(t, repo)
	if st.Staged != 1 || st.Unstaged != 1 || st.Untracked != 1 {
		t.Errorf("counts = staged %d unstaged %d untracked %d, want 1 1 1", st.Staged, st.Unstaged, st.Untracked)
	}

	diff, err := Diff(tctx(t), repo, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(diff, "a/한글 파일.txt b/한글 파일.txt") || strings.Contains(diff, `\355`) {
		t.Errorf("unstaged diff does not show the raw name:\n%s", diff)
	}
	staged, err := Diff(tctx(t), repo, true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(staged, "rename to 이름 바꿈.txt") {
		t.Errorf("staged diff lacks the rename:\n%s", staged)
	}
	if strings.Contains(staged, "한글 파일") {
		t.Errorf("staged diff contains the unstaged change:\n%s", staged)
	}
	log, err := Log(tctx(t), repo, 5)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log, "한글 커밋") || !strings.Contains(log, "HEAD -> main") {
		t.Errorf("log:\n%s", log)
	}
}

func TestParseStatus(t *testing.T) {
	out := strings.Join([]string{
		"# branch.oid 0123456789abcdef0123456789abcdef01234567",
		"# branch.head feature",
		"# branch.upstream origin/feature",
		"# branch.ab +3 -4",
		"1 M. N... 100644 100644 100644 aaaa bbbb staged.txt",
		"1 .M N... 100644 100644 100644 aaaa bbbb unstaged with space.txt",
		"1 MM N... 100644 100644 100644 aaaa bbbb both.txt",
		"2 R. N... 100644 100644 100644 aaaa bbbb R100 new name.txt",
		"? looks like an entry.txt", // rename source field, must be skipped
		"u UU N... 100644 100644 100644 100644 aaaa bbbb cccc conflict.txt",
		"? untracked.txt",
		"",
	}, "\x00")
	st, err := parseStatus(out)
	if err != nil {
		t.Fatal(err)
	}
	want := Status{
		Branch: "feature", Upstream: "origin/feature", Ahead: 3, Behind: 4,
		Staged: 3, Unstaged: 2, Untracked: 1, Conflicts: 1,
		Head: "0123456789abcdef0123456789abcdef01234567",
	}
	if st != want {
		t.Errorf("parseStatus = %+v\nwant %+v", st, want)
	}
	if _, err := parseStatus("# branch.ab +x -1\x00"); err == nil {
		t.Error("malformed branch.ab accepted")
	}
}
