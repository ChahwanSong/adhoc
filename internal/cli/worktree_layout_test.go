package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/gitx"
	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// TestMainCheckoutDirExternal: M-n next to a session in a worktree under
// the v0.10 root opens in the repository's own checkout, found with git
// (the path no longer names the repository).
func TestMainCheckoutDirExternal(t *testing.T) {
	_, repo := gitApp(t)
	if err := os.MkdirAll(filepath.Join(repo, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "pkg", "x.go"), []byte("package x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitT(t, repo, "add", ".")
	gitT(t, repo, "commit", "-q", "-m", "pkg")
	l := gitx.Layout{Root: filepath.Join(t.TempDir(), "worktrees")}
	wt, _, err := gitx.AddWorktree(context.Background(), l, repo, "w", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(wt, "new"), 0o755); err != nil {
		t.Fatal(err)
	}
	real, _ := filepath.EvalSymlinks(repo)
	for _, c := range []struct{ cwd, want string }{
		{filepath.Join(wt, "pkg"), filepath.Join(real, "pkg")},
		{filepath.Join(wt, "new"), real},
		{wt, real},
	} {
		if got := mainCheckoutDir(rpc.SessionView{Cwd: c.cwd, Worktree: wt}); got != c.want {
			t.Errorf("cwd %s: %s, want %s", c.cwd, got, c.want)
		}
	}
	// A Worktree field naming the main checkout itself changes nothing.
	if got := mainCheckoutDir(rpc.SessionView{Cwd: filepath.Join(repo, "pkg"), Worktree: repo}); got != filepath.Join(repo, "pkg") {
		t.Errorf("main checkout as worktree: %s", got)
	}
	// Deleted: git cannot answer and the path names no repository.
	if err := os.RemoveAll(wt); err != nil {
		t.Fatal(err)
	}
	if got := mainCheckoutDir(rpc.SessionView{Cwd: filepath.Join(wt, "pkg"), Worktree: wt}); got != filepath.Join(wt, "pkg") {
		t.Errorf("deleted external worktree: %s", got)
	}
}

// TestMainCheckoutDirLegacy: a real <repo>/.adhoc/worktrees worktree
// (before v0.10) still leads back to its repository through git.
func TestMainCheckoutDirLegacy(t *testing.T) {
	_, repo := gitApp(t)
	wt, _, err := gitx.AddWorktree(context.Background(), gitx.Layout{}, repo, "w", "")
	if err != nil {
		t.Fatal(err)
	}
	real, _ := filepath.EvalSymlinks(repo)
	if got := mainCheckoutDir(rpc.SessionView{Cwd: wt, Worktree: wt}); got != real {
		t.Errorf("legacy worktree: %s, want %s", got, real)
	}
}

// TestNewFormDefaultsWorktree: the new-session form gets the layout the
// daemon uses: the default root under the data directory, a configured
// root, or none ("repo").
func TestNewFormDefaultsWorktree(t *testing.T) {
	_, repo := gitApp(t)
	p, err := paths.Resolve(func(k string) string {
		return map[string]string{"HOME": t.TempDir(), "ADHOC_HOME": t.TempDir()}[k]
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	d := newFormDefaults(p, cfg, repo)
	if d.WorktreeRoot != p.WorktreesDir || d.WorktreeDir == nil {
		t.Fatalf("default: root %q", d.WorktreeRoot)
	}
	dir, err := d.WorktreeDir(repo)
	key, _ := gitx.RepoKey(context.Background(), repo)
	if err != nil || dir != filepath.Join(p.WorktreesDir, key) {
		t.Errorf("WorktreeDir = %q, %v", dir, err)
	}
	if _, err := os.Stat(p.WorktreesDir); err == nil {
		t.Error("asking where worktrees go created the root")
	}
	cfg.Worktree.Root = config.WorktreeRootRepo
	d = newFormDefaults(p, cfg, repo)
	dir, err = d.WorktreeDir(repo)
	if d.WorktreeRoot != "" || err != nil || !strings.HasSuffix(dir, filepath.Join(".adhoc", "worktrees")) {
		t.Errorf("repo layout: root %q, dir %q, %v", d.WorktreeRoot, dir, err)
	}
}

// TestWorktreeRemoveCLIExternal: `adhoc worktree remove` removes a
// worktree under the root (and its emptied repo directory) and refuses a
// foreign one.
func TestWorktreeRemoveCLIExternal(t *testing.T) {
	ta, repo := gitApp(t)
	l := gitx.Layout{Root: filepath.Join(t.TempDir(), "worktrees")}
	wt, _, err := gitx.AddWorktree(context.Background(), l, repo, "ext", "")
	if err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(t.TempDir(), "foreign")
	gitT(t, repo, "worktree", "add", "-q", "-b", "foreign", foreign)
	if code := ta.exec("worktree", "remove", foreign); code == 0 || !exists(foreign) {
		t.Errorf("foreign worktree: exit %d", code)
	}
	if code := ta.exec("worktree", "remove", wt); code != 0 || exists(wt) || exists(filepath.Dir(wt)) {
		t.Fatalf("exit %d (%s); worktree left %v, repo dir left %v", code, ta.errb, exists(wt), exists(filepath.Dir(wt)))
	}
	if gitT(t, repo, "branch", "--list", "adhoc/ext") == "" {
		t.Error("branch deleted")
	}
}
