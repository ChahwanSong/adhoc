// Package placeholder draws the screen shown in the main window's slot when
// no session is displayed (`adhoc placeholder`): logo and key hints. The
// placeholder pane is also the anchor of the swap-pane chain, so it must
// never exit on its own.
package placeholder

import (
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

var logo = []string{
	`            _ _                `,
	`   __ _  __| | |__   ___   ___ `,
	"  / _` |/ _` | '_ \\ / _ \\ / __|",
	` | (_| | (_| | | | | (_) | (__ `,
	`  \__,_|\__,_|_| |_|\___/ \___|`,
}

var cheats = [][2]string{
	{"M-n", "new session"},
	{"M-j / M-k", "next / previous"},
	{"M-1 … M-9", "jump to session"},
	{"M-u", "next needing attention"},
	{"M-s", "sidebar focus"},
	{"M-z", "zoom"},
	{"M-q", "detach (sessions keep running)"},
}

// current is the theme Run draws with; UseTheme sets it from ui.theme.
var current = theme.ByName("")

// UseTheme makes Run draw with th (the configured ui.theme) instead of the
// default theme.
func UseTheme(th theme.Theme) { current = th }

type model struct {
	th            theme.Theme
	width, height int
}

// Run draws the placeholder and redraws on resize. It returns only on a
// fatal terminal error.
func Run() error {
	// The program never quits by itself (keys and Ctrl-C are ignored;
	// SIGTERM/SIGHUP keep their default fatal action). Should it ever end
	// cleanly, the process stays alive so the swap-pane anchor survives.
	if _, err := tea.NewProgram(model{th: current}, tea.WithoutSignalHandler()).Run(); err != nil {
		return err
	}
	for {
		time.Sleep(time.Hour)
	}
}

func (m model) Init() tea.Cmd { return nil }

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if ws, ok := msg.(tea.WindowSizeMsg); ok {
		m.width, m.height = ws.Width, ws.Height
	}
	return m, nil
}

func (m model) View() tea.View {
	v := tea.NewView(render(m.th, m.width, m.height))
	v.AltScreen = true
	return v
}

// render centres the logo and cheat sheet in a w x h area, dropping the
// big logo (then the tagline) when the area is too small.
func render(th theme.Theme, w, h int) string {
	if w <= 0 || h <= 0 {
		return ""
	}
	keyW := 0
	for _, c := range cheats {
		keyW = max(keyW, lipgloss.Width(c[0]))
	}
	keySt := lipgloss.NewStyle().Foreground(th.Accent).Bold(true).Width(keyW + 3)
	descSt := lipgloss.NewStyle().Foreground(th.Fg)
	var sheet []string
	sheetW := 0
	for _, c := range cheats {
		sheet = append(sheet, keySt.Render(c[0])+descSt.Render(c[1]))
		sheetW = max(sheetW, lipgloss.Width(sheet[len(sheet)-1]))
	}
	// Equal-width lines keep the key column aligned when JoinVertical
	// centres the blocks line by line.
	for i := range sheet {
		sheet[i] = lipgloss.NewStyle().Width(sheetW).Render(sheet[i])
	}
	cheat := strings.Join(sheet, "\n")

	tagline := lipgloss.NewStyle().Foreground(th.Muted).Render("claude code sessions, side by side")
	var title string
	if w >= lipgloss.Width(logo[0])+2 && h >= len(logo)+len(cheats)+5 {
		cols := lipgloss.Blend1D(len(logo), th.Accent, th.Working)
		rows := make([]string, len(logo))
		for i, l := range logo {
			rows[i] = lipgloss.NewStyle().Foreground(cols[i]).Bold(true).Render(l)
		}
		title = strings.Join(rows, "\n")
	} else {
		title = lipgloss.NewStyle().Foreground(th.Accent).Bold(true).Render("adhoc")
	}

	parts := []string{title, tagline, "", cheat}
	if h < len(cheats)+4 {
		parts = []string{title, cheat}
	}
	body := lipgloss.JoinVertical(lipgloss.Center, parts...)
	placed := lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, body)
	return lipgloss.NewStyle().MaxWidth(w).MaxHeight(h).Render(placed)
}
