package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/tmux"
)

func (e *testEnv) sidebarWidth(p rpc.SidebarWidthParams) rpc.SidebarWidthResult {
	e.t.Helper()
	var res rpc.SidebarWidthResult
	e.mustCall(rpc.MethodUISidebarWidth, p, &res)
	return res
}

// TestSidebarWidthPersisted (v0.10.5): ui.sidebarWidth changes the width
// within its bounds and resizes the sidebar and the hidden windows at
// once; the choice survives a daemon restart and wins over a changed
// [ui] sidebar_width until Reset.
func TestSidebarWidthPersisted(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	e.newSession("a")
	e.checkSidebarSizes(34, 200-34-1, 50-borderRows)

	if r := e.sidebarWidth(rpc.SidebarWidthParams{Delta: 2}); r.Effective != 36 || r.Width != 36 || !r.Custom ||
		r.Default != 34 || r.Min != 20 || r.Max != 70 {
		t.Errorf("wider: %+v", r)
	}
	e.checkSidebarSizes(36, 200-36-1, 50-borderRows)
	if r := e.sidebarWidth(rpc.SidebarWidthParams{Delta: -40}); r.Effective != 20 {
		t.Errorf("much narrower: %+v, want the minimum 20", r)
	}
	// 35% of a 200-column window is the widest.
	if r := e.sidebarWidth(rpc.SidebarWidthParams{Width: 300}); r.Effective != 70 {
		t.Errorf("width 300: %+v, want 70", r)
	}
	if r := e.sidebarWidth(rpc.SidebarWidthParams{Delta: 2}); r.Effective != 70 {
		t.Errorf("wider at the widest: %+v", r)
	}
	e.sidebarWidth(rpc.SidebarWidthParams{Width: 50})
	e.checkSidebarSizes(50, 200-50-1, 50-borderRows)

	// A daemon restart keeps it, also with another configured width.
	e.stopDaemon()
	e.cfg.UI.SidebarWidth = 30
	e.startDaemon()
	if r := e.sidebarWidth(rpc.SidebarWidthParams{}); r.Width != 50 || r.Default != 30 || !r.Custom {
		t.Errorf("after a restart: %+v", r)
	}
	e.checkSidebarSizes(50, 200-50-1, 50-borderRows)

	// A narrow window narrows it (35%), and gives it back when wide again.
	mainW := e.global(tmux.OptMainWindow)
	resize := func(w, h int) {
		t.Helper()
		if _, err := e.tm.Run(context.Background(), "resize-window", "-t", mainW, "-x", fmt.Sprint(w), "-y", fmt.Sprint(h)); err != nil {
			t.Fatal(err)
		}
	}
	resize(100, 30)
	e.checkSidebarSizes(35, 100-35-1, 30-borderRows)
	resize(200, 50)
	e.checkSidebarSizes(50, 200-50-1, 50-borderRows)
	if r := e.sidebarWidth(rpc.SidebarWidthParams{}); r.Width != 50 {
		t.Errorf("a narrow window changed the chosen width: %+v", r)
	}

	// Reset: the configured width again, and the stored choice is gone.
	if r := e.sidebarWidth(rpc.SidebarWidthParams{Reset: true}); r.Width != 30 || r.Custom {
		t.Errorf("reset: %+v", r)
	}
	e.checkSidebarSizes(30, 200-30-1, 50-borderRows)
	if _, err := e.d.st.GetKV(context.Background(), kvSidebarWidth); err == nil {
		t.Error("the stored width outlived the reset")
	}
	e.stopDaemon()
	e.startDaemon()
	if r := e.sidebarWidth(rpc.SidebarWidthParams{}); r.Width != 30 || r.Custom {
		t.Errorf("after reset and restart: %+v", r)
	}
}

// TestSidebarDragAdopted (v0.10.5): a sidebar width changed by hand (the
// mouse drag of the border runs resize-pane) while the window keeps its
// width is adopted and persisted instead of snapped back; out of bounds it
// is clamped.
func TestSidebarDragAdopted(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	e.newSession("a")
	e.checkSidebarSizes(34, 200-34-1, 50-borderRows)
	drag := e.dragSidebar
	drag(44)
	waitFor(t, 5*time.Second, "the dragged width adopted", func() bool {
		return e.sidebarWidth(rpc.SidebarWidthParams{}).Width == 44
	})
	time.Sleep(4 * tickInterval)
	e.checkSidebarSizes(44, 200-44-1, 50-borderRows)

	drag(120) // wider than 35% of the window: clamped to 70
	waitFor(t, 5*time.Second, "a too wide drag clamped", func() bool {
		return e.sidebarWidth(rpc.SidebarWidthParams{}).Width == 70
	})
	e.checkSidebarSizes(70, 200-70-1, 50-borderRows)
	drag(5)
	e.checkSidebarSizes(20, 200-20-1, 50-borderRows)

	e.stopDaemon()
	e.startDaemon()
	if r := e.sidebarWidth(rpc.SidebarWidthParams{}); r.Width != 20 {
		t.Errorf("dragged width after a restart: %+v", r)
	}
}

// dragSidebar resizes the sidebar to w columns the way a mouse drag of
// its border does: the MouseDrag1Border binding of the generated tmux.conf
// runs resize-pane -M and counts the drag in the window (tmux.OptDrags).
func (e *testEnv) dragSidebar(w int) {
	e.t.Helper()
	// One tmux command list, as in the binding: a sync must not see the
	// resize without the count.
	if _, err := e.tm.Batch(context.Background(),
		[]string{"resize-pane", "-t", e.role(tmux.RoleSidebar).ID, "-x", fmt.Sprint(w)},
		[]string{"set", "-wF", "-t", e.global(tmux.OptMainWindow), tmux.OptDrags, "#{e|+:#{" + tmux.OptDrags + "},1}"},
	); err != nil {
		e.t.Fatal(err)
	}
}

// resizeMain resizes the main window (as a terminal resize does).
func (e *testEnv) resizeMain(w, h int) {
	e.t.Helper()
	if _, err := e.tm.Run(context.Background(), "resize-window", "-t", e.global(tmux.OptMainWindow),
		"-x", fmt.Sprint(w), "-y", fmt.Sprint(h)); err != nil {
		e.t.Fatal(err)
	}
}

// TestSidebarWidthKeysNarrowWindow (v0.10.5 review): in a window narrow
// enough to narrow the sidebar, > (and the palette's wider) must not save
// the narrowed width, < moves 2 columns from the width in effect, and Max
// is never below the width in effect.
func TestSidebarWidthKeysNarrowWindow(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	e.newSession("a")
	e.checkSidebarSizes(34, 200-34-1, 50-borderRows)

	// 80 columns: 35% = 28 narrows the default 34; > cannot widen it.
	e.resizeMain(80, 30)
	e.checkSidebarSizes(28, 80-28-1, 30-borderRows)
	if r := e.sidebarWidth(rpc.SidebarWidthParams{Delta: 2}); r.Custom || r.Width != 34 || r.Effective != 28 || r.Max < r.Effective {
		t.Errorf("> at 80 columns: %+v, want nothing saved", r)
	}
	// 60 columns: the narrow minimum 24 is above maxSidebarFor(60) = 20.
	e.resizeMain(60, 30)
	e.checkSidebarSizes(24, 60-24-1, 30-borderRows)
	if r := e.sidebarWidth(rpc.SidebarWidthParams{Delta: 2}); r.Custom || r.Effective != 24 || r.Max < r.Effective {
		t.Errorf("> at 60 columns: %+v, want nothing saved and Max >= Effective", r)
	}
	if r := e.sidebarWidth(rpc.SidebarWidthParams{Delta: -2}); !r.Custom || r.Width != 22 || r.Effective != 22 {
		t.Errorf("< at 60 columns: %+v, want 22 (2 narrower than 24)", r)
	}
	e.checkSidebarSizes(22, 60-22-1, 30-borderRows)
	e.resizeMain(200, 50)
	e.checkSidebarSizes(22, 200-22-1, 50-borderRows)

	// A stored width above what a narrow window allows stays stored.
	e.sidebarWidth(rpc.SidebarWidthParams{Width: 44})
	e.resizeMain(100, 30)
	e.checkSidebarSizes(35, 100-35-1, 30-borderRows)
	if r := e.sidebarWidth(rpc.SidebarWidthParams{Delta: 2}); r.Width != 44 || r.Effective != 35 {
		t.Errorf("> at 100 columns with 44 stored: %+v, want 44 kept", r)
	}
	e.resizeMain(200, 50)
	e.checkSidebarSizes(44, 200-44-1, 50-borderRows)
}

// TestSidebarDragNarrowWindow (v0.10.5 review): a drag of the border to a
// wider sidebar in a window under 65 columns (where maxSidebarFor is below
// the automatic narrow width) must not store a narrower width.
func TestSidebarDragNarrowWindow(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	e.newSession("a")
	e.resizeMain(60, 30)
	e.checkSidebarSizes(24, 60-24-1, 30-borderRows)
	time.Sleep(4 * tickInterval) // the sync recorded its baseline
	e.dragSidebar(30)
	time.Sleep(4 * tickInterval)
	e.checkSidebarSizes(24, 60-24-1, 30-borderRows)
	if r := e.sidebarWidth(rpc.SidebarWidthParams{}); r.Custom {
		t.Errorf("a wider drag at 60 columns stored %+v", r)
	}
	e.resizeMain(200, 50)
	e.checkSidebarSizes(34, 200-34-1, 50-borderRows)
}

// TestSidebarResizeDuringBackoff (v0.10.5 review): a terminal resize while
// the resize sync backs off (or after a failed batch) leaves the sidebar
// where tmux put it; the next sync must re-pin it, not adopt it as a
// border drag.
func TestSidebarResizeDuringBackoff(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	e.newSession("a")
	e.checkSidebarSizes(34, 200-34-1, 50-borderRows)
	time.Sleep(4 * tickInterval)
	e.d.mu.Lock()
	now := time.Now()
	for range resizeBurst {
		e.d.resizes = append(e.d.resizes, now)
	}
	e.d.mu.Unlock()
	e.resizeMain(150, 50)
	time.Sleep(resizeWindow + 4*tickInterval)
	if r := e.sidebarWidth(rpc.SidebarWidthParams{}); r.Custom || r.Width != 34 {
		t.Errorf("a terminal resize during the back-off was adopted: %+v", r)
	}
	e.checkSidebarSizes(34, 150-34-1, 50-borderRows)
}

func TestMaxSidebarFor(t *testing.T) {
	for _, c := range []struct{ total, want int }{
		{0, MaxSidebarWidth}, {200, 70}, {300, 80}, {100, 35}, {60, 20}, {40, 20},
	} {
		if got := maxSidebarFor(c.total); got != c.want {
			t.Errorf("maxSidebarFor(%d) = %d, want %d", c.total, got, c.want)
		}
	}
}

// TestSidebarTerminalJiggleNotAdopted (v0.10.5 re-review): a terminal
// resize that ends at the width it started from within one status tick
// (narrower one column at a time, then back in one step: tmux 3.4 hands
// the columns back unevenly) leaves the window as wide as before but the
// sidebar narrower. No border was dragged (tmux.OptDrags did not move):
// the width is pinned again, not stored as the user's.
func TestSidebarTerminalJiggleNotAdopted(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	e.newSession("a")
	e.checkSidebarSizes(34, 200-34-1, 50-borderRows)
	time.Sleep(4 * tickInterval)
	// Hold d.mu so no tick (and so no resize sync) runs in between, as
	// when the excursion is faster than a tick.
	e.d.mu.Lock()
	for _, w := range []int{199, 198, 197, 200} {
		e.resizeMain(w, 50)
	}
	e.d.mu.Unlock()
	time.Sleep(4 * tickInterval)
	if r := e.sidebarWidth(rpc.SidebarWidthParams{}); r.Custom {
		t.Errorf("a terminal resize back to the same width was adopted as a border drag: %+v", r)
	}
	e.checkSidebarSizes(34, 200-34-1, 50-borderRows)
}

// TestSidebarResizeWhileZoomedNotAdopted (v0.10.5 re-review): a terminal
// resize away and back while the slot is zoomed (M-z), however slow, must
// not look like a border drag once the slot is unzoomed.
func TestSidebarResizeWhileZoomedNotAdopted(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	e.newSession("a")
	e.checkSidebarSizes(34, 200-34-1, 50-borderRows)
	time.Sleep(4 * tickInterval)
	e.d.mu.Lock()
	slot := e.d.lay.slot
	e.d.mu.Unlock()
	zoom := func() {
		t.Helper()
		if _, err := e.tm.Run(context.Background(), "resize-pane", "-Z", "-t", slot); err != nil {
			t.Fatal(err)
		}
	}
	zoom()
	time.Sleep(2 * tickInterval)
	for _, w := range []int{199, 198, 197, 200} {
		e.resizeMain(w, 50)
		time.Sleep(2 * tickInterval) // the syncs run, and skip (zoomed)
	}
	zoom() // unzoom
	time.Sleep(4 * tickInterval)
	if r := e.sidebarWidth(rpc.SidebarWidthParams{}); r.Custom {
		t.Errorf("a terminal resize during a zoom was adopted as a border drag: %+v", r)
	}
	e.checkSidebarSizes(34, 200-34-1, 50-borderRows)
}
