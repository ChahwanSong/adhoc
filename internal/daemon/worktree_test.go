package daemon

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/gitx"
	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// TestWorktreeSessionExternalLayout: session.new with Worktree follows
// [worktree] root (d.layout): a configured root, "repo" (the v0.6
// layout), and a daemon.reload that changes it for the next session.
func TestWorktreeSessionExternalLayout(t *testing.T) {
	gitEnv(t)
	e := newEnv(t)
	repo := newGitRepo(t, e, "proj")
	custom := filepath.Join(e.root, "trees")
	e.cfg.Worktree.Root = custom
	e.startDaemon()
	var a rpc.NewResult
	e.mustCall(rpc.MethodSessionNew, rpc.NewParams{Name: "a", Cwd: repo, Worktree: true}, &a)
	key, err := gitx.RepoKey(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	if a.Worktree != filepath.Join(custom, key, "a") {
		t.Errorf("configured root: worktree %s, want %s", a.Worktree, filepath.Join(custom, key, "a"))
	}
	if _, err := os.Stat(filepath.Join(custom, key, gitx.RepoMarker)); err != nil {
		t.Errorf("marker: %v", err)
	}

	// daemon.reload picks up root = "repo" for the next session.
	if err := os.WriteFile(e.p.ConfigFile, []byte("[worktree]\nroot = \"repo\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.mustCall(rpc.MethodDaemonReload, nil, nil)
	var b rpc.NewResult
	e.mustCall(rpc.MethodSessionNew, rpc.NewParams{Name: "b", Cwd: repo, Worktree: true}, &b)
	real, _ := filepath.EvalSymlinks(repo)
	if b.Worktree != filepath.Join(real, ".adhoc", "worktrees", "b") {
		t.Errorf("repo layout: worktree %s", b.Worktree)
	}
	if ex, _ := os.ReadFile(filepath.Join(repo, ".git", "info", "exclude")); !strings.Contains(string(ex), "/.adhoc/") {
		t.Errorf("repo layout without the exclude entry:\n%s", ex)
	}
	e.d.mu.Lock()
	l := e.d.layout()
	e.d.mu.Unlock()
	if !l.InRepo() {
		t.Errorf("layout after reload = %+v", l)
	}
}

// TestLegacyWorktreeSessionStillWorks: a worktree session made in the
// in-repository layout (before v0.10) keeps working after the daemon
// restarts with the default root: it is shown, killed with its worktree
// returned, and the worktree is removed; a new worktree session next to
// it goes under the root.
func TestLegacyWorktreeSessionStillWorks(t *testing.T) {
	gitEnv(t)
	e := newEnv(t)
	repo := newGitRepo(t, e, "proj")
	e.cfg.Worktree.Root = config.WorktreeRootRepo
	e.startDaemon()
	var old rpc.NewResult
	e.mustCall(rpc.MethodSessionNew, rpc.NewParams{Name: "old", Cwd: repo, Worktree: true}, &old)
	if !strings.Contains(old.Worktree, filepath.Join(".adhoc", "worktrees", "old")) {
		t.Fatalf("legacy worktree at %s", old.Worktree)
	}
	e.waitReady(old.ID)
	e.stopDaemon()

	e.cfg = config.Default()
	e.startDaemon()
	e.waitReady(old.ID)
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: old.ID}, nil)
	e.waitState("legacy session shown", 5*time.Second, func(s rpc.Snapshot) bool {
		v, ok := view(s, old.ID)
		return ok && s.Shown == old.ID && v.Worktree == old.Worktree
	})
	var fresh rpc.NewResult
	e.mustCall(rpc.MethodSessionNew, rpc.NewParams{Name: "fresh", Cwd: repo, Worktree: true}, &fresh)
	if !strings.HasPrefix(fresh.Worktree, e.p.WorktreesDir+string(filepath.Separator)) {
		t.Errorf("new worktree at %s, want under %s", fresh.Worktree, e.p.WorktreesDir)
	}

	var kr rpc.KillResult
	e.mustCall(rpc.MethodSessionKill, rpc.IDParams{ID: old.ID}, &kr)
	if kr.Worktree != old.Worktree || kr.Branch != "adhoc/old" {
		t.Fatalf("KillResult = %+v", kr)
	}
	ctx, cancel := context.WithTimeout(context.Background(), gitx.LongTimeout)
	defer cancel()
	if _, err := gitx.RemoveWorktree(ctx, kr.Worktree, false); err != nil {
		t.Fatalf("remove the legacy worktree: %v", err)
	}
	if _, err := os.Stat(old.Worktree); err == nil {
		t.Error("legacy worktree still there")
	}
	if l := gitOut(t, repo, "worktree", "list"); strings.Contains(l, ".adhoc") || !strings.Contains(l, "fresh") {
		t.Errorf("worktree list after removal:\n%s", l)
	}
}

// gitOut runs git in dir and returns its trimmed output.
func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// newGitRepo makes a repository with one commit under e.root.
func newGitRepo(t *testing.T, e *testEnv, name string) string {
	t.Helper()
	repo := filepath.Join(e.root, name)
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "commit", "-q", "-m", "init")
	return repo
}

// TestWorktreeKillReportsOthers: session.kill names the other sessions
// working inside the worktree (one opened there with M-n), so clients keep
// it; sessions elsewhere are not named.
func TestWorktreeKillReportsOthers(t *testing.T) {
	gitEnv(t)
	e := newEnv(t)
	repo := newGitRepo(t, e, "repo")
	e.startDaemon()
	var owner rpc.NewResult
	e.mustCall(rpc.MethodSessionNew, rpc.NewParams{Name: "owner", Cwd: repo, Worktree: true}, &owner)
	e.waitReady(owner.ID)
	var guest, plain rpc.NewResult
	e.mustCall(rpc.MethodSessionNew, rpc.NewParams{Name: "guest", Cwd: owner.Worktree}, &guest)
	e.mustCall(rpc.MethodSessionNew, rpc.NewParams{Name: "plain", Cwd: repo}, &plain)
	var kr rpc.KillResult
	e.mustCall(rpc.MethodSessionKill, rpc.IDParams{ID: owner.ID}, &kr)
	if kr.Worktree != owner.Worktree || !slices.Equal(kr.Others, []string{"guest"}) {
		t.Fatalf("KillResult = %+v", kr)
	}
}

// TestWorktreeNewFailureLeavesNothing: a session.new that cannot start
// (claude missing) creates no worktree or branch; the trust of the source
// repository carries over to the worktree; a name without ASCII letters
// gets the directory's name as its slug.
func TestWorktreeNewFailureLeavesNothing(t *testing.T) {
	gitEnv(t)
	e := newEnv(t)
	repo := newGitRepo(t, e, "proj")
	claudeJSON := `{"projects":{"` + repo + `":{"hasTrustDialogAccepted":true}}}`
	if err := os.MkdirAll(filepath.Dir(e.p.ClaudeJSON), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.p.ClaudeJSON, []byte(claudeJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	e.startDaemon()
	bin := e.d.claudeBin
	e.d.mu.Lock()
	e.d.claudeBin = filepath.Join(e.root, "no-such-claude")
	e.d.mu.Unlock()
	for i := 0; i < 2; i++ {
		if err := e.call(rpc.MethodSessionNew, rpc.NewParams{Name: "x", Cwd: repo, Worktree: true}, nil); err == nil {
			t.Fatal("session.new without claude succeeded")
		}
	}
	if b := gitOut(t, repo, "branch", "--list", "adhoc/*"); b != "" {
		t.Errorf("branches left by failed requests: %q", b)
	}
	if l := gitOut(t, repo, "worktree", "list"); strings.Count(l, "\n") != 0 {
		t.Errorf("worktrees left by failed requests:\n%s", l)
	}
	if ents, _ := os.ReadDir(e.p.WorktreesDir); len(ents) != 0 {
		t.Errorf("worktree directories left by failed requests: %v", ents)
	}
	e.d.mu.Lock()
	e.d.claudeBin = bin
	e.d.mu.Unlock()

	var res rpc.NewResult
	e.mustCall(rpc.MethodSessionNew, rpc.NewParams{Name: "한글 작업", Cwd: repo, Worktree: true}, &res)
	if want, _ := (gitx.Layout{Root: e.p.WorktreesDir}).Target(context.Background(), repo, "proj"); res.Worktree != want || res.Branch != "adhoc/proj" {
		t.Errorf("Hangul name: %+v, want %s", res, want)
	}
	e.d.mu.Lock()
	var trusted bool
	for _, s := range e.d.sessions {
		if s.rec.ID == res.ID {
			trusted = s.trust
		}
	}
	e.d.mu.Unlock()
	if !trusted {
		t.Error("the worktree of a trusted repository is not trusted")
	}
	if _, err := e.d.st.GetKV(context.Background(), kvTrustPrefix+res.ID); err != nil {
		t.Errorf("trust flag not recorded: %v", err)
	}
}
