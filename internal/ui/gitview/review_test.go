package gitview

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

// TestCommitRechecksBeforeCommitting: a change made after the
// confirmation (by the session's claude, say) is not committed unseen:
// nothing is committed, the confirmation shows the new state, and the
// next y commits what it now lists.
func TestCommitRechecksBeforeCommitting(t *testing.T) {
	repo := newRepo(t)
	write(t, filepath.Join(repo, "a.txt"), "changed\n")
	var refreshed []string
	m := open(t, Options{Dir: repo, Refresh: func(cwd, r string) { refreshed = append(refreshed, cwd+"|"+r) }})
	press(t, m, key('c'))
	typeText(t, m, "Change a")
	press(t, m, ctrl('s'))
	if m.mode != modeConfirmCommit || !strings.Contains(plain(m), "Commit all 1 changed tracked file") {
		t.Fatalf("confirm: mode %v\n%s", m.mode, plain(m))
	}
	write(t, filepath.Join(repo, "문서.txt"), "edited meanwhile\n")
	press(t, m, key('y'))
	if commits(t, repo) != 1 {
		t.Fatal("committed although the work tree changed after the confirmation")
	}
	v := plain(m)
	if m.mode != modeConfirmCommit || !strings.Contains(v, "changes moved since you confirmed") || !strings.Contains(v, "Commit all 2 changed tracked files") {
		t.Fatalf("after the change: mode %v\n%s", m.mode, v)
	}
	if len(refreshed) != 0 {
		t.Errorf("git.refresh before anything changed: %q", refreshed)
	}
	press(t, m, key('y'))
	if commits(t, repo) != 2 || g(t, repo, "show", "HEAD:문서.txt") != "edited meanwhile" {
		t.Fatalf("second y: %d commits", commits(t, repo))
	}
	if len(refreshed) != 1 || !strings.HasPrefix(refreshed[0], repo+"|") {
		t.Errorf("git.refresh after the commit = %q", refreshed)
	}
	if _, cmd := m.Update(key('q')); cmd == nil || len(refreshed) != 2 {
		t.Errorf("q: git.refresh calls %q", refreshed)
	}
}

// TestCommitStagedSetChanged: staged-only commit whose staged changes
// vanished meanwhile goes back to the editor.
func TestCommitStagedSetChanged(t *testing.T) {
	repo := newRepo(t)
	write(t, filepath.Join(repo, "a.txt"), "staged\n")
	g(t, repo, "add", "a.txt")
	m := open(t, Options{Dir: repo})
	press(t, m, key('c'))
	typeText(t, m, "Staged")
	g(t, repo, "reset", "-q")
	press(t, m, ctrl('s'))
	if m.mode != modeEdit || !strings.Contains(plain(m), "nothing is staged any more") {
		t.Fatalf("mode %v\n%s", m.mode, plain(m))
	}
}

// TestPushUsesBranchRemote: the popup pushes to the branch's own remote
// (here the only one, "company"), not origin, and names it when asking.
func TestPushUsesBranchRemote(t *testing.T) {
	repo := newRepo(t)
	bare := filepath.Join(t.TempDir(), "company.git")
	g(t, repo, "init", "-q", "--bare", bare)
	g(t, repo, "remote", "add", "company", bare)
	g(t, repo, "push", "-q", "-u", "company", "main")
	write(t, filepath.Join(repo, "a.txt"), "more\n")
	g(t, repo, "commit", "-q", "-am", "more")
	m := open(t, Options{Dir: repo})
	press(t, m, key('p'))
	v := plain(m)
	if m.mode != modeConfirmPush || !strings.Contains(v, "Push main to company?") || !strings.Contains(v, "upstream company/main · 1 ahead") {
		t.Fatalf("confirm: mode %v\n%s", m.mode, v)
	}
	press(t, m, key('y'))
	if !strings.Contains(plain(m), "✓ pushed main to company") {
		t.Fatalf("push:\n%s", plain(m))
	}

	t.Run("no remote at all", func(t *testing.T) {
		repo := newRepo(t)
		m := open(t, Options{Dir: repo})
		press(t, m, key('p'))
		if m.mode != modeBrowse || !strings.Contains(plain(m), "no remote") {
			t.Errorf("mode %v\n%s", m.mode, plain(m))
		}
	})
	t.Run("configured fallback", func(t *testing.T) {
		repo := newRepo(t)
		for _, r := range []string{"origin", "gerrit"} {
			g(t, repo, "remote", "add", r, filepath.Join(t.TempDir(), r+".git"))
		}
		m := open(t, Options{Dir: repo, RemoteFor: func(string) string { return "gerrit" }})
		press(t, m, key('p'))
		if !strings.Contains(plain(m), "Push main to gerrit?") {
			t.Errorf("confirm:\n%s", plain(m))
		}
	})
}

// TestPushConfirmWarnsBehind: a branch behind its upstream is told the
// push will be rejected.
func TestPushConfirmWarnsBehind(t *testing.T) {
	a := newRepo(t)
	bare := filepath.Join(t.TempDir(), "r.git")
	g(t, a, "init", "-q", "--bare", bare)
	g(t, a, "remote", "add", "origin", bare)
	g(t, a, "push", "-q", "-u", "origin", "main")
	b := filepath.Join(t.TempDir(), "b")
	g(t, a, "clone", "-q", bare, b)
	write(t, filepath.Join(a, "a.txt"), "from a\n")
	g(t, a, "commit", "-q", "-am", "a")
	g(t, a, "push", "-q")
	write(t, filepath.Join(b, "문서.txt"), "from b\n")
	g(t, b, "commit", "-q", "-am", "b")
	g(t, b, "fetch", "-q")
	m := open(t, Options{Dir: b})
	press(t, m, key('p'))
	if v := plain(m); !strings.Contains(v, "1 behind: the push will be rejected") {
		t.Errorf("confirm:\n%s", v)
	}
}

// TestDiffPolish: a line going past the right edge ends in "›", n/N jump
// between files, and the hints mention them.
func TestDiffPolish(t *testing.T) {
	repo := newRepo(t)
	write(t, filepath.Join(repo, "a.txt"), "one\n"+strings.Repeat("y", 300)+"\n")
	write(t, filepath.Join(repo, "문서.txt"), strings.Repeat("line\n", 60))
	m := open(t, Options{Dir: repo, Tab: TabDiff})
	v := plain(m)
	if !strings.Contains(v, "›") || !strings.Contains(v, "n/N file") || !strings.Contains(v, "←/→ pan") {
		t.Errorf("diff view:\n%s", v)
	}
	if len(m.marks) != 2 {
		t.Fatalf("marks = %v", m.marks)
	}
	press(t, m, key('n'))
	if m.off[TabDiff] != m.marks[0] {
		t.Errorf("n: off %d, want file 1 at %d", m.off[TabDiff], m.marks[0])
	}
	press(t, m, key('n'))
	if m.off[TabDiff] != m.clampOff(TabDiff, m.marks[1]) {
		t.Errorf("n: off %d, want file 2 at %d", m.off[TabDiff], m.marks[1])
	}
	press(t, m, key('N'))
	if m.off[TabDiff] != m.marks[0] {
		t.Errorf("N: off %d, want %d", m.off[TabDiff], m.marks[0])
	}
}

// TestCombinedDiffColours: a conflicted file's combined diff colours lines
// by either +/- column.
func TestCombinedDiffColours(t *testing.T) {
	st := newStyles(theme.ByName(""))
	diff := "diff --cc a.txt\nindex 1,2..0\n--- a/a.txt\n+++ b/a.txt\n@@@ -1,1 -1,1 +1,5 @@@\n" +
		"++<<<<<<< HEAD\n +mainline\n+ side\n  context\n"
	out := st.colorDiff(diff)
	if len(out) != 9 {
		t.Fatalf("lines = %d", len(out))
	}
	for _, i := range []int{5, 6, 7} {
		if out[i] != st.add.Render(clean(strings.Split(diff, "\n")[i])) {
			t.Errorf("line %d %q not coloured as an addition", i, out[i])
		}
	}
	if out[8] != st.text.Render("  context") {
		t.Errorf("context line %q", out[8])
	}
}

// TestCommitPlaceholderOneLine: the empty editor's placeholder is a single
// muted line.
func TestCommitPlaceholderOneLine(t *testing.T) {
	m := newModel(Options{Theme: theme.ByName("")})
	if strings.Contains(m.editor.Placeholder, "\n") {
		t.Errorf("placeholder %q spans lines", m.editor.Placeholder)
	}
}

// TestSuggestGetsRecentSubjects: the suggester's input starts with the
// repository's recent commit subjects (style reference), then the diff.
func TestSuggestGetsRecentSubjects(t *testing.T) {
	repo := newRepo(t)
	write(t, filepath.Join(repo, "a.txt"), "x\n")
	g(t, repo, "commit", "-q", "-am", "feat: first")
	write(t, filepath.Join(repo, "a.txt"), "y\n")
	got := make(chan string, 1)
	m := open(t, Options{Dir: repo, Suggest: func(_ context.Context, in string) (string, error) {
		got <- in
		return "fix: y", nil
	}})
	press(t, m, key('c'))
	press(t, m, ctrl('g'))
	in := <-got
	if !strings.HasPrefix(in, "Recent commit subjects (style reference only):\n- feat: first\n- init\n") || !strings.Contains(in, "Diff to describe:\n") || !strings.Contains(in, "+y") {
		t.Errorf("suggester input:\n%s", in)
	}
	if !strings.Contains(SuggestPrompt, "subjects") {
		t.Error("the prompt does not explain the subjects")
	}
}
