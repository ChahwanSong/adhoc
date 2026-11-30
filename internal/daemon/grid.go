package daemon

// This file holds the grid view (spec §6.2, v0.4): a window named "grid"
// (its id in the global @adhoc_gridw) tiled 1x1, 1x2 or 2x2 with tile
// placeholders (`adhoc placeholder --tile`, @adhoc_role tile), into which
// up to rpc.MaxGrid session panes are swapped with the slot's chain
// technique: `swap-pane -d -s S -t T` puts the session pane S in tile T's
// place and T in S's home window, where T stands in for S until S goes
// back. Pane ids, pids and @adhoc_sid travel with the pane and nothing is
// joined or broken, so claude is resized once on the way in and once on
// the way out.
//
// Which sessions are tiled is read from tmux (the session panes in the
// grid window), so a restarted daemon adopts the grid it finds. Leaving
// (grid.toggle again, or showing or focusing anything in the main window)
// swaps every pane home, resizes the home windows to the slot size,
// selects the main window and only then kills the grid window, after
// checking that no session pane is left in it. A session pane that dies in
// a tile is swapped home at once, so the tile shows its placeholder and its
// border names the session; one killed from adhoc is swapped home before
// the kill. Either way no tile goes missing and no tile is left orphaned
// in a home window.
//
// Functions on the Daemon run with d.mu held.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/tmux"
)

// gridState is the grid view: its window and the session the grid took out
// of the slot, which leaving the grid shows again.
type gridState struct {
	window string // grid window id; "" = no grid
	prev   string // session id shown in the slot before the grid; "" = none
}

// tileCommand is the pane command of a grid tile.
func (d *Daemon) tileCommand() string {
	return claude.ShellQuote([]string{d.adhocBin, "placeholder", "--tile"})
}

// exitedTileCommand is the command of a tile standing in for session sid,
// which exited in the grid: the tile names the session, how it ended and
// how to resume it (from the daemon's snapshots).
func (d *Daemon) exitedTileCommand(sid string) string {
	return claude.ShellQuote([]string{d.adhocBin, "placeholder", "--tile", "--exited", sid})
}

// gridTiles is the number of tiles for n sessions: 1x1, 1x2 or 2x2 (three
// sessions leave one tile free).
func gridTiles(n int) int {
	switch {
	case n <= 1:
		return 1
	case n == 2:
		return 2
	}
	return rpc.MaxGrid
}

// gridLayout is the tmux layout for n tiles: side by side for two (tiled
// would stack them), else tiled (2x2 for four).
func gridLayout(n int) string {
	if n == 2 {
		return "even-horizontal"
	}
	return "tiled"
}

func (d *Daemon) gridActive() bool { return d.grid.window != "" }

// byID returns the session with exactly this id, or nil.
func (d *Daemon) byID(id string) *session {
	for _, s := range d.sessions {
		if s.rec.ID == id {
			return s
		}
	}
	return nil
}

// tiledPanes lists the session panes in the grid window in tile order.
func (d *Daemon) tiledPanes() []tmux.Pane {
	if d.grid.window == "" {
		return nil
	}
	var out []tmux.Pane
	for _, p := range d.panes {
		if p.WindowID == d.grid.window && p.SID != "" {
			out = append(out, p)
		}
	}
	return out
}

// tiledIDs lists the sessions in the grid in tile order (Snapshot.Grid).
func (d *Daemon) tiledIDs() []string {
	var ids []string
	for _, p := range d.tiledPanes() {
		ids = append(ids, p.SID)
	}
	return ids
}

// inGrid reports whether pane id is in the grid window.
func (d *Daemon) inGrid(id string) bool {
	p, ok := paneByID(d.panes, id)
	return ok && d.grid.window != "" && p.WindowID == d.grid.window
}

// onScreen reports whether s's pane is on screen: in the slot, or in a tile
// of the grid view (whose window is the current one while the grid is up).
// A result that arrives there needs no attention.
func (d *Daemon) onScreen(s *session) bool {
	return d.isShown(s) || (!s.missing && s.rec.PaneID != "" && d.inGrid(s.rec.PaneID))
}

// anchor returns the tile standing in for the session of tiled pane p in
// the session's home window.
func (d *Daemon) anchor(p tmux.Pane) (tmux.Pane, bool) {
	s := d.byID(p.SID)
	if s == nil || s.rec.WindowID == "" || s.rec.WindowID == d.grid.window || s.rec.WindowID == d.lay.mainW {
		return tmux.Pane{}, false
	}
	for _, t := range d.panes {
		if t.Role == tmux.RoleTile && t.WindowID == s.rec.WindowID {
			return t, true
		}
	}
	return tmux.Pane{}, false
}

// listPanes refreshes d.panes, logging (once) a failure.
func (d *Daemon) listPanes(ctx context.Context) {
	panes, err := d.queryPanes(ctx)
	if err != nil {
		d.logOnce("list panes: %v", err)
		return
	}
	d.panes = panes
}

// gridToggle implements grid.toggle. Without ids it leaves the grid, or
// shows the daemon's choice of sessions (gridPicks). ids naming exactly
// the tiled sessions leave the grid; other ids (re)build it with them.
// Errors are also flashed: M-w runs it from a background run-shell.
func (d *Daemon) gridToggle(ctx context.Context, ids []string) error {
	err := d.gridToggleLocked(ctx, ids)
	if err != nil {
		d.flash(ctx, "grid: "+err.Error())
	}
	return err
}

func (d *Daemon) gridToggleLocked(ctx context.Context, ids []string) error {
	if d.gridActive() && len(ids) == 0 {
		return d.leaveGrid(ctx, true)
	}
	picks, err := d.gridPicks(ctx, ids)
	if err != nil {
		return err
	}
	prev := ""
	if d.gridActive() {
		tiled := d.tiledIDs()
		same := len(tiled) == len(picks)
		for _, s := range picks {
			same = same && slices.Contains(tiled, s.rec.ID)
		}
		if same {
			return d.leaveGrid(ctx, true)
		}
		prev = d.grid.prev
		if err := d.leaveGrid(ctx, false); err != nil {
			return err
		}
	}
	return d.enterGrid(ctx, picks, prev)
}

// gridPicks chooses the sessions to tile. Explicit ids must name at most
// rpc.MaxGrid running sessions (a suspended one is started first, as show
// would). Without ids: the shown session, then those needing attention
// (attentionOrder), then the rest in the stable order, skipping sessions
// without a live pane, at most rpc.MaxGrid.
func (d *Daemon) gridPicks(ctx context.Context, ids []string) ([]*session, error) {
	var picks []*session
	add := func(s *session) {
		if s != nil && !slices.Contains(picks, s) {
			picks = append(picks, s)
		}
	}
	if len(ids) > 0 {
		for _, id := range ids {
			s, err := d.resolve(id)
			if err != nil {
				return nil, err
			}
			add(s)
		}
		if len(picks) > rpc.MaxGrid {
			return nil, fmt.Errorf("a grid holds at most %d sessions", rpc.MaxGrid)
		}
		for _, s := range picks {
			if s.missing && awaitingLaunch(s) {
				if _, err := d.ensureRunning(ctx, s, ""); err != nil {
					return nil, err
				}
			}
			switch {
			case s.suspending:
				return nil, fmt.Errorf("session %q is being suspended; try again in a moment", s.rec.Name)
			case s.missing:
				return nil, fmt.Errorf("session %q is not running; resume it first", s.rec.Name)
			case s.dead:
				return nil, fmt.Errorf("session %q has exited; resume it first", s.rec.Name)
			}
		}
		return picks, nil
	}
	live := func(s *session) bool { return s != nil && !s.missing && !s.dead && !s.suspending }
	if s := d.shownSession(); live(s) {
		add(s)
	}
	for _, id := range attentionOrder(d.buildSnapshot().Sessions) {
		if s := d.byID(id); live(s) {
			add(s)
		}
	}
	for _, s := range d.sessions {
		if live(s) {
			add(s)
		}
	}
	if len(picks) == 0 {
		return nil, errors.New("no running session to show")
	}
	return picks[:min(len(picks), rpc.MaxGrid)], nil
}

// enterGrid builds the grid window for picks (1, 2 or 4 tiles), swaps each
// session pane into a tile and selects the window, focusing the first
// tile. A shown session among picks leaves the slot first (placeholder
// chain) and is remembered as prev, the session leaving the grid shows
// again; prev is the one an earlier grid took. One tmux call does the
// swaps; on failure whatever moved goes back home.
func (d *Daemon) enterGrid(ctx context.Context, picks []*session, prev string) error {
	cmd := d.tileCommand()
	first, win, err := d.tm.NewWindow(ctx, tmux.WindowOpts{
		Session: d.lay.session, Name: tmux.GridWindowName, Command: cmd, Detached: true,
	})
	if err != nil {
		return fmt.Errorf("create grid window: %w", err)
	}
	tiles := []string{first}
	for n := gridTiles(len(picks)); len(tiles) < n; {
		out, err := d.tm.Run(ctx, "split-window", "-d", "-P", "-F", "#{pane_id}", "-t", tiles[len(tiles)-1], cmd)
		if err == nil {
			// Even the tiles out after each split so the next one has room.
			_, err = d.tm.Run(ctx, "select-layout", "-t", win, gridLayout(n))
		}
		if err != nil {
			_, _ = d.tm.Run(ctx, "kill-window", "-t", win)
			return fmt.Errorf("split grid window (terminal too small?): %w", err)
		}
		tiles = append(tiles, strings.TrimSpace(out))
	}
	// Tile order is pane index order: the tiled layout's reading order.
	out, err := d.tm.Run(ctx, "list-panes", "-t", win, "-F", "#{pane_id}")
	if err != nil {
		_, _ = d.tm.Run(ctx, "kill-window", "-t", win)
		return fmt.Errorf("list grid tiles: %w", err)
	}
	if ordered := strings.Fields(out); len(ordered) == len(tiles) {
		tiles = ordered
	}

	// The window id goes first, so a grid cut short is still found.
	cmds := [][]string{setGlobalCmd(tmux.OptGridWindow, win)}
	for _, t := range tiles {
		// An empty pane title keeps the shown session's name off the tile
		// borders (pane-border-format falls back to @adhoc_title).
		cmds = append(cmds, setPaneCmd(t, tmux.OptRole, tmux.RoleTile), setPaneCmd(t, tmux.OptTitle, ""))
	}
	cmds = append(cmds, []string{"set-option", "-w", "-t", win, "pane-border-status", "top"})
	hid := false
	if s := d.shownSession(); s != nil && slices.Contains(picks, s) {
		cmds = append(cmds, d.chain(d.lay.placeholder)...)
		prev, hid = s.rec.ID, true
	}
	for i, s := range picks {
		cmds = append(cmds, swapCmd(s.rec.PaneID, tiles[i]))
	}
	cmds = append(cmds, []string{"select-window", "-t", win}, []string{"select-pane", "-t", picks[0].rec.PaneID})
	d.grid = gridState{window: win, prev: prev}
	if _, err := d.tm.Batch(ctx, cmds...); err != nil {
		err = fmt.Errorf("grid: %w", err)
		if rerr := d.refresh(ctx); rerr != nil {
			return errors.Join(err, rerr)
		}
		return errors.Join(err, d.leaveGrid(ctx, false))
	}
	if hid {
		d.lay.slot = d.lay.placeholder
	}
	d.listPanes(ctx)
	d.redrawSoon()
	// The tiles are on screen now: their unread results have been seen.
	for _, s := range picks {
		if next := status.MarkSeen(s.info); !next.Equal(s.info) {
			s.info = next
			d.save(ctx, s)
		}
	}
	names := make([]string, len(picks))
	for i, s := range picks {
		names[i] = short(s.rec.ID)
	}
	d.log.Printf("grid %s: %s", win, strings.Join(names, " "))
	return nil
}

// leaveGrid swaps every tiled session pane back into its home window
// (through the tile standing in for it there; one whose home window is
// gone gets a new one), resizes the home windows to the slot size, selects
// the main window and kills the grid window with its tiles. restore shows
// again the session the grid took out of the slot, when nothing else is
// shown meanwhile.
func (d *Daemon) leaveGrid(ctx context.Context, restore bool) error {
	win := d.grid.window
	if win == "" {
		return nil
	}
	prev := d.grid.prev
	w, h, sized := d.slotSize()
	var cmds [][]string
	for _, p := range d.tiledPanes() {
		t, ok := d.anchor(p)
		if !ok {
			cmds = append(cmds, []string{"break-pane", "-d", "-s", p.ID, "-n", "s-" + short(p.SID)})
			continue
		}
		cmds = append(cmds, swapCmd(p.ID, t.ID), setPaneCmd(t.ID, tmux.OptLabel, ""))
		if sized {
			cmds = append(cmds, resizeWindowCmds(t.WindowID, w, h)...)
		}
	}
	if len(cmds) > 0 {
		if _, err := d.tm.Batch(ctx, cmds...); err != nil {
			d.listPanes(ctx)
			return fmt.Errorf("leave grid: %w", err)
		}
	}
	d.listPanes(ctx)
	// Killing the window kills what is in it: never with a session pane.
	exists := false
	for _, p := range d.panes {
		if p.WindowID != win {
			continue
		}
		if p.SID != "" {
			return fmt.Errorf("leave grid: session pane %s is still in the grid window", p.ID)
		}
		exists = true
	}
	// Select the main window first: a client whose current window is
	// killed moves to another one, which could be a hidden home window.
	cmds = [][]string{{"select-window", "-t", d.lay.mainW}, setGlobalCmd(tmux.OptGridWindow, "")}
	if exists {
		cmds = append(cmds, []string{"kill-window", "-t", win})
	}
	cmds = append(cmds, d.orphanTiles(win)...)
	if _, err := d.tm.Batch(ctx, cmds...); err != nil {
		d.listPanes(ctx)
		return fmt.Errorf("leave grid: %w", err)
	}
	d.grid = gridState{}
	d.listPanes(ctx)
	d.log.Printf("grid %s closed", win)
	if restore && prev != "" && d.lay.slot == d.lay.placeholder {
		if s := d.byID(prev); s != nil && !s.missing && !s.dead {
			return d.show(ctx, s)
		}
	}
	return nil
}

// orphanTiles returns kill-pane commands for the tiles outside window keep
// that stand in for no tiled session (left by a grid that is gone).
func (d *Daemon) orphanTiles(keep string) [][]string {
	anchors := map[string]bool{}
	for _, p := range d.tiledPanes() {
		if t, ok := d.anchor(p); ok {
			anchors[t.ID] = true
		}
	}
	var cmds [][]string
	for _, t := range d.panes {
		if t.Role == tmux.RoleTile && t.WindowID != keep && !anchors[t.ID] {
			cmds = append(cmds, []string{"kill-pane", "-t", t.ID})
		}
	}
	return cmds
}

// reconcileGrid repairs the grid after changes from outside, on every
// tick: a session pane that died in a tile goes home (the tile shows its
// placeholder, its border naming the session); a tile stranded in a home
// window because its session pane was killed from outside joins the grid
// again; a grid window closed from outside ends the grid and its stranded
// tiles are killed (as are tiles left with no grid at all).
func (d *Daemon) reconcileGrid(ctx context.Context) {
	win := d.grid.window
	if win == "" {
		if cmds := d.orphanTiles(""); len(cmds) > 0 {
			d.runGridRepair(ctx, "orphan tiles", cmds)
		}
		return
	}
	var inWin []tmux.Pane
	for _, p := range d.panes {
		if p.WindowID == win {
			inWin = append(inWin, p)
		}
	}
	if len(inWin) == 0 {
		d.log.Printf("grid window %s was closed", win)
		d.grid = gridState{}
		cmds := append([][]string{setGlobalCmd(tmux.OptGridWindow, ""), {"select-window", "-t", d.lay.mainW}},
			d.orphanTiles("")...)
		d.runGridRepair(ctx, "closed grid", cmds)
		return
	}
	w, h, sized := d.slotSize()
	var cmds [][]string
	paired := map[string]bool{}
	for _, p := range d.tiledPanes() {
		t, ok := d.anchor(p)
		if !ok {
			continue
		}
		paired[t.ID] = true
		if !p.Dead {
			continue
		}
		// The tile takes the session's place in the grid: its border keeps
		// the session's name, it says how the session ended (the card
		// reads the exit from the snapshots: tmux may not have the status
		// yet), and resume (OptTileSID) acts on that session while the
		// tile is active.
		name := p.SID
		if s := d.byID(p.SID); s != nil {
			name = oneLine(s.rec.Name)
		}
		cmds = append(cmds, swapCmd(p.ID, t.ID),
			setPaneCmd(t.ID, tmux.OptLabel, tmux.FormatLiteral(name)),
			setPaneCmd(t.ID, tmux.OptLabelState, " · exited"),
			setPaneCmd(t.ID, tmux.OptTileSID, p.SID),
			[]string{"respawn-pane", "-k", "-t", t.ID, d.exitedTileCommand(p.SID)})
		if sized {
			cmds = append(cmds, resizeWindowCmds(t.WindowID, w, h)...)
		}
	}
	tiles := len(inWin)
	for _, t := range d.panes {
		if t.Role != tmux.RoleTile || t.WindowID == win || paired[t.ID] {
			continue
		}
		cmds = append(cmds, []string{"join-pane", "-d", "-s", t.ID, "-t", inWin[len(inWin)-1].ID},
			setPaneCmd(t.ID, tmux.OptLabel, ""))
		tiles++
	}
	if tiles > len(inWin) {
		cmds = append(cmds, []string{"select-layout", "-t", win, gridLayout(tiles)})
	}
	if len(cmds) > 0 {
		d.runGridRepair(ctx, "repair grid", cmds)
	}
}

func (d *Daemon) runGridRepair(ctx context.Context, what string, cmds [][]string) {
	if _, err := d.tm.Batch(ctx, cmds...); err != nil {
		d.logOnce("%s: %v", what, err)
	}
	d.listPanes(ctx)
	d.redrawSoon()
}

// redrawDelays are when redrawSoon redraws the clients after a pane moved
// into the visible grid window.
var redrawDelays = []time.Duration{300 * time.Millisecond, time.Second}

// redrawSoon redraws every attached client (refresh-client) a little after
// panes were swapped into the grid window. tmux 3.4 defers resizing a pane
// moved into another window; a client redrawn before that shows the pane's
// old, larger frame, and the program's repaint after SIGWINCH does not
// always reach the client (in the e2e harness a tile returning from a home
// window stayed stale for ~3 s in 5 of 6 runs; a refresh-client 300 ms
// later fixed every run). It runs outside d.mu: refresh-client changes no
// adhoc state, and a server that is gone by then only fails the call.
func (d *Daemon) redrawSoon() {
	for _, delay := range redrawDelays {
		time.AfterFunc(delay, func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			clients, err := d.tm.ListClients(ctx)
			if err != nil {
				return
			}
			for _, c := range clients {
				if c.TTY != "" { // control-mode clients have no tty and nothing to redraw
					_, _ = d.tm.Run(ctx, "refresh-client", "-t", c.Name)
				}
			}
		})
	}
}

// loadGrid adopts the grid window a previous daemon left (@adhoc_gridw).
// It runs at startup before observe, so tiled panes are not mistaken for
// home windows.
func (d *Daemon) loadGrid(ctx context.Context) {
	out, err := d.tm.Run(ctx, "show-options", "-gqv", tmux.OptGridWindow)
	win := strings.TrimSpace(out)
	if err != nil || win == "" {
		return
	}
	for _, p := range d.panes {
		if p.WindowID == win && p.WindowName == tmux.GridWindowName {
			d.grid = gridState{window: win}
			d.log.Printf("adopted grid window %s", win)
			return
		}
	}
	if _, err := d.tm.Run(ctx, "set-option", "-g", tmux.OptGridWindow, ""); err != nil {
		d.logOnce("clear %s: %v", tmux.OptGridWindow, err)
	}
}

// gridIndicator is the status-line text while the grid is up ("▦ grid").
func (d *Daemon) gridIndicator() string {
	if !d.gridActive() {
		return ""
	}
	return tmux.FormatLiteral(strings.TrimSpace(d.icons.Grid + " grid"))
}
