package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/gitx"
	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// worktreeApp is gitApp with session "api" running in a fresh adhoc
// worktree <repo>/.adhoc/worktrees/<name>, which session.kill returns.
func worktreeApp(t *testing.T, name string) (*testApp, string, string) {
	t.Helper()
	ta, repo := gitApp(t)
	wt := filepath.Join(repo, ".adhoc", "worktrees", name)
	gitT(t, repo, "worktree", "add", "-q", "-b", "adhoc/"+name, wt)
	ta.d.snap.Sessions[0].Worktree, ta.d.snap.Sessions[0].Branch, ta.d.snap.Sessions[0].Cwd = wt, "adhoc/"+name, wt
	ta.d.kill = rpc.KillResult{Worktree: wt, Branch: "adhoc/" + name}
	return ta, repo, wt
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// TestKillForceNeedsDelete: --worktree force deletes only after "delete"
// was typed, even when the CLI did not recognize the reference itself (a
// padded name): it then asks after the kill, and a plain "y" keeps it.
func TestKillForceNeedsDelete(t *testing.T) {
	ta, _, wt := worktreeApp(t, "pad")
	if err := os.WriteFile(filepath.Join(wt, "precious.md"), []byte("uncommitted work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ta.interactive = true
	// The CLI's own lookup misses (the snapshot no longer shows the name
	// the daemon still resolves).
	ta.d.snap.Sessions[0].Name = "other"
	ta.stdin = strings.NewReader("y\nn\n")
	code := ta.exec("kill", "api ", "--worktree", "force")
	if code != 1 || !exists(filepath.Join(wt, "precious.md")) {
		t.Fatalf("force after a plain y: exit %d, precious exists %v\n%s%s", code, exists(filepath.Join(wt, "precious.md")), ta.out, ta.errb)
	}
	if !strings.Contains(ta.out.String(), "Type delete to confirm") || !strings.Contains(ta.out.String(), "adhoc worktree remove") {
		t.Errorf("output:\n%s", ta.out)
	}
	ta.stdin = strings.NewReader("delete\n")
	if code := ta.exec("kill", "api ", "--yes", "--worktree", "force"); code != 0 || exists(wt) {
		t.Fatalf("force with --yes after delete: exit %d (%s), exists %v", code, ta.errb, exists(wt))
	}
}

// TestKillKeepsSharedWorktree: a worktree another session works in is
// kept: the CLI refuses before killing when it sees that session, and
// keeps it when only the daemon reports it.
func TestKillKeepsSharedWorktree(t *testing.T) {
	ta, _, wt := worktreeApp(t, "owner")
	ta.d.snap.Sessions = append(ta.d.snap.Sessions, rpc.SessionView{ID: "bbbbbbbb-2", Name: "guest", Cwd: filepath.Join(wt, "sub")})
	ta.d.taken()
	code := ta.exec("kill", "api", "--yes", "--worktree", "remove")
	if code != 1 || !exists(wt) || !strings.Contains(ta.errb.String(), "also used by session guest") {
		t.Fatalf("shared: exit %d, exists %v\n%s", code, exists(wt), ta.errb)
	}
	for _, c := range ta.d.taken() {
		if strings.HasPrefix(c, rpc.MethodSessionKill) {
			t.Errorf("killed although the worktree stays: %s", c)
		}
	}
	// The snapshot does not show the guest, the daemon does.
	ta.d.snap.Sessions = ta.d.snap.Sessions[:1]
	ta.d.kill.Others = []string{"guest"}
	code = ta.exec("kill", "api", "--worktree", "force", "--confirm", "delete")
	if code != 1 || !exists(wt) || !strings.Contains(ta.errb.String(), "still used by session guest") ||
		!strings.Contains(ta.errb.String(), "adhoc worktree remove "+wt) {
		t.Fatalf("daemon-reported guest: exit %d, exists %v\n%s", code, exists(wt), ta.errb)
	}
}

// TestKillMessages: keep names the adhoc command (not git worktree
// remove, which deletes ignored files unchecked); a refusal names the
// exact command that forces it.
func TestKillMessages(t *testing.T) {
	ta, _, wt := worktreeApp(t, "msg")
	if code := ta.exec("kill", "api", "--yes"); code != 0 || strings.Contains(ta.out.String(), "git worktree remove") ||
		!strings.Contains(ta.out.String(), "adhoc worktree remove "+wt) {
		t.Errorf("keep: exit %d\n%s", code, ta.out)
	}
	if err := os.WriteFile(filepath.Join(wt, "notes.md"), []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code := ta.exec("kill", "api", "--yes", "--worktree", "remove")
	e := ta.errb.String()
	if code != 1 || !exists(wt) || !strings.Contains(e, "untracked: notes.md") ||
		!strings.Contains(e, "adhoc worktree remove --force "+wt) || strings.Contains(e, "remove with force") ||
		!strings.Contains(e, "branch adhoc/msg is kept") {
		t.Errorf("refusal: exit %d\n%s", code, e)
	}
}

// TestWorktreeRemoveCommand: `adhoc worktree remove` removes a kept
// worktree with the same checks, and keeps one a session works in.
func TestWorktreeRemoveCommand(t *testing.T) {
	ta, repo, wt := worktreeApp(t, "kept")
	if code := ta.exec("worktree", "remove", wt); code != 1 || !exists(wt) || !strings.Contains(ta.errb.String(), "used by session api") {
		t.Fatalf("in use: exit %d, exists %v\n%s", code, exists(wt), ta.errb)
	}
	ta.d.snap.Sessions = nil // the session was killed
	if err := os.WriteFile(filepath.Join(wt, ".env"), []byte("KEY=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte(".env\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Ignored in the worktree too (info/exclude is shared).
	gitDir := gitT(t, repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
	f, err := os.OpenFile(filepath.Join(gitDir, "info", "exclude"), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(".env\n")
	f.Close()
	if code := ta.exec("worktree", "remove", wt); code != 1 || !exists(filepath.Join(wt, ".env")) || !strings.Contains(ta.errb.String(), ".env") {
		t.Fatalf("ignored .env: exit %d\n%s", code, ta.errb)
	}
	if code := ta.exec("worktree", "remove", "--force", wt); code != 2 || !exists(wt) {
		t.Fatalf("--force without a terminal: exit %d", code)
	}
	if code := ta.exec("worktree", "remove", "--confirm", "delete", wt); code != 2 {
		t.Fatalf("--confirm without --force: exit %d", code)
	}
	if code := ta.exec("worktree", "remove", "--force", "--confirm", "delete", wt); code != 0 || exists(wt) {
		t.Fatalf("forced: exit %d (%s), exists %v", code, ta.errb, exists(wt))
	}
	if !strings.Contains(ta.out.String(), "worktree removed") || gitT(t, repo, "branch", "--list", "adhoc/kept") == "" {
		t.Errorf("forced: %s", ta.out)
	}
	// Gone already: the registration is cleaned up.
	wt2 := filepath.Join(repo, ".adhoc", "worktrees", "gone")
	gitT(t, repo, "worktree", "add", "-q", "-b", "adhoc/gone", wt2)
	if err := os.RemoveAll(wt2); err != nil {
		t.Fatal(err)
	}
	if code := ta.exec("worktree", "remove", wt2); code != 0 || !strings.Contains(ta.out.String(), "already gone") ||
		strings.Contains(gitT(t, repo, "worktree", "list"), "gone") {
		t.Errorf("gone: exit %d\n%s%s", code, ta.out, ta.errb)
	}
	// Removed before, or never a worktree, next to a worktree folder that
	// still exists: nothing was cleaned up, so no "already gone" (field
	// demo git N1).
	for _, p := range []string{wt2, filepath.Join(repo, ".adhoc", "worktrees", "no-such-wt")} {
		if code := ta.exec("worktree", "remove", p); code != 1 || strings.Contains(ta.out.String(), "already gone") ||
			!strings.Contains(ta.errb.String(), "no worktree at "+p+", nothing removed") {
			t.Errorf("unregistered %s: exit %d\n%s%s", p, code, ta.out, ta.errb)
		}
	}
	// Never there (its folder gone too): nothing is "kept" (field demo
	// git I8).
	never := filepath.Join(t.TempDir(), "gone-key", "wt")
	if code := ta.exec("worktree", "remove", never); code != 1 || !strings.Contains(ta.errb.String(), "no worktree at") ||
		strings.Contains(ta.errb.String(), "worktree kept") {
		t.Errorf("missing path: exit %d\n%s%s", code, ta.out, ta.errb)
	}
}

// TestWorktreeRemoveBusyKeepsForce: a forced removal refused because a
// process works in the worktree suggests the forced command again, not
// the plain one its untracked files would refuse (field demo git I2).
func TestWorktreeRemoveBusyKeepsForce(t *testing.T) {
	ta, _, wt := worktreeApp(t, "busy")
	ta.d.snap.Sessions = nil
	defer func(w time.Duration) { gitx.IdleWait = w }(gitx.IdleWait)
	gitx.IdleWait = 200 * time.Millisecond
	if err := os.WriteFile(filepath.Join(wt, "scratch.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sleep", "30")
	cmd.Dir = wt
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	code := ta.exec("worktree", "remove", "--force", "--confirm", "delete", wt)
	if code != 1 || !exists(wt) || !strings.Contains(ta.errb.String(), "still in use by sleep") ||
		!strings.Contains(ta.errb.String(), "stop them, then: adhoc worktree remove --force ") {
		t.Errorf("busy forced removal: exit %d, exists %v\n%s", code, exists(wt), ta.errb)
	}
}

// TestNewWorktreeOldDaemon: a daemon that ignores Worktree (before v0.6)
// gets its session stopped and the user is told.
func TestNewWorktreeOldDaemon(t *testing.T) {
	ta, repo := gitApp(t)
	ta.d.taken()
	code := ta.exec("new", "--name", "x", "--cwd", repo, "--worktree")
	if code != 1 || !strings.Contains(ta.errb.String(), "cannot create worktree sessions") {
		t.Fatalf("exit %d\n%s", code, ta.errb)
	}
	calls := ta.d.taken()
	if len(calls) == 0 || !strings.HasPrefix(calls[len(calls)-1], rpc.MethodSessionKill+` {"id":"0123456789abcdef"`) {
		t.Errorf("calls %q", calls)
	}
}

// TestMainCheckoutDir: M-n next to a worktree session opens in the
// repository's own checkout, at the same subdirectory when it exists.
func TestMainCheckoutDir(t *testing.T) {
	repo := t.TempDir()
	for _, d := range []string{"pkg", ".adhoc/worktrees/w/pkg", ".adhoc/worktrees/w/new"} {
		if err := os.MkdirAll(filepath.Join(repo, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	wt := filepath.Join(repo, ".adhoc", "worktrees", "w")
	for _, c := range []struct{ cwd, want string }{
		{filepath.Join(wt, "pkg"), filepath.Join(repo, "pkg")},
		{filepath.Join(wt, "new"), repo},
		{wt, repo},
	} {
		if got := mainCheckoutDir(rpc.SessionView{Cwd: c.cwd, Worktree: wt}); got != c.want {
			t.Errorf("cwd %s: %s, want %s", c.cwd, got, c.want)
		}
	}
	if got := mainCheckoutDir(rpc.SessionView{Cwd: "/x/y"}); got != "/x/y" {
		t.Errorf("ordinary session: %s", got)
	}
}
