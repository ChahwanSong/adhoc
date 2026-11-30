//go:build e2e

package e2e

// v0.4 UX end to end: palette, help, sidebar filter/pin/reorder, grid,
// runtime themes, Hangul-mode keys, kill showing the neighbour and the
// new-session form's recent directories and Tab completion.

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/tmux"
)

const (
	palettePrompt = "search sessions, actions, folders…" // empty palette query
	helpPrompt    = "type to search keys and tips"       // empty help search
)

// sessionNames lists the snapshot's session names in sidebar order.
func sessionNames(s rpc.Snapshot) string {
	var out []string
	for _, v := range s.Sessions {
		out = append(out, v.Name)
	}
	return strings.Join(out, ",")
}

func namesAre(want string) func(rpc.Snapshot) bool {
	return func(s rpc.Snapshot) bool { return sessionNames(s) == want }
}

// selectedName returns which of names is on the sidebar's selected row
// (the one drawn with the ▌ bar), or "".
func selectedName(sidebar string, names ...string) string {
	for _, l := range strings.Split(sidebar, "\n") {
		if !strings.Contains(l, "▌") {
			continue
		}
		for _, n := range names {
			if strings.Contains(l, " "+n) {
				return n
			}
		}
	}
	return ""
}

// focusSidebar focuses the sidebar with key and waits until it draws
// every session row (keys sent before its first snapshot would be queued,
// but the tests read the rows).
func focusSidebar(h *Harness, key string, names ...string) {
	h.t.Helper()
	h.Keys(key)
	h.WaitState(func(s rpc.Snapshot) bool { return s.Focus == rpc.FocusSidebar }, 5*time.Second)
	h.WaitSidebar("every session row", 5*time.Second, func(s string) bool {
		for _, n := range names {
			if !strings.Contains(s, n) {
				return false
			}
		}
		return true
	})
}

// waitSelected waits until the sidebar's selected row is name's.
func waitSelected(h *Harness, name string, names ...string) {
	h.t.Helper()
	h.WaitSidebar("the selection on "+name, 5*time.Second, func(s string) bool {
		return selectedName(s, names...) == name
	})
}

// waitGone waits until the screen no longer contains substr (a popup
// closed).
func waitGone(h *Harness, substr string) {
	h.t.Helper()
	h.WaitFor("the screen to lose "+substr, 10*time.Second, func() bool {
		return !strings.Contains(h.Screen(), substr)
	})
}

var paletteCountRE = regexp.MustCompile(`(\d+)/\d+\s*$`)

// paletteHits reads the match count ("n/m") on the palette's query line,
// or -1. Only the text between the ❯ prompt and the popup's right border
// counts: the panes around the popup share the screen row.
func paletteHits(screen string) int {
	for _, l := range strings.Split(screen, "\n") {
		i := strings.Index(l, "❯")
		if i < 0 {
			continue
		}
		rest := l[i:]
		if j := strings.Index(rest, "│"); j >= 0 {
			rest = rest[:j]
		}
		if m := paletteCountRE.FindStringSubmatch(rest); m != nil {
			n, _ := strconv.Atoi(m[1])
			return n
		}
	}
	return -1
}

// openPalette opens the palette with key and waits for its empty query.
func openPalette(h *Harness, key string) {
	h.t.Helper()
	h.Keys(key)
	h.WaitScreen(palettePrompt, 10*time.Second)
}

// TestPaletteJump: M-x, part of a name, Enter shows that session.
func TestPaletteJump(t *testing.T) {
	h := New(t)
	_ = h.NewSession("alpha-api")
	beta := h.NewSession("beta-web")
	_ = h.NewSession("gamma-ops")
	h.WaitScreen("fakeclaude gamma-ops", 10*time.Second)

	openPalette(h, "M-x")
	h.WaitScreen(" commands ", 5*time.Second) // popup title
	h.Type("bweb")
	// beta-web and, since v0.10, its "Suspend session" item (the name in
	// the subtitle, which ranks below a title match). Enter below proves
	// the session ranks first.
	h.WaitFor("beta-web to rank first", 5*time.Second, func() bool {
		s := h.Screen()
		n := paletteHits(s)
		return strings.Contains(s, "bweb") && n >= 1 && n <= 2
	})
	h.Keys("Enter")
	h.WaitState(shownIs(beta), 10*time.Second)
	h.WaitScreen("fakeclaude beta-web", 10*time.Second)
	waitGone(h, " commands ")

	// Esc closes without doing anything; the Hangul-mode key opens it too.
	openPalette(h, "M-ㅌ")
	h.Keys("Escape")
	waitGone(h, palettePrompt)
	if s := h.State(); s.Shown != beta {
		t.Errorf("esc changed the shown session to %q", s.Shown)
	}
}

// TestPaletteChoseong: initial consonants typed in Hangul mode ("ㄹㅍ")
// find "리포트-gpu".
func TestPaletteChoseong(t *testing.T) {
	h := New(t)
	report := h.NewSession("리포트-gpu")
	notes := h.NewSession("notes")
	h.WaitState(shownIs(notes), 10*time.Second)

	openPalette(h, "M-x")
	h.Type("ㄹㅍ")
	// The session ranks first (a title match); its "Suspend session" item
	// (v0.10, the name in the subtitle) may follow. Enter below proves the
	// ranking.
	h.WaitFor("the 리포트-gpu match", 5*time.Second, func() bool {
		s := h.Screen()
		n := paletteHits(s)
		return strings.Contains(s, "ㄹㅍ") && n >= 1 && n <= 2 && strings.Contains(s, "리포트-gpu")
	})
	h.Keys("Enter")
	h.WaitState(shownIs(report), 10*time.Second)
	h.WaitScreen("fakeclaude 리포트-gpu", 10*time.Second)
}

// TestHelpOpens: M-/ and M-? open the searchable help overlay; Esc clears
// the search, then closes it.
func TestHelpOpens(t *testing.T) {
	h := New(t)
	h.Keys("M-/")
	screen := h.WaitScreen(helpPrompt, 10*time.Second)
	for _, want := range []string{" help ", "GLOBAL", "command palette"} {
		if !strings.Contains(screen, want) {
			t.Errorf("help lacks %q:\n%s", want, screen)
		}
	}
	// Hangul-mode typing searches like QWERTY: ㅇㄷㅅㅁㅊㅗ is "detach".
	h.Type("ㅇㄷㅅㅁㅊㅗ")
	h.WaitFor("the detach row", 5*time.Second, func() bool {
		s := h.Screen()
		return strings.Contains(s, "detach") && !strings.Contains(s, "command palette")
	})
	h.Keys("Escape")
	h.WaitScreen(helpPrompt, 5*time.Second)
	h.Keys("Escape")
	waitGone(h, helpPrompt)

	h.Keys("M-?")
	h.WaitScreen(helpPrompt, 10*time.Second)
	h.Keys("Enter")
	waitGone(h, helpPrompt)
}

// TestFilterAndPin: the sidebar filter narrows the rows, p pins the
// selected session to the top, J/K reorder within the group.
func TestFilterAndPin(t *testing.T) {
	h := New(t)
	ids := map[string]string{}
	for _, n := range []string{"one", "two", "three"} {
		ids[n] = h.NewSession(n)
	}
	focusSidebar(h, "M-s", "one", "two", "three")

	h.Keys("/")
	h.Type("thr")
	h.WaitSidebar("only three", 5*time.Second, func(s string) bool {
		return strings.Contains(s, "three") && !strings.Contains(s, " two") && strings.Contains(s, "1/3")
	})
	h.Keys("Enter") // keep the filter, leave the input
	h.Keys("p")
	h.WaitState(func(s rpc.Snapshot) bool {
		return sessionNames(s) == "three,one,two" && s.Sessions[0].Pinned
	}, 5*time.Second)
	h.WaitSidebar("the pin marker", 5*time.Second, func(s string) bool { return strings.Contains(s, "three ▪") })

	h.Keys("Escape") // clears the filter; the cursor stays on three
	h.WaitSidebar("every row again", 5*time.Second, func(s string) bool { return strings.Contains(s, " two") })
	waitSelected(h, "three", "one", "two", "three")

	// two is last; K moves it above one (both unpinned), not above three.
	h.Keys("G")
	waitSelected(h, "two", "one", "two", "three")
	h.Keys("K")
	h.WaitState(namesAre("three,two,one"), 5*time.Second)
	h.Keys("K")
	time.Sleep(300 * time.Millisecond)
	if got := sessionNames(h.State()); got != "three,two,one" {
		t.Errorf("K crossed into the pinned group: %s", got)
	}
	// Unpinning puts three at the top of the unpinned rows.
	h.Keys("Home", "p")
	h.WaitState(func(s rpc.Snapshot) bool { return !s.Sessions[0].Pinned }, 5*time.Second)
	if s := h.State(); sessionNames(s) != "three,two,one" || s.Sessions[0].Index != 1 {
		t.Errorf("after unpin: %s", sessionNames(s))
	}
}

func globalOpt(h *Harness, name string) string {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := h.Inner.Run(ctx, "show-options", "-gv", name)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// checkNoGrid verifies the grid is gone: no grid window or tiles, every
// session pane outside it, the shown one in the main window.
func checkNoGrid(t *testing.T, h *Harness, gridW string) {
	t.Helper()
	h.WaitFor("the grid window to close", 5*time.Second, func() bool { return globalOpt(h, tmux.OptGridWindow) == "" })
	mainW := globalOpt(h, tmux.OptMainWindow)
	shown := h.State().Shown
	for _, p := range h.Panes() {
		if p.WindowID == gridW {
			t.Errorf("pane left in the grid window: %+v", p)
		}
		if p.Role == "tile" {
			t.Errorf("tile pane left: %+v", p)
		}
		if p.SID != "" && p.SID == shown && p.WindowID != mainW {
			t.Errorf("shown session pane not in the main window: %+v", p)
		}
	}
}

// TestGridToggle: M-w tiles the sessions in a grid window and back; the
// sidebar's Space marks pick which ones.
func TestGridToggle(t *testing.T) {
	h := New(t)
	a, b, c := h.NewSession("ga"), h.NewSession("gb"), h.NewSession("gc")
	h.WaitScreen("fakeclaude gc", 10*time.Second)
	before := len(h.Starts())

	h.Keys("M-w")
	s := h.WaitState(func(s rpc.Snapshot) bool { return len(s.Grid) == 3 }, 10*time.Second)
	if s.Grid[0] != c { // the shown session first
		t.Errorf("grid order %v, want the shown %s first", s.Grid, c)
	}
	gridW := globalOpt(h, tmux.OptGridWindow)
	if gridW == "" {
		t.Fatal("no grid window option")
	}
	h.WaitScreen("▦ grid", 10*time.Second) // status line indicator
	h.WaitScreen("fakeclaude ga", 10*time.Second)
	h.WaitScreen("fakeclaude gb", 10*time.Second)
	for _, id := range []string{a, b, c} {
		if p, ok := h.SessionPane(id); !ok || p.WindowID != gridW {
			t.Errorf("session %s pane %+v not in the grid window %s", id, p, gridW)
		}
	}

	h.Keys("M-ㅈ") // Hangul-mode M-w leaves
	h.WaitState(func(s rpc.Snapshot) bool { return len(s.Grid) == 0 && s.Shown == c }, 10*time.Second)
	checkNoGrid(t, h, gridW)
	waitGone(h, "▦ grid")

	// Sidebar: Space marks ga and gb, w tiles exactly those.
	focusSidebar(h, "M-s", "ga", "gb", "gc")
	h.Keys("Home", "Space", "Space")
	h.WaitSidebar("the marks", 5*time.Second, func(s string) bool { return strings.Contains(s, "w grid of 2") })
	h.Keys("w")
	s = h.WaitState(func(s rpc.Snapshot) bool { return len(s.Grid) == 2 }, 10*time.Second)
	if !slices.Equal(s.Grid, []string{a, b}) {
		t.Errorf("marked grid = %v, want [%s %s]", s.Grid, a, b)
	}
	gridW = globalOpt(h, tmux.OptGridWindow)
	h.Keys("M-w")
	h.WaitState(func(s rpc.Snapshot) bool { return len(s.Grid) == 0 }, 10*time.Second)
	checkNoGrid(t, h, gridW)
	if n := len(h.Starts()); n != before {
		t.Errorf("the grid restarted claude: %d starts, want %d", n, before)
	}
}

// TestThemeSwitch: "Theme: light" in the palette restyles tmux at once
// and survives in the snapshot; the CLI switches back.
func TestThemeSwitch(t *testing.T) {
	h := New(t)
	h.NewSession("styled")
	dark := globalOpt(h, "status-style")

	openPalette(h, "M-x")
	h.Type("theme light")
	h.WaitScreen("Theme: light", 5*time.Second)
	h.Keys("Enter")
	h.WaitState(func(s rpc.Snapshot) bool { return s.Theme == "light" }, 10*time.Second)
	h.WaitFor("tmux restyled", 5*time.Second, func() bool {
		st := globalOpt(h, "status-style")
		return st != "" && st != dark
	})
	if out := h.MustCLI("theme"); !strings.Contains(out, "light") {
		t.Errorf("adhoc theme does not list the active light theme:\n%s", out)
	}

	h.MustCLI("theme", "tokyonight")
	h.WaitState(func(s rpc.Snapshot) bool { return s.Theme == "tokyonight" }, 10*time.Second)
	if st := globalOpt(h, "status-style"); st != dark {
		t.Errorf("status-style after switching back = %q, want %q", st, dark)
	}
	if _, err := h.CLI("theme", "nope"); err == nil {
		t.Error("an unknown theme was accepted")
	}
}

// TestHangulSidebarKeys: with the IME in Hangul mode, M-ㄴ focuses the
// sidebar and ㅓ/ㅏ/ㅎ act as j/k/g (g: the git popup, which outside a
// repository says so).
func TestHangulSidebarKeys(t *testing.T) {
	h := New(t)
	_ = h.NewSession("ha")
	b := h.NewSession("hb")
	c := h.NewSession("hc")
	h.WaitState(shownIs(c), 10*time.Second)
	names := []string{"ha", "hb", "hc"}

	focusSidebar(h, "M-ㄴ", names...)
	h.Keys("Home")
	waitSelected(h, "ha", names...)
	h.Type("ㅎ") // g: git popup; the work dir is no repository, which it says
	h.WaitScreen("is not inside a git work tree", 10*time.Second)
	h.Type("q")
	h.WaitFor("the git popup to close", 5*time.Second, func() bool { return !strings.Contains(h.Screen(), "is not inside a git work tree") })
	h.Type("ㅓ") // j
	waitSelected(h, "hb", names...)
	h.Type("ㅓ")
	waitSelected(h, "hc", names...)
	h.Type("ㅏ") // k
	waitSelected(h, "hb", names...)
	h.Keys("Enter")
	h.WaitState(shownIs(b), 5*time.Second)
	h.WaitScreen("fakeclaude hb", 10*time.Second)
}

// TestKillShowsNeighbour: killing the shown session from the sidebar
// (x, y) shows the next one instead of the placeholder.
func TestKillShowsNeighbour(t *testing.T) {
	h := New(t)
	_ = h.NewSession("ka")
	b := h.NewSession("kb")
	c := h.NewSession("kc")
	h.MustCLI("show", b)
	h.WaitState(shownIs(b), 5*time.Second)
	names := []string{"ka", "kb", "kc"}

	focusSidebar(h, "M-s", names...)
	h.Keys("Home", "j")
	waitSelected(h, "kb", names...)
	h.Keys("x")
	h.WaitScreen("Kill kb?", 10*time.Second)
	h.Keys("y")
	h.WaitState(func(s rpc.Snapshot) bool {
		_, alive := Session(s, b)
		return !alive && s.Shown == c
	}, 10*time.Second)
	h.WaitScreen("fakeclaude kc", 10*time.Second)
	if _, ok := h.SessionPane(b); ok {
		t.Error("the killed session's pane survived")
	}

	// The last session's neighbour is the previous one.
	h.MustCLI("kill", c, "--yes")
	s := h.WaitState(func(s rpc.Snapshot) bool { return len(s.Sessions) == 1 }, 10*time.Second)
	if s.Shown != s.Sessions[0].ID {
		t.Errorf("after killing the last session: shown %q, want ka", s.Shown)
	}
}

// TestNewFormRecentDir: the M-n form lists recent directories (a killed
// session's too), filters them as you type, creates the session in the
// picked one with a unique suggested name, and Tab completes paths.
func TestNewFormRecentDir(t *testing.T) {
	h := New(t)
	alpha, beta := filepath.Join(h.Work, "alpha"), filepath.Join(h.Work, "beta")
	for _, d := range []string{alpha, beta} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	old := h.MustCLI("new", "--name", "old", "--cwd", alpha)
	h.WaitState(shownIs(old), 10*time.Second)
	h.MustCLI("kill", old, "--yes") // archived: its directory stays recent
	live := h.MustCLI("new", "--name", "alpha", "--cwd", beta)
	h.WaitState(shownIs(live), 10*time.Second)

	h.Keys("M-n")
	h.WaitScreen("New session", 10*time.Second)
	h.WaitScreen("recent", 5*time.Second)
	h.WaitScreen(alpha, 5*time.Second) // the killed session's directory
	h.Keys("Tab", "C-u")               // directory field, cleared
	h.Type("alp")
	h.Keys("Down") // the only match
	h.WaitFor("the picked directory in the field", 5*time.Second, func() bool {
		return strings.Contains(h.Screen(), "Directory "+alpha)
	})
	h.WaitScreen("alpha-2", 5*time.Second) // suggested name: "alpha" is taken
	h.Keys("Enter")
	s := h.WaitState(func(s rpc.Snapshot) bool { return len(s.Sessions) == 2 }, 10*time.Second)
	if v := s.Sessions[1]; v.Name != "alpha-2" || v.Cwd != alpha {
		t.Fatalf("created %q in %s, want alpha-2 in %s", v.Name, v.Cwd, alpha)
	}
	waitGone(h, "New session")

	// Tab completion: "<work>/be" completes to "<work>/beta/".
	h.Keys("M-n")
	h.WaitScreen("New session", 10*time.Second)
	h.Keys("Tab", "C-u")
	h.Type(h.Work + "/be")
	h.Keys("Tab")
	h.WaitFor("the completed path", 5*time.Second, func() bool {
		return strings.Contains(h.Screen(), "Directory "+beta+"/")
	})
	h.Keys("Enter")
	s = h.WaitState(func(s rpc.Snapshot) bool { return len(s.Sessions) == 3 }, 10*time.Second)
	if v := s.Sessions[2]; v.Name != "beta" || v.Cwd != beta {
		t.Fatalf("created %q in %s, want beta in %s", v.Name, v.Cwd, beta)
	}
}

// TestNewFormSmallTerminal: on a 60x15 terminal M-n falls back to a popup
// of 90% of the client, and the form still shows every field.
func TestNewFormSmallTerminal(t *testing.T) {
	h := New(t)
	h.ResizeClient(60, 15)
	h.WaitFor("the client to shrink", 5*time.Second, func() bool {
		return len(strings.Split(strings.TrimRight(h.Screen(), "\n"), "\n")) <= 15
	})
	h.Keys("M-n")
	screen := h.WaitScreen("Directory", 10*time.Second)
	for _, want := range []string{"Name", "Profile", "enter create"} {
		if !strings.Contains(screen, want) {
			t.Errorf("small form lacks %q:\n%s", want, screen)
		}
	}
	h.Type("tiny")
	h.Keys("Enter")
	s := h.WaitState(func(s rpc.Snapshot) bool { return len(s.Sessions) == 1 }, 10*time.Second)
	if v := s.Sessions[0]; v.Name != "tiny" || v.Cwd != h.Work {
		t.Errorf("created %q in %s", v.Name, v.Cwd)
	}
}
