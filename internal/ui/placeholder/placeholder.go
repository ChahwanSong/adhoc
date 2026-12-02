// Package placeholder draws the screen shown in the main window's slot when
// no session is displayed (`adhoc placeholder`): logo, key hints and a
// one-line session summary. It follows the daemon's snapshots, so a theme
// switch (ui.theme) restyles it and the key hints follow [keys]. The
// placeholder pane is also the anchor of the swap-pane chain, so it must
// never exit on its own.
//
// `adhoc placeholder --tile` (RunTile) is the smaller grid tile: it fills a
// free tile of the grid view and stands in for a tiled session in its home
// window, so it never exits either. A tile whose session exited in the grid
// is respawned as `--tile --exited <session id>` (RunExitedTile) and says
// so.
//
// Ctrl+C detaches the client and Ctrl+D asks to quit adhoc (quit.go,
// v0.10.5), as in the sidebar.
//
// Snapshots arrive with every hook event, but the screen changes only with
// the theme, the key table, the summary or the size: View renders once per
// such change and returns the cached frame otherwise.
package placeholder

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/ui/form"
	"github.com/ChahwanSong/adhoc/internal/ui/keyhint"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

var logo = []string{
	`            _ _                `,
	`   __ _  __| | |__   ___   ___ `,
	"  / _` |/ _` | '_ \\ / _ \\ / __|",
	` | (_| | (_| | | | | (_) | (__ `,
	`  \__,_|\__,_|_| |_|\___/ \___|`,
}

const tagline = "claude code sessions, side by side"

// cheats are the placeholder's key hints for the bound keys (bound is
// Snapshot.Keys; nil = the defaults). Unbound actions are left out.
func cheats(bound map[string]string, ic theme.Icons) [][2]string {
	var rows [][2]string
	add := func(key, desc string) {
		if key != "" {
			rows = append(rows, [2]string{key, desc})
		}
	}
	add(keyhint.Global(bound, "new"), "new session")
	add(keyhint.Global(bound, "palette"), "command palette")
	add(keyhint.Pair(bound, "next", "prev", " / "), "next / previous")
	add(keyhint.Jumps(bound, ic.Ellipsis), "jump to session")
	add(keyhint.Global(bound, "attention"), "next needing attention")
	add(keyhint.Global(bound, "focus"), "sidebar focus")
	add(keyhint.Global(bound, "hosts"), "hosts / SSH windows")
	add(keyhint.Global(bound, "help"), "keys and tips")
	add(keyhint.Global(bound, "detach"), "detach (sessions keep running)")
	// Fixed keys of the placeholder itself (quit.go), no Alt needed.
	add("C-c / C-d", "detach / quit adhoc")
	return rows
}

// tileCheats are the hints of a free grid tile.
func tileCheats(bound map[string]string, ic theme.Icons) [][2]string {
	var rows [][2]string
	add := func(key, desc string) {
		if key != "" {
			rows = append(rows, [2]string{key, desc})
		}
	}
	add(keyhint.Global(bound, "grid"), "leave the grid")
	add(keyhint.Jumps(bound, ic.Ellipsis), "show a session")
	add(keyhint.Global(bound, "palette"), "command palette")
	return rows
}

// current is the theme Run draws with; UseTheme sets it from ui.theme.
// icons supplies the tile's grid glyph and the ellipsis (ui.icons).
var (
	current = theme.ByName("")
	icons   = theme.IconSet("")
)

// UseTheme makes Run draw with th (the configured ui.theme) instead of the
// default theme.
func UseTheme(th theme.Theme) { current = th }

// UseIcons makes Run and RunTile draw with ic (ui.icons).
func UseIcons(ic theme.Icons) { icons = ic }

// redialEvery is how often the placeholder retries the daemon.
const redialEvery = 2 * time.Second

type (
	snapMsg struct {
		snap rpc.Snapshot
		ch   <-chan rpc.Snapshot
	}
	lostMsg struct{}
)

// exitedTile is a grid tile standing in for a session that exited there.
// Its name and how it ended come from the daemon's snapshots (they may
// arrive after the tile starts, and the session may be renamed).
type exitedTile struct {
	sid    string
	name   string // "" until a snapshot names the session
	detail string // the session's exit detail ("exit 3", "signal 9", ...)
}

type model struct {
	th            theme.Theme
	ic            theme.Icons
	sock          string      // daemon socket; "" = static (no summary, fixed theme)
	tile          bool        // a grid tile (RunTile)
	exited        *exitedTile // a tile standing in for an exited session
	width, height int
	summary       string            // session summary line, "" until the first snapshot
	keys          map[string]string // Snapshot.Keys; nil = the default keys
	keysSig       string            // keys in a comparable form
	running       int               // sessions with a running claude (the quit question)
	snapped       bool              // a snapshot arrived (running is known)
	cache         *frameCache
}

// frameCache holds the last rendered frame and what it was rendered from.
// It is a pointer so the copies Bubble Tea makes of the model share it.
type frameCache struct {
	key   frameKey
	frame string
	ok    bool
}

type frameKey struct {
	theme         string
	width, height int
	summary, keys string
}

// Run draws the placeholder and redraws on resize and on daemon snapshots
// from sock ("" = none). It returns only on a fatal terminal error.
func Run(sock string) error { return run(newModel(sock, false, nil)) }

// RunTile draws a free grid tile like Run draws the placeholder.
func RunTile(sock string) error { return run(newModel(sock, true, nil)) }

// RunExitedTile draws the grid tile standing in for session sid, which
// exited there.
func RunExitedTile(sock, sid string) error {
	return run(newModel(sock, true, &exitedTile{sid: sid}))
}

func newModel(sock string, tile bool, ex *exitedTile) model {
	return model{th: current, ic: icons, sock: sock, tile: tile, exited: ex, cache: &frameCache{}}
}

func run(m model) error {
	// The program never quits by itself (keys are ignored but Ctrl+C,
	// which detaches, and Ctrl+D, which asks to quit adhoc: quit.go;
	// SIGTERM/SIGHUP keep their default fatal action). Should it ever end
	// cleanly, the process stays alive so the swap-pane anchor survives.
	if _, err := tea.NewProgram(m, tea.WithoutSignalHandler(), theme.ProgramColorProfile()).Run(); err != nil {
		return err
	}
	for {
		time.Sleep(time.Hour)
	}
}

func (m model) Init() tea.Cmd { return m.connect(0) }

// connect subscribes to the daemon after delay. Failures retry forever:
// the placeholder outlives daemon restarts.
func (m model) connect(delay time.Duration) tea.Cmd {
	if m.sock == "" {
		return nil
	}
	sock := m.sock
	return tea.Tick(delay, func(time.Time) tea.Msg {
		c, err := rpc.Dial(sock, time.Second)
		if err != nil {
			return lostMsg{}
		}
		ch, err := c.Subscribe(context.Background())
		if err != nil {
			c.Close()
			return lostMsg{}
		}
		return waitSnap(ch)()
	})
}

func waitSnap(ch <-chan rpc.Snapshot) tea.Cmd {
	return func() tea.Msg {
		s, ok := <-ch
		if !ok {
			return lostMsg{}
		}
		return snapMsg{s, ch}
	}
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case snapMsg:
		if msg.snap.Theme != "" && msg.snap.Theme != m.th.Name {
			m.th = theme.ByName(msg.snap.Theme)
		}
		switch {
		case m.exited != nil:
			// The summary slot of the frame key carries what the card
			// shows of its session.
			if i := slices.IndexFunc(msg.snap.Sessions, func(v rpc.SessionView) bool { return v.ID == m.exited.sid }); i >= 0 {
				v := msg.snap.Sessions[i]
				ex := *m.exited
				ex.name, ex.detail = v.Name, v.Detail
				m.exited, m.summary = &ex, ex.name+"\x00"+ex.detail
			}
		case !m.tile:
			m.summary = summarize(msg.snap)
		}
		m.running, m.snapped = form.RunningSessions(msg.snap), true
		if sig := keysSignature(msg.snap.Keys); sig != m.keysSig {
			m.keys, m.keysSig = msg.snap.Keys, sig
		}
		return m, waitSnap(msg.ch)
	case lostMsg:
		return m, m.connect(redialEvery)
	case tea.KeyPressMsg:
		return m, m.key(msg)
	}
	return m, nil
}

// keysSignature is bound in a comparable form ("" = the defaults).
func keysSignature(bound map[string]string) string {
	if bound == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("|")
	for _, k := range slices.Sorted(maps.Keys(bound)) {
		b.WriteString(k + "=" + bound[k] + "|")
	}
	return b.String()
}

func (m model) View() tea.View {
	v := tea.NewView(m.frame())
	v.AltScreen = true
	return v
}

// frame is the rendered screen, from the cache unless what it shows
// changed.
func (m model) frame() string {
	key := frameKey{theme: m.th.Name, width: m.width, height: m.height, summary: m.summary, keys: m.keysSig}
	if m.cache != nil && m.cache.ok && m.cache.key == key {
		return m.cache.frame
	}
	var out string
	switch {
	case m.exited != nil:
		out = renderExited(m.th, m.ic, m.width, m.height, *m.exited, m.keys)
	case m.tile:
		out = renderTile(m.th, m.ic, m.width, m.height, m.keys)
	default:
		out = render(m.th, m.ic, m.width, m.height, m.summary, m.keys)
	}
	if m.cache != nil {
		*m.cache = frameCache{key: key, frame: out, ok: true}
	}
	return out
}

// summarize is the one-line session summary under the tagline:
// "4 sessions · 1 needs you · 2 working", or a nudge when there are none.
func summarize(s rpc.Snapshot) string {
	n := len(s.Sessions)
	if n == 0 {
		return "no sessions yet"
	}
	parts := []string{plural(n, "session")}
	for _, c := range []struct {
		state status.State
		label string
	}{
		{status.NeedsInput, "needs you"},
		{status.Error, "failed"},
		{status.Working, "working"},
		{status.Done, "done"},
	} {
		if k := s.Counts[string(c.state)]; k > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", k, c.label))
		}
	}
	return strings.Join(parts, " · ")
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// cheatSheet renders key/description pairs as an aligned block whose lines
// all have the same width, so the key column stays aligned when
// JoinVertical centres the blocks line by line.
func cheatSheet(th theme.Theme, rows [][2]string) string {
	keyW := 0
	for _, c := range rows {
		keyW = max(keyW, lipgloss.Width(c[0]))
	}
	keySt := lipgloss.NewStyle().Foreground(th.Accent).Bold(true).Width(keyW + 3)
	descSt := lipgloss.NewStyle().Foreground(th.Fg)
	sheet := make([]string, 0, len(rows))
	sheetW := 0
	for _, c := range rows {
		sheet = append(sheet, keySt.Render(c[0])+descSt.Render(c[1]))
		sheetW = max(sheetW, lipgloss.Width(sheet[len(sheet)-1]))
	}
	for i := range sheet {
		sheet[i] = lipgloss.NewStyle().Width(sheetW).Render(sheet[i])
	}
	return strings.Join(sheet, "\n")
}

// place centres the parts in a w x h area, clipped to it.
func place(w, h int, parts ...string) string {
	body := lipgloss.JoinVertical(lipgloss.Center, parts...)
	placed := lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, body)
	return lipgloss.NewStyle().MaxWidth(w).MaxHeight(h).Render(placed)
}

// fits reports whether text (one or more lines) is at most w cells wide.
func fits(text string, w int) bool { return lipgloss.Width(text) <= w }

// renderTile centres a free grid tile's title and hints in a w x h area,
// dropping the hints, then the subtitle, when it is too small (never
// clipping them mid-word).
func renderTile(th theme.Theme, ic theme.Icons, w, h int, bound map[string]string) string {
	if w <= 0 || h <= 0 {
		return ""
	}
	title := lipgloss.NewStyle().Foreground(th.Accent).Bold(true).Render(strings.TrimSpace(ic.Grid + " free tile"))
	sub := lipgloss.NewStyle().Foreground(th.Muted).Render("pick sessions with Space, then w, in the sidebar")
	rows := tileCheats(bound, ic)
	sheet := cheatSheet(th, rows)
	parts := []string{title}
	switch {
	case len(rows) == 0:
	case h >= len(rows)+4 && fits(sub, w-2) && fits(sheet, w):
		parts = append(parts, sub, "", sheet)
	case h >= len(rows)+2 && fits(sheet, w):
		parts = append(parts, "", sheet)
	}
	return place(w, h, parts...)
}

// renderExited is the tile standing in for a session that exited in the
// grid: its name, how it ended and how to resume it or leave the grid.
func renderExited(th theme.Theme, ic theme.Icons, w, h int, ex exitedTile, bound map[string]string) string {
	if w <= 0 || h <= 0 {
		return ""
	}
	name := cleanName(ex.name)
	if name == "" {
		name = "session"
	}
	if room := max(w-len(" exited")-2, 1); room < lipgloss.Width(name) {
		name = truncate(name, room, ic.Ellipsis)
	}
	title := lipgloss.NewStyle().Foreground(th.Fg).Bold(true).Render(name) +
		lipgloss.NewStyle().Foreground(th.Error).Bold(true).Render(" exited")
	// "exit 3" reads as "exit status 3"; other details (a signal, "not
	// running") as they are.
	how := cleanName(ex.detail)
	if rest, ok := strings.CutPrefix(how, "exit "); ok {
		how = "exit status " + rest
	}
	sub := lipgloss.NewStyle().Foreground(th.Muted).Render(truncate(how, max(w-2, 1), ic.Ellipsis))
	var rows [][2]string
	if k := keyhint.Global(bound, "resume"); k != "" {
		rows = append(rows, [2]string{k, "resume it"})
	}
	if k := keyhint.Global(bound, "grid"); k != "" {
		rows = append(rows, [2]string{k, "leave the grid"})
	}
	sheet := cheatSheet(th, rows)
	parts := []string{title}
	if h >= 3 && how != "" {
		parts = append(parts, sub)
	}
	if len(rows) > 0 && h >= len(rows)+4 && fits(sheet, w) {
		parts = append(parts, "", sheet)
	}
	return place(w, h, parts...)
}

// cleanName makes untrusted text (a session name, a detail) safe to draw on
// one line: control characters become spaces, whitespace runs collapse.
func cleanName(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// truncate cuts s to at most n cells, ending with ellipsis when cut.
func truncate(s string, n int, ellipsis string) string {
	if lipgloss.Width(s) <= n {
		return s
	}
	ew := lipgloss.Width(ellipsis)
	var b strings.Builder
	used := 0
	for _, r := range s {
		rw := lipgloss.Width(string(r))
		if used+rw+ew > n {
			break
		}
		b.WriteRune(r)
		used += rw
	}
	return b.String() + ellipsis
}

// render centres the logo, the session summary and the cheat sheet in a
// w x h area. What does not fit is dropped, never clipped: the big logo,
// then the tagline and summary, then the cheat sheet (a narrow slot keeps
// one hint, the help key).
func render(th theme.Theme, ic theme.Icons, w, h int, summary string, bound map[string]string) string {
	if w <= 0 || h <= 0 {
		return ""
	}
	rows := cheats(bound, ic)
	cheat := cheatSheet(th, rows)
	if !fits(cheat, w) {
		// Narrower: drop the parenthesised asides.
		short := make([][2]string, len(rows))
		for i, r := range rows {
			desc, _, _ := strings.Cut(r[1], " (")
			short[i] = [2]string{r[0], desc}
		}
		cheat = cheatSheet(th, short)
	}
	n := len(rows)

	var title string
	if w >= lipgloss.Width(logo[0])+2 && h >= len(logo)+n+6 {
		cols := lipgloss.Blend1D(len(logo), th.Accent, th.Working)
		lines := make([]string, len(logo))
		for i, l := range logo {
			lines[i] = lipgloss.NewStyle().Foreground(cols[i]).Bold(true).Render(l)
		}
		title = strings.Join(lines, "\n")
	} else {
		title = lipgloss.NewStyle().Foreground(th.Accent).Bold(true).Render("adhoc")
	}

	parts := []string{title}
	if fits(tagline, w-2) {
		parts = append(parts, lipgloss.NewStyle().Foreground(th.Muted).Render(tagline))
	}
	if summary != "" && h >= n+6 && fits(summary, w-2) {
		parts = append(parts, lipgloss.NewStyle().Foreground(th.Accent).Render(summary))
	}
	switch {
	case n > 0 && fits(cheat, w) && h >= n+4:
		parts = append(parts, "", cheat)
	case n > 0 && fits(cheat, w) && h >= n+1:
		parts = []string{title, cheat}
	default:
		// Too narrow (or short) for the sheet: one hint says where the
		// keys are.
		if k := keyhint.Global(bound, "help"); k != "" {
			hint := lipgloss.NewStyle().Foreground(th.Accent).Bold(true).Render(k) +
				lipgloss.NewStyle().Foreground(th.Muted).Render(" keys")
			if fits(hint, w) && h >= 3 {
				parts = append(parts, "", hint)
			}
		}
	}
	return place(w, h, parts...)
}
