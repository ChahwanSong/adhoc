package daemon

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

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
	if l := gitOut(t, repo, "worktree", "list"); strings.Contains(l, ".adhoc") {
		t.Errorf("worktrees left by failed requests:\n%s", l)
	}
	e.d.mu.Lock()
	e.d.claudeBin = bin
	e.d.mu.Unlock()

	var res rpc.NewResult
	e.mustCall(rpc.MethodSessionNew, rpc.NewParams{Name: "한글 작업", Cwd: repo, Worktree: true}, &res)
	if res.Worktree != filepath.Join(repo, ".adhoc", "worktrees", "proj") || res.Branch != "adhoc/proj" {
		t.Errorf("Hangul name: %+v", res)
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
