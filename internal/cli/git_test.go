package cli

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/ui/gitview"
)

// gitTestEnv isolates git from the user's configuration for one test.
func gitTestEnv(t *testing.T) {
	t.Helper()
	cfg := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(cfg, []byte("[user]\n\tname = Adhoc Test\n\temail = adhoc@test.invalid\n"+
		"[init]\n\tdefaultBranch = main\n[commit]\n\tgpgsign = false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", cfg)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, k := range []string{"GIT_SSH_COMMAND", "GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
}

func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "LC_ALL=C", "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// gitApp returns a test app whose fake daemon shows one session ("api",
// id aaaaaaaa-1) working in a fresh repository, and that repository.
func gitApp(t *testing.T) (*testApp, string) {
	t.Helper()
	gitTestEnv(t)
	repo := filepath.Join(t.TempDir(), "repo")
	gitT(t, filepath.Dir(repo), "init", "-q", repo)
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitT(t, repo, "add", ".")
	gitT(t, repo, "commit", "-q", "-m", "init")
	ta := newTestApp(t)
	ta.d.snap = rpc.Snapshot{
		Shown:    "aaaaaaaa-1",
		Sessions: []rpc.SessionView{{ID: "aaaaaaaa-1", Name: "api", Cwd: repo, Profile: "default", Index: 1}},
	}
	return ta, repo
}

func TestGitStatusDiffLog(t *testing.T) {
	ta, repo := gitApp(t)
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "새 파일.txt"), []byte("x\x1b]0;t\x07\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitT(t, repo, "add", "새 파일.txt")

	// No verb and no session: status of the shown session.
	if code := ta.exec("git"); code != 0 {
		t.Fatalf("git: exit %d: %s", code, ta.errb)
	}
	out := ta.out.String()
	for _, want := range []string{"session  api", "branch   main", "changes  1 staged, 1 unstaged, 0 untracked", " M a.txt", "A  새 파일.txt"} {
		if !strings.Contains(out, want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
	if code := ta.exec("git", "diff", "api"); code != 0 {
		t.Fatalf("git diff: exit %d: %s", code, ta.errb)
	}
	out = ta.out.String()
	if !strings.Contains(out, "## staged changes\ndiff --git a/새 파일.txt") || !strings.Contains(out, "## unstaged changes") ||
		!strings.Contains(out, "+two") || strings.ContainsAny(out, "\x1b\x07") {
		t.Errorf("diff:\n%q", out)
	}
	if code := ta.exec("git", "log", "-n", "1", "aaaa"); code != 0 || !strings.Contains(ta.out.String(), "init") {
		t.Errorf("git log: exit %d: %s%s", code, ta.out, ta.errb)
	}
	if code := ta.exec("git", "status", "nope"); code != 1 || !strings.Contains(ta.errb.String(), `no session "nope"`) {
		t.Errorf("unknown session: exit %d %s", code, ta.errb)
	}
	if code := ta.exec("git", "status", "a", "b"); code != 2 {
		t.Errorf("two sessions: exit %d", code)
	}
	if code := ta.exec("git", "--popup", "--plain"); code != 2 {
		t.Errorf("--popup --plain: exit %d", code)
	}
	if code := ta.exec("git", "--plain", "status"); code != 0 || !strings.Contains(ta.out.String(), "session  api") {
		t.Errorf("--plain: exit %d %s", code, ta.errb)
	}
	ta.d.snap.Shown = ""
	if code := ta.exec("git"); code != 1 || !strings.Contains(ta.errb.String(), "no session is shown") {
		t.Errorf("nothing shown: exit %d %s", code, ta.errb)
	}
	ta.d.snap.Sessions[0].Cwd = t.TempDir()
	if code := ta.exec("git", "status", "api"); code != 1 || !strings.Contains(ta.errb.String(), "is not inside a git work tree") {
		t.Errorf("not a repo: exit %d %s", code, ta.errb)
	}
}

func TestGitCommitCLIConfirms(t *testing.T) {
	ta, repo := gitApp(t)
	count := func() string { return gitT(t, repo, "rev-list", "--count", "HEAD") }
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Without a terminal it refuses unless --yes.
	if code := ta.exec("git", "commit", "-m", "msg", "--all"); code != 2 || count() != "1" {
		t.Errorf("non-interactive: exit %d, %s commits", code, count())
	}
	// Nothing staged and no --all.
	if code := ta.exec("git", "commit", "-m", "msg", "--yes"); code != 1 || !strings.Contains(ta.errb.String(), "nothing is staged") {
		t.Errorf("unstaged only: exit %d %s", code, ta.errb)
	}
	ta.interactive = true
	ta.stdin = strings.NewReader("n\n")
	if code := ta.exec("git", "commit", "-m", "Change a", "-a"); code != 1 || count() != "1" {
		t.Errorf("declined: exit %d, %s commits", code, count())
	}
	if out := ta.out.String(); !strings.Contains(out, "Commit all tracked changes (0 staged, 1 unstaged) on main") ||
		!strings.Contains(out, "│ Change a") {
		t.Errorf("question:\n%s", out)
	}
	ta.stdin = strings.NewReader("y\n")
	if code := ta.exec("git", "commit", "-m", "Change a", "-a"); code != 0 || count() != "2" {
		t.Errorf("confirmed: exit %d (%s), %s commits", code, ta.errb, count())
	}
	if !strings.Contains(ta.out.String(), "committed ") || gitT(t, repo, "log", "-1", "--format=%s") != "Change a" {
		t.Errorf("after commit: %s", ta.out)
	}
	if code := ta.exec("git", "commit", "-m", "again", "-a", "--yes"); code != 1 || !strings.Contains(ta.errb.String(), "nothing to commit") {
		t.Errorf("clean: exit %d %s", code, ta.errb)
	}
	// No -m and no terminal: a usage error, not an editor.
	if code := ta.exec("git", "commit"); code != 2 {
		t.Errorf("no message: exit %d", code)
	}
}

func TestGitPushCLI(t *testing.T) {
	ta, repo := gitApp(t)
	bare := filepath.Join(t.TempDir(), "remote.git")
	gitT(t, repo, "init", "-q", "--bare", bare)
	gitT(t, repo, "remote", "add", "origin", bare)
	if code := ta.exec("git", "push"); code != 0 || !strings.Contains(ta.out.String(), "pushed main to origin") {
		t.Fatalf("push: exit %d %s%s", code, ta.out, ta.errb)
	}
	if gitT(t, bare, "rev-parse", "main") != gitT(t, repo, "rev-parse", "HEAD") {
		t.Error("remote not updated")
	}
	if code := ta.exec("git", "push", "--remote", "nope"); code != 1 || !strings.Contains(ta.errb.String(), "nope") {
		t.Errorf("unknown remote: exit %d %s", code, ta.errb)
	}
	if code := ta.exec("git", "push", "--remote", "--force"); code != 2 {
		t.Errorf("option-like remote: exit %d", code)
	}
}

func TestGitPopupOptions(t *testing.T) {
	ta, repo := gitApp(t)
	var got []gitview.Options
	old := runGitView
	runGitView = func(o gitview.Options) error { got = append(got, o); return nil }
	t.Cleanup(func() { runGitView = old })

	for _, c := range []struct {
		args   []string
		tab    gitview.Tab
		action string
	}{
		{[]string{"git", "--popup", ""}, gitview.TabStatus, ""},
		{[]string{"git", "--popup", "diff", "api"}, gitview.TabDiff, ""},
		{[]string{"git", "--popup", "log"}, gitview.TabLog, ""},
		{[]string{"git", "--popup", "commit", "aaaaaaaa-1"}, gitview.TabStatus, gitview.ActionCommit},
		{[]string{"git", "push", "--popup", "--remote", "upstream"}, gitview.TabStatus, gitview.ActionPush},
	} {
		got = nil
		if code := ta.exec(c.args...); code != 0 || len(got) != 1 {
			t.Fatalf("%v: exit %d (%s), %d runs", c.args, code, ta.errb, len(got))
		}
		o := got[0]
		if o.Err != nil || o.Dir != repo || o.Title != "api" || o.Tab != c.tab || o.Action != c.action || o.Suggest == nil {
			t.Errorf("%v: options %+v", c.args, o)
		}
		if c.action == gitview.ActionPush && o.Remote != "upstream" {
			t.Errorf("remote = %q", o.Remote)
		}
	}
	// Inside tmux without a session argument (the M-g popup) the focused
	// session is asked for: the active grid tile's session, or "" = shown.
	oldFocused := focusedSession
	t.Cleanup(func() { focusedSession = oldFocused })
	ta.vars["TMUX"] = "/tmp/sock,1,0"
	ta.d.snap.Sessions = append(ta.d.snap.Sessions, rpc.SessionView{ID: "bbbbbbbb-2", Name: "tile", Cwd: t.TempDir(), Index: 2})
	for focused, want := range map[string]string{"bbbbbbbb-2": "tile", "": "api"} {
		focusedSession = func(string) string { return focused }
		got = nil
		if code := ta.exec("git", "--popup"); code != 0 || len(got) != 1 || got[0].Title != want {
			t.Errorf("focused %q: exit %d, %+v", focused, code, got)
		}
	}
	focusedSession = func(string) string { t.Error("asked tmux with an explicit session"); return "" }
	if code := ta.exec("git", "--popup", "api"); code != 0 {
		t.Errorf("explicit session: exit %d", code)
	}
	delete(ta.vars, "TMUX")

	// Errors are shown in the view instead of closing the popup.
	got = nil
	ta.d.snap.Shown = ""
	if code := ta.exec("git", "--popup", ""); code != 0 || len(got) != 1 || got[0].Err == nil ||
		!strings.Contains(got[0].Err.Error(), "no session is shown") {
		t.Errorf("no shown session: exit %d, %+v", code, got)
	}
	got = nil
	ta.d.fail = rpc.MethodStateGet
	if code := ta.exec("git", "--popup"); code != 0 || len(got) != 1 || got[0].Err == nil {
		t.Errorf("daemon error: exit %d, %+v", code, got)
	}
	// A view failure is the command's failure.
	runGitView = func(gitview.Options) error { return errors.New("no terminal") }
	if code := ta.exec("git", "--popup"); code != 1 {
		t.Errorf("view error: exit %d", code)
	}
}

// TestKillWorktreeCLI: kill keeps a worktree by default; --worktree remove
// removes a clean one, refuses one with work (offering the forced removal
// after typing "delete"); --worktree force needs "delete" first. The
// branch is always kept.
func TestKillWorktreeCLI(t *testing.T) {
	ta, repo := gitApp(t)
	add := func(name string) string {
		wt := filepath.Join(repo, ".adhoc", "worktrees", name)
		gitT(t, repo, "worktree", "add", "-q", "-b", "adhoc/"+name, wt)
		ta.d.snap.Sessions[0].Worktree, ta.d.snap.Sessions[0].Branch = wt, "adhoc/"+name
		ta.d.kill = rpc.KillResult{Worktree: wt, Branch: "adhoc/" + name}
		return wt
	}
	exists := func(p string) bool { _, err := os.Stat(p); return err == nil }

	wt := add("keep")
	if code := ta.exec("kill", "api", "--yes"); code != 0 || !exists(wt) || !strings.Contains(ta.out.String(), "worktree kept") {
		t.Errorf("default keep: exit %d, exists %v\n%s", code, exists(wt), ta.out)
	}

	wt = add("clean")
	if code := ta.exec("kill", "api", "--yes", "--worktree", "remove"); code != 0 || exists(wt) {
		t.Errorf("remove clean: exit %d (%s), exists %v", code, ta.errb, exists(wt))
	}
	// The worktree is gone: restoring needs it back, in this repository.
	if out := ta.out.String(); !strings.HasPrefix(out, "killed api\n") || strings.Contains(out, "restore it with") ||
		!strings.Contains(out, "the conversation is kept; restoring it needs the worktree back: git -C "+repo+" worktree add "+wt+" adhoc/clean, then: adhoc restore api\n") {
		t.Errorf("remove clean output:\n%s", out)
	}
	if gitT(t, repo, "branch", "--list", "adhoc/clean") == "" {
		t.Error("branch deleted")
	}

	wt = add("dirty")
	if err := os.WriteFile(filepath.Join(wt, "notes.md"), []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := ta.exec("kill", "api", "--yes", "--worktree", "remove"); code != 1 || !exists(wt) || !strings.Contains(ta.errb.String(), "1 untracked") {
		t.Errorf("remove dirty (no terminal): exit %d, exists %v\n%s", code, exists(wt), ta.errb)
	}
	if out := ta.out.String(); !strings.Contains(out, "restore it with: adhoc restore api\n") {
		t.Errorf("worktree kept: no restore hint:\n%s", out)
	}
	ta.interactive = true
	ta.stdin = strings.NewReader("no\n")
	if code := ta.exec("kill", "api", "--yes", "--worktree", "remove"); code != 1 || !exists(wt) {
		t.Errorf("declined force: exit %d, exists %v", code, exists(wt))
	}
	ta.stdin = strings.NewReader("delete\n")
	if code := ta.exec("kill", "api", "--yes", "--worktree", "remove"); code != 0 || exists(wt) {
		t.Errorf("typed delete: exit %d (%s), exists %v", code, ta.errb, exists(wt))
	}

	wt = add("forced")
	ta.interactive = false
	ta.d.taken()
	if code := ta.exec("kill", "api", "--worktree", "force"); code != 2 || !exists(wt) || len(ta.d.taken()) != 0 {
		t.Errorf("force without a terminal: exit %d, exists %v", code, exists(wt))
	}
	ta.interactive = true
	ta.stdin = strings.NewReader("yes\n")
	if code := ta.exec("kill", "api", "--worktree", "force"); code != 1 || !exists(wt) {
		t.Errorf("force answered yes, not delete: exit %d, exists %v", code, exists(wt))
	}
	for _, c := range ta.d.taken() {
		if strings.HasPrefix(c, rpc.MethodSessionKill) {
			t.Errorf("killed without the typed confirmation: %s", c)
		}
	}
	ta.stdin = strings.NewReader("delete\n")
	if code := ta.exec("kill", "api", "--worktree", "force"); code != 0 || exists(wt) {
		t.Errorf("force: exit %d (%s), exists %v", code, ta.errb, exists(wt))
	}
	wt = add("scripted")
	ta.interactive = false
	if code := ta.exec("kill", "api", "--worktree", "force", "--confirm", "delete"); code != 0 || exists(wt) {
		t.Errorf("force --confirm delete: exit %d (%s), exists %v", code, ta.errb, exists(wt))
	}
}

// TestGitVerbSessionAmbiguous: a lone verb that is also a session name is
// refused instead of acting on the shown session.
func TestGitVerbSessionAmbiguous(t *testing.T) {
	ta, _ := gitApp(t)
	ta.d.snap.Sessions = append(ta.d.snap.Sessions, rpc.SessionView{ID: "bbbbbbbb-2", Name: "push", Cwd: t.TempDir(), Index: 2})
	if code := ta.exec("git", "push", "--plain"); code != 2 || !strings.Contains(ta.errb.String(), "both a verb and a session name") {
		t.Errorf("exit %d %s", code, ta.errb)
	}
	if code := ta.exec("git", "status", "push", "--plain"); code != 1 || !strings.Contains(ta.errb.String(), "not inside a git work tree") {
		t.Errorf("explicit verb: exit %d %s", code, ta.errb)
	}
}
