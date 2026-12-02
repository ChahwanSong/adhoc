package help

import (
	"regexp"
	"strconv"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/tmux"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

var ansiRE = regexp.MustCompile(`\x1b\[[0-9;:]*m`)

func plain(s string) string { return ansiRE.ReplaceAllString(s, "") }

func newModel(t *testing.T, keys map[string]string, w, h int) *Model {
	t.Helper()
	bs, errs := tmux.Bindings(keys, "/opt/adhoc")
	if len(errs) != 0 {
		t.Fatalf("bindings: %v", errs)
	}
	m := New(theme.ByName(""), bs)
	m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	return m
}

func screen(t *testing.T, m *Model) []string {
	t.Helper()
	lines, _ := m.render()
	for i, l := range lines {
		if lw := lipgloss.Width(l); lw > m.w {
			t.Errorf("line %d is %d cells wide (> %d): %q", i, lw, m.w, plain(l))
		}
	}
	if len(lines) != m.h {
		t.Errorf("%d lines, want the full height %d", len(lines), m.h)
	}
	return lines
}

func typeText(m *Model, s string) {
	for _, r := range s {
		m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

func TestHelpRenderGroups(t *testing.T) {
	m := newModel(t, nil, 110, 100)
	out := plain(strings.Join(screen(t, m), "\n"))
	for _, want := range []string{
		"adhoc help", "GLOBAL · no prefix", "SIDEBAR · M-s or a click focuses it", "POPUPS", "CLAUDE CODE", "WSL & WINDOWS TERMINAL",
		"M-j ㅓ", "next session", "M-1…M-9", "M-x ㅌ", "command palette", "M-/ M-?", "M-w ㅈ",
		"M-Enter C-j", "C-o", "Esc×2", "adhoc setup-wsl", "esc clear/close",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("help lacks %q:\n%s", want, out)
		}
	}
	// Two columns at this width: GLOBAL and SIDEBAR share a line.
	if !regexp.MustCompile(`GLOBAL[^\n]*SIDEBAR`).MatchString(out) {
		t.Errorf("expected two columns:\n%s", out)
	}
	// Groups appear in order in the single-column layout.
	narrow := plain(strings.Join(screen(t, newModel(t, nil, 70, 200)), "\n"))
	last := -1
	for _, h := range []string{"GLOBAL", "SIDEBAR", "POPUPS", "CLAUDE CODE", "WSL"} {
		i := strings.Index(narrow, h)
		if i <= last {
			t.Errorf("%s out of order in:\n%s", h, narrow)
		}
		last = i
	}
	// Global rows follow tmux.Actions order.
	if strings.Index(narrow, "next session") > strings.Index(narrow, "detach (sessions keep running)") {
		t.Error("global rows out of order")
	}
}

func TestHelpReflectsKeyConfig(t *testing.T) {
	m := newModel(t, map[string]string{"next": "M-l", "jump3": "M-F3", "grid": "none", "focus": "C-M-s"}, 70, 200)
	out := plain(strings.Join(screen(t, m), "\n"))
	for _, want := range []string{"M-l ㅣ", "next session", "M-F3", "show session 3", "M-1", "show session 1",
		"SIDEBAR · C-M-s or a click focuses it"} {
		if !strings.Contains(out, want) {
			t.Errorf("help lacks %q:\n%s", want, out)
		}
	}
	for _, bad := range []string{"M-j", "M-1…M-9", "grid view"} {
		if strings.Contains(out, bad) {
			t.Errorf("help shows %q", bad)
		}
	}
}

func TestHelpSearch(t *testing.T) {
	m := newModel(t, nil, 70, 40)
	typeText(m, "detach")
	out := plain(strings.Join(screen(t, m), "\n"))
	if !strings.Contains(out, "M-q ㅂ") || strings.Contains(out, "next session") || !strings.Contains(out, "GLOBAL") {
		t.Errorf("search detach:\n%s", out)
	}
	// v0.10.5: C-c in the sidebar detaches too.
	if !strings.Contains(out, "C-c  detach") {
		t.Errorf("search detach lacks the sidebar's C-c:\n%s", out)
	}
	shown, total := m.counts()
	if shown != 2 || !strings.Contains(out, " 2/"+strconv.Itoa(total)) {
		t.Errorf("counts %d/%d:\n%s", shown, total, out)
	}

	// Esc clears the search first, then quits.
	if _, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape}); cmd != nil || m.in.Value() != "" {
		t.Fatalf("esc with a query: value %q, cmd %v", m.in.Value(), cmd)
	}
	// Hangul typed with the IME in Hangul mode reads as QWERTY.
	typeText(m, "ㅇㄷㅅㅁㅊㅗ")
	if out := plain(strings.Join(screen(t, m), "\n")); !strings.Contains(out, "detach") {
		t.Errorf("jamo search:\n%s", out)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	// A section title match keeps the whole section.
	typeText(m, "wsl")
	out = plain(strings.Join(screen(t, m), "\n"))
	if !strings.Contains(out, "Shift+drag") {
		t.Errorf("title search:\n%s", out)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	typeText(m, "zzzz")
	if out := plain(strings.Join(screen(t, m), "\n")); !strings.Contains(out, `no match for "zzzz"`) {
		t.Errorf("no-match:\n%s", out)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if _, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape}); cmd == nil {
		t.Error("esc with an empty search does not quit")
	}
}

// TestHelpTinyTerminal: a 60x15 client gives a 48x12 popup; the overlay
// fits exactly, scrolls and says there is more.
func TestHelpTinyTerminal(t *testing.T) {
	m := newModel(t, nil, 48, 12)
	lines := screen(t, m)
	if !strings.Contains(plain(lines[len(lines)-1]), "↓ lines 1–") {
		t.Errorf("no more-indicator: %q", plain(lines[len(lines)-1]))
	}
	first := plain(lines[2])
	for range 200 {
		m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	}
	lines = screen(t, m)
	if plain(lines[2]) == first || strings.Contains(plain(lines[len(lines)-1]), "↓ lines") {
		t.Errorf("pgdown did not reach the end: %q / %q", plain(lines[2]), plain(lines[len(lines)-1]))
	}
	for range 400 {
		m.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	}
	if got := plain(screen(t, m)[2]); got != first {
		t.Errorf("up did not return to the top: %q", got)
	}
	// Even narrower than any sane popup: still within bounds.
	screen(t, newModel(t, nil, 12, 5))
}

func TestHelpCursorOnSearch(t *testing.T) {
	m := newModel(t, nil, 80, 24)
	typeText(m, "ab")
	_, cur := m.render()
	if cur == nil || cur.Y != 0 || cur.X != 1+len("adhoc help")+3+2+2 {
		t.Errorf("cursor = %+v", cur)
	}
}

func TestPlain(t *testing.T) {
	bs := tmux.DefaultBindings("/x")
	out := Plain(bs)
	for _, want := range []string{"Global (no prefix)\n", "Sidebar (M-s or a click focuses it)\n", "  M-j ㅓ", "next session",
		"Claude Code\n", "WSL & Windows Terminal\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("plain lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "\x1b") {
		t.Error("plain output has escape codes")
	}
}
