package theme

import (
	"math"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestByNameFallsBack(t *testing.T) {
	want := []string{"tokyonight", "catppuccin", "light", "contrast"}
	if got := Names(); !slices.Equal(got, want) {
		t.Fatalf("Names() = %v, want %v", got, want)
	}
	Names()[0] = "mutated"
	if Names()[0] != DefaultName {
		t.Error("Names() returned the package slice")
	}
	for _, name := range want {
		if got := ByName(name).Name; got != name {
			t.Errorf("ByName(%q).Name = %q", name, got)
		}
		if th, ok := Lookup(" " + strings.ToUpper(name) + " "); !ok || th.Name != name {
			t.Errorf("Lookup(%q) = %q, %v", name, th.Name, ok)
		}
	}
	for _, name := range []string{"nope", ""} {
		if got := ByName(name).Name; got != DefaultName {
			t.Errorf("ByName(%q) = %q, want %s", name, got, DefaultName)
		}
		if _, ok := Lookup(name); ok {
			t.Errorf("Lookup(%q) found a theme", name)
		}
	}
}

func TestContrastRatio(t *testing.T) {
	for _, tc := range []struct {
		fg, bg string
		want   float64
	}{
		{"#000000", "#ffffff", 21},
		{"#ffffff", "#000000", 21}, // symmetric
		{"#777777", "#777777", 1},
		{"#fff", "#000", 21},         // short form
		{"#767676", "#ffffff", 4.54}, // the classic AA-on-white grey
		{"red", "#000000", 0},
		{"#12345", "#000000", 0},
		{"#gggggg", "#000000", 0},
	} {
		if got := ContrastRatio(tc.fg, tc.bg); math.Abs(got-tc.want) > 0.01 {
			t.Errorf("ContrastRatio(%s, %s) = %.3f, want %.2f", tc.fg, tc.bg, got, tc.want)
		}
	}
}

// TestThemesContrast checks every palette against its intended background
// (Theme.Bg) and the selected-row background (SelBg), as WCAG 2.x ratios:
//   - Fg (names, body text): >= 4.5 on Bg, >= 3 on SelBg;
//   - Accent and every state colour (working, needs input, done, error,
//     idle: icons and status chips): >= 3 on Bg and on SelBg (the plan's
//     "state colours vs background >= 3:1", extended to selected rows);
//   - Muted (cwd lines, hints, borders): >= 3 on Bg;
//   - Exited is deliberately dim but visible: >= 1.5 on Bg and dimmer than
//     Idle;
//   - SelBg is distinguishable from Bg (>= 1.1).
func TestThemesContrast(t *testing.T) {
	for _, name := range Names() {
		th := ByName(name)
		bg, sel := hex(th.Bg), hex(th.SelBg)
		check := func(what, col, against string, min float64) {
			t.Helper()
			if r := ContrastRatio(col, against); r < min {
				t.Errorf("%s: %s %s on %s = %.2f:1, want >= %.1f", name, what, col, against, r, min)
			}
		}
		check("fg", hex(th.Fg), bg, 4.5)
		check("fg", hex(th.Fg), sel, 3)
		for _, s := range []struct {
			what string
			col  string
		}{
			{"accent", hex(th.Accent)}, {"working", hex(th.Working)}, {"needs-input", hex(th.NeedsInput)},
			{"done", hex(th.Done)}, {"error", hex(th.Error)}, {"idle", hex(th.Idle)},
		} {
			check(s.what, s.col, bg, 3)
			check(s.what, s.col, sel, 3)
		}
		// The needs-input pulse alternates with PulseShade: both shades
		// must read on plain and selected rows.
		check("needs-input pulse", hex(th.PulseShade()), bg, 3)
		check("needs-input pulse", hex(th.PulseShade()), sel, 3)
		if hex(th.PulseShade()) == hex(th.NeedsInput) {
			t.Errorf("%s: the pulse shade equals needs-input (no pulse)", name)
		}
		check("muted", hex(th.Muted), bg, 3)
		check("exited", hex(th.Exited), bg, 1.5)
		if ContrastRatio(hex(th.Exited), bg) >= ContrastRatio(hex(th.Idle), bg) {
			t.Errorf("%s: exited is not dimmer than idle", name)
		}
		check("selection background", sel, bg, 1.1)
	}
}

func TestTmuxColorsAreHex(t *testing.T) {
	re := regexp.MustCompile(`^#[0-9a-f]{6}$`)
	for _, name := range Names() {
		c := ByName(name).TmuxColors()
		for _, s := range []string{c.Fg, c.Muted, c.Accent, c.Working, c.NeedsInput, c.Done, c.Error, c.Idle, c.Exited, c.SelBg} {
			if !re.MatchString(s) {
				t.Errorf("%s: colour %q is not #rrggbb", name, s)
			}
		}
	}
	if Hex(nil) != "" || Hex(ByName("").Bg) != "#1a1b26" {
		t.Errorf("Hex: %q %q", Hex(nil), Hex(ByName("").Bg))
	}
	if c := ByName("tokyonight").TmuxColors(); c.Accent != "#7aa2f7" {
		t.Errorf("Accent = %q, want #7aa2f7", c.Accent)
	}
}

func TestASCIIIconsArePure(t *testing.T) {
	ic := IconSet("ascii")
	b := ic.Border
	all := append([]string{ic.NeedsInput, ic.Done, ic.Error, ic.Idle, ic.Exited, ic.Starting, ic.Suspended,
		ic.Busy, ic.Bar, ic.Ellipsis, ic.Dot, ic.Subagent, ic.Pin, ic.Grid, ic.Orchestrate, ic.TreeMid, ic.TreeEnd, ic.Branch, ic.Ahead, ic.Behind, b.Top, b.Bottom, b.Left, b.Right,
		b.TopLeft, b.TopRight, b.BottomLeft, b.BottomRight}, ic.Working...)
	for _, s := range all {
		for _, r := range s {
			if r > 127 {
				t.Errorf("ascii icon %q contains %q", s, r)
			}
		}
	}
	if IconSet("whatever").Done != IconSet("unicode").Done || !strings.Contains(IconSet("").Bar, "▌") {
		t.Error("unknown icon kind should fall back to unicode")
	}
	for _, set := range []Icons{IconSet("ascii"), IconSet("unicode")} {
		if set.TreeMid == "" || set.TreeEnd == "" {
			t.Errorf("tree glyphs missing: %+v", set)
		}
	}
}

// TestRoleColors: every adhoc role has a palette colour, roles of one kind
// share it, and unknown agent types fall back to Fg.
func TestRoleColors(t *testing.T) {
	th := ByName("")
	if got := RoleName("adhoc:git-steward"); got != "git-steward" {
		t.Errorf("RoleName(adhoc:git-steward) = %q", got)
	}
	for _, typ := range []string{"Explore", "other:reviewer", "adhoc-spike:researcher", ""} {
		if got := RoleName(typ); got != typ {
			t.Errorf("RoleName(%q) = %q, want unchanged", typ, got)
		}
		if th.Role(typ) != th.Fg {
			t.Errorf("Role(%q) is not Fg", typ)
		}
	}
	palette := []any{th.Accent, th.Working, th.Done, th.NeedsInput, th.Error}
	for _, role := range []string{"planner", "explorer", "implementer", "tester", "reviewer", "researcher", "remote-ops", "reporter", "git-steward"} {
		col := th.Role("adhoc:" + role)
		found := false
		for _, p := range palette {
			if p == any(col) {
				found = true
			}
		}
		if !found {
			t.Errorf("Role(adhoc:%s) = %v, not a palette state colour", role, col)
		}
	}
	if th.Role("adhoc:reviewer") != th.Role("adhoc:tester") || th.Role("adhoc:explorer") != th.Role("adhoc:researcher") {
		t.Error("roles of one kind should share a colour")
	}
}
