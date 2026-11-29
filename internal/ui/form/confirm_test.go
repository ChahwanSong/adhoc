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

// TestConfirmDetailsStyle: RunConfirm draws every paragraph (a guard's
// findings, the "Run anyway?" question) in the warning style; only the
// details of RunConfirmDetails (the kill dialogs) are muted.
func TestConfirmDetailsStyle(t *testing.T) {
	st := newStyles(popupTheme)
	const w = 60
	render := func(style lipgloss.Style, paras ...string) []string {
		var out []string
		for _, p := range paras {
			out = append(out, strings.Split(style.Width(w).Render(p), "\n")...)
		}
		return out
	}
	guard := &confirmModel{st: st, title: "adhoc guard: dangerous\nAll findings:\n- rm -rf\nRun anyway?"}
	guard.Update(tea.WindowSizeMsg{Width: w + 2, Height: 20})
	want := render(st.warning, "adhoc guard: dangerous", "All findings:", "- rm -rf", "Run anyway?")
	if got := guard.titleLines(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("RunConfirm lines =\n%q\nwant all in the warning style\n%q", got, want)
	}
	kill := &confirmModel{st: st, title: "Kill api?", details: "aaaaaaaa · ~/src/api\nThe conversation is kept."}
	kill.Update(tea.WindowSizeMsg{Width: w + 2, Height: 20})
	want = append(render(st.warning, "Kill api?"), render(st.muted, "aaaaaaaa · ~/src/api", "The conversation is kept.")...)
	if got := kill.titleLines(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("RunConfirmDetails lines =\n%q\nwant question warning, details muted\n%q", got, want)
	}
	if st.warning.Render("x") == st.muted.Render("x") {
		t.Fatal("warning and muted styles render alike; the test proves nothing")
	}
}
