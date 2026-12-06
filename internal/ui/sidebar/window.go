package sidebar

// The maintenance window's marks in the sidebar (v0.11): the chip on a
// session row ("⚒23m"), the header counter, and the note on the Hosts
// tab's rows of covered hosts. The snapshot carries each window's wall
// deadline (WindowView.Until), so the countdown follows the sidebar's own
// refresh tick.

import (
	"fmt"
	"image/color"
	"strings"
	"time"

	"github.com/ChahwanSong/adhoc/internal/guardwin"
	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// windowNow is the clock of the window marks (tests replace it).
var windowNow = time.Now

// windowWarnLeft: under this much time left the chip turns red.
const windowWarnLeft = 2 * time.Minute

// windowLeftText is a remaining time as "23m" (ceil), or "<1m" under a
// minute (the sidebar does not redraw every second, so seconds would
// stand still).
func windowLeftText(left time.Duration) string {
	if left < time.Minute {
		return "<1m"
	}
	return guardwin.LeftText(left)
}

// windowChip is the chip of an open window: the icon and the time left
// ("⚒23m", "⚒5h12m"), with a "+" when it includes subagent commands; red
// while Claude cannot prompt or under two minutes left.
func (p painter) windowChip(w *rpc.WindowView) (string, color.Color) {
	left := w.Left(windowNow())
	col := p.th.NeedsInput
	if w.NoPrompt || left < windowWarnLeft {
		col = p.th.Error
	}
	text := p.ic.Window + windowLeftText(left)
	if w.Subagents {
		text += "+"
	}
	return text, col
}

// windowCount is the header's open-window counter ("⚒1"), red when any
// open window's Claude cannot prompt; nil when none is open.
func (p painter) windowCount(s rpc.Snapshot) []seg {
	n, red := 0, false
	for _, v := range s.Sessions {
		if v.Window != nil {
			n++
			red = red || v.Window.NoPrompt
		}
	}
	if n == 0 {
		return nil
	}
	col := p.th.NeedsInput
	if red {
		col = p.th.Error
	}
	return []seg{{text: " " + p.ic.Window, fg: col}, {text: fmt.Sprint(n), fg: p.th.Muted}}
}

// hostWindow is the first open window covering host, with its session's
// name (the row chip).
func hostWindow(s rpc.Snapshot, host string) (*rpc.WindowView, bool) {
	if ws := hostWindows(s, host); len(ws) > 0 {
		return ws[0], true
	}
	return nil, false
}

// hostWindows are every open window covering host, with their sessions'
// names (the details lines).
func hostWindows(s rpc.Snapshot, host string) []*rpc.WindowView {
	var out []*rpc.WindowView
	for _, v := range s.Sessions {
		if v.Window != nil && guardwin.HostIn(v.Window.Hosts, host) {
			w := *v.Window
			if w.Name == "" {
				w.Name = v.Name
			}
			out = append(out, &w)
		}
	}
	return out
}

// hostWindowNote is the Hosts tab note of a covered host:
// "⚒ <session cut to 10> 23m", plus " +subagents" when the window
// includes subagent commands.
func (p painter) hostWindowNote(w *rpc.WindowView) string {
	name := []rune(cleanLine(w.Name))
	if len(name) > 10 {
		name = append(name[:9], []rune(p.ic.Ellipsis)...)
	}
	note := strings.TrimSpace(p.ic.Window + " " + string(name) + " " + windowLeftText(w.Left(windowNow())))
	if w.Subagents {
		note += " +subagents"
	}
	return note
}
