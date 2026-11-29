package placeholder

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

// TestHintsFollowKeys: the cheat sheet names the keys in effect (the
// snapshot's Keys, from [keys]) and leaves out unbound actions; the tile
// does the same.
func TestHintsFollowKeys(t *testing.T) {
	m := newModel("", false, nil)
	var tm tea.Model = m
	tm, _ = tm.Update(tea.WindowSizeMsg{Width: 100, Height: 40})
	keys := map[string]string{"new": "M-n", "palette": "M-l", "next": "M-j", "prev": "M-k", "help": "M-/"}
	tm, _ = tm.Update(snapMsg{rpc.Snapshot{Keys: keys}, make(chan rpc.Snapshot)})
	out := ansiRE.ReplaceAllString(tm.View().Content, "")
	if !strings.Contains(out, "M-l") || strings.Contains(out, "M-x") || strings.Contains(out, "M-u") {
		t.Errorf("cheat sheet with palette = M-l, attention unbound:\n%s", out)
	}
	tile := ansiRE.ReplaceAllString(renderTile(theme.ByName(""), theme.IconSet(""), 60, 12, keys), "")
	if strings.Contains(tile, "leave the grid") || !strings.Contains(tile, "M-l") {
		t.Errorf("tile with grid unbound:\n%s", tile)
	}
}

// TestNarrowPlaceholderDropsInsteadOfClipping: in a slot too narrow for
// the cheat sheet (a 60-column terminal leaves ~25) the sheet and the
// tagline are dropped, not cut mid-word; the help key remains.
func TestNarrowPlaceholderDropsInsteadOfClipping(t *testing.T) {
	out := ansiRE.ReplaceAllString(render(theme.ByName(""), theme.IconSet(""), 25, 13, "3 sessions · 1 needs you", nil), "")
	for _, cut := range []string{"palet", "detach (sess", "side by"} {
		if strings.Contains(out, cut) {
			t.Errorf("clipped text %q in:\n%s", cut, out)
		}
	}
	if !strings.Contains(out, "adhoc") || !strings.Contains(out, "M-/ keys") {
		t.Errorf("narrow placeholder:\n%s", out)
	}
	for i, l := range strings.Split(out, "\n") {
		if w := lipgloss.Width(l); w > 25 {
			t.Errorf("line %d is %d wide", i, w)
		}
	}
}

// TestViewCachedBetweenChanges: snapshots that change nothing on screen
// reuse the rendered frame; a changed summary, size or theme renders anew.
func TestViewCachedBetweenChanges(t *testing.T) {
	var tm tea.Model = newModel("", false, nil)
	tm, _ = tm.Update(tea.WindowSizeMsg{Width: 80, Height: 30})
	snap := rpc.Snapshot{Sessions: []rpc.SessionView{{ID: "a"}}, Counts: map[string]int{"idle": 1}}
	tm, _ = tm.Update(snapMsg{snap, make(chan rpc.Snapshot)})
	first := tm.View().Content
	cache := tm.(model).cache
	cache.frame = "SENTINEL"
	snap.Seq = 7 // a new snapshot with the same summary
	tm, _ = tm.Update(snapMsg{snap, make(chan rpc.Snapshot)})
	if got := tm.View().Content; got != "SENTINEL" {
		t.Errorf("unchanged snapshot re-rendered the frame")
	}
	snap.Counts = map[string]int{"working": 1}
	tm, _ = tm.Update(snapMsg{snap, make(chan rpc.Snapshot)})
	if got := tm.View().Content; got == "SENTINEL" || got == first || !strings.Contains(ansiRE.ReplaceAllString(got, ""), "1 working") {
		t.Errorf("changed summary not rendered:\n%s", got)
	}
	tm, _ = tm.Update(tea.WindowSizeMsg{Width: 60, Height: 20})
	if lines := strings.Split(tm.View().Content, "\n"); len(lines) != 20 {
		t.Errorf("resize not rendered: %d lines", len(lines))
	}
}

// BenchmarkPlaceholderSnapshot is the cost of one daemon snapshot that
// changes nothing on screen (the common case): an Update and a View.
func BenchmarkPlaceholderSnapshot(b *testing.B) {
	var tm tea.Model = newModel("", false, nil)
	tm, _ = tm.Update(tea.WindowSizeMsg{Width: 120, Height: 45})
	snap := rpc.Snapshot{Sessions: []rpc.SessionView{{ID: "a"}, {ID: "b"}}, Counts: map[string]int{"working": 2}}
	ch := make(chan rpc.Snapshot)
	for b.Loop() {
		tm, _ = tm.Update(snapMsg{snap, ch})
		_ = tm.View()
	}
}

// TestExitedTile: the tile standing in for a session that exited in the
// grid names it (from the snapshots), its exit and the resume and leave
// keys, at any size.
func TestExitedTile(t *testing.T) {
	th, ic := theme.ByName(""), theme.IconSet("unicode")
	var tm tea.Model = newModel("", true, &exitedTile{sid: "s1"})
	tm, _ = tm.Update(tea.WindowSizeMsg{Width: 60, Height: 14})
	snap := rpc.Snapshot{Sessions: []rpc.SessionView{{ID: "s0", Name: "other"}, {ID: "s1", Name: "done-task", State: "exited", Detail: "exit 3"}}}
	tm, _ = tm.Update(snapMsg{snap, make(chan rpc.Snapshot)})
	out := ansiRE.ReplaceAllString(tm.View().Content, "")
	for _, want := range []string{"done-task exited", "exit status 3", "M-r", "resume it", "M-w", "leave the grid"} {
		if !strings.Contains(out, want) {
			t.Errorf("exited tile lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "free tile") || strings.Contains(out, "other") {
		t.Errorf("exited tile shows the wrong content:\n%s", out)
	}
	// A rename reaches the card.
	snap.Sessions[1].Name = "renamed"
	snap.Seq = 2
	tm, _ = tm.Update(snapMsg{snap, make(chan rpc.Snapshot)})
	if out := ansiRE.ReplaceAllString(tm.View().Content, ""); !strings.Contains(out, "renamed exited") {
		t.Errorf("renamed session not drawn:\n%s", out)
	}
	sig := ansiRE.ReplaceAllString(renderExited(th, ic, 60, 14, exitedTile{name: "x", detail: "signal 9"}, nil), "")
	if !strings.Contains(sig, "signal 9") || strings.Contains(sig, "status signal") {
		t.Errorf("signal exit:\n%s", sig)
	}
	for _, sz := range [][2]int{{12, 3}, {5, 1}, {1, 1}} {
		out := renderExited(th, ic, sz[0], sz[1], exitedTile{name: "아주-긴-세션-이름", detail: "exit 1"}, nil)
		for i, l := range strings.Split(out, "\n") {
			if w := lipgloss.Width(l); w > sz[0] {
				t.Errorf("%dx%d: line %d is %d wide", sz[0], sz[1], i, w)
			}
		}
	}
}
