package daemon

// This file holds the user's sidebar width (v0.10.5, ui.sidebarWidth): the
// sidebar keys < > = and the palette change it, a drag of the
// sidebar/slot border with the mouse is adopted, and the choice is
// persisted in the store (kvSidebarWidth), so it outlives reattach, a
// daemon restart and a reboot. [ui] sidebar_width stays the default: a
// later edit of it does not override a stored choice until = (Reset)
// drops it. The narrow-window limit (narrowSidebarShare) still applies on
// top: the width in effect is min(chosen, limit). Functions on the Daemon
// run with d.mu held.

import (
	"context"
	"fmt"
	"strconv"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/rpc"
)

const (
	// kvSidebarWidth holds the sidebar width the user chose (columns).
	kvSidebarWidth = "ui/sidebar_width"
	// MaxSidebarWidth is the widest sidebar a user can choose.
	MaxSidebarWidth = rpc.SidebarMaxWidth
	// minSlotKeep is the fewest columns a user width leaves the slot.
	minSlotKeep = 40
)

// sbSeen is the main window's width, the sidebar width and the window's
// border drag count (tmux.OptDrags) at the end of the last resize sync:
// the next sync that finds the same window width but another sidebar
// width and a new drag count sees a border drag and adopts it. ok is false
// until a sync recorded it, and after anything that re-lays the window out
// (ensureLayout, a width change) or hides the sidebar (a zoomed slot).
type sbSeen struct {
	total, width int
	drags        string
	ok           bool
}

// baseSidebarWidth is the width chosen by the user, else [ui]
// sidebar_width.
func (d *Daemon) baseSidebarWidth() int {
	if d.userSidebarWidth > 0 {
		return d.userSidebarWidth
	}
	return d.cfg.UI.SidebarWidth
}

// narrowLimit is the widest sidebar a main window total cells wide allows
// (0 = unknown: no limit): narrowSidebarShare percent of it, at least
// narrowSidebarMin.
func narrowLimit(total int) int {
	if total <= 0 {
		return MaxSidebarWidth
	}
	return max(narrowSidebarMin, total*narrowSidebarShare/100)
}

// maxSidebarFor is the widest width a user may choose in a main window
// total cells wide: MaxSidebarWidth, the narrow-window limit and
// minSlotKeep columns for the slot, but never under MinSidebarWidth.
func maxSidebarFor(total int) int {
	w := min(MaxSidebarWidth, narrowLimit(total))
	if total > 0 {
		w = min(w, total-1-minSlotKeep)
	}
	return max(w, config.MinSidebarWidth)
}

// loadSidebarWidth reads the stored user width at startup. A value out of
// bounds (an older or hand-edited store) is clamped.
func (d *Daemon) loadSidebarWidth(ctx context.Context) {
	v, err := d.st.GetKV(ctx, kvSidebarWidth)
	if err != nil {
		return
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		d.deleteKV(ctx, kvSidebarWidth)
		return
	}
	d.userSidebarWidth = min(max(n, config.MinSidebarWidth), MaxSidebarWidth)
}

// storeSidebarWidth sets and persists the user width (0 = drop it: the
// configured width applies).
func (d *Daemon) storeSidebarWidth(ctx context.Context, w int) {
	if w == d.userSidebarWidth {
		return
	}
	d.userSidebarWidth = w
	if w == 0 {
		d.deleteKV(ctx, kvSidebarWidth)
		return
	}
	if err := d.st.SetKV(ctx, kvSidebarWidth, strconv.Itoa(w)); err != nil {
		d.log.Printf("persist sidebar width: %v", err)
	}
}

// mainTotal is the main window's width from the sidebar and slot panes
// (0 = unknown, or the slot is zoomed).
func (d *Daemon) mainTotal() int {
	sb, ok := paneByID(d.panes, d.lay.sidebar)
	if !ok {
		return 0
	}
	slot, ok := paneByID(d.panes, d.lay.slot)
	if !ok || slot.WindowID != sb.WindowID || slot.Zoomed {
		return 0
	}
	return sb.Width + 1 + slot.Width
}

// widthBound is the widest width a user may choose in a main window
// total cells wide (maxSidebarFor), but never under the width in effect
// there: a small window whose automatic narrow width (narrowSidebarMin)
// exceeds maxSidebarFor must not turn a "wider" into a narrower width.
func (d *Daemon) widthBound(total int) int {
	return max(maxSidebarFor(total), d.sidebarWidth(total))
}

// deltaWidth is the user width a Delta press asks for in a main window
// total cells wide, and whether it changes anything. The Delta applies to
// the width in effect. A narrow window may narrow that below the chosen
// width (narrowLimit): "wider" then only stores a width above the chosen
// one, never the narrowed one ("this window is the limit"), and
// "narrower" only one below the width in effect. Nothing is stored when
// the clamp leaves the width where it is.
func (d *Daemon) deltaWidth(total, delta int) (int, bool) {
	cur := d.sidebarWidth(total)
	base := d.baseSidebarWidth()
	next := min(max(cur+delta, config.MinSidebarWidth), d.widthBound(total))
	switch {
	case delta > 0:
		return next, next > cur && next > base
	case delta < 0:
		return next, next < cur
	}
	return cur, false
}

// sidebarWidthRPC is ui.sidebarWidth: it changes the user width (Delta
// from the width in effect, see deltaWidth; Width exactly, clamped to
// [MinSidebarWidth, MaxSidebarWidth]; Reset drops it), persists it and
// resizes the sidebar and the hidden windows now. A press that changes
// nothing stores nothing.
func (d *Daemon) sidebarWidthRPC(ctx context.Context, p rpc.SidebarWidthParams) (rpc.SidebarWidthResult, error) {
	total := d.mainTotal()
	before := d.sidebarWidth(total)
	changed := false
	switch {
	case p.Reset:
		changed = d.userSidebarWidth > 0
		d.storeSidebarWidth(ctx, 0)
	case p.Width > 0:
		w := min(max(p.Width, config.MinSidebarWidth), MaxSidebarWidth)
		changed = w != d.baseSidebarWidth() || d.userSidebarWidth == 0
		d.storeSidebarWidth(ctx, w)
	case p.Delta != 0:
		if next, ok := d.deltaWidth(total, p.Delta); ok {
			changed = true
			d.storeSidebarWidth(ctx, next)
		}
	}
	if changed {
		d.sbSeen = sbSeen{}
		d.syncSizes(ctx)
		if panes, err := d.queryPanes(ctx); err == nil {
			d.panes = panes
		}
		d.log.Printf("sidebar width %d (effective %d)", d.baseSidebarWidth(), d.sidebarWidth(total))
	}
	res := d.sidebarWidthResult(total)
	if p.Flash {
		d.flash(ctx, "sidebar "+res.Message(p, before))
	}
	return res, nil
}

// sidebarWidthResult reports the widths for a main window total cells
// wide.
func (d *Daemon) sidebarWidthResult(total int) rpc.SidebarWidthResult {
	return rpc.SidebarWidthResult{
		Width:     d.baseSidebarWidth(),
		Effective: d.sidebarWidth(total),
		Default:   d.cfg.UI.SidebarWidth,
		Min:       config.MinSidebarWidth,
		Max:       d.widthBound(total),
		Custom:    d.userSidebarWidth > 0,
	}
}

// adoptSidebarDrag is called by the resize sync when the sidebar width
// changed while the main window kept its width: the user dragged the
// border (or resized the pane by hand). The new width, within the bounds,
// becomes the user width.
func (d *Daemon) adoptSidebarDrag(ctx context.Context, width, total int) {
	cur := d.sidebarWidth(total)
	w := min(max(width, config.MinSidebarWidth), d.widthBound(total))
	if w == cur || (width > cur) != (w > cur) {
		return // nothing to adopt, or the clamp turned the drag around
	}
	d.storeSidebarWidth(ctx, w)
	d.log.Printf("sidebar width %d (border dragged to %d)", w, width)
	d.flash(ctx, fmt.Sprintf("sidebar width %d (kept; = in the sidebar resets)", w))
}
