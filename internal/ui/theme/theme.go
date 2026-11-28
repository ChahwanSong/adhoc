// Package theme defines adhoc's colour palettes (Tokyo Night default, light,
// high contrast), lipgloss styles and status icon sets (unicode / ascii)
// shared by the sidebar, popups and the generated tmux.conf (spec §6.9).
package theme

import (
	"fmt"
	"image/color"

	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/tmux"
)

// Theme is a colour palette. Colours are lipgloss v2 colours
// (image/color.Color, e.g. lipgloss.Color("#7aa2f7")).
type Theme struct {
	Name       string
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

var themes = map[string]Theme{
	"tokyonight": {
		Name:       "tokyonight",
		Fg:         c("#c0caf5"),
		Muted:      c("#565f89"),
		Accent:     c("#7aa2f7"),
		Working:    c("#7dcfff"),
		NeedsInput: c("#ff9e64"),
		Done:       c("#9ece6a"),
		Error:      c("#f7768e"),
		Idle:       c("#787c99"),
		Exited:     c("#414868"),
		SelBg:      c("#283457"),
	},
	"light": {
		Name:       "light",
		Fg:         c("#3760bf"),
		Muted:      c("#848cb5"),
		Accent:     c("#2e7de9"),
		Working:    c("#007197"),
		NeedsInput: c("#b15c00"),
		Done:       c("#587539"),
		Error:      c("#f52a65"),
		Idle:       c("#6172b0"),
		Exited:     c("#a8aecb"),
		SelBg:      c("#c4cbe8"),
	},
	"contrast": {
		Name:       "contrast",
		Fg:         c("#ffffff"),
		Muted:      c("#b2b2b2"),
		Accent:     c("#00d7ff"),
		Working:    c("#00ffff"),
		NeedsInput: c("#ffaf00"),
		Done:       c("#5fff00"),
		Error:      c("#ff5f5f"),
		Idle:       c("#d0d0d0"),
		Exited:     c("#8a8a8a"),
		SelBg:      c("#005f87"),
	},
}

// ByName returns the named theme: "tokyonight" (default, also used for
// unknown names), "light" or "contrast".
func ByName(name string) Theme {
	if t, ok := themes[name]; ok {
		return t
	}
	return themes["tokyonight"]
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
	Border   lipgloss.Border // header box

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
			Border:     lipgloss.ASCIIBorder(),
			ASCII:      true,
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
		Border:     lipgloss.RoundedBorder(),
	}
}
