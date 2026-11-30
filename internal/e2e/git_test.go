//go:build e2e

package e2e

// v0.6 scenarios (plan Task 4): git badges from the poller and the
// PostToolUse hook, the git popup (M-g and the sidebar's g), worktree
// sessions and their safe cleanup, against a real daemon, tmux and
// fakeclaude. Every repository is a temp one under the harness; nothing
// is pushed anywhere.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/gitx"
	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// wtPath is where adhoc puts repo's worktree slug under the default
// [worktree] root (v0.10): <ADHOC_HOME>/data/worktrees/<repo>-<hash>/<slug>.
// Call it once the root exists (after the first worktree session), as the
// daemon resolves symlinks in it.
func wtPath(h *Harness, repo, slug string) string {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	p, err := gitx.Layout{Root: filepath.Join(h.AdhocHome, "data", "worktrees")}.Target(ctx, repo, slug)
	if err != nil {
		h.t.Fatal(err)
	}
	return p
}

// gitIdentity gives the harness HOME a git identity, so commits made by
// adhoc (the popup) and by the tests work without the user's config.
func gitIdentity(h *Harness) {
	h.t.Helper()
	h.writeFile(filepath.Join(h.Home, ".gitconfig"),
		"[user]\n\tname = Adhoc E2E\n\temail = e2e@adhoc.invalid\n[init]\n\tdefaultBranch = main\n[commit]\n\tgpgsign = false\n")
}

// gitH runs git in dir with the harness HOME (its identity) and a timeout,
// returning trimmed output.
func gitH(h *Harness, dir string, args ...string) string {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "HOME="+h.Home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+filepath.Join(h.Home, ".gitconfig"),
		"LC_ALL=C", "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		h.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// newGitRepo creates <work>/<name> with one commit and returns it.
func newGitRepo(h *Harness, name string) string {
	h.t.Helper()
	repo := filepath.Join(h.Work, name)
	if err := os.MkdirAll(repo, 0o755); err != nil {
		h.t.Fatal(err)
	}
	gitH(h, repo, "init", "-q")
	h.writeFile(filepath.Join(repo, "main.go"), "package main\n")
	gitH(h, repo, "add", ".")
	gitH(h, repo, "commit", "-q", "-m", "init")
	return repo
}

// newSessionIn creates a session in dir (extra flags appended) and waits
// until it is shown and hooked.
func newSessionIn(h *Harness, name, dir string, extra ...string) string {
	h.t.Helper()
	id := h.MustCLI(append([]string{"new", "--name", name, "--cwd", dir}, extra...)...)
	h.WaitState(shownIs(id), 15*time.Second)
	waitHooked(h, id)
	return id
}

func gitIs(pred func(*rpc.GitView) bool) func(rpc.SessionView) bool {
	return func(v rpc.SessionView) bool { return v.Git != nil && pred(v.Git) }
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// TestGitBadgeUpdatesAfterEdit: a file edit followed by PostToolUse(Edit)
// turns the badge dirty within about 2 s (debounce 1 s), far ahead of the
// 5 s schedule; the badge and the border label show the branch.
func TestGitBadgeUpdatesAfterEdit(t *testing.T) {
	h := New(t)
	gitIdentity(h)
	repo := newGitRepo(h, "badge")
	id := newSessionIn(h, "badge", repo)
	h.WaitSession(id, 10*time.Second, gitIs(func(g *rpc.GitView) bool { return g.Branch == "main" && !g.Dirty }))
	h.WaitScreen("badge · ⎇ main", 10*time.Second)

	h.writeFile(filepath.Join(repo, "main.go"), "package main\n\nfunc main() {}\n")
	start := time.Now()
	h.SessionLine(id, "/fake tool Edit 0.1")
	h.WaitSession(id, 4*time.Second, gitIs(func(g *rpc.GitView) bool { return g.Dirty }))
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("dirty after %v, want about 2 s", d)
	}
	h.WaitSidebar("the dirty badge", 5*time.Second, func(s string) bool { return strings.Contains(s, "⎇ main*") })
}

// TestGitPopupOpens: M-g opens the git view of the shown session, the
// sidebar's g that of the selected one; q closes both. A commit made from
// the popup of a session that is not shown updates its badge at once
// (git.refresh), not on the 30 s schedule.
func TestGitPopupOpens(t *testing.T) {
	h := New(t)
	gitIdentity(h)
	repo := newGitRepo(h, "pop")
	a := newSessionIn(h, "popa", repo)
	h.WaitSession(a, 10*time.Second, gitIs(func(g *rpc.GitView) bool { return g.Branch == "main" }))

	h.Keys("M-g")
	h.WaitScreen("Git · popa", 10*time.Second)
	h.WaitScreen("1 Status", 5*time.Second)
	h.Type("q")
	waitGone(h, "Git · popa")

	// A second session takes the slot: popa is polled every 30 s now.
	b := newSessionIn(h, "popb", h.Work)
	h.WaitState(shownIs(b), 5*time.Second)
	h.writeFile(filepath.Join(repo, "main.go"), "package main // changed\n")
	h.SessionLine(a, "/fake tool Edit 0.1")
	h.WaitSession(a, 5*time.Second, gitIs(func(g *rpc.GitView) bool { return g.Dirty }))

	focusSidebar(h, "M-s", "popa", "popb")
	h.Keys("Home")
	waitSelected(h, "popa", "popa", "popb")
	h.Type("g")
	h.WaitScreen("Git · popa", 10*time.Second)
	h.WaitScreen("M  main.go", 5*time.Second)
	h.Type("c")
	h.WaitScreen("ctrl+s commit", 5*time.Second)
	h.Type("Change main")
	h.Keys("C-s")
	h.WaitScreen("Commit all 1 changed tracked file", 10*time.Second)
	start := time.Now()
	h.Type("y")
	h.WaitScreen("committed: Change main", 15*time.Second)
	h.WaitSession(a, 5*time.Second, gitIs(func(g *rpc.GitView) bool { return !g.Dirty }))
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("badge clean %v after the commit, want at once (git.refresh)", d)
	}
	if got := gitH(h, repo, "log", "-1", "--format=%s"); got != "Change main" {
		t.Errorf("last commit %q", got)
	}
	h.Type("q")
	waitGone(h, "Git · popa")
}

// TestWorktreeSession: `adhoc new --worktree` runs the session in
// <ADHOC_HOME>/data/worktrees/<repo>-<hash>/<slug> (the v0.10 default
// [worktree] root) on adhoc/<slug>; the base checkout is untouched (no
// .adhoc in it, so `git clean -ffdx` there cannot reach the worktree)
// and the badge shows the worktree's branch.
func TestWorktreeSession(t *testing.T) {
	h := New(t)
	gitIdentity(h)
	repo := newGitRepo(h, "wtrepo")
	id := newSessionIn(h, "wt one", repo, "--worktree")
	wt := wtPath(h, repo, "wt-one")
	if !exists(wt) {
		t.Fatalf("worktree %s missing", wt)
	}
	if exists(filepath.Join(repo, ".adhoc")) {
		t.Error(".adhoc created inside the repository")
	}
	h.writeFile(filepath.Join(wt, "draft.txt"), "uncommitted\n")
	gitH(h, repo, "clean", "-ffdx")
	if !exists(filepath.Join(wt, "draft.txt")) {
		t.Fatal("git clean -ffdx in the base checkout deleted the worktree's work")
	}
	if err := os.Remove(filepath.Join(wt, "draft.txt")); err != nil {
		t.Fatal(err)
	}
	if got := gitH(h, wt, "branch", "--show-current"); got != "adhoc/wt-one" {
		t.Errorf("worktree branch %q", got)
	}
	if got := gitH(h, repo, "branch", "--show-current"); got != "main" {
		t.Errorf("base checkout moved to %q", got)
	}
	if st := gitH(h, repo, "status", "--porcelain"); st != "" {
		t.Errorf("base checkout dirty: %q", st)
	}
	v := h.WaitSession(id, 10*time.Second, gitIs(func(g *rpc.GitView) bool { return g.Branch == "adhoc/wt-one" }))
	if v.Worktree != wt || v.Branch != "adhoc/wt-one" || v.Cwd != wt {
		t.Errorf("session view: worktree %q branch %q cwd %q", v.Worktree, v.Branch, v.Cwd)
	}
	starts := h.StartsFor(id)
	if len(starts) == 0 || starts[0].Cwd != wt {
		t.Errorf("claude started in %+v, want %s", starts, wt)
	}
	h.WaitScreen("wt one · ⎇ adhoc/wt-one", 10*time.Second)

	// A second session whose name has the same slug (names themselves are
	// unique) gets its own worktree.
	id2 := newSessionIn(h, "wt-one", repo, "--worktree")
	v2 := h.WaitSession(id2, 10*time.Second, func(v rpc.SessionView) bool { return v.Worktree != "" })
	if v2.Worktree != wt+"-2" || v2.Branch != "adhoc/wt-one-2" {
		t.Errorf("second worktree %q on %q", v2.Worktree, v2.Branch)
	}
}

// TestWorktreeSessionRepoLayout: with [worktree] root = "repo" the v0.6
// layout <repo>/.adhoc/worktrees/<slug> is kept, and such a worktree is
// still removed by the kill flow.
func TestWorktreeSessionRepoLayout(t *testing.T) {
	h := New(t, WithConfig("[worktree]\nroot = \"repo\"\n"))
	gitIdentity(h)
	repo := newGitRepo(h, "inrepo")
	id := newSessionIn(h, "legacy", repo, "--worktree")
	real, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(real, ".adhoc", "worktrees", "legacy")
	v := h.WaitSession(id, 10*time.Second, func(v rpc.SessionView) bool { return v.Worktree != "" })
	if v.Worktree != wt || !exists(wt) {
		t.Fatalf("worktree %q, want %s", v.Worktree, wt)
	}
	if exists(filepath.Join(h.AdhocHome, "data", "worktrees")) {
		t.Error("the default root was used with root = \"repo\"")
	}
	if st := gitH(h, repo, "status", "--porcelain"); st != "" {
		t.Errorf("base checkout dirty (info/exclude?): %q", st)
	}
	h.MustCLI("kill", id, "--yes", "--worktree", "remove")
	if exists(wt) {
		t.Error("legacy worktree not removed")
	}
}

// TestKillWorktreeSessionSafety: removing a worktree with work in it is
// refused with the reason (the session is stopped, the worktree kept);
// the kill popup then deletes it only after "delete" is typed; a clean
// worktree goes without asking. Branches are always kept.
func TestKillWorktreeSessionSafety(t *testing.T) {
	h := New(t)
	gitIdentity(h)
	repo := newGitRepo(h, "safety")

	// CLI: a clean worktree is removed, a dirty one refused.
	clean := newSessionIn(h, "clean", repo, "--worktree")
	cleanWT := wtPath(h, repo, "clean")
	h.MustCLI("kill", clean, "--yes", "--worktree", "remove")
	if exists(cleanWT) {
		t.Error("clean worktree not removed")
	}
	if gitH(h, repo, "branch", "--list", "adhoc/clean") == "" {
		t.Error("branch adhoc/clean deleted")
	}

	dirty := newSessionIn(h, "dirty", repo, "--worktree")
	dirtyWT := wtPath(h, repo, "dirty")
	h.writeFile(filepath.Join(dirtyWT, "notes.md"), "keep me\n")
	_, err := h.CLI("kill", dirty, "--yes", "--worktree", "remove")
	if err == nil || !strings.Contains(err.Error(), "1 untracked") || !strings.Contains(err.Error(), "worktree kept") {
		t.Errorf("dirty removal: %v", err)
	}
	if !exists(filepath.Join(dirtyWT, "notes.md")) {
		t.Fatal("refused removal lost the untracked file")
	}
	h.WaitState(func(s rpc.Snapshot) bool { _, ok := Session(s, dirty); return !ok }, 5*time.Second)

	// The sidebar's kill popup: r refuses with the report, "delete" forces.
	ui := newSessionIn(h, "ui", repo, "--worktree")
	uiWT := wtPath(h, repo, "ui")
	gitH(h, uiWT, "commit", "-q", "--allow-empty", "-m", "worktree work")
	focusSidebar(h, "M-s", "ui")
	waitSelected(h, "ui", "ui")
	h.Type("x")
	h.WaitScreen("stop it, keep the worktree", 10*time.Second)
	h.Type("r")
	h.WaitScreen("Type delete to delete it anyway", 15*time.Second)
	h.WaitScreen("worktree work", 5*time.Second)
	if !exists(uiWT) {
		t.Fatal("worktree removed despite the refusal")
	}
	h.WaitState(func(s rpc.Snapshot) bool { _, ok := Session(s, ui); return !ok }, 5*time.Second)
	h.Type("delete")
	h.Keys("Enter")
	h.WaitScreen("worktree removed", 15*time.Second)
	h.Type("q")
	waitGone(h, "worktree removed")
	if exists(uiWT) {
		t.Error("worktree still there after typing delete")
	}
	if gitH(h, repo, "branch", "--list", "adhoc/ui") == "" {
		t.Error("branch adhoc/ui deleted")
	}
	if !strings.Contains(gitH(h, repo, "log", "--format=%s", "adhoc/ui"), "worktree work") {
		t.Error("the worktree's commit is gone")
	}
}

// TestKillSharedWorktreeKept: a session opened inside another session's
// worktree keeps that worktree alive: killing the owner with --worktree
// remove refuses before killing, a kept worktree names the adhoc command
// that removes it later, and that command waits until the guest is gone.
func TestKillSharedWorktreeKept(t *testing.T) {
	h := New(t)
	gitIdentity(h)
	repo := newGitRepo(h, "shared")
	owner := newSessionIn(h, "owner", repo, "--worktree")
	wt := wtPath(h, repo, "owner")
	guest := newSessionIn(h, "guest", wt)
	_, err := h.CLI("kill", owner, "--yes", "--worktree", "remove")
	if err == nil || !strings.Contains(err.Error(), "also used by session guest") || !exists(wt) {
		t.Fatalf("kill owner: %v, worktree exists %v", err, exists(wt))
	}
	// The owner was not killed: keep its worktree this time.
	out := h.MustCLI("kill", owner, "--yes")
	if !strings.Contains(out, "adhoc worktree remove "+wt) {
		t.Errorf("keep output: %q", out)
	}
	if _, err := h.CLI("worktree", "remove", wt); err == nil || !strings.Contains(err.Error(), "used by session guest") || !exists(wt) {
		t.Fatalf("worktree remove under the guest: %v", err)
	}
	h.MustCLI("kill", guest, "--yes")
	h.WaitState(func(s rpc.Snapshot) bool { _, ok := Session(s, guest); return !ok }, 5*time.Second)
	if out := h.MustCLI("worktree", "remove", wt); !strings.Contains(out, "worktree removed") || exists(wt) {
		t.Errorf("worktree remove: %q, exists %v", out, exists(wt))
	}
}

// TestKillWaitsForWriters: a process the session started that outlives
// claude's SIGHUP (a background task) and still writes into the worktree
// is waited for; its late write is then seen by the safety check, so the
// worktree is kept with it.
func TestKillWaitsForWriters(t *testing.T) {
	root := t.TempDir()
	wrapper := filepath.Join(root, "claude-wrapper")
	script := "#!/bin/sh\n" +
		"( trap '' HUP; sleep 3; echo 'final output' > \"$PWD/result.txt\" ) </dev/null >/dev/null 2>&1 &\n" +
		"exec " + FakeBin() + " \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	h := New(t, WithClaude(wrapper))
	gitIdentity(h)
	repo := newGitRepo(h, "writing")
	id := newSessionIn(h, "writer", repo, "--worktree")
	wt := wtPath(h, repo, "writer")
	start := time.Now()
	_, err := h.CLI("kill", id, "--yes", "--worktree", "remove")
	if err == nil || !strings.Contains(err.Error(), "untracked: result.txt") {
		t.Fatalf("kill after %v: %v", time.Since(start), err)
	}
	if b, rerr := os.ReadFile(filepath.Join(wt, "result.txt")); rerr != nil || !strings.Contains(string(b), "final output") {
		t.Fatalf("the late write is lost: %v", rerr)
	}
}
