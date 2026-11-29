package palette

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

func itemsByTitle(items []Item) map[string]Item {
	out := map[string]Item{}
	for _, it := range items {
		out[it.Title] = it
	}
	return out
}

// TestItemsOverGrid: while the grid is up the session actions name the
// active tile's session (env.Focused), not the session hidden in the slot;
// over a free tile there are none, and Toggle grid offers to leave.
func TestItemsOverGrid(t *testing.T) {
	rec := &recorder{}
	s := sampleSnapshot()
	s.Grid = []string{"bbbbbbbb-2", "cccccccc-3"}
	env := rec.env()
	env.Focused = "bbbbbbbb-2"
	by := itemsByTitle(Items(s, env))
	if it, ok := by["Kill session"]; !ok || it.Subtitle != "infra-check" {
		t.Errorf("Kill over the grid = %+v, want infra-check (the active tile)", it)
	}
	if it := by["Zoom session"]; it.Subtitle != "toggle the tile's zoom" {
		t.Errorf("Zoom over the grid = %+v", it)
	}
	if it := by["Toggle grid"]; it.Subtitle != "leave the grid view" {
		t.Errorf("Toggle grid over the grid = %+v", it)
	}
	env.Focused = ""
	by = itemsByTitle(Items(s, env))
	if _, ok := by["Kill session"]; ok {
		t.Error("session actions offered over a free tile")
	}
}

// TestItemsKeysAndEmpty: key hints follow the snapshot's Keys; with no
// running session there is no Toggle grid.
func TestItemsKeysAndEmpty(t *testing.T) {
	rec := &recorder{}
	s := sampleSnapshot()
	s.Keys = map[string]string{"new": "M-n", "jump1": "M-1", "zoom": "C-z", "help": "F1"}
	by := itemsByTitle(Items(s, rec.env()))
	for title, want := range map[string]string{"New session": "M-n", "api-refactor": "M-1", "infra-check": "",
		"Zoom session": "C-z", "Help": "F1", "Toggle grid": "", "Detach": ""} {
		if got := by[title].Key; got != want {
			t.Errorf("%s key = %q, want %q", title, got, want)
		}
	}
	if _, ok := by["Toggle grid"]; !ok {
		t.Error("Toggle grid missing while sessions run")
	}
	empty := itemsByTitle(Items(rpc.Snapshot{}, rec.env()))
	if _, ok := empty["Toggle grid"]; ok {
		t.Error("Toggle grid offered with no running session")
	}
	exited := sampleSnapshot()
	exited.Sessions = exited.Sessions[3:] // only the exited one
	if _, ok := itemsByTitle(Items(exited, rec.env()))["Toggle grid"]; ok {
		t.Error("Toggle grid offered with only an exited session")
	}
}

// TestLongTitlesKeepColumns: a long session name is cut so its subtitle
// starts in the shared column; long folder titles keep their tail.
func TestLongTitlesKeepColumns(t *testing.T) {
	rec := &recorder{}
	s := sampleSnapshot()
	s.Sessions[1].Name = "infra-check-with-a-really-long-session-name-that-should-truncate"
	m := testModel(t, Items(s, rec.env()), 80, 24)
	out, _ := m.render()
	lines := checkBox(t, out, 80, 24)
	col := func(sub string) int {
		l := plain(lineWith(t, lines, sub))
		return lipgloss.Width(l[:strings.Index(l, sub)])
	}
	if a, b := col("~/src/api · working"), col("~/ops · needs input"); a != b {
		t.Errorf("subtitle columns %d (short title) and %d (long title) differ:\n%s", a, b, plain(out))
	}
	if !strings.Contains(plain(lineWith(t, lines, "~/ops · needs input")), "infra-check-with-a-really-long-…") {
		t.Errorf("long title not cut with an ellipsis:\n%s", plain(out))
	}
}
