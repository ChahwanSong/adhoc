package sidebar

import (
	"slices"
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

// TestGitBadgeUnpublishedAndGone: a branch without an upstream shows its
// commits on no remote in the needs-input colour; a gone upstream says so.
func TestGitBadgeUnpublishedAndGone(t *testing.T) {
	th, ic := theme.ByName("tokyonight"), theme.IconSet("unicode")
	p := painter{th: th, ic: ic, w: 34}
	segs := p.gitBadge(&rpc.GitView{Branch: "adhoc/x", Unpublished: 3}, 40)
	if segsText(segs) != "⎇ adhoc/x ↑3" || len(segs) != 2 || segs[1].fg != th.NeedsInput {
		t.Errorf("unpublished: %q %+v", segsText(segs), segs)
	}
	segs = p.gitBadge(&rpc.GitView{Branch: "feat", Gone: true}, 40)
	if segsText(segs) != "⎇ feat gone" || segs[1].fg != th.Muted {
		t.Errorf("gone: %q", segsText(segs))
	}
	// Ahead/behind of a real upstream win over both.
	if got := segsText(p.gitBadge(&rpc.GitView{Branch: "m", Ahead: 1, Unpublished: 5, Gone: true}, 40)); got != "⎇ m ↑1" {
		t.Errorf("ahead: %q", got)
	}
}

// TestKillPopupWorktree: x on a worktree session opens the kill form; an
// ordinary session keeps the yes/no confirmation.
func TestKillPopupWorktree(t *testing.T) {
	plain := popupKill(rpc.SessionView{ID: "id1", Name: "a"})
	if len(plain.steps) != 2 || plain.steps[0][1] != "confirm" {
		t.Errorf("ordinary kill steps %q", plain.steps)
	}
	wt := popupKill(rpc.SessionView{ID: "id2", Name: "b", Worktree: "/r/.adhoc/worktrees/b"})
	if len(wt.steps) != 1 || !slices.Equal(wt.steps[0], []string{"form", "kill", "id2"}) || wt.height < 15 {
		t.Errorf("worktree kill popup %+v", wt)
	}
	if !strings.Contains(wt.title, "kill") {
		t.Errorf("title %q", wt.title)
	}
}
