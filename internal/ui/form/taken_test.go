package form

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// TestNewFormTypedNameTaken: a typed name another session has is flagged
// at once with the free name, and enter creates that one (session names
// are unique; the daemon refuses a taken one).
func TestNewFormTypedNameTaken(t *testing.T) {
	home := mkdirs(t, t.TempDir(), "api")
	api := filepath.Join(home, "api")
	var sent []rpc.NewParams
	m := newNew(NewDefaults{Cwd: api, Names: []string{"인프라점검", "인프라점검-2"}}, home)
	m.create = func(p rpc.NewParams) error { sent = append(sent, p); return nil }
	m.name.SetValue("인프라점검")
	if v := formView(m); !strings.Contains(v, "인프라점검 is taken; enter creates 인프라점검-3") {
		t.Errorf("taken name not flagged:\n%s", v)
	}
	if !drive(t, m, "enter") || len(sent) != 1 || sent[0].Name != "인프라점검-3" {
		t.Errorf("taken name should submit the free one: %+v", sent)
	}
	m2 := newNew(NewDefaults{Cwd: api, Names: []string{"other"}}, home)
	m2.name.SetValue("fresh")
	if v := formView(m2); strings.Contains(v, "is taken") {
		t.Errorf("free name flagged:\n%s", v)
	}
}
