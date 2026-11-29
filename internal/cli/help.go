package cli

import (
	"flag"
	"fmt"

	"github.com/ChahwanSong/adhoc/internal/tmux"
	"github.com/ChahwanSong/adhoc/internal/ui/help"
)

// cmdHelp handles `help --popup`: the searchable help overlay (bound to M-/
// and M-? in a display-popup). Its global keys are generated from the same
// [keys] table as the tmux.conf, so overrides show up. Outside a terminal
// it prints the cheat sheet as plain text. Plain `adhoc help` (no
// arguments) prints the usage text instead and is handled by run.
func (a *app) cmdHelp(args []string) error {
	fs := flag.NewFlagSet("help", flag.ContinueOnError)
	popup := fs.Bool("popup", false, "open the help overlay")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 || !*popup {
		return usagef("help: want no arguments or --popup")
	}
	p, err := a.paths()
	if err != nil {
		return err
	}
	cfg := a.loadConfig(p)
	exe, err := selfPath()
	if err != nil {
		return err
	}
	// Problems in [keys] are reported by the launcher and doctor; the
	// overlay shows what is actually bound.
	bindings, _ := tmux.Bindings(cfg.Keys, exe)
	if !a.interactive || !isTerminal(a.stdout) {
		fmt.Fprint(a.stdout, help.Plain(bindings))
		return nil
	}
	return help.Run(activeTheme(p, cfg), bindings)
}
