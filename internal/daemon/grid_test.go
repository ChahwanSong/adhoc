package daemon

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/tmux"
)

// gridWindow is the grid window id from @adhoc_gridw ("" = no grid).
func (e *testEnv) gridWindow() string {
	e.t.Helper()
	return e.global(tmux.OptGridWindow)
}

// currentWindow is the window the tmux session (and so every client) is on.
func (e *testEnv) currentWindow() string {
	e.t.Helper()
	out, err := e.tm.Run(context.Background(), "display-message", "-p", "-t", "="+tmux.DefaultSession+":", "#{window_id}")
	if err != nil {
		e.t.Fatal(err)
	}
	return strings.TrimSpace(out)
}

func panesIn(panes []tmux.Pane, win string) []tmux.Pane {
	var out []tmux.Pane
	for _, p := range panes {
		if p.WindowID == win {
			out = append(out, p)
		}
	}
	return out
}

func withRole(panes []tmux.Pane, role string) []tmux.Pane {
	var out []tmux.Pane
	for _, p := range panes {
		if p.Role == role {
			out = append(out, p)
		}
	}
	return out
}

// checkGrid asserts the grid shows want (session ids, tile order) in
// tiles tiles: the snapshot, the status indicator, the window and its
// panes, and a tile standing in for each tiled session in its home window.
func (e *testEnv) checkGrid(want []string, tiles int) string {
	e.t.Helper()
	s := e.state()
	if !slices.Equal(s.Grid, want) {
		e.t.Fatalf("snapshot grid = %v, want %v", s.Grid, want)
	}
	win := e.gridWindow()
	if win == "" {
		e.t.Fatal("no @adhoc_gridw")
	}
	if got := e.global(tmux.OptGrid); got != "▦ grid" {
		e.t.Errorf("@adhoc_grid = %q", got)
	}
	if cur := e.currentWindow(); cur != win {
		e.t.Errorf("current window %s, want the grid %s", cur, win)
	}
	panes := e.panes()
	in := panesIn(panes, win)
	if len(in) != tiles {
		e.t.Fatalf("grid window has %d panes, want %d: %+v", len(in), tiles, in)
	}
	var got []string
	for _, p := range in {
		switch {
		case p.SID != "":
			got = append(got, p.SID)
		case p.Role != tmux.RoleTile:
			e.t.Errorf("stray pane in the grid: %+v", p)
		}
		if p.WindowName != tmux.GridWindowName {
			e.t.Errorf("grid window named %q", p.WindowName)
		}
	}
	if !slices.Equal(got, want) {
		e.t.Errorf("tiled panes %v, want %v", got, want)
	}
	// Every tile outside the grid stands alone in a tiled session's home.
	for _, t := range withRole(panes, tmux.RoleTile) {
		if t.WindowID == win {
			continue
		}
		if !slices.ContainsFunc(want, func(id string) bool { return t.WindowName == "s-"+id[:8] }) {
			e.t.Errorf("tile %s in window %q stands in for no tiled session", t.ID, t.WindowName)
		}
		if n := len(panesIn(panes, t.WindowID)); n != 1 {
			e.t.Errorf("home window %s of tile %s has %d panes", t.WindowID, t.ID, n)
		}
	}
	return win
}

// checkNoGrid asserts the grid is gone without a trace: no window, no
// tile, no indicator, every session pane outside it, the main window
// current.
func (e *testEnv) checkNoGrid(old string) {
	e.t.Helper()
	if s := e.state(); len(s.Grid) != 0 {
		e.t.Errorf("snapshot grid = %v after leaving", s.Grid)
	}
	if w := e.gridWindow(); w != "" {
		e.t.Errorf("@adhoc_gridw = %q after leaving", w)
	}
	if got := e.global(tmux.OptGrid); got != "" {
		e.t.Errorf("@adhoc_grid = %q after leaving", got)
	}
	panes := e.panes()
	if in := panesIn(panes, old); len(in) != 0 {
		e.t.Errorf("grid window %s still has panes: %+v", old, in)
	}
	if tiles := withRole(panes, tmux.RoleTile); len(tiles) != 0 {
		e.t.Errorf("tiles left behind: %+v", tiles)
	}
	if cur, main := e.currentWindow(), e.global(tmux.OptMainWindow); cur != main {
		e.t.Errorf("current window %s, want main %s", cur, main)
	}
}

// TestGridShowsUpToFour: grid.toggle without ids tiles the shown session,
// then the others in order, at most four in a 2x2; explicit ids give 1x1,
// 1x2 or 2x2 (three leave a free tile); the same ids leave, others
// rebuild; more than four or unknown ids are refused.
func TestGridShowsUpToFour(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	a, b, c, dd, ee := e.newSession("a"), e.newSession("b"), e.newSession("c"), e.newSession("d"), e.newSession("e")
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: b}, nil)
	slotW, slotH := e.paneOf(b).Width, e.paneOf(b).Height

	e.mustCall(rpc.MethodGridToggle, rpc.GridParams{}, nil)
	win := e.checkGrid([]string{b, a, c, dd}, 4)
	if s := e.state(); s.Shown != "" {
		t.Errorf("shown %q while its pane is tiled", s.Shown)
	}
	if ph := e.role(tmux.RolePlaceholder); ph.WindowID != e.global(tmux.OptMainWindow) {
		t.Errorf("placeholder not back in the slot: %+v", ph)
	}
	if p := e.paneOf(ee); p.WindowID == win {
		t.Errorf("a fifth session was tiled")
	}
	// The tiles form a 2x2: two distinct columns and two distinct rows.
	tops, lefts := map[string]bool{}, map[string]bool{}
	for _, p := range panesIn(e.panes(), win) {
		out, err := e.tm.Run(context.Background(), "display-message", "-p", "-t", p.ID, "#{pane_left} #{pane_top}")
		if err != nil {
			t.Fatal(err)
		}
		l, tp, _ := strings.Cut(out, " ")
		lefts[l], tops[tp] = true, true
	}
	if len(lefts) != 2 || len(tops) != 2 {
		t.Errorf("4 tiles are not a 2x2: lefts %v tops %v", lefts, tops)
	}

	// Toggling leaves; the session the grid took from the slot returns.
	e.mustCall(rpc.MethodGridToggle, rpc.GridParams{}, nil)
	e.checkNoGrid(win)
	if s := e.state(); s.Shown != b {
		t.Errorf("after leaving, shown %q, want b", s.Shown)
	}

	e.mustCall(rpc.MethodGridToggle, rpc.GridParams{IDs: []string{"c"}}, nil)
	win = e.checkGrid([]string{c}, 1)
	if s := e.state(); s.Shown != b {
		t.Errorf("tiling a hidden session changed the shown one to %q", s.Shown)
	}
	// Other ids rebuild the grid: two tiles side by side.
	e.mustCall(rpc.MethodGridToggle, rpc.GridParams{IDs: []string{"c", "a"}}, nil)
	e.checkNoGridWindow(win)
	win = e.checkGrid([]string{c, a}, 2)
	in := panesIn(e.panes(), win)
	if in[0].Height != in[1].Height || in[0].Width+in[1].Width+1 < 80 {
		t.Errorf("2 tiles are not side by side: %+v", in)
	}
	// The same ids leave.
	e.mustCall(rpc.MethodGridToggle, rpc.GridParams{IDs: []string{a, "c"}}, nil)
	e.checkNoGrid(win)

	// Three sessions: a 2x2 with one free tile; ids may repeat.
	e.mustCall(rpc.MethodGridToggle, rpc.GridParams{IDs: []string{"a", "d", "e", "a"}}, nil)
	win = e.checkGrid([]string{a, dd, ee}, 4)
	if tiles := withRole(panesIn(e.panes(), win), tmux.RoleTile); len(tiles) != 1 {
		t.Errorf("free tiles: %+v", tiles)
	}

	for _, ids := range [][]string{{"a", "b", "c", "d", "e"}, {"nope"}} {
		if err := e.call(rpc.MethodGridToggle, rpc.GridParams{IDs: ids}, nil); err == nil {
			t.Errorf("grid.toggle %v succeeded", ids)
		}
	}
	// A refused request leaves the grid as it was.
	e.checkGrid([]string{a, dd, ee}, 4)
	e.mustCall(rpc.MethodGridToggle, rpc.GridParams{}, nil)
	e.checkNoGrid(win)
	e.checkSizes(slotW, slotH)
}

// checkNoGridWindow asserts window win is gone.
func (e *testEnv) checkNoGridWindow(win string) {
	e.t.Helper()
	if in := panesIn(e.panes(), win); len(in) != 0 {
		e.t.Errorf("old grid window %s survived: %+v", win, in)
	}
}

// TestGridToggleRestoresHomes: leaving the grid puts every pane back in
// its own home window, slot-sized, with the same pane and process (no
// relaunch); a restarted daemon adopts the grid it finds.
func TestGridToggleRestoresHomes(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	ids := []string{e.newSession("one"), e.newSession("two"), e.newSession("three")}
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: ids[0]}, nil)
	for _, id := range ids {
		e.waitReady(id)
	}
	slotW, slotH := e.paneOf(ids[0]).Width, e.paneOf(ids[0]).Height
	type home struct {
		pane, window string
		pid          int
	}
	homes := map[string]home{}
	for _, id := range ids {
		// The shown session's home window holds the placeholder.
		p := e.paneOf(id)
		homes[id] = home{p.ID, e.homeWindow(id), p.PID}
	}

	e.mustCall(rpc.MethodGridToggle, rpc.GridParams{IDs: ids}, nil)
	win := e.checkGrid(ids, 4)
	for _, id := range ids {
		p := e.paneOf(id)
		if p.ID != homes[id].pane || p.PID != homes[id].pid {
			t.Errorf("%s: tiled pane %s pid %d, want %s pid %d", id[:8], p.ID, p.PID, homes[id].pane, homes[id].pid)
		}
		if p.Width >= slotW {
			t.Errorf("%s: tile width %d not smaller than the slot's %d", id[:8], p.Width, slotW)
		}
		// The home window lives on, held by a slot-sized tile.
		in := panesIn(e.panes(), homes[id].window)
		if len(in) != 1 || in[0].Role != tmux.RoleTile || in[0].Width != slotW || in[0].Height != slotH {
			t.Errorf("%s: home window while tiled: %+v", id[:8], in)
		}
	}

	// A restarted daemon adopts the grid.
	e.stopDaemon()
	e.startDaemon()
	if got := e.state().Grid; !slices.Equal(got, ids) {
		t.Fatalf("grid after a daemon restart = %v", got)
	}

	e.mustCall(rpc.MethodGridToggle, rpc.GridParams{}, nil)
	e.checkNoGrid(win)
	for _, id := range ids {
		p := e.paneOf(id)
		want := homes[id]
		if p.ID != want.pane || p.PID != want.pid || p.Dead {
			t.Errorf("%s: pane %s pid %d dead %v after the grid, want %s pid %d", id[:8], p.ID, p.PID, p.Dead, want.pane, want.pid)
		}
		if p.WindowID != want.window || p.Width != slotW || p.Height != slotH {
			t.Errorf("%s: back in %s at %dx%d, want %s at %dx%d", id[:8], p.WindowID, p.Width, p.Height, want.window, slotW, slotH)
		}
		if n := len(e.starts(id)); n != 1 {
			t.Errorf("%s: claude started %d times", id[:8], n)
		}
	}
	// The restarted daemon does not know which session the grid took from
	// the slot, so the placeholder stays.
	if s := e.state(); s.Shown != "" {
		t.Errorf("shown %q after leaving an adopted grid", s.Shown)
	}
	e.checkSizes(slotW, slotH)
}

// TestGridKillInside: a session killed in the grid, one whose claude dies
// there, one whose pane is killed from outside, and the grid window closed
// from outside each leave placeholder tiles and no orphan pane; leaving
// returns every pane home.
func TestGridKillInside(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	a, b, c := e.newSession("a"), e.newSession("b"), e.newSession("c")
	for _, id := range []string{a, b, c} {
		e.waitReady(id)
	}
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: a}, nil)
	slotW, slotH := e.paneOf(a).Width, e.paneOf(a).Height
	e.mustCall(rpc.MethodGridToggle, rpc.GridParams{IDs: []string{a, b, c}}, nil)
	win := e.checkGrid([]string{a, b, c}, 4)

	// Kill from adhoc: b goes home first, so its tile stays.
	e.mustCall(rpc.MethodSessionKill, rpc.IDParams{ID: b}, nil)
	win = e.checkGrid([]string{a, c}, 4)
	if tiles := withRole(panesIn(e.panes(), win), tmux.RoleTile); len(tiles) != 2 {
		t.Errorf("free tiles after the kill: %+v", tiles)
	}
	for _, p := range e.panes() {
		if p.SID == b {
			t.Errorf("b's pane survived the kill: %+v", p)
		}
	}

	// claude dies in a tile: its pane goes home, the tile names it.
	e.typeLine(a, "/fake exit 3")
	e.waitState("a exited", 5*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, a)
		return v.State == string(status.Exited) && v.Dead
	})
	waitFor(t, 5*time.Second, "a's dead pane home", func() bool { return e.paneOf(a).WindowID != win })
	win = e.checkGrid([]string{c}, 4)
	labels := map[string]bool{}
	for _, tile := range withRole(panesIn(e.panes(), win), tmux.RoleTile) {
		l := e.label(tile.ID)
		labels[l] = true
		if l != "a · exited" {
			continue
		}
		// The tile stands in for a: resume targets it, and it runs the
		// exited-session card with the exit status.
		if sid := e.paneOption(tile.ID, tmux.OptTileSID); sid != a {
			t.Errorf("exited tile %s = %q, want %q", tmux.OptTileSID, sid, a)
		}
		var cmd string
		for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(25 * time.Millisecond) {
			cmd, _ = e.tm.Run(context.Background(), "display-message", "-p", "-t", tile.ID, "#{pane_start_command}")
			if strings.Contains(cmd, "--exited "+a) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("exited tile %s runs %q, want the --exited card of %s", tile.ID, cmd, a)
			}
		}
	}
	if !labels["a · exited"] {
		t.Errorf("tile labels %v lack %q", labels, "a · exited")
	}
	if p := e.paneOf(a); !p.Dead || p.WindowName != "s-"+a[:8] || p.Width != slotW || p.Height != slotH {
		t.Errorf("a's dead pane: %+v", p)
	}

	// c's pane killed from outside: its stranded tile joins the grid again.
	if _, err := e.tm.Run(context.Background(), "kill-pane", "-t", e.paneOf(c).ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "c's tile back in the grid", func() bool {
		in := panesIn(e.panes(), win)
		return len(in) == 4 && len(withRole(in, tmux.RoleTile)) == 4
	})
	if tiles := withRole(e.panes(), tmux.RoleTile); len(tiles) != 4 {
		t.Errorf("tiles outside the grid: %+v", tiles)
	}

	// Leaving with nothing tiled.
	e.mustCall(rpc.MethodGridToggle, rpc.GridParams{}, nil)
	e.checkNoGrid(win)
	if p := e.paneOf(a); !p.Dead || p.WindowName != "s-"+a[:8] {
		t.Errorf("a's dead pane after leaving: %+v", p)
	}

	// The grid window closed from outside ends the grid; the tiles left
	// in home windows go too.
	dd := e.newSession("d")
	e.waitReady(dd)
	e.mustCall(rpc.MethodGridToggle, rpc.GridParams{IDs: []string{dd}}, nil)
	win = e.checkGrid([]string{dd}, 1)
	if _, err := e.tm.Run(context.Background(), "kill-window", "-t", win); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "grid ended", func() bool { return e.gridWindow() == "" && len(e.state().Grid) == 0 })
	e.checkNoGrid(win)
	e.waitState("d not running", 5*time.Second, func(s rpc.Snapshot) bool {
		v, ok := view(s, dd)
		return ok && v.Dead
	})
	e.checkSizes(slotW, slotH)
}

// TestShowWhileGridReturnsPanes: showing a session, stepping with M-j or
// focusing the sidebar while the grid is up returns every pane home
// first; focus brings back the session the grid took from the slot.
func TestShowWhileGridReturnsPanes(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	a, b, c, dd := e.newSession("a"), e.newSession("b"), e.newSession("c"), e.newSession("d")
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: a}, nil)
	slotW, slotH := e.paneOf(a).Width, e.paneOf(a).Height
	main := e.global(tmux.OptMainWindow)

	e.mustCall(rpc.MethodGridToggle, rpc.GridParams{}, nil)
	win := e.checkGrid([]string{a, b, c, dd}, 4)
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: c}, nil)
	e.checkNoGrid(win)
	s := e.state()
	if s.Shown != c || e.paneOf(c).WindowID != main || s.Focus != rpc.FocusSlot {
		t.Errorf("after show c: shown %q focus %q, c in %s", s.Shown, s.Focus, e.paneOf(c).WindowID)
	}
	for _, id := range []string{a, b, dd} {
		if p := e.paneOf(id); p.WindowName != "s-"+id[:8] {
			t.Errorf("%s not home: %+v", id[:8], p)
		}
	}
	e.checkSizes(slotW, slotH)

	// M-j from the grid steps from the session it took out of the slot:
	// c, so d.
	e.mustCall(rpc.MethodGridToggle, rpc.GridParams{IDs: []string{"c", "b"}}, nil)
	win = e.checkGrid([]string{c, b}, 2)
	e.mustCall(rpc.MethodSessionNext, nil, nil)
	e.checkNoGrid(win)
	if s := e.state(); s.Shown != dd {
		t.Errorf("after next: shown %q, want d", s.Shown)
	}

	// Focusing the sidebar leaves the grid and shows d again.
	e.mustCall(rpc.MethodGridToggle, rpc.GridParams{IDs: []string{"a", "d"}}, nil)
	win = e.checkGrid([]string{a, dd}, 2)
	e.mustCall(rpc.MethodUIFocus, rpc.FocusParams{Target: rpc.FocusSidebar}, nil)
	e.checkNoGrid(win)
	if s := e.state(); s.Shown != dd || s.Focus != rpc.FocusSidebar {
		t.Errorf("after focus: shown %q focus %q, want d and the sidebar", s.Shown, s.Focus)
	}
	e.checkSizes(slotW, slotH)
}

func TestGridTiles(t *testing.T) {
	for n, want := range map[int]int{0: 1, 1: 1, 2: 2, 3: 4, 4: 4} {
		if got := gridTiles(n); got != want {
			t.Errorf("gridTiles(%d) = %d, want %d", n, got, want)
		}
	}
}
