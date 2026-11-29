package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/tmux"
	"github.com/ChahwanSong/adhoc/internal/ui/form"
	"github.com/ChahwanSong/adhoc/internal/ui/palette"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

// cmdPalette runs the command palette (`adhoc palette`), which the M-x /
// M-ㅌ binding opens in a display-popup. Items that need the terminal (the
// new-session, rename and confirm forms, the events view, doctor, help)
// run in the same popup after the palette closes.
func (a *app) cmdPalette(args []string) error {
	if err := noArgs("palette", args); err != nil {
		return err
	}
	p, err := a.paths()
	if err != nil {
		return err
	}
	cfg := a.loadConfig(p)
	th := activeTheme(p, cfg)
	ic := theme.IconSet(cfg.UI.Icons)
	form.UseTheme(th)
	return palette.RunWith(palette.Options{Theme: th, Icons: ic, Env: a.paletteEnv(p, cfg, th, ic)})
}

func (a *app) paletteEnv(p paths.Paths, cfg config.Config, th theme.Theme, ic theme.Icons) palette.Env {
	env := palette.DefaultEnv(p.CtlSocket)
	env.NewSession = func(dir string) error {
		if dir == "" {
			dir = newFormDir(p)
		}
		return form.RunNew(p.CtlSocket, newFormDefaults(p, cfg, dir))
	}
	// Recent folders beyond the live sessions': the daemon's frecency
	// list (archived sessions included). An older daemon has none.
	var recent rpc.RecentDirsResult
	if err := callAt(p, rpc.MethodSessionRecentDirs, rpc.RecentDirsParams{}, &recent); err == nil {
		for _, d := range recent.Dirs {
			env.Dirs = append(env.Dirs, d.Path)
		}
	}
	env.Exec = func(hold bool, args ...string) error {
		err := a.run(args)
		if !hold {
			return err
		}
		// The output is the result (doctor exits 1 when a check fails):
		// show it, and any error, until a key closes the popup.
		var ee exitError
		if err != nil && !errors.As(err, &ee) {
			fmt.Fprintf(a.stdout, "\nadhoc: %s\n", cleanErrorText(err.Error()))
		}
		fmt.Fprint(a.stdout, "\npress any key to close")
		waitKey(a.stdin)
		return nil
	}
	env.Tmux = func(args ...string) error {
		_, err := tmux.New(p.Socket).Run(context.Background(), args...)
		return err
	}
	// Over the grid view the session actions act on the active tile's
	// session ("" elsewhere and for a free tile).
	if out, err := tmux.New(p.Socket).Run(context.Background(), "display-message", "-p", tmux.FocusedSessionFormat); err == nil {
		env.Focused = strings.TrimSpace(out)
	}
	env.Themes = theme.Names()
	env.Theme = th.Name
	env.Home = p.Home
	env.Dot = ic.Dot
	return env
}

// waitKey reads one key press from in when it is a terminal.
func waitKey(in io.Reader) {
	f, ok := in.(*os.File)
	if !ok || !term.IsTerminal(int(f.Fd())) {
		return
	}
	if st, err := term.MakeRaw(int(f.Fd())); err == nil {
		defer term.Restore(int(f.Fd()), st)
	}
	var b [16]byte
	_, _ = f.Read(b[:])
}
