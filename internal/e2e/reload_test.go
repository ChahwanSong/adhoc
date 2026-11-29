//go:build e2e

package e2e

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// TestRelaunchAppliesConfig: editing config.toml and running adhoc again on
// the live server replaces the key table (a moved or unbound key and its
// Hangul duplicate stop working) and the daemon takes the new ui.theme over
// an earlier runtime switch, so the UIs and tmux agree, and the snapshot's
// key hints name the new keys.
func TestRelaunchAppliesConfig(t *testing.T) {
	h := New(t)
	h.NewSession("cfg")
	h.MustCLI("theme", "catppuccin")
	h.WaitState(func(s rpc.Snapshot) bool { return s.Theme == "catppuccin" }, 10*time.Second)

	h.Detach()
	h.writeFile(filepath.Join(h.AdhocHome, "config", "config.toml"),
		"[env]\npassthrough = [\"FAKECLAUDE_*\"]\n\n[ui]\ntheme = \"light\"\n\n[keys]\nnext = \"M-l\"\ngrid = \"none\"\n")
	h.Reattach()

	s := h.WaitState(func(s rpc.Snapshot) bool { return s.Theme == "light" && s.Keys["next"] == "M-l" }, 10*time.Second)
	if _, ok := s.Keys["grid"]; ok {
		t.Errorf("snapshot keys still name grid: %v", s.Keys)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := h.Inner.Run(ctx, "list-keys", "-T", "root")
	if err != nil {
		t.Fatal(err)
	}
	bound := map[string]bool{}
	for _, l := range strings.Split(out, "\n") {
		if f := strings.Fields(l); len(f) >= 4 {
			bound[f[3]] = true
		}
	}
	for _, k := range []string{"M-j", "M-ㅓ", "M-w", "M-ㅈ"} {
		if bound[k] {
			t.Errorf("%s is still bound after the relaunch", k)
		}
	}
	for _, k := range []string{"M-l", "M-ㅣ", "M-k", "M-x"} {
		if !bound[k] {
			t.Errorf("%s is not bound after the relaunch", k)
		}
	}
}
