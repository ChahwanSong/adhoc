package placeholder

import (
	"regexp"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

var ansiRE = regexp.MustCompile(`\x1b\[[0-9;:]*[A-Za-z]`)

func TestRenderFitsAndShowsHints(t *testing.T) {
	th := theme.ByName("")
	for _, sz := range [][2]int{{166, 48}, {80, 24}, {40, 12}, {26, 15}, {10, 3}} {
		w, h := sz[0], sz[1]
		out := render(th, theme.IconSet(""), w, h, "2 sessions · 1 needs you", nil)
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
	big := ansiRE.ReplaceAllString(render(th, theme.IconSet(""), 166, 48, "", nil), "")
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

// TestSnapshotRestylesAndSummarizes: a snapshot switches the theme (ui.theme
// at runtime) and fills the session summary; a lost daemon schedules a
// redial instead of quitting.
func TestSnapshotRestylesAndSummarizes(t *testing.T) {
	var m tea.Model = model{th: theme.ByName("tokyonight"), sock: "/nonexistent/ctl.sock"}
	m, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 40})
	ch := make(chan rpc.Snapshot)
	snap := rpc.Snapshot{
		Theme:    "light",
		Sessions: []rpc.SessionView{{ID: "a"}, {ID: "b"}, {ID: "c"}},
		Counts:   map[string]int{"needs_input": 1, "working": 2},
	}
	m, cmd := m.Update(snapMsg{snap, ch})
	if cmd == nil {
		t.Error("no wait for the next snapshot")
	}
	pm := m.(model)
	if pm.th.Name != "light" {
		t.Errorf("theme = %s, want light", pm.th.Name)
	}
	if want := "3 sessions · 1 needs you · 2 working"; pm.summary != want {
		t.Errorf("summary = %q, want %q", pm.summary, want)
	}
	if out := ansiRE.ReplaceAllString(m.View().Content, ""); !strings.Contains(out, "3 sessions") {
		t.Errorf("summary not drawn:\n%s", out)
	}
	if _, cmd := m.Update(lostMsg{}); cmd == nil {
		t.Error("lost daemon: no redial scheduled")
	}
	if got := summarize(rpc.Snapshot{}); got != "no sessions yet" {
		t.Errorf("empty summary = %q", got)
	}
	if got := summarize(rpc.Snapshot{Sessions: []rpc.SessionView{{ID: "a"}}}); got != "1 session" {
		t.Errorf("single summary = %q", got)
	}
}

// TestRenderTile: a free grid tile fits any size, names itself and shows
// the grid keys when there is room; the tile model draws it.
func TestRenderTile(t *testing.T) {
	th := theme.ByName("")
	for _, ic := range []theme.Icons{theme.IconSet("unicode"), theme.IconSet("ascii")} {
		for _, sz := range [][2]int{{99, 24}, {60, 12}, {39, 11}, {20, 4}, {8, 2}, {1, 1}} {
			w, h := sz[0], sz[1]
			out := renderTile(th, ic, w, h, nil)
			lines := strings.Split(out, "\n")
			if len(lines) > h {
				t.Errorf("%dx%d: %d lines", w, h, len(lines))
			}
			for i, l := range lines {
				if lw := lipgloss.Width(l); lw > w {
					t.Errorf("%dx%d: line %d is %d wide", w, h, i, lw)
				}
			}
			txt := ansiRE.ReplaceAllString(out, "")
			if w >= 20 && !strings.Contains(txt, ic.Grid+" free tile") {
				t.Errorf("%dx%d: no title:\n%s", w, h, txt)
			}
			if w >= 39 && h >= 11 && !strings.Contains(txt, "leave the grid") {
				t.Errorf("%dx%d: no hints:\n%s", w, h, txt)
			}
			if w >= 99 && !strings.Contains(txt, "Space, then w") {
				t.Errorf("%dx%d: no subtitle:\n%s", w, h, txt)
			}
		}
	}
	var m tea.Model = model{th: th, tile: true}
	m, _ = m.Update(tea.WindowSizeMsg{Width: 60, Height: 12})
	if v := ansiRE.ReplaceAllString(m.View().Content, ""); !strings.Contains(v, "free tile") || strings.Contains(v, "M-n") {
		t.Errorf("tile view:\n%s", v)
	}
}
