package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/store"
)

// TestStoredTheme: without a database (first launch) the configured theme
// applies and nothing is created; with one that holds no runtime choice,
// too. Unknown names resolve to the default theme.
func TestStoredTheme(t *testing.T) {
	dir := t.TempDir()
	p := paths.Paths{DBFile: filepath.Join(dir, "adhoc.db"), CtlSocket: filepath.Join(dir, "none.sock")}
	cfg := config.Default()
	cfg.UI.Theme = "catppuccin"
	if got := storedTheme(p, cfg); got != "catppuccin" {
		t.Errorf("no database: %q", got)
	}
	if _, err := os.Stat(p.DBFile); !os.IsNotExist(err) {
		t.Errorf("storedTheme created the database: %v", err)
	}
	st, err := store.Open(p.DBFile)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	if got := storedTheme(p, cfg); got != "catppuccin" {
		t.Errorf("empty database: %q", got)
	}
	cfg.UI.Theme = "bogus"
	if got := activeTheme(p, cfg).Name; got != "tokyonight" {
		t.Errorf("unknown configured theme, no daemon: %q", got)
	}
}
