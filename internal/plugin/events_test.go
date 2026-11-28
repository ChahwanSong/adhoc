package plugin

import (
	"slices"
	"testing"
)

func TestEventsList(t *testing.T) {
	if len(Events) != 14 {
		t.Fatalf("len(Events) = %d, want 14", len(Events))
	}
	seen := map[string]bool{}
	for _, ev := range Events {
		if seen[ev] {
			t.Errorf("duplicate event %q", ev)
		}
		seen[ev] = true
	}
	for _, banned := range []string{"MessageDisplay", "WorktreeCreate", "WorktreeRemove"} {
		if slices.Contains(Events, banned) {
			t.Errorf("Events registers forbidden %q", banned)
		}
	}
	var sync []string
	for _, ev := range Events {
		if Sync(ev) {
			sync = append(sync, ev)
		}
	}
	if !slices.Equal(sync, []string{"SessionStart", "UserPromptSubmit"}) {
		t.Errorf("sync events = %v, want [SessionStart UserPromptSubmit]", sync)
	}
}
