package theme

import (
	"regexp"
	"strings"
	"testing"
)

func TestByNameFallsBack(t *testing.T) {
	for _, name := range []string{"tokyonight", "light", "contrast"} {
		if got := ByName(name).Name; got != name {
			t.Errorf("ByName(%q).Name = %q", name, got)
		}
	}
	if got := ByName("nope").Name; got != "tokyonight" {
		t.Errorf("unknown theme = %q, want tokyonight", got)
	}
}

func TestTmuxColorsAreHex(t *testing.T) {
	re := regexp.MustCompile(`^#[0-9a-f]{6}$`)
	c := ByName("tokyonight").TmuxColors()
	for _, s := range []string{c.Fg, c.Muted, c.Accent, c.Working, c.NeedsInput, c.Done, c.Error, c.Idle, c.Exited, c.SelBg} {
		if !re.MatchString(s) {
			t.Errorf("colour %q is not #rrggbb", s)
		}
	}
	if c.Accent != "#7aa2f7" {
		t.Errorf("Accent = %q, want #7aa2f7", c.Accent)
	}
}

func TestASCIIIconsArePure(t *testing.T) {
	ic := IconSet("ascii")
	b := ic.Border
	all := append([]string{ic.NeedsInput, ic.Done, ic.Error, ic.Idle, ic.Exited, ic.Starting, ic.Suspended,
		ic.Busy, ic.Bar, ic.Ellipsis, ic.Dot, ic.Subagent, b.Top, b.Bottom, b.Left, b.Right,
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
}
