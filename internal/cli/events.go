package cli

import (
	"context"
	"flag"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/ChahwanSong/adhoc/internal/daemon"
	"github.com/ChahwanSong/adhoc/internal/notify"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/tmux"
	"github.com/ChahwanSong/adhoc/internal/ui/form"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

// cmdEvents handles `events <id|name> [--limit N] [--plain]`: the session's
// recent events (hook events, state changes, trust and /clear handling),
// oldest first. On a terminal it opens a scrolling view that refreshes
// every second and quits with q or Esc (the sidebar's `l` popup runs it);
// otherwise, or with --plain, it prints them and exits.
func (a *app) cmdEvents(args []string) error {
	fs := flag.NewFlagSet("events", flag.ContinueOnError)
	limit := fs.Int("limit", 0, "number of events (default 50 printed, 200 in the view)")
	plain := fs.Bool("plain", false, "print instead of opening the view")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("events: want <id|name>")
	}
	p, err := a.paths()
	if err != nil {
		return err
	}
	var snap rpc.Snapshot
	if err := callAt(p, rpc.MethodStateGet, nil, &snap); err != nil {
		return err
	}
	v, ok := findSession(snap, pos[0])
	if !ok {
		return fmt.Errorf("no session %q", pos[0])
	}
	if a.interactive && isTerminal(a.stdout) && !*plain {
		cfg := a.loadConfig(p)
		form.UseTheme(theme.ByName(cfg.UI.Theme))
		return form.RunEvents(p.CtlSocket, v.ID, v.Name)
	}
	var res rpc.EventsResult
	if err := callAt(p, rpc.MethodSessionEvents, rpc.EventsParams{ID: v.ID, Limit: *limit}, &res); err != nil {
		return err
	}
	if len(res.Events) == 0 {
		fmt.Fprintf(a.stdout, "no events for %s\n", v.Name)
		return nil
	}
	rows := make([][]string, 0, len(res.Events))
	for _, ev := range res.Events {
		rows = append(rows, []string{ev.TS.Local().Format("2006-01-02 15:04:05.000"), oneLine(ev.Kind), oneLine(ev.Detail)})
	}
	writeColumns(a.stdout, rows, 2)
	return nil
}

// oneLine replaces control characters (escape sequences included) with
// spaces and collapses whitespace, so recorded text cannot drive the
// terminal.
func oneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, "�"))
	return strings.Join(strings.Fields(s), " ")
}

// cmdNotify handles `notify test`: one notification through the channels
// enabled in [notify] (tmux message, BEL, OSC 777/9, Windows toast) to the
// clients attached to adhoc's tmux server, without the daemon.
func (a *app) cmdNotify(args []string) error {
	if len(args) != 1 || args[0] != "test" {
		return usagef("notify: want test")
	}
	p, err := a.paths()
	if err != nil {
		return err
	}
	cfg := a.loadConfig(p)
	tm := tmux.New(p.Socket)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !tm.HasServer(ctx) {
		return fmt.Errorf("adhoc is not running (no tmux server on socket %q)", p.Socket)
	}
	n := daemon.NewNotifier(cfg.Notify, tm)
	ttys := n.TTYs()
	channels := []string{"tmux message"}
	if cfg.Notify.Bell {
		channels = append(channels, "bell")
	}
	if cfg.Notify.OSC777 {
		channels = append(channels, "osc777/osc9")
	}
	if cfg.Notify.WindowsToast {
		if notify.WSLToastAvailable() {
			channels = append(channels, "windows toast")
		} else {
			channels = append(channels, "windows toast (unavailable here)")
		}
	}
	n.Notify("adhoc-notify-test", notify.KindNeedsInput, "adhoc", "test notification")
	n.Wait() // the toast runs in the background
	fmt.Fprintf(a.stdout, "sent a test notification to %s via %s\n", clientsText(len(ttys)), strings.Join(channels, ", "))
	if len(ttys) == 0 {
		fmt.Fprintln(a.stdout, "no client is attached: run 'adhoc' in a terminal first")
	}
	return nil
}

func clientsText(n int) string {
	if n == 1 {
		return "1 attached client"
	}
	return strconv.Itoa(n) + " attached clients"
}
