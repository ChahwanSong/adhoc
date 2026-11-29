package form

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

func plainView(m tea.Model) string {
	v := m.View()
	return stripANSI(v.Content)
}

// stripANSI removes SGR sequences from rendered output.
func stripANSI(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && (s[j] < 0x40 || s[j] > 0x7e) {
				j++
			}
			i = j
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func TestEventsView(t *testing.T) {
	base := time.Now().Add(-time.Minute)
	var evs []rpc.EventView
	for i := range 30 {
		evs = append(evs, rpc.EventView{TS: base.Add(time.Duration(i) * time.Second), Kind: "PreToolUse", Detail: fmt.Sprintf("tool-%02d", i)})
	}
	evs = append(evs, rpc.EventView{TS: base.Add(time.Hour), Kind: "Stop", Detail: "끝났습니다 \x1b[31mred\x1b[0m\nnext " + strings.Repeat("긴", 80)})
	fetches := 0
	m := newEvents("api #1", func() ([]rpc.EventView, error) { fetches++; return evs, nil })
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 12})
	if cmd := m.Init(); cmd == nil {
		t.Fatal("Init does not load")
	} else {
		m.Update(cmd())
	}
	out := plainView(m)
	if !strings.Contains(out, "Events · api #1") || !strings.Contains(out, "31") {
		t.Errorf("header missing:\n%s", out)
	}
	// Newest at the bottom; the oldest rows scrolled out of view.
	if !strings.Contains(out, "Stop") || strings.Contains(out, "tool-00") || !strings.Contains(out, "tool-29") {
		t.Errorf("tail not shown:\n%s", out)
	}
	for _, line := range strings.Split(out, "\n") {
		if w := lipgloss.Width(line); w > 60 {
			t.Errorf("line wider than 60 cells (%d): %q", w, line)
		}
	}
	if raw := m.View().Content; strings.Contains(raw, "\x1b[31mred") || strings.Contains(raw, "red\x1b[0m") {
		t.Errorf("escape sequence from the detail leaked: %q", raw)
	}

	m.Update(key("g"))
	if out := plainView(m); !strings.Contains(out, "tool-00") || strings.Contains(out, "Stop ") {
		t.Errorf("g did not scroll to the oldest:\n%s", out)
	}
	m.Update(key("G"))
	if out := plainView(m); !strings.Contains(out, "tool-29") {
		t.Errorf("G did not scroll back:\n%s", out)
	}
	m.Update(key("k"))
	if m.off != 1 {
		t.Errorf("k: off = %d", m.off)
	}
	// A refresh with a new event keeps the scrolled rows in view.
	evs = append(evs, rpc.EventView{TS: time.Now(), Kind: "Notification", Detail: "idle_prompt"})
	m.Update(m.load()())
	if m.off != 2 || fetches != 2 {
		t.Errorf("after refresh: off %d fetches %d", m.off, fetches)
	}
	// A failed refresh keeps the rows and shows the error.
	m.fetch = func() ([]rpc.EventView, error) { return nil, errors.New("daemon not reachable") }
	m.Update(m.load()())
	if out := plainView(m); !strings.Contains(out, "daemon not reachable") || !strings.Contains(out, "tool-") {
		t.Errorf("error refresh:\n%s", out)
	}
	if _, cmd := m.Update(key("q")); cmd == nil || cmd() != tea.Quit() {
		t.Error("q does not quit")
	}
	if _, cmd := m.Update(key("esc")); cmd == nil || cmd() != tea.Quit() {
		t.Error("esc does not quit")
	}
}

// TestEventsViewFillsHeight: the view is exactly as tall as the terminal,
// with the hint on the last line (no trailing blank row in the popup).
func TestEventsViewFillsHeight(t *testing.T) {
	for _, n := range []int{0, 3, 50} {
		var evs []rpc.EventView
		for i := range n {
			evs = append(evs, rpc.EventView{TS: time.Now(), Kind: "Stop", Detail: fmt.Sprint(i)})
		}
		m := newEvents("x", func() ([]rpc.EventView, error) { return evs, nil })
		m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
		m.Update(m.load()())
		lines := strings.Split(plainView(m), "\n")
		if len(lines) != 24 || !strings.Contains(lines[23], "close") {
			t.Errorf("%d events: %d lines, last %q", n, len(lines), lines[len(lines)-1])
		}
	}
}

// TestEventsViewSubagentRoles: subagent events show the agent's role in
// its role colour, the rest of the detail as plain text; other events and
// a bare role are drawn intact.
func TestEventsViewSubagentRoles(t *testing.T) {
	now := time.Now()
	evs := []rpc.EventView{
		{TS: now, Kind: "SubagentStart", Detail: "adhoc:implementer · a6417e54"},
		{TS: now, Kind: "SubagentStop", Detail: "adhoc:reviewer · a6f78106 · PASS: 문제 없음"},
		{TS: now, Kind: "SubagentStart", Detail: "Explore"},
		{TS: now, Kind: "Stop", Detail: "adhoc:reviewer · not an agent row"},
	}
	m := newEvents("팀", func() ([]rpc.EventView, error) { return evs, nil })
	m.Update(tea.WindowSizeMsg{Width: 90, Height: 12})
	m.Update(m.load()())
	out := plainView(m)
	for _, want := range []string{"adhoc:implementer · a6417e54", "adhoc:reviewer · a6f78106 · PASS: 문제 없음", "Explore", "not an agent row"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	th := m.st.th
	raw := m.View().Content
	if want := lipgloss.NewStyle().Foreground(th.Role("adhoc:reviewer")).Render("adhoc:reviewer"); !strings.Contains(raw, want) {
		t.Errorf("reviewer role not in its colour")
	}
	if want := lipgloss.NewStyle().Foreground(th.Role("adhoc:implementer")).Render("adhoc:implementer"); !strings.Contains(raw, want) {
		t.Errorf("implementer role not in its colour")
	}
	if got, want := m.kindStyle("SubagentStart").GetForeground(), th.Working; got != want {
		t.Errorf("SubagentStart kind colour = %v, want %v", got, want)
	}
	if got, want := m.kindStyle("SubagentStop").GetForeground(), th.Done; got != want {
		t.Errorf("SubagentStop kind colour = %v, want %v", got, want)
	}
}

func TestEventsViewEmpty(t *testing.T) {
	m := newEvents("x", func() ([]rpc.EventView, error) { return nil, nil })
	m.Update(m.load()())
	if out := plainView(m); !strings.Contains(out, "no events yet") {
		t.Errorf("empty view:\n%s", out)
	}
}

func TestClipCells(t *testing.T) {
	if got := clipCells("한국어텍스트", 7); got != "한국어…" {
		t.Errorf("clipCells = %q", got)
	}
	if got := clipCells("abc", 3); got != "abc" {
		t.Errorf("clipCells = %q", got)
	}
	if got := cleanText("a\x1b[2Jb‮c\n\td"); got != "a [2Jb c d" {
		t.Errorf("cleanText = %q", got)
	}
}
