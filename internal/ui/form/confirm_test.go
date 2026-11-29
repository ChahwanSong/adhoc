package form

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// A long confirmation (a guard reason) is wrapped to the popup, never cut.
func TestConfirmWrapsLongTitle(t *testing.T) {
	reason := "adhoc guard: remote command on gpu1, gpu2, gpu3, node01, node02 +43 more matches dangerous pattern " +
		"\"rm -rf\": `rm -rf /scratch/old-checkpoints`."
	m := &confirmModel{st: newStyles(popupTheme), title: reason + "\nRun anyway?"}
	m.Update(tea.WindowSizeMsg{Width: 70, Height: 20})
	text := ansiRE.ReplaceAllString(m.View().Content, "")
	for _, l := range strings.Split(text, "\n") {
		if w := lipgloss.Width(l); w > 70 {
			t.Errorf("line %q is %d cells wide", l, w)
		}
	}
	// Compare without spaces: the wrap may break at a space or a hyphen.
	flat := strings.Join(strings.Fields(text), "")
	for _, want := range []string{`"rm-rf"`, "rm-rf/scratch/old-checkpoints", "Runanyway?", "+43more"} {
		if !strings.Contains(flat, want) {
			t.Errorf("view lacks %q:\n%s", want, text)
		}
	}
}
