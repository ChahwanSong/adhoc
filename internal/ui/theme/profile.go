package theme

import (
	"os"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
)

// ProgramColorProfile is the Bubble Tea option every adhoc UI starts with.
// Inside adhoc's own tmux server (TMUX and ADHOC_SOCKET set, as in every
// pane and popup of it) it forces truecolor: colorprofile sees
// TERM=tmux-256color and would quantize the theme to 256 colours (SelBg
// #283457 turns teal, the needs-input pulse red-brown), so the sidebar and
// popups would not match the truecolor status line and borders tmux draws.
// tmux itself converts RGB for a client terminal without it. Elsewhere the
// profile is detected as usual.
func ProgramColorProfile() tea.ProgramOption {
	return programColorProfile(os.Getenv)
}

func programColorProfile(getenv func(string) string) tea.ProgramOption {
	if getenv("TMUX") != "" && getenv("ADHOC_SOCKET") != "" && getenv("NO_COLOR") == "" {
		return tea.WithColorProfile(colorprofile.TrueColor)
	}
	return func(*tea.Program) {}
}
