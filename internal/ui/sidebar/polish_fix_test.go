package sidebar

import (
	"testing"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// TestBGCursorFollowsID: the Claude BG cursor stays on the background
// session the user picked when a newer one appears above it or one above
// it ends.
func TestBGCursorFollowsID(t *testing.T) {
	m := newModel(t, nil, 40, 44)
	s := sampleSnapshot()
	s.BG = []rpc.BGView{
		{ID: "bg-a", Name: "a", Attachable: true},
		{ID: "bg-b", Name: "b", Attachable: true},
	}
	m.apply(s)
	press(m, "G", "j", "enter", "j", "j")
	if got := m.bgSelectedID(); got != "bg-b" {
		t.Fatalf("selected %q, want bg-b", got)
	}
	// A new background session starts (newest first).
	s.BG = append([]rpc.BGView{{ID: "bg-new", Name: "new", Attachable: true}}, s.BG...)
	m.apply(s)
	if got := m.bgSelectedID(); got != "bg-b" {
		t.Fatalf("after one started above: selected %q, want bg-b", got)
	}
	// The two above it end.
	s.BG = s.BG[2:]
	m.apply(s)
	if got := m.bgSelectedID(); got != "bg-b" {
		t.Fatalf("after two above ended: selected %q, want bg-b", got)
	}
	// It ends itself: the cursor stays in range.
	s.BG = []rpc.BGView{{ID: "bg-z", Name: "z", Attachable: true}}
	m.apply(s)
	if m.bgCursor < 0 || m.bgCursor > len(s.BG) {
		t.Fatalf("cursor %d out of range", m.bgCursor)
	}
}
