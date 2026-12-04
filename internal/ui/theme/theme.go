// Package theme defines adhoc's colour palettes (Tokyo Night default,
// Catppuccin, light, high contrast), lipgloss styles and status icon sets
// (unicode / ascii) shared by the sidebar, popups and the generated
// tmux.conf (spec §6.9).
package theme

import (
	"fmt"
	"image/color"
	"math"
	"strconv"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/orchestrate"
	"github.com/ChahwanSong/adhoc/internal/tmux"
)

// Theme is a colour palette. Colours are lipgloss v2 colours
// (image/color.Color, e.g. lipgloss.Color("#7aa2f7")).
//
// adhoc never paints the terminal background (tmux styles use bg=default
// and the UIs leave it unset), so a theme is designed for a terminal whose
// background is Bg: Bg is the reference for the contrast check
// (TestThemesContrast) and is not drawn.
type Theme struct {
	Name       string
	Bg         color.Color // intended terminal background (not drawn)
	Fg         color.Color
	Muted      color.Color
	Accent     color.Color
	Working    color.Color
	NeedsInput color.Color
	Done       color.Color
	Error      color.Color
	Idle       color.Color
	Exited     color.Color
	SelBg      color.Color
}

var c = lipgloss.Color

// DefaultName is the theme used when ui.theme is empty or unknown.
const DefaultName = "tokyonight"

// names lists the themes in display order (default first).
var names = []string{"tokyonight", "catppuccin", "light", "contrast"}

var themes = map[string]Theme{
	// Tokyo Night (night): https://github.com/folke/tokyonight.nvim, with
	// muted text lifted to dark5 and a lighter idle grey so secondary text
	// stays readable (>= 3:1) on the background.
	"tokyonight": {
		Name:       "tokyonight",
		Bg:         c("#1a1b26"),
		Fg:         c("#c0caf5"),
		Muted:      c("#737aa2"),
		Accent:     c("#7aa2f7"),
		Working:    c("#7dcfff"),
		NeedsInput: c("#ff9e64"),
		Done:       c("#9ece6a"),
		Error:      c("#f7768e"),
		Idle:       c("#8b91b5"),
		Exited:     c("#414868"),
		SelBg:      c("#283457"),
	},
	// Catppuccin Mocha: https://catppuccin.com/palette (text, overlay1, blue,
	// sky, peach, green, red, overlay2, surface2, surface0 on base).
	"catppuccin": {
		Name:       "catppuccin",
		Bg:         c("#1e1e2e"),
		Fg:         c("#cdd6f4"),
		Muted:      c("#7f849c"),
		Accent:     c("#89b4fa"),
		Working:    c("#89dceb"),
		NeedsInput: c("#fab387"),
		Done:       c("#a6e3a1"),
		Error:      c("#f38ba8"),
		Idle:       c("#9399b2"),
		Exited:     c("#585b70"),
		SelBg:      c("#313244"),
	},
	// Tokyo Night Day (background #e1e2e7), every foreground darkened a
	// step so state colours keep 3:1 on the selection background too.
	"light": {
		Name:       "light",
		Bg:         c("#e1e2e7"),
		Fg:         c("#2e55ad"),
		Muted:      c("#6a719c"),
		Accent:     c("#2563d0"),
		Working:    c("#006a8e"),
		NeedsInput: c("#9c5100"),
		Done:       c("#4d6b2f"),
		Error:      c("#b83232"),
		Idle:       c("#5a6290"),
		Exited:     c("#a8aecb"),
		SelBg:      c("#c4cbe8"),
	},
	// High contrast for a black background: text is 21:1, state colours
	// are >= 4:1 even on the (dark navy) selection.
	"contrast": {
		Name:       "contrast",
		Bg:         c("#000000"),
		Fg:         c("#ffffff"),
		Muted:      c("#b2b2b2"),
		Accent:     c("#00d7ff"),
		Working:    c("#00ffff"),
		NeedsInput: c("#ffaf00"),
		Done:       c("#5fff00"),
		Error:      c("#ff5f5f"),
		Idle:       c("#d0d0d0"),
		Exited:     c("#8a8a8a"),
		SelBg:      c("#00305f"),
	},
}

// ForBackground says which terminal background the named theme is made
// for: adhoc never paints a background (Bg is not drawn), so "light" is
// readable only on a light terminal and the others only on a dark one.
func ForBackground(name string) string {
	if strings.EqualFold(strings.TrimSpace(name), "light") {
		return "for light terminal backgrounds"
	}
	return "for dark terminal backgrounds"
}

// Names returns the theme names in display order, the default
// ("tokyonight") first. The slice is a copy.
func Names() []string { return append([]string(nil), names...) }

// Lookup returns the named theme (case-insensitive, surrounding space
// ignored) and whether it exists.
func Lookup(name string) (Theme, bool) {
	t, ok := themes[strings.ToLower(strings.TrimSpace(name))]
	return t, ok
}

// ByName returns the named theme (see Names); unknown or empty names yield
// the default theme, "tokyonight".
func ByName(name string) Theme {
	if t, ok := Lookup(name); ok {
		return t
	}
	return themes[DefaultName]
}

// Hex formats a colour as "#rrggbb" (alpha ignored); nil yields "".
func Hex(col color.Color) string { return hex(col) }

// ContrastRatio is the WCAG 2.x contrast ratio (1 to 21) between two
// "#rrggbb" (or "#rgb") colours. It returns 0 if either is not such a
// colour, so a malformed palette entry fails any minimum-ratio check.
func ContrastRatio(fg, bg string) float64 {
	l1, ok1 := luminance(fg)
	l2, ok2 := luminance(bg)
	if !ok1 || !ok2 {
		return 0
	}
	if l1 < l2 {
		l1, l2 = l2, l1
	}
	return (l1 + 0.05) / (l2 + 0.05)
}

// luminance is the WCAG relative luminance of a hex colour.
func luminance(s string) (float64, bool) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "#")
	if len(s) == 3 {
		s = string([]byte{s[0], s[0], s[1], s[1], s[2], s[2]})
	}
	if len(s) != 6 {
		return 0, false
	}
	v, err := strconv.ParseUint(s, 16, 32)
	if err != nil {
		return 0, false
	}
	lin := func(c uint64) float64 {
		x := float64(c) / 255
		if x <= 0.04045 {
			return x / 12.92
		}
		return math.Pow((x+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(v>>16&0xff) + 0.7152*lin(v>>8&0xff) + 0.0722*lin(v&0xff), true
}

// RoleName is the display name of a subagent type: the adhoc role without
// its plugin namespace ("adhoc:reviewer" -> "reviewer"); any other type
// (another plugin's "x:y", claude's "Explore") is returned as is.
func RoleName(agentType string) string {
	return strings.TrimPrefix(agentType, orchestrate.Namespace+":")
}

// Role is the colour of a subagent role in the agent tree and the events
// view, picked from the palette's state colours so it meets their contrast
// (TestThemesContrast): planning and reporting in Accent, read-only
// investigation in Working, building in Done, verification in NeedsInput,
// remote operations in Error (they touch live systems). Other agent types
// use Fg.
func (t Theme) Role(agentType string) color.Color {
	switch RoleName(agentType) {
	case "planner", "reporter":
		return t.Accent
	case "explorer", "researcher":
		return t.Working
	case "implementer", "git-steward":
		return t.Done
	case "tester", "reviewer":
		return t.NeedsInput
	case "remote-ops":
		return t.Error
	}
	return t.Fg
}

// PulseShade is the second shade of the needs-input pulse: NeedsInput
// halfway to Fg. Both ends contrast with Bg and SelBg, so the blinking icon
// and prompt stay readable in both shades on any row (darkening it instead
// dropped below 3:1 on the selection).
func (t Theme) PulseShade() color.Color {
	return lipgloss.Blend1D(3, t.NeedsInput, t.Fg)[1]
}

// TmuxColors converts the palette to tmux colour strings ("#rrggbb") for
// tmux.RenderConf.
func (t Theme) TmuxColors() tmux.ConfColors {
	return tmux.ConfColors{
		Fg:         hex(t.Fg),
		Muted:      hex(t.Muted),
		Accent:     hex(t.Accent),
		Working:    hex(t.Working),
		NeedsInput: hex(t.NeedsInput),
		Done:       hex(t.Done),
		Error:      hex(t.Error),
		Idle:       hex(t.Idle),
		Exited:     hex(t.Exited),
		SelBg:      hex(t.SelBg),
	}
}

// hex formats an opaque colour as "#rrggbb"; nil yields "" (tmux "default").
func hex(col color.Color) string {
	if col == nil {
		return ""
	}
	r, g, b, _ := col.RGBA()
	return fmt.Sprintf("#%02x%02x%02x", r>>8, g>>8, b>>8)
}

// Icons are the status glyphs. Working holds spinner frames.
//
// Busy, Bar, Ellipsis, Dot, Subagent and Border extend the plan's set with the UI
// chrome glyphs, so that an ascii set renders a pure 7-bit sidebar.
type Icons struct {
	Working    []string
	NeedsInput string
	Done       string
	Error      string
	Idle       string
	Exited     string
	Starting   string
	Suspended  string // restored without a process until shown ("⏸")

	Busy     string          // working count in the header ("⚡")
	Bar      string          // selection bar ("▌")
	Ellipsis string          // truncation marker ("…")
	Dot      string          // separator between cwd and detail ("·")
	Subagent string          // running-subagent count prefix ("↯3")
	Pin      string          // pinned-session marker ("▪")
	Grid     string          // grid view: indicator and marked/tiled rows ("▦")
	Border   lipgloss.Border // header box

	// Orchestrate marks orchestrated sessions and counts them in the
	// sidebar header ("⚙", v0.5).
	Orchestrate string
	// TreeMid and TreeEnd draw the agent tree under a session row ("├",
	// "└", v0.5).
	TreeMid, TreeEnd string
	// Branch leads a session's git badge ("⎇ main*"); Ahead and Behind
	// prefix its commit counts ("↑2↓1", v0.6).
	Branch, Ahead, Behind string
	// Window marks an open maintenance window ("⚒23m", v0.11).
	Window string

	// ASCII marks the 7-bit set, whose state glyphs are not self-explanatory:
	// rows then spell out states the glyph alone would carry ("suspended").
	ASCII bool
}

// IconSet returns "unicode" (default, also for unknown kinds) or "ascii"
// icons. ascii icons are pure 7-bit ASCII.
func IconSet(kind string) Icons {
	if kind == "ascii" {
		return Icons{
			Working:    []string{"|", "/", "-", `\`},
			NeedsInput: "!",
			Done:       "v",
			Error:      "x",
			Idle:       "o",
			Exited:     "-",
			Starting:   ".",
			Suspended:  "=",
			Busy:       "*",
			Bar:        ">",
			Ellipsis:   "~",
			Dot:        "-",
			Subagent:   "&",
			Pin:        "^",
			Grid:       "+",
			Border:     lipgloss.ASCIIBorder(),
			ASCII:      true,

			Orchestrate: "@",
			TreeMid:     "|",
			TreeEnd:     "`",
			Branch:      "git",
			Ahead:       "+",
			Behind:      "-",
			Window:      "M!",
		}
	}
	return Icons{
		Working:    []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"},
		NeedsInput: "⚠",
		Done:       "✓",
		Error:      "✗",
		Idle:       "○",
		Exited:     "◌",
		Starting:   "◐",
		Suspended:  "⏸",
		Busy:       "⚡",
		Bar:        "▌",
		Ellipsis:   "…",
		Dot:        "·",
		Subagent:   "↯",
		Pin:        "▪",
		Grid:       "▦",
		Border:     lipgloss.RoundedBorder(),

		Orchestrate: "⚙",
		TreeMid:     "├",
		TreeEnd:     "└",
		Branch:      "⎇",
		Ahead:       "↑",
		Behind:      "↓",
		Window:      "⚒",
	}
}
