package form

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
)

// TestFitSummary: a profile summary too wide for the popup abbreviates its
// words instead of losing its end, the orchestration on/off (field demo
// core I5 / git I9: "… no MCP · orchestrati").
func TestFitSummary(t *testing.T) {
	full := "model haiku · permissions default · no MCP · orchestration off"
	if got := fitSummary(full, 80); got != full {
		t.Errorf("fits: %q", got)
	}
	got := fitSummary(full, 56)
	if lipgloss.Width(got) > 56 || !strings.HasSuffix(got, "off") || !strings.Contains(got, "no MCP") {
		t.Errorf("fitSummary(56) = %q (%d cells)", got, lipgloss.Width(got))
	}
}

// TestMiddleCellsKeepsThreeComponents: a long worktree target keeps its
// last three components when they fit, so the default layout
// (…/worktrees/<key>/<slug>) and the repo layout (…/.adhoc/worktrees/
// <slug>) look different (field demo git I3).
func TestMiddleCellsKeepsThreeComponents(t *testing.T) {
	def := "~/workspace/.adhoc-smoke/field/git/home/data/worktrees/proj-e68968b1/wt-count"
	if got := middleCells(def, 60); !strings.HasSuffix(got, "/worktrees/proj-e68968b1/wt-count") || lipgloss.Width(got) > 60 {
		t.Errorf("default layout = %q", got)
	}
	repo := "~/workspace/.adhoc-smoke/field/git/proj2/.adhoc/worktrees/legacy"
	if got := middleCells(repo, 40); !strings.HasSuffix(got, "/.adhoc/worktrees/legacy") || lipgloss.Width(got) > 40 {
		t.Errorf("repo layout = %q", got)
	}
}
