//go:build e2e

package e2e

// v0.10.5 session removal and restore (plan Task 5): a killed session
// comes back with its conversation (claude --resume, no prompt), also
// after a daemon restart; restore refuses what it cannot bring back; `adhoc
// kill --exited` removes only ended sessions and keeps worktrees; the
// palette finds Kill session by "삭제" and opens the restore picker.

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// absent reports whether session id is gone from the snapshot.
func absent(id string) func(rpc.Snapshot) bool {
	return func(s rpc.Snapshot) bool { _, ok := Session(s, id); return !ok }
}

// checkResumed checks that session id's latest start resumed its own
// conversation with no prompt (-n name last) and that no resume prompt
// reached it.
func checkResumed(t *testing.T, h *Harness, id, name string, starts int) {
	t.Helper()
	h.WaitFor("a new start of "+name, 10*time.Second, func() bool { return len(h.StartsFor(id)) == starts })
	argv := h.StartsFor(id)[starts-1].Argv
	if !resumedWith(argv, id) || lastArg(argv) != name {
		t.Errorf("restore argv %q, want --resume %s -n %s and no prompt", argv, id, name)
	}
	h.WaitSession(id, 15*time.Second, func(v rpc.SessionView) bool { return v.State == "idle" && !v.Dead })
	if slices.ContainsFunc(h.Events(id), func(e Event) bool {
		return e.Kind == "UserPromptSubmit" && strings.Contains(e.Detail, "시스템 재시작")
	}) {
		t.Error("the restored session got the resume prompt")
	}
}

func TestKillRestoreResumes(t *testing.T) {
	h := New(t)
	a := h.NewSession("a")
	waitHooked(h, a)
	prompt(h, a)
	b := h.NewSession("b")
	waitHooked(h, b)

	if out := h.MustCLI("kill", "a", "--yes"); !strings.Contains(out, "adhoc restore a") {
		t.Errorf("kill output %q lacks the restore hint", out)
	}
	h.WaitState(absent(a), 10*time.Second)
	list := h.MustCLI("restore")
	if !strings.Contains(list, "KILLED") || !strings.Contains(list, " a ") || !strings.Contains(list, a[:8]) {
		t.Errorf("adhoc restore list:\n%s", list)
	}
	if out := h.MustCLI("restore", "a"); out != "restored a (claude --resume "+a[:8]+")" {
		t.Errorf("adhoc restore a: %q", out)
	}
	h.WaitState(shownIs(a), 10*time.Second)
	checkResumed(t, h, a, "a", 2)
	if list := h.MustCLI("restore"); strings.Contains(list, a[:8]) {
		t.Errorf("restored session still listed:\n%s", list)
	}
}

func TestRestoreAfterDaemonRestart(t *testing.T) {
	h := New(t)
	b := h.NewSession("b")
	waitHooked(h, b)
	prompt(h, b)
	h.MustCLI("kill", "b", "--yes")
	h.WaitState(absent(b), 10*time.Second)
	h.MustCLI("restart-daemon")
	h.WaitState(absent(b), 10*time.Second)
	h.MustCLI("restore", "b")
	h.WaitState(shownIs(b), 10*time.Second)
	checkResumed(t, h, b, "b", 2)
}

func TestRestoreRefusalsE2E(t *testing.T) {
	h := New(t)
	// Never prompted: claude kept no transcript.
	fresh := h.NewSession("fresh")
	waitHooked(h, fresh)
	h.MustCLI("kill", "fresh", "--yes")
	if _, err := h.CLI("restore", "fresh"); err == nil || !strings.Contains(err.Error(), "no transcript") {
		t.Errorf("restore of a never-prompted session: %v", err)
	}
	// Its folder removed after the kill.
	dir := filepath.Join(h.Work, "tmpdir")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	gone := newSessionIn(h, "gone", dir)
	prompt(h, gone)
	h.MustCLI("kill", "gone", "--yes")
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := h.CLI("restore", "gone"); err == nil || !strings.Contains(err.Error(), "no longer exists") {
		t.Errorf("restore without its folder: %v", err)
	}
	if list := h.MustCLI("restore"); !strings.Contains(list, "cwd missing") || !strings.Contains(list, "no transcript") {
		t.Errorf("list notes:\n%s", list)
	}
	// Its name taken meanwhile: restored as c-2.
	c := h.NewSession("c")
	waitHooked(h, c)
	prompt(h, c)
	h.MustCLI("kill", "c", "--yes")
	c2 := h.NewSession("c")
	waitHooked(h, c2)
	if out := h.MustCLI("restore", "c"); !strings.HasPrefix(out, "restored as c-2 (c is taken)") {
		t.Errorf("restore with a taken name: %q", out)
	}
	h.WaitState(shownIs(c), 10*time.Second)
	checkResumed(t, h, c, "c-2", 2)
}

func TestKillEndedKeepsSuspendedRunningAndWorktrees(t *testing.T) {
	h := New(t)
	gitIdentity(h)
	e1 := h.NewSession("e1")
	waitHooked(h, e1)
	e2 := h.NewSession("e2")
	waitHooked(h, e2)
	s := h.NewSession("s")
	waitHooked(h, s)
	repo := newGitRepo(h, "wtrepo")
	w := newSessionIn(h, "w", repo, "--worktree")
	prompt(h, w)
	wt := wtPath(h, repo, "w")
	r := h.NewSession("r") // shown
	waitHooked(h, r)

	for _, id := range []string{e1, e2, w} {
		h.SessionLine(id, "/exit")
		h.WaitSession(id, 10*time.Second, stateIs("exited"))
	}
	h.MustCLI("suspend", "s")
	h.WaitSession(s, 10*time.Second, suspendedView)
	startsS, startsR := len(h.StartsFor(s)), len(h.StartsFor(r))

	if _, err := h.CLI("kill", "--exited"); err == nil || !strings.Contains(err.Error(), "refusing without --yes (stdin is not a terminal)") {
		t.Errorf("kill --exited without --yes: %v", err)
	}
	if len(h.State().Sessions) != 5 {
		t.Fatal("the refusal removed sessions")
	}
	out := h.MustCLI("kill", "--exited", "--yes")
	for _, want := range []string{"removed e1", "removed e2", "removed w", "worktree kept: " + wt, "restore any of them with: adhoc restore <name>"} {
		if !strings.Contains(out, want) {
			t.Errorf("kill --exited output lacks %q:\n%s", want, out)
		}
	}
	st := h.WaitState(func(s rpc.Snapshot) bool { return len(s.Sessions) == 2 }, 10*time.Second)
	if v, ok := Session(st, s); !ok || !suspendedView(v) {
		t.Errorf("suspended session after kill --exited: %+v, %v", v, ok)
	}
	if v, ok := Session(st, r); !ok || v.State != "idle" {
		t.Errorf("running session after kill --exited: %+v, %v", v, ok)
	}
	if len(h.StartsFor(s)) != startsS || len(h.StartsFor(r)) != startsR {
		t.Error("kill --exited started a kept session")
	}
	if !exists(wt) || !strings.Contains(gitH(h, repo, "worktree", "list"), wt) {
		t.Errorf("worktree %s removed", wt)
	}
	// Nothing ended any more.
	if out := h.MustCLI("kill", "--exited", "--yes"); out != "no ended sessions" {
		t.Errorf("second kill --exited: %q", out)
	}
	// The worktree session comes back in its worktree.
	h.MustCLI("restore", "w")
	h.WaitState(shownIs(w), 10*time.Second)
	checkResumed(t, h, w, "w", 2)
	if got := h.StartsFor(w)[1].Cwd; got != wt {
		t.Errorf("restored w runs in %s, want %s", got, wt)
	}
}

// TestPaletteFindsKillAndRestore: "삭제" in the palette finds Kill
// session; "복원" opens the restore picker, whose Enter restores.
func TestPaletteFindsKillAndRestore(t *testing.T) {
	h := New(t)
	gone := h.NewSession("gone")
	waitHooked(h, gone)
	prompt(h, gone)
	h.MustCLI("kill", "gone", "--yes")
	a := h.NewSession("a")
	waitHooked(h, a)

	openPalette(h, "M-x")
	h.Type("삭제")
	h.WaitScreen("Kill session", 5*time.Second)
	h.Keys("Escape")
	waitGone(h, " commands ")

	openPalette(h, "M-x")
	h.Type("복원")
	h.WaitScreen("Restore killed session", 5*time.Second)
	h.Keys("Enter")
	h.WaitScreen("gone ·", 10*time.Second) // the picker's row
	h.Keys("Enter")
	h.WaitState(shownIs(gone), 15*time.Second)
	checkResumed(t, h, gone, "gone", 2)
}
