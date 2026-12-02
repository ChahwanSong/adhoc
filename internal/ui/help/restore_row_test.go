package help

import (
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/tmux"
)

// The restore row names the palette key in effect, or the CLI when the
// palette is unbound; the shared fixed sections stay untouched.
func TestHelpRestoreRowFollowsPaletteKey(t *testing.T) {
	restoreRow := func(keys map[string]string) Row {
		t.Helper()
		bs, errs := tmux.Bindings(keys, "/opt/adhoc")
		if len(errs) != 0 {
			t.Fatalf("bindings: %v", errs)
		}
		for _, s := range Sections(bs) {
			for _, r := range s.Rows {
				if strings.Contains(r.Desc, "restore a killed session") {
					return r
				}
			}
		}
		t.Fatal("no restore row")
		return Row{}
	}
	if r := restoreRow(nil); strings.Join(r.Keys, " ") != "M-x" {
		t.Errorf("default restore row keys %q", r.Keys)
	}
	if r := restoreRow(map[string]string{"palette": "M-F2"}); strings.Join(r.Keys, " ") != "M-F2" {
		t.Errorf("rebound restore row keys %q", r.Keys)
	}
	if r := restoreRow(map[string]string{"palette": "none"}); len(r.Keys) != 0 || !strings.Contains(r.Desc, "adhoc restore") {
		t.Errorf("unbound restore row = %+v", r)
	}
	if r := restoreRow(nil); strings.Join(r.Keys, " ") != "M-x" || r.Desc != restoreRowDesc {
		t.Errorf("fixed sections changed: %+v", r)
	}
}
