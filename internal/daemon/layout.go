package daemon

// This file holds main-window layout management (spec §6.2): finding panes
// by @adhoc_role, building/repairing the sidebar + placeholder split, the
// placeholder swap-pane chain (one Batch per switch) and resize sync on
// %layout-change of the main window (re-pin the sidebar width, or adopt a
// width the user dragged the border to (sidebarwidth.go), resize every
// session home window to the slot size, ignore slot widths < 20, never
// resize the main window itself).

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/tmux"
)

// layout holds the ids of the main window and its fixed panes. They are
// mirrored in the tmux globals @adhoc_mainw/@adhoc_sidebar/
// @adhoc_placeholder/@adhoc_shown.
type layout struct {
	session     string // tmux session id ($N) owning every adhoc window
	mainW       string // main window id
	sidebar     string // sidebar pane id
	placeholder string // placeholder pane id (in main, or in the shown session's home window)
	slot        string // pane currently in the slot: placeholder or a session pane
}

// backoff throttles respawning a sidebar/placeholder pane that keeps dying.
type backoff struct {
	last  time.Time
	delay time.Duration
}

const (
	maxRespawnDelay = 30 * time.Second
	// resizeBurst batches within resizeWindow are allowed before the resize
	// sync backs off: a guard against any feedback loop between our resizes
	// and tmux's %layout-change notifications.
	resizeBurst  = 20
	resizeWindow = 2 * time.Second
)

func paneByID(panes []tmux.Pane, id string) (tmux.Pane, bool) {
	if id == "" {
		return tmux.Pane{}, false
	}
	for _, p := range panes {
		if p.ID == id {
			return p, true
		}
	}
	return tmux.Pane{}, false
}

func swapCmd(src, dst string) []string { return []string{"swap-pane", "-d", "-s", src, "-t", dst} }

func setGlobalCmd(name, value string) []string { return []string{"set-option", "-g", name, value} }

func setPaneCmd(pane, name, value string) []string {
	return []string{"set-option", "-p", "-t", pane, name, value}
}

// roleCommand is the pane command of a sidebar, placeholder or tile pane.
func (d *Daemon) roleCommand(role string) string {
	if role == tmux.RoleTile {
		return d.tileCommand()
	}
	return claude.ShellQuote([]string{d.adhocBin, role})
}

// refresh re-lists panes and re-reads the layout from them, repairing it
// when the sidebar, placeholder or slot is gone. Callers hold d.mu.
func (d *Daemon) refresh(ctx context.Context) error {
	panes, err := d.queryPanes(ctx)
	if err != nil {
		return err
	}
	d.panes = panes
	if !d.layoutValid() {
		return d.ensureLayout(ctx)
	}
	d.readLayout()
	return nil
}

func (d *Daemon) layoutValid() bool {
	sb, ok := paneByID(d.panes, d.lay.sidebar)
	if !ok || sb.Role != tmux.RoleSidebar || sb.WindowID != d.lay.mainW {
		return false
	}
	if ph, ok := paneByID(d.panes, d.lay.placeholder); !ok || ph.Role != tmux.RolePlaceholder {
		return false
	}
	_, ok = d.slotPane(d.panes, d.lay.mainW, d.lay.sidebar)
	return ok
}

// slotPane picks the slot among the main window's non-sidebar panes,
// preferring the placeholder or a session pane over anything else (a pane
// the user split off by hand).
func (d *Daemon) slotPane(panes []tmux.Pane, mainW, sidebar string) (tmux.Pane, bool) {
	var slot tmux.Pane
	found := false
	for _, p := range panes {
		if p.WindowID != mainW || p.ID == sidebar {
			continue
		}
		known := p.Role == tmux.RolePlaceholder || p.SID != ""
		if !found || (known && slot.Role != tmux.RolePlaceholder && slot.SID == "") {
			slot, found = p, true
		}
	}
	return slot, found
}

// readLayout updates the slot and focus from d.panes.
func (d *Daemon) readLayout() {
	if slot, ok := d.slotPane(d.panes, d.lay.mainW, d.lay.sidebar); ok {
		d.lay.slot = slot.ID
		if slot.Active {
			d.focus = rpc.FocusSlot
		}
	}
	if sb, ok := paneByID(d.panes, d.lay.sidebar); ok && sb.Active {
		d.focus = rpc.FocusSidebar
	}
}

// findSidebar returns the sidebar pane. The launcher tags it with
// @adhoc_role; an untagged first pane of the "main" window is adopted.
func (d *Daemon) findSidebar(ctx context.Context, panes []tmux.Pane) (tmux.Pane, bool) {
	var sb tmux.Pane
	found := false
	for _, p := range panes {
		if p.Role == tmux.RoleSidebar && (!found || p.ID == d.lay.sidebar) {
			sb, found = p, true
		}
	}
	if found {
		return sb, true
	}
	for _, p := range panes {
		if p.WindowName == tmux.MainWindowName && p.Role == "" && p.SID == "" {
			if err := d.tm.SetPaneOption(ctx, p.ID, tmux.OptRole, tmux.RoleSidebar); err != nil {
				return tmux.Pane{}, false
			}
			p.Role = tmux.RoleSidebar
			return p, true
		}
	}
	return tmux.Pane{}, false
}

// ensureLayout builds or repairs the main window: sidebar on the left at
// the configured width, the slot on the right holding the placeholder or
// the shown session, and the globals that record their ids. Callers hold
// d.mu.
func (d *Daemon) ensureLayout(ctx context.Context) error {
	panes, err := d.queryPanes(ctx)
	if err != nil {
		return err
	}
	sb, ok := d.findSidebar(ctx, panes)
	if !ok {
		target := d.lay.session
		if target == "" {
			target = tmux.DefaultSession
		}
		pane, win, err := d.tm.NewWindow(ctx, tmux.WindowOpts{
			Session: target, Name: tmux.MainWindowName,
			Command: d.roleCommand(tmux.RoleSidebar), Detached: true,
		})
		if err != nil {
			return fmt.Errorf("create main window: %w", err)
		}
		if _, err := d.tm.Batch(ctx, setPaneCmd(pane, tmux.OptRole, tmux.RoleSidebar),
			[]string{"select-window", "-t", win}); err != nil {
			return err
		}
		d.log.Printf("created main window %s (sidebar %s)", win, pane)
		if panes, err = d.queryPanes(ctx); err != nil {
			return err
		}
		if sb, ok = paneByID(panes, pane); !ok {
			return errors.New("main window vanished while being created")
		}
	}
	var cmds [][]string
	for _, p := range panes {
		if p.WindowName == tmux.DaemonWindowName && p.Role == "" && p.SID == "" {
			cmds = append(cmds, setPaneCmd(p.ID, tmux.OptRole, tmux.RoleDaemon))
		}
	}

	mainW := sb.WindowID
	slot, hasSlot := d.slotPane(panes, mainW, sb.ID)
	mainWidth := sb.Width // a lone sidebar spans the window
	if hasSlot && !slot.Zoomed {
		mainWidth = sb.Width + 1 + slot.Width
	}
	var ph tmux.Pane
	hasPH := false
	for _, p := range panes {
		if p.Role != tmux.RolePlaceholder {
			continue
		}
		if !hasPH || p.ID == d.lay.placeholder || (hasSlot && p.ID == slot.ID) {
			ph, hasPH = p, true
		}
	}

	var phID, slotID string
	switch {
	case !hasPH && !hasSlot:
		out, err := d.tm.Run(ctx, "split-window", "-h", "-d", "-P", "-F", "#{pane_id}",
			"-t", sb.ID, d.roleCommand(tmux.RolePlaceholder))
		if err != nil {
			return fmt.Errorf("create placeholder: %w", err)
		}
		phID = strings.TrimSpace(out)
		slotID = phID
		cmds = append(cmds, setPaneCmd(phID, tmux.OptRole, tmux.RolePlaceholder))
	case !hasPH && slot.SID == "":
		// An unknown pane sits in the slot: adopt it as the placeholder.
		phID, slotID = slot.ID, slot.ID
		cmds = append(cmds, setPaneCmd(phID, tmux.OptRole, tmux.RolePlaceholder))
	case !hasPH:
		// A session is shown but the placeholder is gone (its window was
		// killed): give the placeholder a new home window, which becomes
		// the shown session's home.
		pane, _, err := d.tm.NewWindow(ctx, tmux.WindowOpts{
			Session: sb.SessionID, Name: "s-" + short(slot.SID),
			Command: d.roleCommand(tmux.RolePlaceholder), Detached: true,
		})
		if err != nil {
			return fmt.Errorf("recreate placeholder: %w", err)
		}
		phID, slotID = pane, slot.ID
		cmds = append(cmds, setPaneCmd(phID, tmux.OptRole, tmux.RolePlaceholder))
	case !hasSlot:
		// The slot pane was killed from outside: bring the placeholder back.
		cmds = append(cmds, []string{"join-pane", "-h", "-d", "-s", ph.ID, "-t", sb.ID})
		phID, slotID = ph.ID, ph.ID
	default:
		phID, slotID = ph.ID, slot.ID
	}
	cmds = append(cmds,
		[]string{"resize-pane", "-t", sb.ID, "-x", strconv.Itoa(d.sidebarWidth(mainWidth))},
		// The slot's top border shows the shown session's @adhoc_label
		// (spec §6.9). Only on the main window: globally it would also take
		// a row from every hidden single-pane session window.
		[]string{"set-option", "-w", "-t", mainW, "pane-border-status", "top"},
		setGlobalCmd(tmux.OptMainWindow, mainW),
		setGlobalCmd(tmux.OptSidebar, sb.ID),
		setGlobalCmd(tmux.OptPlaceholder, phID),
		setGlobalCmd(tmux.OptShown, slotID),
	)
	if _, err := d.tm.Batch(ctx, cmds...); err != nil {
		return fmt.Errorf("repair layout: %w", err)
	}
	if d.lay.mainW != mainW || d.lay.sidebar != sb.ID || d.lay.placeholder != phID {
		d.log.Printf("layout: main %s sidebar %s placeholder %s slot %s", mainW, sb.ID, phID, slotID)
	}
	d.lay = layout{session: sb.SessionID, mainW: mainW, sidebar: sb.ID, placeholder: phID, slot: slotID}
	d.sbSeen = sbSeen{} // the window was laid out again: nothing to adopt
	if d.panes, err = d.queryPanes(ctx); err != nil {
		return err
	}
	d.readLayout()
	return nil
}

// chain returns the placeholder swap chain (spec §6.2) that puts target in
// the slot; target == placeholder hides the shown session.
//
//	placeholder shown: swap-pane -d -s NEW -t P ; set -g @adhoc_shown NEW
//	switch:            swap-pane -d -s CUR -t P ; swap-pane -d -s NEW -t P ; set …
//	hide:              swap-pane -d -s CUR -t P ; set -g @adhoc_shown P
func (d *Daemon) chain(target string) [][]string {
	ph, cur := d.lay.placeholder, d.lay.slot
	var cmds [][]string
	if cur != target {
		if cur != "" && cur != ph {
			cmds = append(cmds, swapCmd(cur, ph))
		}
		if target != ph {
			cmds = append(cmds, swapCmd(target, ph))
		}
	}
	return append(cmds, setGlobalCmd(tmux.OptShown, target))
}

// putInSlot runs the swap chain for target in one tmux call, optionally
// focusing the slot. A failure (layout changed behind our back) repairs the
// layout and retries once. A target tiled in the grid ends the grid first.
func (d *Daemon) putInSlot(ctx context.Context, target string, focus bool) error {
	if d.inGrid(target) {
		if err := d.leaveGrid(ctx, false); err != nil {
			return err
		}
	}
	for attempt := 0; ; attempt++ {
		cmds := d.chain(target)
		if focus {
			cmds = append(cmds,
				[]string{"select-window", "-t", d.lay.mainW},
				[]string{"select-pane", "-t", target})
		}
		_, err := d.tm.Batch(ctx, cmds...)
		if err == nil {
			d.lay.slot = target
			if focus {
				d.focus = rpc.FocusSlot
			}
			return nil
		}
		if attempt > 0 {
			return err
		}
		if rerr := d.ensureLayout(ctx); rerr != nil {
			return errors.Join(err, rerr)
		}
		if _, ok := paneByID(d.panes, target); !ok {
			return fmt.Errorf("pane %s is gone", target)
		}
	}
}

// syncSizes pins the sidebar width and pre-sizes every hidden home window
// (session windows and the placeholder's current window) to the slot size,
// so a swap never resizes claude (spec §6.2). It only resizes the sidebar
// pane and hidden windows, never the main window, so the %layout-change it
// causes settles after one more no-op pass. Callers hold d.mu.
func (d *Daemon) syncSizes(ctx context.Context) {
	sb, ok := paneByID(d.panes, d.lay.sidebar)
	if !ok {
		return
	}
	slot, ok := paneByID(d.panes, d.lay.slot)
	if !ok || slot.WindowID != sb.WindowID {
		d.sbSeen = sbSeen{}
		return
	}
	if slot.Zoomed {
		// M-z: the zoomed slot spans the whole window. Propagating that
		// width would reflow every hidden claude twice per zoom toggle,
		// and resizing the sidebar would unzoom the window. The drag
		// baseline goes too: a terminal resize during the zoom (tmux
		// hands columns back unevenly) must not look like a drag once
		// the slot is unzoomed.
		d.sbSeen = sbSeen{}
		return
	}
	slotW, slotH := slot.Width, slot.Height
	var cmds [][]string
	// The two panes plus the 1-column border span the window.
	total := sb.Width + 1 + slot.Width
	if d.sbSeen.ok && d.sbSeen.total == total && d.sbSeen.width != sb.Width && d.sbSeen.drags != sb.Drags {
		// The window kept its width but the sidebar did not, and the
		// user dragged a border of the window since the last sync
		// (tmux.OptDrags): adopt the width rather than snap back
		// (v0.10.5). Without a drag it was a terminal resize that ended
		// at the same width (tmux takes and gives back columns
		// unevenly): the width is pinned again.
		d.adoptSidebarDrag(ctx, sb.Width, total)
	}
	// seen is the sidebar width once this sync is applied. It is recorded
	// as the baseline for drag adoption only when the resize-pane really
	// ran: a sync that backed off or failed leaves no baseline (the next
	// one sets it), else a terminal resize tmux applied in its own way
	// would look like a border drag.
	seen := sb.Width
	if width := d.sidebarWidth(total); sb.Width != width && total >= width+2 {
		cmds = append(cmds, []string{"resize-pane", "-t", sb.ID, "-x", strconv.Itoa(width)})
		slotW = total - width - 1
		seen = width
	}
	d.sbSeen = sbSeen{}
	if slotW >= minSlotWidth && slotH > 0 {
		count := map[string]int{}
		for _, p := range d.panes {
			count[p.WindowID]++
		}
		for _, p := range d.panes {
			// The grid window follows the client like the main window;
			// tiles standing in for tiled sessions keep their home
			// windows slot-sized.
			if p.WindowID == d.lay.mainW || p.WindowID == d.grid.window || count[p.WindowID] != 1 {
				continue
			}
			if p.SID == "" && p.Role != tmux.RolePlaceholder && p.Role != tmux.RoleTile {
				continue
			}
			if p.Width != slotW || p.Height != slotH {
				cmds = append(cmds, resizeWindowCmds(p.WindowID, slotW, slotH)...)
			}
		}
	}
	if len(cmds) == 0 {
		d.sbSeen = sbSeen{total: total, width: seen, drags: sb.Drags, ok: true}
		return
	}
	now := time.Now()
	recent := d.resizes[:0]
	for _, t := range d.resizes {
		if now.Sub(t) < resizeWindow {
			recent = append(recent, t)
		}
	}
	d.resizes = recent
	if len(d.resizes) >= resizeBurst {
		d.logOnce("resize sync: %d batches in %v, backing off", len(d.resizes), resizeWindow)
		return
	}
	d.resizes = append(d.resizes, now)
	if _, err := d.tm.Batch(ctx, cmds...); err != nil {
		d.logOnce("resize sync: %v", err)
		return
	}
	d.sbSeen = sbSeen{total: total, width: seen, drags: sb.Drags, ok: true}
}

// On a narrow terminal the sidebar takes at most narrowSidebarShare
// percent of the main window, but no less than narrowSidebarMin cells.
const (
	narrowSidebarShare = 35
	narrowSidebarMin   = 24
)

// sidebarWidth is the sidebar width for a main window total cells wide
// (0 = unknown): the user's width (sidebarwidth.go) or ui.sidebar_width,
// narrowed on a small terminal so the slot keeps room for claude (60
// columns leave it 35, not 25).
func (d *Daemon) sidebarWidth(total int) int {
	w := d.baseSidebarWidth()
	if total > 0 {
		w = min(w, narrowLimit(total))
	}
	return w
}

// resizeWindowCmds sizes one hidden window. window-size manual is set per
// window only: `set -g window-size manual` crashes tmux 3.4.
func resizeWindowCmds(win string, w, h int) [][]string {
	return [][]string{
		{"set-option", "-w", "-t", win, "window-size", "manual"},
		{"resize-window", "-t", win, "-x", strconv.Itoa(w), "-y", strconv.Itoa(h)},
	}
}

// slotSize is the size new session windows are created with; ok is false
// when the slot is unknown or narrower than minSlotWidth.
func (d *Daemon) slotSize() (w, h int, ok bool) {
	sb, okSB := paneByID(d.panes, d.lay.sidebar)
	slot, okSlot := paneByID(d.panes, d.lay.slot)
	if !okSB || !okSlot {
		return 0, 0, false
	}
	w, h = slot.Width, slot.Height
	total := sb.Width + 1 + slot.Width
	if slot.Zoomed {
		// The zoomed slot spans the window; size for the unzoomed layout.
		total = slot.Width
		w = total - sb.Width - 1
	}
	if width := d.sidebarWidth(total); sb.Width != width && total >= width+2 {
		w = total - width - 1
	}
	return w, h, w >= minSlotWidth && h > 0
}

// respawnRole restarts a dead sidebar, placeholder or tile pane with
// exponential backoff. The daemon pane is never respawned from here: if it is dead
// while this daemon runs, this daemon is not in it, and a second daemon
// would fail to bind the socket, die and be respawned in a loop.
func (d *Daemon) respawnRole(ctx context.Context, p tmux.Pane) {
	if p.Role != tmux.RoleSidebar && p.Role != tmux.RolePlaceholder && p.Role != tmux.RoleTile {
		return
	}
	b := d.respawns[p.ID]
	if b == nil {
		b = &backoff{}
		d.respawns[p.ID] = b
	}
	now := time.Now()
	if !b.last.IsZero() && now.Sub(b.last) < b.delay {
		return
	}
	if now.Sub(b.last) > maxRespawnDelay {
		b.delay = 0
	}
	b.last = now
	b.delay = min(max(2*b.delay, time.Second), maxRespawnDelay)
	if _, err := d.tm.Run(ctx, "respawn-pane", "-k", "-t", p.ID, d.roleCommand(p.Role)); err != nil {
		d.log.Printf("respawn %s %s: %v", p.Role, p.ID, err)
		return
	}
	d.log.Printf("respawned %s pane %s (exit %d signal %d)", p.Role, p.ID, p.DeadStatus, p.DeadSignal)
}
