package palette

import (
	"strings"
	"testing"
)

// TestKillWorktreeSessionUsesForm: killing a worktree session from the
// palette opens the kill form (keep / remove / delete) instead of the
// plain yes/no confirmation.
func TestKillWorktreeSessionUsesForm(t *testing.T) {
	snap := sampleSnapshot()
	snap.Sessions[0].Worktree = "/home/u/src/api/.adhoc/worktrees/x"
	snap.Sessions[0].Branch = "adhoc/x"
	rec := &recorder{}
	it := find(t, Items(snap, rec.env()), KindAction, "Kill session")
	if !strings.Contains(it.Subtitle, "worktree") {
		t.Errorf("subtitle %q", it.Subtitle)
	}
	if err := it.Run(); err != nil {
		t.Fatal(err)
	}
	if len(rec.calls) != 1 || rec.calls[0] != "exec false form kill aaaaaaaa-1" {
		t.Errorf("calls = %q", rec.calls)
	}
}
