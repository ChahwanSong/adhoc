// Package help implements the help overlay (`adhoc help --popup`, bound to
// M-/ and M-?): a searchable cheat sheet grouped into the effective global
// keys (generated from the tmux bindings, so [keys] overrides show up),
// sidebar keys, popup keys, Claude Code tips and WSL / Windows Terminal
// tips (spec §6.8, §6.9).
package help

import (
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/tmux"
	"github.com/ChahwanSong/adhoc/internal/ui/keys"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

// Row is one cheat-sheet line: keys (each drawn as a key cap), optional
// Hangul aliases (drawn dimmed after the keys) and a description.
type Row struct {
	Keys  []string
	Alias []string
	Desc  string
}

// Section is a titled group of rows. Note is shown dimmed after the title
// (e.g. which key focuses the sidebar).
type Section struct {
	Title string
	Note  string
	Rows  []Row
}

// Sections builds the cheat sheet for the effective root-table bindings:
// Global (one row per action in tmux.Actions order; M-1..M-9 folded into
// one row when all nine are bound to their defaults; unbound actions are
// left out), then the fixed Sidebar, Popups, Claude Code and WSL sections.
func Sections(bindings []tmux.Binding) []Section {
	byAction := map[string]*Row{}
	for _, b := range bindings {
		if b.Action == "" {
			continue
		}
		r := byAction[b.Action]
		if r == nil {
			r = &Row{}
			byAction[b.Action] = r
		}
		if b.Alias {
			r.Alias = append(r.Alias, strings.TrimPrefix(b.Key, "M-"))
		} else {
			r.Keys = append(r.Keys, b.Key)
		}
	}
	jumpsDefault := true
	for i := 1; i <= 9; i++ {
		r := byAction["jump"+strconv.Itoa(i)]
		if r == nil || len(r.Keys) != 1 || r.Keys[0] != "M-"+strconv.Itoa(i) {
			jumpsDefault = false
		}
	}
	global := Section{Title: "Global", Note: "no prefix"}
	for _, a := range tmux.Actions() {
		r := byAction[a.Name]
		if r == nil || len(r.Keys) == 0 {
			continue
		}
		if strings.HasPrefix(a.Name, "jump") && jumpsDefault {
			if a.Name == "jump1" {
				global.Rows = append(global.Rows, Row{Keys: []string{"M-1…M-9"}, Desc: "show session 1-9 (sidebar order)"})
			}
			continue
		}
		global.Rows = append(global.Rows, Row{Keys: r.Keys, Alias: r.Alias, Desc: a.Desc})
	}
	out := append([]Section{global}, fixedSections...)
	if r := byAction["focus"]; r != nil && len(r.Keys) > 0 {
		out[1].Note = r.Keys[0] + " or a click focuses it"
	}
	// The restore row names the palette key in effect ([keys] may rebind
	// or unbind it); fixedSections is shared, so the section is copied.
	var paletteKeys []string
	if r := byAction["palette"]; r != nil && len(r.Keys) > 0 {
		paletteKeys = r.Keys[:1]
	}
	for i := range out {
		for j, r := range out[i].Rows {
			if r.Desc != restoreRowDesc {
				continue
			}
			rows := slices.Clone(out[i].Rows)
			rows[j].Keys = paletteKeys
			if paletteKeys == nil {
				rows[j].Desc = restoreRowCLI
			}
			out[i].Rows = rows
		}
	}
	return out
}

// The Popups row about restoring killed sessions (Sections fills in the
// palette key, or names the CLI when the palette is unbound).
const (
	restoreRowDesc = "palette: restore a killed session (Restore killed session; 삭제 / delete finds Kill)"
	restoreRowCLI  = "restore a killed session: adhoc restore (the palette is unbound)"
)

func row(desc string, keys ...string) Row { return Row{Keys: keys, Desc: desc} }

// fixedSections mirror the sidebar and popup key maps (internal/ui/sidebar,
// form, palette) and collect the Claude Code and WSL tips that save a trip
// to the docs. Keys in a row are alternatives; "×2" means press twice.
var fixedSections = []Section{
	{Title: "Sidebar", Rows: []Row{
		row("move", "j", "k", "↑", "↓"),
		row("top", "Home"),
		row("bottom", "G", "End"),
		row("show (resumes exited, starts paused)", "Enter"),
		row("filter by name or folder; ㄹㅍ finds 리포트", "/"),
		row("filter: keep / clear", "Enter", "Esc"),
		row("new session", "n"),
		row("rename", "r"),
		row("kill: remove from the list (asks; restore from the palette; worktree: keep or remove)", "x"),
		row("resume", "R"),
		row("suspend: stop an idle session's claude to free memory (showing resumes it)", "z"),
		row("pin / unpin (pinned rows come first)", "p"),
		row("orchestration on / off (⚙; from the next prompt)", "a"),
		row("move down / up past the row shown below / above", "J", "K", "S-↓", "S-↑"),
		row("group by status (ui.group_by_status)", "o"),
		row("mark / unmark for the grid (up to 4; Esc clears)", "Space"),
		row("grid of the marked sessions (none marked: toggle)", "w"),
		row("grid: pick the tile that gets keys, M-z, M-r, M-a, M-g (tmux prefix + arrow; o = next tile)", "click", "C-b ←→↑↓", "C-b o"),
		row("events log", "l"),
		row("git popup: status, diff, log, commit, push", "g"),
		row("maintenance window (hosts, duration, code)", "m"),
		row("this help", "?"),
		row("back to the session", "q", "Esc"),
		row("sidebar narrower / wider by 2 / default width (kept; dragging the border works too)", "<", ">", "="),
		row("detach (sessions keep running; sidebar and empty slot only, every tab)", "C-c"),
		row("quit adhoc: stop all sessions (asks; conversations kept, adhoc resumes them)", "C-d"),
		row("focus the sidebar / select / show (double-click) / scroll", "click", "wheel"),
		row("Hangul jamo act as their Latin key", "ㅓ=j"),
		row("in Hangul mode Shift+j/k/g give ㅓ/ㅏ/ㅎ (= j/k/g) again: use these", "S-↓", "S-↑", "End"),
		row("next / previous tab: Sessions, Hosts, Flows, Reports", "Tab", "S-Tab"),
		row("new flow (goal, folder, max workers, in-place, model)", "N"),
		row("Claude BG (claude's background sessions): j past the last row, Enter unfolds", "j", "Enter"),
		row("Claude BG: attach the session in the slot (x leaves claude's session running) / ask claude again", "Enter", "r"),
	}},
	{Title: "Hosts tab", Rows: []Row{
		row("open the host's SSH window (a group: fold / unfold)", "Enter"),
		row("quick command on the host or group (adhoc exec)", "x"),
		row("close the host's SSH window (asks first when connected)", "c"),
		row("fold / unfold the group", "Space", "h", "l"),
		row("probe reachability now (every 30 s otherwise)", "r"),
		row("new flow", "N"),
		row("filter by name, group, address, tag or notes", "/"),
		row("● up · ● down · ● unknown or via proxy; ▣ linux · ⇄ switch · ! critical", "●"),
		row("SSH window: ▸ connected (dim while the host does not answer: connecting) · ◦ waiting at its reconnect prompt", "▸", "◦"),
		row("SSH window prompt: reconnect / close the window", "Enter", "q"),
	}},
	{Title: "Flows tab", Rows: []Row{
		row("follow the flow: live tasks and the selected task's log", "Enter"),
		row("approve the task's denied calls (shows the rules first)", "a"),
		row("cancel the flow (asks first; resume it later)", "c"),
		row("resume a failed, cancelled or waiting flow", "R"),
		row("promote the task's worker to an interactive session", "P"),
		row("new flow", "N"),
		row("fold / unfold the flow's tasks", "Space", "h", "l"),
		row("filter by goal, id, folder or task", "/"),
		row("▰▰▱▱▱ tasks done · ! waits for approval · ×2 retried after review", "▰"),
		row("follow view: select a task / close", "j", "k", "q"),
	}},
	{Title: "Reports tab", Rows: []Row{
		row("open the report in the browser (Windows browser through wslview / explorer.exe)", "Enter"),
		row("start / stop the local report server (127.0.0.1) and show its URL", "s"),
		row("copy the report's URL to the clipboard (OSC 52)", "y"),
		row("rescan ~/reports, sessions' reports/ and written reports", "r"),
		row("filter by title, path or session", "/"),
		row("◆ written by a session · ◆ found in a report folder", "◆"),
	}},
	{Title: "Popups", Rows: []Row{
		row("close / cancel", "Esc", "C-c"),
		row("confirm / run", "Enter"),
		row("next / previous field", "Tab", "S-Tab"),
		row("new: complete the folder path", "Tab"),
		row("new: clear the folder (typing replaces it)", "C-u"),
		row("new: pick a recent folder", "↑", "↓"),
		row("new: take the suggested name", "→"),
		row("new: isolated git worktree on / off (on the worktree field)", "Space"),
		row("palette: choose / run", "↑", "↓", "click"),
		row("palette: next / previous kind filter", "Tab", "S-Tab"),
		row(restoreRowDesc, "M-x"),
		row("events: scroll, oldest / newest", "j", "k", "g", "G"),
		row("events: close", "q", "Esc"),
		row("git: Status / Diff / Log tab", "1", "2", "3", "Tab"),
		row("git: next / previous file in the diff", "n", "N"),
		row("git: scroll a line / a page", "j", "k", "PgUp", "PgDn"),
		row("git: top / bottom, scroll sideways", "g", "G", "←", "→"),
		row("git commit: staged changes only / all tracked changes", "C-a"),
		row("git: commit (C-g suggests a message, C-s then y commits)", "c"),
		row("git: push (asks first; never prompts for credentials)", "p"),
		row("git: tig / lazygit (when installed), refresh", "t", "l", "r"),
	}},
	{Title: "Claude Code", Rows: []Row{
		row(`newline (or \ then Enter)`, "M-Enter", "C-j"),
		row("newline (Windows Terminal 1.25+)", "S-Enter"),
		row("interrupt Claude", "Esc"),
		row("clear the draft / rewind", "Esc×2"),
		row("cycle permission modes", "S-Tab"),
		row("transcript with tool details", "C-o"),
		row("search prompt history", "C-r"),
		row("background the task (C-b is tmux's)", "C-b×2"),
		row("model picker / thinking", "M-p", "M-t"),
		row("paste an image (WSL)", "M-v"),
		row("shell / mention a file / shortcuts", "!", "@", "?"),
	}},
	{Title: "WSL & Windows Terminal", Rows: []Row{
		row("keep WSL up when the window closes", "adhoc setup-wsl"),
		row("diagnose WSL, tmux, claude and keys", "adhoc doctor"),
		row("reattach; sessions kept running", "adhoc"),
		row("select text to copy", "Shift+drag"),
		row("taken by Windows Terminal (+M-S-…)", "M-Space", "M-←→"),
		row("Alt keys work in Hangul (IME) mode", "M-ㅓ"),
	}},
}

// Run shows the overlay until Esc (with an empty search), Enter or Ctrl-C.
func Run(th theme.Theme, bindings []tmux.Binding) error {
	_, err := tea.NewProgram(New(th, bindings), theme.ProgramColorProfile()).Run()
	return err
}

// Plain renders the cheat sheet as plain text (no colours), for `adhoc
// help --popup` outside a terminal.
func Plain(bindings []tmux.Binding) string {
	var b strings.Builder
	for i, s := range Sections(bindings) {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(s.Title)
		if s.Note != "" {
			b.WriteString(" (" + s.Note + ")")
		}
		b.WriteByte('\n')
		kw := 0
		for _, r := range s.Rows {
			kw = max(kw, lipgloss.Width(r.keyText()))
		}
		for _, r := range s.Rows {
			k := r.keyText()
			b.WriteString("  " + k + strings.Repeat(" ", kw-lipgloss.Width(k)) + "  " + r.Desc + "\n")
		}
	}
	return b.String()
}

// keyText is the row's keys as plain text ("M-j ㅓ").
func (r Row) keyText() string {
	return strings.TrimSpace(strings.Join(r.Keys, " ") + " " + strings.Join(r.Alias, " "))
}

// Model is the overlay's Bubble Tea model.
type Model struct {
	st       styles
	sections []Section
	in       textinput.Model
	w, h     int
	off      int // first body line shown
}

type styles struct {
	title, heading, key, alias, desc, muted, match, rule lipgloss.Style
}

func newStyles(th theme.Theme) styles {
	s := lipgloss.NewStyle()
	return styles{
		title:   s.Foreground(th.Accent).Bold(true),
		heading: s.Foreground(th.NeedsInput).Bold(true),
		key:     s.Foreground(th.Accent).Bold(true),
		alias:   s.Foreground(th.Muted),
		desc:    s.Foreground(th.Fg),
		muted:   s.Foreground(th.Muted),
		match:   s.Foreground(th.Done).Bold(true).Underline(true),
		rule:    s.Foreground(th.Exited),
	}
}

// New returns the overlay model (80x24 until the first WindowSizeMsg).
func New(th theme.Theme, bindings []tmux.Binding) *Model {
	st := newStyles(th)
	in := textinput.New()
	in.Prompt = ""
	in.Placeholder = "type to search keys and tips"
	// A real terminal cursor lets the Korean IME draw its preedit in place.
	in.SetVirtualCursor(false)
	ts := textinput.DefaultStyles(true)
	ts.Focused.Text, ts.Blurred.Text = st.desc, st.muted
	ts.Focused.Placeholder, ts.Blurred.Placeholder = st.muted, st.muted
	in.SetStyles(ts)
	in.Focus()
	return &Model{st: st, sections: Sections(bindings), in: in, w: 80, h: 24}
}

// Init implements tea.Model.
func (m *Model) Init() tea.Cmd { return nil }

// Update implements tea.Model.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
	case tea.KeyPressMsg:
		switch msg.String() {
		case "ctrl+c", "enter":
			return m, tea.Quit
		case "esc":
			if m.in.Value() == "" {
				return m, tea.Quit
			}
			m.in.SetValue("")
			m.off = 0
			return m, nil
		case "up", "ctrl+p":
			m.scroll(-1)
			return m, nil
		case "down", "ctrl+n":
			m.scroll(1)
			return m, nil
		case "pgup", "ctrl+u":
			m.scroll(-m.bodyRows())
			return m, nil
		case "pgdown", "ctrl+d":
			m.scroll(m.bodyRows())
			return m, nil
		}
		before := m.in.Value()
		var cmd tea.Cmd
		m.in, cmd = m.in.Update(msg)
		if m.in.Value() != before {
			m.off = 0
		}
		return m, cmd
	}
	var cmd tea.Cmd
	m.in, cmd = m.in.Update(msg)
	return m, cmd
}

func (m *Model) scroll(d int) {
	m.off = min(max(m.off+d, 0), max(len(m.body())-m.bodyRows(), 0))
}

// bodyRows is the number of body lines that fit: the title/search line,
// the rule and the hint line take 3 rows, so the view fills the popup
// exactly.
func (m *Model) bodyRows() int { return max(m.h-3, 1) }

// innerWidth is the drawable width inside the one-cell side margins.
func (m *Model) innerWidth() int { return max(m.w-2, 10) }

// View implements tea.Model.
func (m *Model) View() tea.View {
	lines, cur := m.render()
	v := tea.NewView(strings.Join(lines, "\n"))
	v.Cursor = cur
	v.AltScreen = true
	return v
}

// render draws the screen: title and search field, a rule, the body
// window at m.off, and the key hints. Every line is at most m.w cells.
func (m *Model) render() ([]string, *tea.Cursor) {
	st := m.st
	w := m.innerWidth()
	body := m.body()
	shown, total := m.counts()

	// " adhoc help   / <search…>          12/50"
	title := st.title.Render(helpTitle)
	countText := strconv.Itoa(shown) + "/" + strconv.Itoa(total)
	fieldW := w - lipgloss.Width(helpTitle) - 3 - 2 - 1 - lipgloss.Width(countText)
	head := title
	if fieldW >= 4 {
		// textinput draws one cell past its width for the cursor.
		m.in.SetWidth(fieldW - 1)
		field := clipStyled(m.in.View(), fieldW)
		field += strings.Repeat(" ", fieldW-lipgloss.Width(field))
		head += "   " + st.key.Render("/") + " " + field + " " + st.muted.Render(countText)
	}

	lines := []string{" " + clipStyled(head, w), " " + st.rule.Render(strings.Repeat("─", w))}
	rows := m.bodyRows()
	off := min(m.off, max(len(body)-rows, 0))
	end := min(off+rows, len(body))
	if len(body) == 0 {
		lines = append(lines, " "+st.muted.Render(clip("no match for "+strconv.Quote(m.in.Value()), w)))
	}
	for _, l := range body[off:end] {
		lines = append(lines, " "+l)
	}
	for len(lines) < rows+2 {
		lines = append(lines, "")
	}
	more := ""
	if end < len(body) {
		// Lines, not entries: the header counts entries, and the body
		// also holds section titles and gaps.
		more = "↓ lines " + strconv.Itoa(off+1) + "–" + strconv.Itoa(end) + " of " + strconv.Itoa(len(body))
	}
	lines = append(lines, " "+m.hints(w, more, "type", "search", "↑↓", "scroll", "esc", "clear/close"))

	var cur *tea.Cursor
	if c := m.in.Cursor(); c != nil && fieldW >= 4 {
		c.X += 1 + lipgloss.Width(helpTitle) + 3 + 2
		c.Y = 0
		cur = c
	}
	return lines, cur
}

const helpTitle = "adhoc help"

// hints renders "key label · key label" pairs that fit in w cells, with
// more (the scroll indicator, if any) right-aligned and never dropped.
func (m *Model) hints(w int, more string, pairs ...string) string {
	budget := w
	if more != "" {
		budget -= lipgloss.Width(more) + 2
	}
	out, used := "", 0
	for i := 0; i+1 < len(pairs); i += 2 {
		pw := lipgloss.Width(pairs[i]) + 1 + lipgloss.Width(pairs[i+1])
		sep := ""
		if used > 0 {
			sep = " · "
		}
		if used+len(sep)+pw > budget {
			break
		}
		out += m.st.muted.Render(sep) + m.st.key.Render(pairs[i]) + " " + m.st.muted.Render(pairs[i+1])
		used += lipgloss.Width(sep) + pw
	}
	if more != "" {
		out += strings.Repeat(" ", max(w-used-lipgloss.Width(more), 1)) + m.st.muted.Render(more)
	}
	return clipStyled(out, w)
}

// query is the lower-cased search text and its QWERTY reading (Hangul
// jamo typed with the IME in Hangul mode map to their Latin keys, so
// "ㅇㄷㅅㅁㅊㅗ" finds "detach").
func (m *Model) query() (string, string) {
	q := strings.ToLower(strings.TrimSpace(m.in.Value()))
	latin := strings.Map(keys.Latin, q)
	return q, strings.ToLower(latin)
}

// filtered returns the sections with only the rows matching the query (a
// section whose title matches keeps all rows); empty sections are dropped.
func (m *Model) filtered() []Section {
	q, latin := m.query()
	if q == "" {
		return m.sections
	}
	match := func(s string) bool {
		s = strings.ToLower(s)
		return strings.Contains(s, q) || strings.Contains(s, latin)
	}
	var out []Section
	for _, s := range m.sections {
		if match(s.Title) {
			out = append(out, s)
			continue
		}
		var rows []Row
		for _, r := range s.Rows {
			if match(r.Desc) || match(r.keyText()) {
				rows = append(rows, r)
			}
		}
		if len(rows) > 0 {
			out = append(out, Section{Title: s.Title, Note: s.Note, Rows: rows})
		}
	}
	return out
}

func (m *Model) counts() (shown, total int) {
	for _, s := range m.sections {
		total += len(s.Rows)
	}
	for _, s := range m.filtered() {
		shown += len(s.Rows)
	}
	return shown, total
}

// Column layout: two columns when each gets at least minColumn cells.
const (
	minColumn = 40
	columnGap = 3
)

// body lays the filtered sections out in one column, or two when wide
// enough (sections stay whole and fill the shorter column, in order).
func (m *Model) body() []string {
	secs := m.filtered()
	w := m.innerWidth()
	if w < 2*minColumn+columnGap || len(secs) < 2 {
		var out []string
		for i, s := range secs {
			if i > 0 {
				out = append(out, "")
			}
			out = append(out, m.section(s, w)...)
		}
		return out
	}
	colW := (w - columnGap) / 2
	var cols [2][]string
	for _, s := range secs {
		i := 0
		if len(cols[1]) < len(cols[0]) {
			i = 1
		}
		if len(cols[i]) > 0 {
			cols[i] = append(cols[i], "")
		}
		cols[i] = append(cols[i], m.section(s, colW)...)
	}
	n := max(len(cols[0]), len(cols[1]))
	out := make([]string, n)
	for i := range n {
		left := ""
		if i < len(cols[0]) {
			left = cols[0][i]
		}
		left += strings.Repeat(" ", max(colW-lipgloss.Width(left), 0))
		right := ""
		if i < len(cols[1]) {
			right = cols[1][i]
		}
		out[i] = strings.TrimRight(left+strings.Repeat(" ", columnGap)+right, " ")
	}
	return out
}

// maxKeyColumn caps the key column so descriptions keep some room.
const maxKeyColumn = 20

// section renders a heading and its rows in w cells: a key column as wide
// as the widest keys (capped), then the description, both clipped.
func (m *Model) section(s Section, w int) []string {
	st := m.st
	q, latin := m.query()
	title := clip(strings.ToUpper(s.Title), w)
	heading := st.heading.Render(title)
	if room := w - lipgloss.Width(title) - 3; s.Note != "" && room > 2 {
		heading += st.muted.Render(" · " + clip(s.Note, room))
	}
	out := []string{heading}
	kw := 0
	for _, r := range s.Rows {
		kw = max(kw, lipgloss.Width(r.keyText()))
	}
	kw = min(kw, maxKeyColumn, max(w/2, 1))
	descW := max(w-kw-2, 0)
	indent := strings.Repeat(" ", kw+2)
	for _, r := range s.Rows {
		keys := clip(r.keyText(), kw)
		pad := strings.Repeat(" ", kw-lipgloss.Width(keys))
		// A long description wraps under itself rather than being cut, so
		// a wide terminal (two columns) shows as much as a narrow one.
		for i, part := range wrap(r.Desc, descW) {
			if i == 0 {
				out = append(out, m.keyCaps(r, keys)+pad+"  "+m.highlight(part, q, latin))
			} else {
				out = append(out, indent+m.highlight(part, q, latin))
			}
		}
	}
	return out
}

// keyCaps styles the (possibly clipped) key text: the keys in the key
// colour and the Hangul aliases after them dimmed.
func (m *Model) keyCaps(r Row, text string) string {
	plain := strings.Join(r.Keys, " ")
	rest, ok := strings.CutPrefix(text, plain)
	if !ok || rest == "" {
		return m.st.key.Render(text)
	}
	return m.st.key.Render(plain) + m.st.alias.Render(rest)
}

// highlight marks the first match of the query (or its QWERTY reading) in
// desc.
func (m *Model) highlight(desc, q, latin string) string {
	lower := strings.ToLower(desc)
	for _, needle := range []string{q, latin} {
		if needle == "" {
			continue
		}
		// Lower-casing keeps byte offsets for the ASCII and Hangul text
		// used here; fall back to no highlight if it ever does not.
		if i := strings.Index(lower, needle); i >= 0 && len(lower) == len(desc) {
			j := i + len(needle)
			return m.st.desc.Render(desc[:i]) + m.st.match.Render(desc[i:j]) + m.st.desc.Render(desc[j:])
		}
	}
	return m.st.desc.Render(desc)
}

// clip cuts s to at most w display cells, ending with "…" when cut; wide
// (CJK) characters are never split.
func clip(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if lipgloss.Width(s) <= w {
		return s
	}
	var b strings.Builder
	used := 0
	for _, r := range s {
		rw := lipgloss.Width(string(r))
		if used+rw > w-1 {
			break
		}
		b.WriteRune(r)
		used += rw
	}
	return b.String() + "…"
}

// wrapLines caps the lines one description wraps to; the last one is
// clipped.
const wrapLines = 3

// wrap breaks s at spaces into lines of at most w cells (a word wider
// than w is cut across lines), at most wrapLines of them, the last one
// clipped with "…" when text remains.
func wrap(s string, w int) []string {
	if w <= 0 {
		return []string{""}
	}
	if lipgloss.Width(s) <= w {
		return []string{s}
	}
	var lines []string
	line, lw := "", 0
	flush := func() {
		lines = append(lines, line)
		line, lw = "", 0
	}
	for _, word := range strings.Fields(s) {
		ww := lipgloss.Width(word)
		if lw > 0 && lw+1+ww > w {
			flush()
		}
		if lw > 0 {
			line += " "
			lw++
		}
		for ww > w-lw { // a word too long for any line: cut it
			cut, cw := "", 0
			for _, r := range word {
				rw := lipgloss.Width(string(r))
				if cw+rw > w-lw {
					break
				}
				cut += string(r)
				cw += rw
			}
			if cut == "" {
				if lw == 0 {
					// A rune wider than a whole line (w == 1): it
					// cannot be drawn, so "…" stands for it.
					_, size := utf8.DecodeRuneInString(word)
					line, lw = "…", 1
					flush()
					word = word[size:]
					ww = lipgloss.Width(word)
					continue
				}
				flush()
				continue
			}
			line += cut
			flush()
			word = word[len(cut):]
			ww = lipgloss.Width(word)
		}
		line += word
		lw += ww
	}
	if lw > 0 {
		flush()
	}
	if len(lines) > wrapLines {
		rest := strings.Join(lines[wrapLines-1:], " ")
		lines = append(lines[:wrapLines-1], clip(rest, w))
	}
	return lines
}

// clipStyled truncates an already styled line to w cells.
func clipStyled(s string, w int) string {
	if lipgloss.Width(s) <= w {
		return s
	}
	return lipgloss.NewStyle().MaxWidth(w).Render(s)
}
