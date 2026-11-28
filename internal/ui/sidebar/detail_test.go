package sidebar

import (
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

const koreanMessage = "작업을 완료했습니다. 테스트 12개가 모두 통과했고 README의 설치 절차도 갱신했습니다.\n\n" +
	"다음 단계: 원격 노드 설정을 검토해 주세요. https://example.com/very/long/path/without/any/spaces/at/all/whatsoever"

// panelLines returns the plain detail panel lines (the rule and the text
// under it, up to the footer rule).
func panelLines(t *testing.T, out string) []string {
	t.Helper()
	lines := strings.Split(plain(out), "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, "── last") {
			end := i + 1
			for end < len(lines) && !strings.HasPrefix(lines[end], "──────") {
				end++
			}
			return lines[i:end]
		}
	}
	return nil
}

func TestRenderDetailPanel(t *testing.T) {
	th, ic := theme.ByName("tokyonight"), theme.IconSet("unicode")
	s := sampleSnapshot()
	s.Sessions[2].LastMessage = koreanMessage

	// The panel belongs to the selected session only.
	if p := panelLines(t, Render(s, 0, 34, 40, th, ic, 0)); p != nil {
		t.Errorf("panel shown for a session without a message:\n%s", strings.Join(p, "\n"))
	}

	for _, w := range []int{34, 27, 20, 12} {
		out := Render(s, 2, w, 40, th, ic, 0)
		lines := checkBox(t, out, w, 40)
		p := panelLines(t, out)
		if len(p) < 2 {
			t.Fatalf("width %d: no detail panel:\n%s", w, plain(out))
		}
		if len(p) > 1+panelText {
			t.Errorf("width %d: panel has %d text lines, max %d", w, len(p)-1, panelText)
		}
		text := strings.Join(p[1:], "\n")
		if !strings.Contains(text, "작업을") {
			t.Errorf("width %d: message start missing:\n%s", w, text)
		}
		for _, l := range p[1:] {
			if !strings.HasPrefix(l, " ") || lipgloss.Width(strings.TrimRight(l, " ")) > w-1 {
				t.Errorf("width %d: panel line %q not indented / too wide", w, l)
			}
			if strings.ContainsRune(l, '�') {
				t.Errorf("width %d: a Hangul syllable was split: %q", w, l)
			}
		}
		// Words are not split when they fit: every Korean word of the
		// first sentence appears whole on some line.
		if w >= 20 {
			for _, word := range []string{"작업을", "완료했습니다.", "테스트"} {
				if !strings.Contains(text, word) {
					t.Errorf("width %d: word %q split across lines:\n%s", w, word, text)
				}
			}
		}
		// The message is longer than six lines at these widths: the last
		// line ends with an ellipsis, and the footer is still there.
		if len(p) == 1+panelText && !strings.HasSuffix(strings.TrimRight(p[len(p)-1], " "), "…") {
			t.Errorf("width %d: truncated panel lacks the ellipsis: %q", w, p[len(p)-1])
		}
		if !strings.Contains(plain(lines[len(lines)-1]), "enter") {
			t.Errorf("width %d: footer pushed out by the panel", w)
		}
		// The selected row stays visible.
		if !strings.Contains(plain(out), "repor") {
			t.Errorf("width %d: selected row hidden by the panel", w)
		}
	}

	// A short message is not padded with blank panel lines or an ellipsis.
	s.Sessions[2].LastMessage = "Done."
	p := panelLines(t, Render(s, 2, 34, 40, th, ic, 0))
	if len(p) != 2 || strings.TrimSpace(p[1]) != "Done." {
		t.Errorf("short message panel = %q", p)
	}
}

func TestRenderDetailPanelYieldsToList(t *testing.T) {
	th, ic := theme.ByName(""), theme.IconSet("unicode")
	s := sampleSnapshot()
	s.Sessions[1].LastMessage = strings.Repeat("long message ", 40)
	for h := 1; h <= 30; h++ {
		out := Render(s, 1, 34, h, th, ic, 0)
		checkBox(t, out, 34, h)
		p := panelLines(t, out)
		if p == nil {
			continue
		}
		// Whenever the panel shows, the list keeps the minimum lines (here
		// all 4 rows = 8 lines) and the selected row.
		if !strings.Contains(plain(out), "notes") || !strings.Contains(plain(out), "infra-check") {
			t.Errorf("height %d: panel squeezed the list:\n%s", h, plain(out))
		}
	}
	if p := panelLines(t, Render(s, 1, 34, 24, th, ic, 0)); len(p) < 2 {
		t.Error("no panel at height 24")
	}
	if p := panelLines(t, Render(s, 1, 34, 14, th, ic, 0)); p != nil {
		t.Errorf("panel shown at height 14 where the list needs the room: %q", p)
	}
	// Unlimited height: full panel.
	if p := panelLines(t, Render(s, 1, 34, 0, th, ic, 0)); len(p) != 1+panelText {
		t.Errorf("unlimited height panel has %d lines", len(p))
	}
}

func TestRenderDetailPanelStripsEscapes(t *testing.T) {
	th, ic := theme.ByName(""), theme.IconSet("unicode")
	s := sampleSnapshot()
	s.Sessions[0].LastMessage = "ok \x1b[2J\x1b[31mred\x1b[0m \x1b]0;title\a\x1b]8;;http://x\x1b\\link\x1b]8;;\x1b\\ bell\a tab\there\r‮done"
	out := Render(s, 0, 34, 0, th, ic, 0)
	p := panelLines(t, out)
	if len(p) != 2 {
		t.Fatalf("panel = %q", p)
	}
	if got, want := strings.TrimSpace(p[1]), "ok red link bell tab heredone"; got != want {
		t.Errorf("panel text = %q, want %q", got, want)
	}
	if strings.Contains(out, "\x1b[2J") || strings.Contains(out, "\x1b]") || strings.Contains(out, "\a") {
		t.Errorf("escape sequence leaked into the render: %q", out)
	}
}

func TestWrap(t *testing.T) {
	cases := []struct {
		in    string
		w, n  int
		want  []string
		label string
	}{
		{"hello world foo", 11, 6, []string{"hello world", "foo"}, "word wrap"},
		{"abcdefghij", 4, 6, []string{"abcd", "efgh", "ij"}, "hard break"},
		{"가나다라마바", 5, 6, []string{"가나", "다라", "마바"}, "wide runes never split"},
		{"가나 다라 마바 사아 자차", 9, 2, []string{"가나 다라", "마바 사…"}, "ellipsis"},
		{"가나 다라 마바 사아", 9, 2, []string{"가나 다라", "마바 사아"}, "exact fit, no ellipsis"},
		{"one\n\n\ntwo", 10, 6, []string{"one", "two"}, "blank lines collapse"},
		{"one\ntwo", 10, 1, []string{"one…"}, "leftover paragraph"},
		{"été é", 4, 6, []string{"été", "é"}, "combining marks"},
		{"", 10, 6, nil, "empty"},
		{"x", 0, 6, nil, "zero width"},
	}
	for _, c := range cases {
		got := wrap(c.in, c.w, c.n, "…")
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: wrap(%q, %d, %d) = %q, want %q", c.label, c.in, c.w, c.n, got, c.want)
		}
	}
	// No width ever exceeds w, for any width, with mixed scripts and
	// emoji sequences.
	in := "한국어 텍스트와 English words 섞임 👨‍👩‍👧 family ☺️ smile " + strings.Repeat("가", 30)
	for w := 1; w <= 40; w++ {
		for _, l := range wrap(in, w, 50, "…") {
			if lipgloss.Width(l) > w {
				t.Errorf("w=%d: line %q is %d cells", w, l, lipgloss.Width(l))
			}
		}
	}
}

func TestRenderToolDetail(t *testing.T) {
	th, ic := theme.ByName("tokyonight"), theme.IconSet("unicode")
	s := sampleSnapshot()
	s.Sessions[0].Detail, s.Sessions[0].Tool, s.Sessions[0].Subagents = "", "WebFetch", 3
	s.Sessions[1].Detail, s.Sessions[1].Tool = "permission prompt", "Bash" // generic sessions-json detail
	s.Sessions[2].Tool = "Edit"                                            // done: stale tool is not shown
	s.Sessions[3].State, s.Sessions[3].Detail, s.Sessions[3].Tool = "working", "background", "Agent"
	out := Render(s, 0, 34, 0, th, ic, 0)
	lines := checkBox(t, out, 34, 0)

	row := func(name string) (string, string) {
		i, first := listLine(t, lines[4:], name)
		return first, plain(lines[4+i+1])
	}
	first, second := row("api-refactor")
	if !strings.Contains(first, "↯3") || !strings.Contains(first, "12m") {
		t.Errorf("subagent chip missing: %q", first)
	}
	if strings.Index(first, "api-refactor") > strings.Index(first, "↯3") {
		t.Errorf("chip should follow the name: %q", first)
	}
	if !strings.Contains(second, "~/src/api · WebFetch") {
		t.Errorf("working row should show the tool: %q", second)
	}
	if _, second := row("infra-check"); !strings.Contains(second, "permission: Bash") {
		t.Errorf("needs_input row should name the tool: %q", second)
	}
	if _, second := row("report-gpu"); strings.Contains(second, "Edit") {
		t.Errorf("done row shows a stale tool: %q", second)
	}
	if _, second := row("notes"); !strings.Contains(second, "background") || strings.Contains(second, "Agent") {
		t.Errorf("background detail should win over the tool: %q", second)
	}

	// Specific needs_input details are kept as they are.
	for detail, want := range map[string]string{"permission: Edit": "permission: Edit", "question": "question", "dialog open": "dialog open"} {
		v := rpc.SessionView{State: "needs_input", Detail: detail, Tool: "Bash"}
		if got := detailText(v); got != want {
			t.Errorf("detailText(%q) = %q, want %q", detail, got, want)
		}
	}

	// The chip gives way on narrow sidebars, never overflowing.
	s.Sessions[0].Subagents = 12
	for w := 1; w <= 40; w++ {
		checkBox(t, Render(s, 0, w, 20, th, ic, 0), w, 20)
	}
	if out := plain(Render(s, 0, 14, 0, th, ic, 0)); strings.Contains(out, "↯") {
		t.Errorf("chip kept at width 14 where the name needs the room:\n%s", out)
	}
	// ascii icons.
	if out := plain(Render(s, 0, 34, 0, th, theme.IconSet("ascii"), 0)); !strings.Contains(out, "&12") {
		t.Errorf("ascii subagent chip missing:\n%s", out)
	}
}

// TestNeedsInputDetailNotCut: at the default width the prompt detail is
// shown whole; the cwd gives way (it keeps no 10-cell floor then).
func TestNeedsInputDetailNotCut(t *testing.T) {
	th, ic := theme.ByName("tokyonight"), theme.IconSet("unicode")
	s := sampleSnapshot()
	s.Sessions[1].Cwd = "/home/user/workspace/.adhoc-smoke"
	s.Sessions[1].Detail, s.Sessions[1].Tool = "permission prompt", "Bash"
	lines := checkBox(t, Render(s, 0, 34, 0, th, ic, 0), 34, 0)
	i, _ := listLine(t, lines[4:], "infra-check")
	if second := plain(lines[4+i+1]); !strings.Contains(second, "permission: Bash") {
		t.Errorf("needs_input detail cut: %q", second)
	}
	// AskUserQuestion is a question, also when the sessions json says
	// "input needed".
	for _, detail := range []string{"permission prompt", "input needed", ""} {
		v := rpc.SessionView{State: "needs_input", Detail: detail, Tool: "AskUserQuestion"}
		if got := detailText(v); got != "question" {
			t.Errorf("detailText(%q, AskUserQuestion) = %q, want question", detail, got)
		}
	}
	if got := detailText(rpc.SessionView{State: "needs_input", Detail: "input needed", Tool: "Bash"}); got != "input needed" {
		t.Errorf("input needed with a stale tool = %q", got)
	}
}

func TestEventsKey(t *testing.T) {
	m := New(nil, theme.ByName(""), theme.IconSet(""), 34).(*model)
	var started [][]string
	m.pop = popupEnv{
		socket: "adhoc-test-x",
		bin:    "/usr/bin/adhoc",
		start:  func(argv []string) error { started = append(started, argv); return nil },
		size:   func(string) (int, int, error) { return 120, 40, nil },
	}
	m.apply(sampleSnapshot())
	m.move(1)
	for _, k := range []tea.KeyPressMsg{{Code: 'l', Text: "l"}, {Code: 'ㅣ', Text: "ㅣ"}} {
		cmd := m.key(k)
		if cmd == nil {
			t.Fatalf("key %q: no command", k.Text)
		}
		if msg := cmd(); msg != nil {
			t.Fatalf("key %q: %+v", k.Text, msg)
		}
	}
	if len(started) != 2 {
		t.Fatalf("started %d popups, want 2", len(started))
	}
	argv := started[0]
	if last := argv[len(argv)-1]; last != "/usr/bin/adhoc events bbbbbbbb-2" {
		t.Errorf("popup command = %q", last)
	}
	if !slices.Contains(argv, "-E") {
		// `adhoc events` is an interactive view on the popup's tty; quitting
		// it (q/Esc) must close the popup.
		t.Errorf("events popup must close when the view exits (-E): %q", argv)
	}
	if i := slices.Index(argv, "-T"); i < 0 || !strings.Contains(argv[i+1], "infra-check") {
		t.Errorf("title lacks the session name: %q", argv)
	}
	if !slices.Equal(started[0], started[1]) {
		t.Errorf("ㅣ and l opened different popups:\n%q\n%q", started[0], started[1])
	}

	// No session selected: nothing happens.
	m.apply(rpc.Snapshot{})
	if cmd := m.key(tea.KeyPressMsg{Code: 'l', Text: "l"}); cmd != nil {
		t.Error("events key with no sessions returned a command")
	}
}

func TestPopupEventsTitleEscaped(t *testing.T) {
	s := popupEvents(rpc.SessionView{ID: "id-1", Name: "#(rm -rf ~)#{pane_id}\x1b[31m"})
	if strings.Contains(strings.ReplaceAll(s.title, "##", ""), "#") {
		t.Errorf("title has an unescaped '#': %q", s.title)
	}
	if strings.ContainsRune(s.title, '\x1b') {
		t.Errorf("title has an escape: %q", s.title)
	}
	if s.hold || !slices.Equal(s.steps[0], []string{"events", "id-1"}) {
		t.Errorf("spec = %+v", s)
	}
}
