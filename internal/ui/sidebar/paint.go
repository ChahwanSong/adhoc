package sidebar

import (
	"image/color"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// The sidebar redraws every snapshot and every spinner frame, and nearly
// all of a frame is short single-line runs of clean text. lipgloss's
// Style.Render handles blocks (wrapping, padding, borders, margins) and
// costs most of a frame on that path; paint and textWidth do the same for
// a single run directly. BenchmarkRender20 measures the difference.

// paint renders t in one style, byte for byte as
// style(fg, bg, bold).Underline(ul).Render(t) would. Text that lipgloss
// would rework (tabs, line breaks) or that it underlines space by space
// goes through lipgloss itself.
func paint(t string, fg, bg color.Color, bold, ul bool) string {
	if ul || strings.ContainsAny(t, "\t\r\n") {
		return style(fg, bg, bold).Underline(ul).Render(t)
	}
	var st ansi.Style
	if bold {
		st = st.Bold()
	}
	if fg != nil {
		st = st.ForegroundColor(fg)
	}
	if bg != nil {
		st = st.BackgroundColor(bg)
	}
	return st.Styled(t)
}

// textWidth is lipgloss.Width with a fast path for printable ASCII, where
// every byte is one cell.
func textWidth(s string) int {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x20 || c > 0x7e {
			return lipgloss.Width(s)
		}
	}
	return len(s)
}

// runeWidth is the display width of one rune drawn alone.
func runeWidth(r rune) int {
	if r >= 0x20 && r <= 0x7e {
		return 1
	}
	return lipgloss.Width(string(r))
}
