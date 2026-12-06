package cli

// `adhoc guard window status [--json] | close [<session>|--all]` (v0.11):
// the open maintenance windows, and closing them. There is no verb that
// opens one: only the popup (M-i, the sidebar's m, the palette) can, with
// a code it shows. The command is left out of helpText, since claude
// reads `adhoc --help`.

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/ChahwanSong/adhoc/internal/guardwin"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/ui/form"
)

const guardUsage = "usage: adhoc guard window status [--json] | close [<session>|--all]"

// guardNow is the clock of the window lines (tests replace it).
var guardNow = time.Now

func (a *app) cmdGuard(args []string) error {
	if len(args) < 2 || args[0] != "window" {
		return usagef(guardUsage)
	}
	switch args[1] {
	case "status":
		fs := flag.NewFlagSet("guard window status", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "print the windows as JSON")
		pos, err := parseFlags(fs, args[2:])
		if err != nil {
			return err
		}
		if len(pos) != 0 {
			return usagef(guardUsage)
		}
		var res rpc.GuardWindowStatus
		if err := a.call(rpc.MethodGuardWindowStatus, nil, &res); err != nil {
			return windowMethodErr(rpc.MethodGuardWindowStatus, err)
		}
		if *asJSON {
			enc := json.NewEncoder(a.stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(res)
		}
		if len(res.Windows) == 0 {
			fmt.Fprintln(a.stdout, "no maintenance window open")
			return nil
		}
		writeWindowLines(a.stdout, res.Windows, guardNow())
		return nil
	case "close":
		fs := flag.NewFlagSet("guard window close", flag.ContinueOnError)
		all := fs.Bool("all", false, "close every window")
		pos, err := parseFlags(fs, args[2:])
		if err != nil {
			return err
		}
		if len(pos) > 1 || (*all && len(pos) > 0) {
			return usagef(guardUsage)
		}
		p := rpc.GuardWindowCloseParams{All: *all}
		target := "the shown session"
		if len(pos) == 1 {
			p.SID, target = pos[0], pos[0]
		}
		var res rpc.GuardWindowCloseResult
		if err := a.call(rpc.MethodGuardWindowClose, p, &res); err != nil {
			return windowMethodErr(rpc.MethodGuardWindowClose, err)
		}
		if len(res.Closed) == 0 {
			if *all {
				fmt.Fprintln(a.stdout, "no maintenance window open")
			} else {
				fmt.Fprintf(a.stdout, "no maintenance window open for %s\n", oneLine(target))
			}
			return nil
		}
		for _, n := range res.Closed {
			fmt.Fprintf(a.stdout, "closed %s\n", oneLine(n))
		}
		return nil
	}
	return usagef(guardUsage)
}

// windowMethodErr maps an old daemon's answer to the restart hint.
func windowMethodErr(method string, err error) error {
	if e := form.OldDaemonErr(method, err); e != nil && e.Error() == form.ErrOldDaemon {
		return errors.New(form.ErrOldDaemon)
	}
	return err
}

// windowLine is one open window as `adhoc ls` and `guard window status`
// print it: "window <name>: <hosts> until 15:04 (23m left)[, subagent
// commands included][, Claude cannot prompt]".
func windowLine(w rpc.WindowView, now time.Time) string {
	left := w.Left(now)
	l := fmt.Sprintf("window %s: %s until %s (%s left)", oneLine(w.Name), oneLine(strings.Join(w.Hosts, ",")),
		w.Until.Local().Format("15:04"), leftShort(left))
	if w.Subagents {
		l += ", subagent commands included"
	}
	capd := guardwin.FormatDur(w.Until.Sub(w.OpenedAt))
	switch {
	case w.NoPrompt:
		l += ", Claude cannot prompt"
	case w.CappedMode == "unknown":
		l += ", capped at " + capd + " (opened while Claude's mode was unknown)"
	case w.CappedMode != "":
		l += ", capped at " + capd + " (opened in " + oneLine(w.CappedMode) + ")"
	}
	return l
}

func leftShort(left time.Duration) string {
	if left < time.Minute {
		return fmt.Sprintf("%ds", int((left+time.Second-1)/time.Second))
	}
	return guardwin.LeftText(left)
}

func writeWindowLines(w io.Writer, ws []rpc.WindowView, now time.Time) {
	for _, v := range ws {
		fmt.Fprintln(w, windowLine(v, now))
	}
}
