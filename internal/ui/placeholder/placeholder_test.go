package placeholder

import (
	"regexp"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

var ansiRE = regexp.MustCompile(`\x1b\[[0-9;:]*[A-Za-z]`)

func TestRenderFitsAndShowsHints(t *testing.T) {
	th := theme.ByName("")
	for _, sz := range [][2]int{{166, 48}, {80, 24}, {40, 12}, {26, 15}, {10, 3}} {
		w, h := sz[0], sz[1]
		out := render(th, w, h)
		lines := strings.Split(out, "\n")
		if len(lines) > h {
			t.Errorf("%dx%d: %d lines", w, h, len(lines))
		}
		for i, l := range lines {
			if lw := lipgloss.Width(l); lw > w {
				t.Errorf("%dx%d: line %d is %d wide", w, h, i, lw)
			}
		}
		if w >= 40 && !strings.Contains(ansiRE.ReplaceAllString(out, ""), "M-n") {
			t.Errorf("%dx%d: no M-n hint:\n%s", w, h, out)
		}
	}
	big := ansiRE.ReplaceAllString(render(th, 166, 48), "")
	if !strings.Contains(big, `\__,_|`) {
		t.Errorf("big logo missing:\n%s", big)
	}
}

func TestModelIgnoresKeysAndTracksSize(t *testing.T) {
	var m tea.Model = model{th: theme.ByName("")}
	for _, k := range []tea.KeyPressMsg{{Code: 'q', Text: "q"}, {Code: 'c', Mod: tea.ModCtrl}, {Code: tea.KeyEscape}} {
		var cmd tea.Cmd
		m, cmd = m.Update(k)
		if cmd != nil {
			t.Errorf("key %v produced a command", k)
		}
	}
	m, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	if v := m.View().Content; !strings.Contains(ansiRE.ReplaceAllString(v, ""), "M-q") {
		t.Errorf("view after resize lacks hints:\n%s", v)
	}
}
