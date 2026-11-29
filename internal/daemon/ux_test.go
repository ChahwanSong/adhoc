package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/store"
	"github.com/ChahwanSong/adhoc/internal/tmux"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

func names(s rpc.Snapshot) string {
	var out []string
	for _, v := range s.Sessions {
		out = append(out, v.Name)
	}
	return strings.Join(out, ",")
}

// TestKillShownShowsNeighbour: killing the shown session shows the next
// session in order (else the previous one), skipping sessions show cannot
// display, in the same swap; killing a hidden one leaves the slot alone.
func TestKillShownShowsNeighbour(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	a, b, c, dd := e.newSession("a"), e.newSession("b"), e.newSession("c"), e.newSession("d")
	slot := e.role(tmux.RolePlaceholder)
	ctx := context.Background()

	// c loses its window from outside: not running, so not showable.
	if _, err := e.tm.Run(ctx, "kill-window", "-t", e.homeWindow(c)); err != nil {
		t.Fatal(err)
	}
	e.waitState("c not running", 5*time.Second, func(s rpc.Snapshot) bool {
		v, ok := view(s, c)
		return ok && v.Dead && v.Detail == detailNotRunning
	})

	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: b}, nil)
	e.mustCall(rpc.MethodSessionKill, rpc.IDParams{ID: dd}, nil) // hidden: slot untouched
	if s := e.state(); s.Shown != b {
		t.Fatalf("killing a hidden session changed the shown one to %q", s.Shown)
	}

	// b's next is c (not running, skipped), then nothing: the previous, a.
	e.mustCall(rpc.MethodSessionKill, rpc.IDParams{ID: b}, nil)
	s := e.state()
	if s.Shown != a || e.global(tmux.OptShown) != e.paneOf(a).ID {
		t.Fatalf("after killing b: shown %q (want a), slot %s", s.Shown, e.global(tmux.OptShown))
	}
	if pa := e.paneOf(a); pa.WindowID != e.global(tmux.OptMainWindow) {
		t.Errorf("a's pane is not in the main window: %+v", pa)
	}
	ph := e.role(tmux.RolePlaceholder)
	if ph.WindowID == e.global(tmux.OptMainWindow) {
		t.Errorf("placeholder still in the main window")
	}
	for _, p := range e.panes() {
		if p.SID == b {
			t.Errorf("b's pane survived: %+v", p)
		}
	}
	e.checkSizes(slot.Width, slot.Height)

	// a's neighbour is c, which cannot be shown: the placeholder returns.
	e.mustCall(rpc.MethodSessionKill, rpc.IDParams{ID: a}, nil)
	if s := e.state(); s.Shown != "" || e.global(tmux.OptShown) != e.role(tmux.RolePlaceholder).ID {
		t.Errorf("after killing a: shown %q, slot %s", s.Shown, e.global(tmux.OptShown))
	}
	e.checkSizes(slot.Width, slot.Height)
}

type orderStep struct {
	method string
	params any
	want   string // session names in snapshot order
}

// runOrderSteps creates sessions a..d and applies steps, checking the
// order and the 1-based indexes after each one.
func runOrderSteps(t *testing.T, e *testEnv, steps []orderStep) {
	t.Helper()
	for _, n := range []string{"a", "b", "c", "d"} {
		e.newSession(n)
	}
	for i, st := range steps {
		e.mustCall(st.method, st.params, nil)
		s := e.state()
		if got := names(s); got != st.want {
			t.Fatalf("step %d %s %+v: order %s, want %s", i, st.method, st.params, got, st.want)
		}
		for k, v := range s.Sessions {
			if v.Index != k+1 {
				t.Errorf("step %d: %s has index %d at position %d", i, v.Name, v.Index, k+1)
			}
		}
	}
}

// TestPinOrder: pinned sessions come first; a newly pinned one joins the
// end of the pinned group, an unpinned one heads the rest; the order
// survives a daemon restart.
func TestPinOrder(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	runOrderSteps(t, e, []orderStep{
		{rpc.MethodSessionPin, rpc.PinParams{ID: "c", Pinned: true}, "c,a,b,d"},
		{rpc.MethodSessionPin, rpc.PinParams{ID: "b", Pinned: true}, "c,b,a,d"},
		{rpc.MethodSessionPin, rpc.PinParams{ID: "b", Pinned: true}, "c,b,a,d"}, // no-op
		{rpc.MethodSessionPin, rpc.PinParams{ID: "c", Pinned: false}, "b,c,a,d"},
		{rpc.MethodSessionPin, rpc.PinParams{ID: "d", Pinned: true}, "b,d,c,a"},
	})
	if s := e.state(); !s.Sessions[0].Pinned || !s.Sessions[1].Pinned || s.Sessions[2].Pinned {
		t.Errorf("pinned flags: %+v", s.Sessions)
	}
	if err := e.call(rpc.MethodSessionPin, rpc.PinParams{ID: "nope", Pinned: true}, nil); err == nil {
		t.Error("pinning an unknown session succeeded")
	}
	e.stopDaemon()
	e.startDaemon()
	if got := names(e.state()); got != "b,d,c,a" {
		t.Errorf("order after a daemon restart = %s", got)
	}
}

// TestMoveSwapsWithinGroup: J/K (session.move) swap a session with its
// neighbour inside its group (pinned or not), stop at the group's ends and
// persist.
func TestMoveSwapsWithinGroup(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	runOrderSteps(t, e, []orderStep{
		{rpc.MethodSessionPin, rpc.PinParams{ID: "c", Pinned: true}, "c,a,b,d"},
		{rpc.MethodSessionMove, rpc.MoveParams{ID: "d", Delta: -1}, "c,a,d,b"},
		{rpc.MethodSessionMove, rpc.MoveParams{ID: "a", Delta: -5}, "c,a,d,b"}, // top of its group
		{rpc.MethodSessionMove, rpc.MoveParams{ID: "c", Delta: 1}, "c,a,d,b"},  // alone among pinned
		{rpc.MethodSessionMove, rpc.MoveParams{ID: "a", Delta: 2}, "c,d,b,a"},
		{rpc.MethodSessionPin, rpc.PinParams{ID: "b", Pinned: true}, "c,b,d,a"},
		{rpc.MethodSessionMove, rpc.MoveParams{ID: "b", Delta: -1}, "b,c,d,a"},
		{rpc.MethodSessionMove, rpc.MoveParams{ID: "d", Delta: -1}, "b,c,d,a"}, // never into the pinned group
	})
	if err := e.call(rpc.MethodSessionMove, rpc.MoveParams{ID: "nope", Delta: 1}, nil); err == nil {
		t.Error("moving an unknown session succeeded")
	}
	e.stopDaemon()
	e.startDaemon()
	if got := names(e.state()); got != "b,c,d,a" {
		t.Errorf("order after a daemon restart = %s", got)
	}
}

// TestThemeSwitchLive: ui.theme restyles the running tmux server (status
// line, borders) without touching bindings, pushes the theme in snapshots,
// persists across daemon restarts, and yields again once config.toml's
// ui.theme is edited.
func TestThemeSwitchLive(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	if got := e.state().Theme; got != "tokyonight" {
		t.Fatalf("initial snapshot theme = %q", got)
	}
	before := e.global("status-style")
	bindBefore, _ := e.tm.Run(context.Background(), "list-keys", "-T", "root")

	sub, err := rpc.Dial(e.p.CtlSocket, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	ch, err := sub.Subscribe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	<-ch // current snapshot

	e.mustCall(rpc.MethodUITheme, rpc.ThemeParams{Name: "Light"}, nil)
	light := theme.ByName("light").TmuxColors()
	if got := e.global("status-style"); got == before || !strings.Contains(got, light.Fg) {
		t.Errorf("status-style after switching to light = %q (before %q)", got, before)
	}
	if got := e.global("pane-active-border-style"); !strings.Contains(got, light.Accent) {
		t.Errorf("pane-active-border-style = %q, want accent %s", got, light.Accent)
	}
	if got, _ := e.tm.Run(context.Background(), "list-keys", "-T", "root"); got != bindBefore {
		t.Errorf("bindings changed by the theme switch")
	}
	deadline := time.After(5 * time.Second)
	for pushed := false; !pushed; {
		select {
		case s := <-ch:
			pushed = s.Theme == "light"
		case <-deadline:
			t.Fatal("no snapshot with theme light was pushed")
		}
	}
	if _, err := os.Stat(filepath.Join(e.p.DataDir, stylesFile)); err != nil {
		t.Errorf("styles file: %v", err)
	}

	if err := e.call(rpc.MethodUITheme, rpc.ThemeParams{Name: "solarized"}, nil); err == nil ||
		!strings.Contains(err.Error(), "catppuccin") {
		t.Errorf("unknown theme: err = %v, want the list of themes", err)
	}
	if got := e.state().Theme; got != "light" {
		t.Errorf("a failed switch changed the theme to %q", got)
	}

	// The choice survives a daemon restart, and the daemon restyles tmux
	// even when the server's conf has the configured theme.
	e.mustCall(rpc.MethodUITheme, rpc.ThemeParams{Name: "contrast"}, nil)
	e.stopDaemon()
	if _, err := e.tm.Run(context.Background(), "source-file", e.p.TmuxConf); err != nil {
		t.Fatal(err)
	}
	e.startDaemon()
	if got := e.state().Theme; got != "contrast" {
		t.Errorf("theme after a daemon restart = %q, want contrast", got)
	}
	if got := e.global("status-style"); !strings.Contains(got, theme.ByName("contrast").TmuxColors().Fg) {
		t.Errorf("status-style after restart = %q", got)
	}

	// Editing config.toml's ui.theme overrides the runtime choice.
	e.stopDaemon()
	e.cfg.UI.Theme = "catppuccin"
	e.startDaemon()
	if got := e.state().Theme; got != "catppuccin" {
		t.Errorf("theme after config edit = %q, want catppuccin", got)
	}
	st, err := store.Open(e.p.DBFile)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if got := ActiveTheme(context.Background(), st, "catppuccin"); got != "catppuccin" {
		t.Errorf("ActiveTheme = %q", got)
	}
	// Choosing the configured theme again drops the override.
	e.mustCall(rpc.MethodUITheme, rpc.ThemeParams{Name: "light"}, nil)
	if got := ActiveTheme(context.Background(), st, "catppuccin"); got != "light" {
		t.Errorf("ActiveTheme after a switch = %q, want light", got)
	}
	e.mustCall(rpc.MethodUITheme, rpc.ThemeParams{Name: "catppuccin"}, nil)
	if _, err := st.GetKV(context.Background(), kvTheme); err == nil {
		t.Errorf("runtime theme still stored after choosing the configured one")
	}
}

func TestActiveThemeWithoutStore(t *testing.T) {
	if got := ActiveTheme(context.Background(), nil, "LIGHT"); got != "light" {
		t.Errorf("ActiveTheme(nil, LIGHT) = %q", got)
	}
	if got := ActiveTheme(context.Background(), nil, "bogus"); got != theme.DefaultName {
		t.Errorf("ActiveTheme(nil, bogus) = %q", got)
	}
}
