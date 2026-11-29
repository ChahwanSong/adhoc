package sidebar

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

// TestGridMarkKeys: Space marks the selected session for the grid and
// moves down (again unmarks); a fifth mark is refused; 'w' (or ㅈ) sends
// grid.toggle with the marked ids in sidebar order and clears the marks,
// with nothing marked it sends no ids; Esc clears the marks before it
// leaves the sidebar. Marked rows carry the grid glyph, as do tiled ones.
func TestGridMarkKeys(t *testing.T) {
	c, h := paramsDaemon(t)
	m := newModel(t, c, 34, 30)
	s := sampleSnapshot()
	s.Sessions = append(s.Sessions, rpc.SessionView{ID: "eeeeeeee-5", Name: "extra", State: "idle", Index: 5, Since: t0})
	m.apply(s)
	grid := theme.IconSet("unicode").Grid

	m.move(2)
	press(m, " ") // report-gpu, cursor -> notes
	if m.cursor != 3 {
		t.Errorf("space did not move down: cursor %d", m.cursor)
	}
	m.move(0)
	press(m, " ", " ") // api-refactor, infra-check
	lines := strings.Split(plain(m.View().Content), "\n")
	for _, name := range []string{"api-refactor", "infra-check", "report-gpu"} {
		if _, line := listLine(t, lines, name); !strings.Contains(line, name+" "+grid) {
			t.Errorf("marked row lacks the grid glyph: %q", line)
		}
	}
	if _, line := listLine(t, lines, "notes"); strings.Contains(line, grid) {
		t.Errorf("unmarked row has the grid glyph: %q", line)
	}
	if out := plain(m.View().Content); !strings.Contains(out, "w grid of 3") {
		t.Errorf("footer lacks the grid hint:\n%s", out)
	}

	m.move(4)
	press(m, " ") // extra: the fourth
	m.move(3)
	_, cmd := m.Update(tea.KeyPressMsg{Code: ' ', Text: " "}) // notes: a fifth is refused
	if cmd == nil {
		t.Fatal("a fifth mark gave no feedback")
	}
	if msg, ok := cmd().(actionErrMsg); !ok || !strings.Contains(msg.err.Error(), "4") {
		t.Errorf("fifth mark: %#v", msg)
	}
	m.move(4)
	press(m, " ") // unmark extra

	run(press(m, "ㅈ")) // w in Hangul mode
	if len(m.marked) != 0 {
		t.Errorf("marks kept after w: %v", m.marked)
	}
	run(press(m, "w"))
	got := h.taken()
	want := []call{
		{rpc.MethodGridToggle, `{"ids":["aaaaaaaa-1","bbbbbbbb-2","cccccccc-3"]}`},
		{rpc.MethodGridToggle, `{}`},
	}
	if len(got) != len(want) {
		t.Fatalf("calls = %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("call %d = %+v, want %+v", i, got[i], want[i])
		}
	}

	// Esc clears marks first, then leaves the sidebar.
	press(m, " ")
	run(press(m, "esc"))
	if len(m.marked) != 0 || len(h.taken()) != 0 {
		t.Errorf("esc with marks: marks %v", m.marked)
	}
	run(press(m, "esc"))
	if got := h.taken(); len(got) != 1 || got[0].method != rpc.MethodUIFocus {
		t.Errorf("second esc sent %+v", got)
	}

	// Marks of sessions that went away are dropped; tiled rows show the
	// glyph too.
	m.marked = []string{"gone", "dddddddd-4"}
	s.Grid = []string{"bbbbbbbb-2"}
	m.apply(s)
	if len(m.marked) != 1 || m.marked[0] != "dddddddd-4" {
		t.Errorf("marks after a snapshot: %v", m.marked)
	}
	lines = strings.Split(plain(m.View().Content), "\n")
	if _, line := listLine(t, lines, "infra-check"); !strings.Contains(line, "infra-check "+grid) {
		t.Errorf("tiled row lacks the grid glyph: %q", line)
	}
	checkBox(t, m.View().Content, 34, 30)
}
