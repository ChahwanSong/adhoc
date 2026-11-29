package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/daemon"
	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/store"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

// themeAskTimeout bounds the daemon query of activeTheme: a popup must
// open promptly even when the daemon is busy or gone.
const themeAskTimeout = 500 * time.Millisecond

// activeTheme is the colour theme the UIs draw with: the daemon's
// (Snapshot.Theme, which follows runtime switches made with the palette),
// else the one persisted in the database (daemon.ActiveTheme, read-only),
// else the configured ui.theme.
func activeTheme(p paths.Paths, cfg config.Config) theme.Theme {
	if c, err := rpc.Dial(p.CtlSocket, themeAskTimeout); err == nil {
		defer c.Close()
		ctx, cancel := context.WithTimeout(context.Background(), themeAskTimeout)
		defer cancel()
		var snap rpc.Snapshot
		if err := c.Call(ctx, rpc.MethodStateGet, nil, &snap); err == nil && snap.Theme != "" {
			return theme.ByName(snap.Theme)
		}
	}
	return theme.ByName(storedTheme(p, cfg))
}

// cmdTheme implements `adhoc theme [<name>]`: with a name it switches the
// running adhoc to that theme (persisted, like the palette's "Theme: …"
// items); without one it lists the themes, marking the active one.
func (a *app) cmdTheme(args []string) error {
	switch len(args) {
	case 0:
		p, err := a.paths()
		if err != nil {
			return err
		}
		cur := activeTheme(p, a.loadConfig(p)).Name
		for _, name := range theme.Names() {
			mark := "  "
			if name == cur {
				mark = "* "
			}
			fmt.Fprintf(a.stdout, "%s%-11s %s\n", mark, name, theme.ForBackground(name))
		}
		return nil
	case 1:
		return a.call(rpc.MethodUITheme, rpc.ThemeParams{Name: args[0]}, nil)
	default:
		return usagef("theme: want at most one theme name (%s)", strings.Join(theme.Names(), ", "))
	}
}

// storedTheme is daemon.ActiveTheme over a read-only database, or the
// configured theme when there is none (first launch, another schema).
func storedTheme(p paths.Paths, cfg config.Config) string {
	st, err := store.OpenReadOnly(p.DBFile)
	if err != nil {
		return theme.ByName(cfg.UI.Theme).Name
	}
	defer st.Close()
	return daemon.ActiveTheme(context.Background(), st, cfg.UI.Theme)
}
