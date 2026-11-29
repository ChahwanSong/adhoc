package daemon

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// TestReloadConfig: daemon.reload (what the launcher calls after re-sourcing
// tmux.conf on a running server) takes config.toml's new ui.theme over a
// runtime choice made before the edit, as the re-sourced conf does, and the
// snapshot's key hints follow the new [keys].
func TestReloadConfig(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	if k := e.state().Keys; k["palette"] != "M-x" || k["grid"] != "M-w" || k["jump9"] != "M-9" {
		t.Fatalf("default snapshot keys = %v", k)
	}
	e.mustCall(rpc.MethodUITheme, rpc.ThemeParams{Name: "catppuccin"}, nil)

	if err := os.MkdirAll(filepath.Dir(e.p.ConfigFile), 0o755); err != nil {
		t.Fatal(err)
	}
	conf := "[ui]\ntheme = \"light\"\n\n[keys]\npalette = \"M-l\"\ngrid = \"none\"\n"
	if err := os.WriteFile(e.p.ConfigFile, []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	e.mustCall(rpc.MethodDaemonReload, nil, nil)
	s := e.state()
	if s.Theme != "light" {
		t.Errorf("theme after reload = %q, want light (the edited config)", s.Theme)
	}
	if s.Keys["palette"] != "M-l" || s.Keys["next"] != "M-j" {
		t.Errorf("keys after reload = %v", s.Keys)
	}
	if _, ok := s.Keys["grid"]; ok {
		t.Errorf("unbound grid still has a key: %v", s.Keys)
	}
}
