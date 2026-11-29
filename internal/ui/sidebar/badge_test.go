package sidebar

import (
	"image/color"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

func segsText(segs []seg) string {
	var b strings.Builder
	for _, s := range segs {
		b.WriteString(s.text)
	}
	return b.String()
}

// TestRenderGitBadge: the second line carries "⎇ branch" with a dirty or
// conflict mark, ahead/behind counts and a colour per state; it shrinks
// the branch, then drops the counts, then itself, and never overflows.
func TestRenderGitBadge(t *testing.T) {
	th, ic := theme.ByName("tokyonight"), theme.IconSet("unicode")
	p := painter{th: th, ic: ic, w: 34}

	for _, tc := range []struct {
		name string
		g    rpc.GitView
		text string
		col  color.Color
	}{
		{"clean", rpc.GitView{Branch: "main"}, "⎇ main", th.Done},
		{"dirty", rpc.GitView{Branch: "main", Dirty: true}, "⎇ main*", th.NeedsInput},
		{"conflict", rpc.GitView{Branch: "main", Dirty: true, Conflicts: 2}, "⎇ main!", th.Error},
		{"detached", rpc.GitView{Branch: "1a2b3c4", Detached: true}, "⎇ (1a2b3c4)", th.Accent},
		{"detached dirty", rpc.GitView{Branch: "1a2b3c4", Detached: true, Dirty: true}, "⎇ (1a2b3c4)*", th.NeedsInput},
		{"ahead behind", rpc.GitView{Branch: "feat/x", Ahead: 2, Behind: 1}, "⎇ feat/x ↑2↓1", th.Done},
		{"ahead only", rpc.GitView{Branch: "dev", Ahead: 3}, "⎇ dev ↑3", th.Done},
		{"stale", rpc.GitView{Branch: "main", Dirty: true, Stale: true}, "⎇ main*?", th.Muted},
		{"stale unknown", rpc.GitView{Stale: true}, "⎇ ?", th.Muted},
		{"korean", rpc.GitView{Branch: "기능/한글"}, "⎇ 기능/한글", th.Done},
		{"escape", rpc.GitView{Branch: "x\x1b[31my"}, "⎇ xy", th.Done},
	} {
		segs := p.gitBadge(&tc.g, 40)
		if got := segsText(segs); got != tc.text {
			t.Errorf("%s: badge %q, want %q", tc.name, got, tc.text)
		}
		if len(segs) == 0 || segs[0].fg != tc.col {
			t.Errorf("%s: colour %v, want %v", tc.name, segs[0].fg, tc.col)
		}
	}
	// Counts in the accent colour (muted when stale).
	if segs := p.gitBadge(&rpc.GitView{Branch: "m", Ahead: 1}, 40); len(segs) != 2 || segs[1].fg != th.Accent {
		t.Errorf("ahead count segs = %+v", segs)
	}

	// Shrinking: branch first (down to 4 cells), then the counts, then nil.
	g := &rpc.GitView{Branch: "feature/very-long-name", Dirty: true, Ahead: 12}
	for w, want := range map[int]string{
		40: "⎇ feature/very-long-name* ↑12",
		20: "⎇ feature/very…* ↑12",
		12: "⎇ feat…* ↑12",
		9:  "⎇ featu…*",
		6:  "⎇ fe…*",
		5:  "",
	} {
		got := segsText(p.gitBadge(g, w))
		if got != want {
			t.Errorf("width %d: %q, want %q", w, got, want)
		}
		if textWidth(got) > w {
			t.Errorf("width %d: %q overflows", w, got)
		}
	}

	// In the sidebar: the second line of the row, after the cwd.
	s := sampleSnapshot()
	s.Sessions[0].Git = &rpc.GitView{Branch: "main", Dirty: true, Ahead: 1}
	s.Sessions[2].Git = &rpc.GitView{Branch: "1a2b3c4", Detached: true}
	s.Sessions[3].Git = &rpc.GitView{Branch: "feature/a-really-long-branch-name", Behind: 4}
	out := Render(s, 0, 34, 0, th, ic, 0)
	lines := checkBox(t, out, 34, 0)
	second := func(name string) string {
		i, _ := listLine(t, lines[4:], name)
		return plain(lines[4+i+1])
	}
	if got := second("api-refactor"); !strings.Contains(got, "~/src/api ⎇ main* ↑1 · Bash") {
		t.Errorf("working row: %q", got)
	}
	if got := second("report-gpu"); !strings.Contains(got, "/srv/reports ⎇ (1a2b3c4)") {
		t.Errorf("detached row: %q", got)
	}
	// The cwd keeps its tail ("~" fits whole), the branch is cut.
	if got := second("notes"); !strings.Contains(got, "~ ⎇ feature/") || !strings.Contains(got, "…") || !strings.Contains(got, "↓4") {
		t.Errorf("long branch row: %q", got)
	}
	// A needs_input prompt still wins the line.
	s.Sessions[1].Git = &rpc.GitView{Branch: "main"}
	s.Sessions[1].Detail = "permission: Bash"
	if got := second2(t, s, th, ic, "infra-check"); !strings.Contains(got, "permission: Bash") {
		t.Errorf("needs_input detail cut by the badge: %q", got)
	}
	// The cwd keeps cwdKeep cells when the branch can give way.
	s.Sessions[0].Cwd = "/home/u/src/some/deep/project"
	s.Sessions[0].Git = &rpc.GitView{Branch: "feature/a-really-long-branch-name"}
	s.Sessions[0].Detail = ""
	s.Sessions[0].State = "idle"
	got := second2(t, s, th, ic, "api-refactor")
	if !strings.Contains(got, "project ⎇ feature") {
		t.Errorf("cwd tail lost to the badge: %q", got)
	}

	// Every width: never wider than the sidebar; ascii icons are pure.
	for w := 1; w <= 40; w++ {
		checkBox(t, Render(s, 0, w, 0, th, ic, 0), w, 0)
		checkBox(t, Render(s, 0, w, 12, th, ic, 0), w, 12) // compact
	}
	a := plain(Render(s, 0, 34, 0, th, theme.IconSet("ascii"), 0))
	if !strings.Contains(a, "git feature") {
		t.Errorf("ascii badge missing:\n%s", a)
	}
	for _, r := range a {
		if r > 127 {
			t.Errorf("ascii render contains %q", r)
			break
		}
	}
	// No badge without git info.
	if out := plain(Render(sampleSnapshot(), 0, 34, 0, th, ic, 0)); strings.Contains(out, "⎇") {
		t.Errorf("badge without Git:\n%s", out)
	}
}

func second2(t *testing.T, s rpc.Snapshot, th theme.Theme, ic theme.Icons, name string) string {
	t.Helper()
	lines := checkBox(t, Render(s, 0, 34, 0, th, ic, 0), 34, 0)
	i, _ := listLine(t, lines[4:], name)
	return plain(lines[4+i+1])
}

// TestGitKey: g opens the git popup of the selected session (ㅎ too); a
// session outside any repository flashes instead. Home goes to the top
// and G / End to the bottom.
func TestGitKey(t *testing.T) {
	m := New(nil, theme.ByName(""), theme.IconSet(""), 34).(*model)
	var started [][]string
	m.pop = popupEnv{
		socket: "adhoc-test-x",
		bin:    "/usr/bin/adhoc",
		start:  func(argv []string) error { started = append(started, argv); return nil },
		size:   func(string) (int, int, error) { return 120, 40, nil },
	}
	s := sampleSnapshot()
	s.Sessions[1].Git = &rpc.GitView{Branch: "main"}
	m.apply(s)
	m.move(1)
	for _, k := range []tea.KeyPressMsg{{Code: 'g', Text: "g"}, {Code: 'ㅎ', Text: "ㅎ"}} {
		cmd := m.key(k)
		if cmd == nil {
			t.Fatalf("key %q: no command", k.Text)
		}
		if msg := cmd(); msg != nil {
			t.Fatalf("key %q: %+v", k.Text, msg)
		}
	}
	if m.cursorID != "bbbbbbbb-2" {
		t.Errorf("g moved the cursor to %q", m.cursorID)
	}
	if len(started) != 2 || !slices.Equal(started[0], started[1]) {
		t.Fatalf("popups = %q", started)
	}
	argv := started[0]
	if last := argv[len(argv)-1]; last != "/usr/bin/adhoc git bbbbbbbb-2" {
		t.Errorf("popup command = %q", last)
	}
	if !slices.Contains(argv, "-E") {
		t.Errorf("git popup must close when the view exits (-E): %q", argv)
	}
	if i := slices.Index(argv, "-T"); i < 0 || !strings.Contains(argv[i+1], "infra-check") {
		t.Errorf("title lacks the session name: %q", argv)
	}
	if i := slices.Index(argv, "-w"); i < 0 || argv[i+1] != "90%" {
		t.Errorf("popup size: %q", argv)
	}

	// No badge (not a repository, or not polled yet): the view opens
	// anyway and says so itself.
	m.move(0)
	cmd := m.key(tea.KeyPressMsg{Code: 'g', Text: "g"})
	if cmd == nil {
		t.Fatal("g without a badge: no command")
	}
	if msg := cmd(); msg != nil {
		t.Errorf("g without a badge = %+v, want the popup", msg)
	}
	if len(started) != 3 {
		t.Errorf("popups = %d, want the git view opened without a badge", len(started))
	}

	// Navigation keys.
	m.move(2)
	m.key(tea.KeyPressMsg{Code: tea.KeyHome})
	if m.cursor != 0 {
		t.Errorf("Home went to %d", m.cursor)
	}
	m.key(tea.KeyPressMsg{Code: 'G', Text: "G"})
	if m.cursor != 3 {
		t.Errorf("G went to %d", m.cursor)
	}
	m.move(1)
	m.key(tea.KeyPressMsg{Code: tea.KeyEnd})
	if m.cursor != 3 {
		t.Errorf("End went to %d", m.cursor)
	}

	// The title is escaped for tmux.
	ps := popupGit(rpc.SessionView{ID: "id-1", Name: "#(rm -rf ~)#{pane_id}\x1b[31m"})
	if strings.Contains(strings.ReplaceAll(ps.title, "##", ""), "#") || strings.ContainsRune(ps.title, '\x1b') {
		t.Errorf("title not escaped: %q", ps.title)
	}
	if ps.hold || !slices.Equal(ps.steps[0], []string{"git", "id-1"}) {
		t.Errorf("spec = %+v", ps)
	}
}
