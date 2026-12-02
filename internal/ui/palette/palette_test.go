package palette

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/tmux"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

var ansiRE = regexp.MustCompile(`\x1b\[[0-9;:?]*[A-Za-z]`)

func plain(s string) string { return ansiRE.ReplaceAllString(s, "") }

var t0 = time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

func sampleSnapshot() rpc.Snapshot {
	return rpc.Snapshot{
		Shown: "aaaaaaaa-1",
		Sessions: []rpc.SessionView{
			{ID: "aaaaaaaa-1", Name: "api-refactor", Cwd: "/home/u/src/api", State: "working", Index: 1, Since: t0.Add(-12 * time.Minute), Git: &rpc.GitView{Branch: "main"}},
			{ID: "bbbbbbbb-2", Name: "infra-check", Cwd: "/home/u/ops", State: "needs_input", Index: 2, Since: t0.Add(-2 * time.Minute)},
			{ID: "cccccccc-3", Name: "리포트-gpu", Cwd: "/srv/reports", State: "done", Unread: true, Index: 3, Since: t0.Add(-10 * time.Second)},
			{ID: "dddddddd-4", Name: "notes", Cwd: "/home/u/src/api", State: "exited", Dead: true, Index: 4, Since: t0.Add(-90 * time.Minute)},
		},
	}
}

// recorder is a fake Env that logs what items do.
type recorder struct{ calls []string }

func (r *recorder) log(format string, args ...any) {
	r.calls = append(r.calls, fmt.Sprintf(format, args...))
}

func (r *recorder) env() Env {
	return Env{
		Call: func(method string, params, _ any) error {
			b, _ := json.Marshal(params)
			r.log("call %s %s", method, b)
			return nil
		},
		NewSession: func(dir string) error { r.log("new %q", dir); return nil },
		Rename:     func(id, name string) error { r.log("rename %s %s", id, name); return nil },
		Confirm:    func(title string) (bool, error) { r.log("confirm %s", title); return true, nil },
		Events:     func(id, name string) error { r.log("events %s", id); return nil },
		Exec: func(hold bool, args ...string) error {
			r.log("exec %v %s", hold, strings.Join(args, " "))
			return nil
		},
		Tmux:   func(args ...string) error { r.log("tmux %s", strings.Join(args, " ")); return nil },
		Themes: []string{"tokyonight", "catppuccin"},
		Theme:  "catppuccin",
		Dirs:   []string{"/home/u/extra", "/srv/reports"},
		Home:   "/home/u",
	}
}

func find(t *testing.T, items []Item, kind, title string) Item {
	t.Helper()
	for _, it := range items {
		if it.Kind == kind && it.Title == title {
			return it
		}
	}
	t.Fatalf("no %s item %q", kind, title)
	return Item{}
}

func TestPaletteItemsFromSnapshot(t *testing.T) {
	rec := &recorder{}
	items := Items(sampleSnapshot(), rec.env())

	// Sessions first, in sidebar order, then actions, then directories.
	var kinds, sessions []string
	for _, it := range items {
		if len(kinds) == 0 || kinds[len(kinds)-1] != it.Kind {
			kinds = append(kinds, it.Kind)
		}
		if it.Kind == KindSession {
			sessions = append(sessions, it.Title)
		}
	}
	if got := strings.Join(kinds, ","); got != "session,action,dir" {
		t.Errorf("kind order = %s", got)
	}
	if got := strings.Join(sessions, ","); got != "api-refactor,infra-check,리포트-gpu,notes" {
		t.Errorf("sessions = %s", got)
	}

	api := find(t, items, KindSession, "api-refactor")
	if api.Subtitle != "~/src/api · working · shown" || api.Key != "M-1" || api.State != "working" {
		t.Errorf("api item = %+v", api)
	}
	if it := find(t, items, KindSession, "infra-check"); it.Subtitle != "~/ops · needs input" || it.Key != "M-2" {
		t.Errorf("infra item = %+v", it)
	}
	if it := find(t, items, KindSession, "리포트-gpu"); it.Subtitle != "/srv/reports · done, unread" {
		t.Errorf("report item = %+v", it)
	}
	if it := find(t, items, KindSession, "notes"); it.State != "exited" {
		t.Errorf("dead session state = %q, want exited", it.State)
	}

	// The shown session is running: no Resume.
	for _, it := range items {
		if it.Title == "Resume session" {
			t.Error("Resume offered for a running session")
		}
	}
	wantActions := map[string]string{ // title -> key hint
		"New session": "M-n", "Rename session": "", "Kill session": "", "Pin session": "",
		"Move session up": "", "Move session down": "", "Session events": "", "Zoom session": "M-z",
		"Toggle grid": "M-w", "Theme: tokyonight": "", "Theme: catppuccin": "", "Doctor": "",
		"Help": "M-/", "Detach": "M-q", "Toggle orchestration": "M-a",
		"Git: status": "M-g", "Git: diff": "", "Git: commit": "", "Git: push": "", "New flow…": "",
		"Reports": "M-e", "Start report server": "", "Token usage": "", "Claude background sessions": "",
		"Update: check for a new release": "", "Update: install the latest release": "",
		// v0.10: the done session 리포트-gpu can be suspended.
		"Suspend session": "", "Suspend idle sessions": "",
		// v0.10.5: notes has exited.
		"Remove ended sessions (1)": "",
		// v0.10.5: the sidebar width and quitting adhoc.
		"Sidebar wider": "", "Sidebar narrower": "", "Sidebar default width": "",
		"Quit adhoc (stop all sessions)": "",
	}
	n := 0
	for _, it := range items {
		if it.Kind != KindAction {
			continue
		}
		n++
		key, ok := wantActions[it.Title]
		if !ok {
			t.Errorf("unexpected action %q", it.Title)
		} else if it.Key != key {
			t.Errorf("%s key = %q, want %q", it.Title, it.Key, key)
		}
	}
	if n != len(wantActions) {
		t.Errorf("%d actions, want %d", n, len(wantActions))
	}
	if it := find(t, items, KindAction, "Theme: catppuccin"); it.Subtitle != "current theme" {
		t.Errorf("current theme subtitle = %q", it.Subtitle)
	}
	// A theme switched at runtime (snapshot) is the current one.
	runtime := sampleSnapshot()
	runtime.Theme = "tokyonight"
	for _, it := range Items(runtime, rec.env()) {
		if it.Title == "Theme: tokyonight" && it.Subtitle != "current theme" ||
			it.Title == "Theme: catppuccin" && it.Subtitle == "current theme" {
			t.Errorf("with snapshot theme tokyonight: %s = %q", it.Title, it.Subtitle)
		}
	}
	if it := find(t, items, KindAction, "Kill session"); it.Subtitle != "api-refactor" {
		t.Errorf("kill subtitle = %q", it.Subtitle)
	}

	// Directories: distinct session cwds by recent activity, then extras.
	var dirs []string
	for _, it := range items {
		if it.Kind == KindDir {
			dirs = append(dirs, it.Title)
		}
	}
	if got := strings.Join(dirs, ","); got != "/srv/reports,~/ops,~/src/api,~/extra" {
		t.Errorf("dirs = %s", got)
	}

	// Running items performs the right calls.
	for _, c := range []struct{ kind, title, want string }{
		{KindSession, "infra-check", `call session.show {"id":"bbbbbbbb-2"}`},
		{KindAction, "New session", `new ""`},
		{KindAction, "Rename session", "rename aaaaaaaa-1 api-refactor"},
		{KindAction, "Pin session", `call session.pin {"id":"aaaaaaaa-1","pinned":true}`},
		{KindAction, "Move session down", `call session.move {"id":"aaaaaaaa-1","delta":1}`},
		{KindAction, "Toggle orchestration", `call session.orchestrate {"id":"aaaaaaaa-1","on":true}`},
		{KindAction, "Theme: tokyonight", `call ui.theme {"name":"tokyonight"}`},
		{KindAction, "Toggle grid", "call grid.toggle {}"},
		{KindAction, "Doctor", "exec true doctor"},
		{KindAction, "Help", "exec false help --popup"},
		{KindAction, "Detach", "tmux detach-client"},
		{KindAction, "Zoom session", `tmux run-shell -C resize-pane -Z -t "` + tmux.ZoomTargetFormat + `"`},
		{KindAction, "Session events", "events aaaaaaaa-1"},
		{KindAction, "Git: status", "exec false git --popup status aaaaaaaa-1"},
		{KindAction, "Git: diff", "exec false git --popup diff aaaaaaaa-1"},
		{KindAction, "Git: commit", "exec false git --popup commit aaaaaaaa-1"},
		{KindAction, "Git: push", "exec false git --popup push aaaaaaaa-1"},
		{KindDir, "~/ops", `new "/home/u/ops"`},
	} {
		rec.calls = nil
		if err := find(t, items, c.kind, c.title).Run(); err != nil {
			t.Errorf("%s: %v", c.title, err)
		}
		if got := strings.Join(rec.calls, "; "); got != c.want {
			t.Errorf("%s ran %q, want %q", c.title, got, c.want)
		}
	}
	rec.calls = nil
	if err := find(t, items, KindAction, "Kill session").Run(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(rec.calls, "; "); got != "confirm Kill api-refactor?\naaaaaaaa · ~/src/api\n"+
		"Stops claude and removes the session from the list.\n"+
		"It has no conversation yet (never prompted), so\nthere may be nothing to restore."+`; call session.kill {"id":"aaaaaaaa-1"}` {
		t.Errorf("kill ran %q", got)
	}

	// With ConfirmDetails the question and the (muted) details are apart.
	env := rec.env()
	env.ConfirmDetails = func(q, d string) (bool, error) { rec.log("details %s | %s", q, d); return true, nil }
	rec.calls = nil
	if err := find(t, Items(sampleSnapshot(), env), KindAction, "Kill session").Run(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(rec.calls, "; "); got != "details Kill api-refactor? | aaaaaaaa · ~/src/api\n"+
		"Stops claude and removes the session from the list.\n"+
		"It has no conversation yet (never prompted), so\nthere may be nothing to restore."+`; call session.kill {"id":"aaaaaaaa-1"}` {
		t.Errorf("kill with ConfirmDetails ran %q", got)
	}

	// A declined confirmation kills nothing.
	env = rec.env()
	env.Confirm = func(string) (bool, error) { return false, nil }
	rec.calls = nil
	if err := find(t, Items(sampleSnapshot(), env), KindAction, "Kill session").Run(); err != nil || len(rec.calls) != 0 {
		t.Errorf("declined kill: err %v, calls %v", err, rec.calls)
	}

	// An exited, pinned shown session offers Resume and Unpin.
	s := sampleSnapshot()
	s.Shown = "dddddddd-4"
	s.Sessions[3].Pinned = true
	items = Items(s, rec.env())
	rec.calls = nil
	if err := find(t, items, KindAction, "Resume session").Run(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(rec.calls, ""); got != `call session.resume {"id":"dddddddd-4"}` {
		t.Errorf("resume ran %q", got)
	}
	find(t, items, KindAction, "Unpin session")

	// No sessions (and nothing shown): only global actions, no directories
	// besides the extras; no session-scoped actions.
	items = Items(rpc.Snapshot{}, rec.env())
	for _, it := range items {
		if it.Kind == KindSession || strings.HasSuffix(it.Title, " session") && it.Title != "New session" || it.Title == "Session events" {
			t.Errorf("unexpected item without sessions: %+v", it)
		}
	}
	find(t, items, KindDir, "~/extra")

	// A bare Env yields no items that would crash.
	for _, it := range Items(sampleSnapshot(), Env{}) {
		if it.Run != nil {
			t.Errorf("item %q runnable without an Env", it.Title)
		}
	}
}

func testModel(t *testing.T, items []Item, w, h int) *model {
	t.Helper()
	m := newModel(items, theme.ByName("tokyonight"), theme.IconSet("unicode"))
	m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	return m
}

func typeText(m *model, s string) {
	for _, r := range s {
		m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

func press(m *model, k tea.KeyPressMsg) tea.Cmd {
	_, cmd := m.Update(k)
	return cmd
}

func checkBox(t *testing.T, out string, w, h int) []string {
	t.Helper()
	lines := strings.Split(out, "\n")
	if len(lines) != h {
		t.Errorf("%d lines, want %d", len(lines), h)
	}
	for i, l := range lines {
		if got := lipgloss.Width(l); got != w {
			t.Errorf("line %d is %d cells, want %d: %q", i, got, w, plain(l))
		}
	}
	return lines
}

func lineWith(t *testing.T, lines []string, sub string) string {
	t.Helper()
	for _, l := range lines {
		if strings.Contains(plain(l), sub) {
			return l
		}
	}
	t.Fatalf("no line contains %q:\n%s", sub, plain(strings.Join(lines, "\n")))
	return ""
}

// highlighted returns the text of line drawn underlined in the theme's
// accent colour: the matched runes.
func highlighted(line string, th theme.Theme) string {
	r, g, b, _ := th.Accent.RGBA()
	accent := fmt.Sprintf("%d;%d;%d", r>>8, g>>8, b>>8)
	var out strings.Builder
	under, fg := false, ""
	for _, tok := range regexp.MustCompile(`\x1b\[[0-9;:]*m|[^\x1b]`).FindAllString(line, -1) {
		if !strings.HasPrefix(tok, "\x1b[") {
			if under && fg == accent {
				out.WriteString(tok)
			}
			continue
		}
		ps := strings.Split(strings.TrimSuffix(strings.TrimPrefix(tok, "\x1b["), "m"), ";")
		for i := 0; i < len(ps); i++ {
			switch ps[i] {
			case "", "0":
				under, fg = false, ""
			case "4":
				under = true
			case "24":
				under = false
			case "38", "48":
				if i+4 < len(ps) && ps[i+1] == "2" {
					if ps[i] == "38" {
						fg = strings.Join(ps[i+2:i+5], ";")
					}
					i += 4
				}
			}
		}
	}
	return out.String()
}

func TestPaletteRenderHighlights(t *testing.T) {
	th := theme.ByName("tokyonight")
	rec := &recorder{}
	items := Items(sampleSnapshot(), rec.env())
	m := testModel(t, items, 72, 18)

	out, cur := m.render()
	lines := checkBox(t, out, 72, 18)
	if !strings.Contains(plain(lines[0]), "❯") || !strings.Contains(plain(lines[0]), fmt.Sprintf("%d/%d", len(items), len(items))) {
		t.Errorf("query line = %q", plain(lines[0]))
	}
	if cur == nil || cur.Y != 0 || cur.X != 3 {
		t.Errorf("cursor = %+v, want the query caret at (3,0)", cur)
	}
	for _, tab := range []string{"All 41", "Sessions 4", "Actions 33", "Dirs 4"} {
		if !strings.Contains(plain(lines[1]), tab) {
			t.Errorf("tabs line %q lacks %q", plain(lines[1]), tab)
		}
	}
	// First row selected: bar, icon, title, subtitle, right-aligned key.
	first := plain(lineWith(t, lines, "api-refactor"))
	if !strings.HasPrefix(first, "▌ ⚡ api-refactor          ~/src/api · working · shown") || !strings.HasSuffix(first, "M-1 ") {
		t.Errorf("first row = %q", first)
	}
	// Subtitles share one column, wide (Korean) titles included.
	col := func(sub string) int {
		l := plain(lineWith(t, lines, sub))
		return lipgloss.Width(l[:strings.Index(l, sub)])
	}
	if a, b, c := col("~/src/api · working"), col("~/ops"), col("/srv/reports · done"); a != b || b != c {
		t.Errorf("subtitle columns %d %d %d differ", a, b, c)
	}

	// 초성 query: the matched syllables are highlighted, the rest is not.
	typeText(m, "ㄹㅍ")
	out, cur = m.render()
	lines = checkBox(t, out, 72, 18)
	row := lineWith(t, lines, "리포트-gpu")
	if got := highlighted(row, th); got != "리포" {
		t.Errorf("highlighted %q in %q, want 리포", got, plain(row))
	}
	if !strings.HasPrefix(plain(row), "▌ ✓ 리포트-gpu") {
		t.Errorf("best match not first/selected: %q", plain(row))
	}
	if cur == nil || cur.X != 3+4 { // two wide jamo
		t.Errorf("cursor after ㄹㅍ = %+v, want x=7", cur)
	}

	// Subtitle matches highlight in the subtitle.
	m = testModel(t, items, 72, 18)
	typeText(m, "ops")
	lines = strings.Split(func() string { s, _ := m.render(); return s }(), "\n")
	row = lineWith(t, lines, "infra-check")
	if got := highlighted(row, th); got != "ops" {
		t.Errorf("subtitle highlight = %q in %q", got, plain(row))
	}

	// Tab cycles the kind filter; the count and rows follow.
	m = testModel(t, items, 72, 18)
	press(m, tea.KeyPressMsg{Code: tea.KeyTab})
	press(m, tea.KeyPressMsg{Code: tea.KeyTab})
	s, _ := m.render()
	lines = checkBox(t, s, 72, 18)
	if !strings.Contains(plain(lines[0]), "33/33") {
		t.Errorf("actions filter count: %q", plain(lines[0]))
	}
	if strings.Contains(plain(s), "infra-check") || !strings.Contains(plain(s), "New session") {
		t.Errorf("actions filter rows:\n%s", plain(s))
	}
	press(m, tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	if filters[m.filter].kind != KindSession {
		t.Errorf("shift+tab -> filter %q", filters[m.filter].label)
	}

	// Empty state.
	typeText(m, "zzzz")
	s, _ = m.render()
	checkBox(t, s, 72, 18)
	if !strings.Contains(plain(s), "No sessions match “zzzz”") {
		t.Errorf("empty state:\n%s", plain(s))
	}

	// Errors replace the key hints.
	m = testModel(t, items, 72, 18)
	m.flash = "unknown method \"ui.theme\""
	s, _ = m.render()
	if last := plain(strings.Split(s, "\n")[17]); !strings.Contains(last, "✗ unknown method") {
		t.Errorf("footer = %q", last)
	}
}

func TestPaletteKeysAndSelection(t *testing.T) {
	rec := &recorder{}
	m := testModel(t, Items(sampleSnapshot(), rec.env()), 72, 12)
	press(m, tea.KeyPressMsg{Code: tea.KeyDown})
	press(m, tea.KeyPressMsg{Code: 'n', Mod: tea.ModCtrl})
	if m.cursor != 2 {
		t.Fatalf("cursor = %d, want 2", m.cursor)
	}
	for i := 0; i < 100; i++ {
		press(m, tea.KeyPressMsg{Code: tea.KeyDown})
	}
	if m.cursor != len(m.hits)-1 {
		t.Errorf("cursor = %d, want clamped at %d", m.cursor, len(m.hits)-1)
	}
	s, _ := m.render()
	lines := checkBox(t, s, 72, 12)
	if !strings.Contains(plain(strings.Join(lines, "\n")), "▌ ⌂ ~/extra") {
		t.Errorf("selection scrolled out of view:\n%s", plain(s))
	}
	// Scrolling back up one row keeps the window still.
	off := m.offset
	press(m, tea.KeyPressMsg{Code: tea.KeyUp})
	if m.offset != off {
		t.Errorf("offset moved %d -> %d on one step up", off, m.offset)
	}

	// Typing resets the selection to the best match; Enter chooses it.
	typeText(m, "infra")
	if cmd := press(m, tea.KeyPressMsg{Code: tea.KeyEnter}); cmd == nil || m.chosen == nil || m.chosen.Title != "infra-check" {
		t.Fatalf("enter chose %+v", m.chosen)
	}

	// Clicking a row runs it.
	m = testModel(t, Items(sampleSnapshot(), rec.env()), 72, 12)
	y := m.lay.rowsTop + 1
	if _, cmd := m.Update(tea.MouseClickMsg{X: 5, Y: y, Button: tea.MouseLeft}); cmd == nil || m.chosen == nil || m.chosen.Title != "infra-check" {
		t.Errorf("click on row %d chose %+v", y, m.chosen)
	}

	// Esc closes without choosing.
	m = testModel(t, Items(sampleSnapshot(), rec.env()), 72, 12)
	if cmd := press(m, tea.KeyPressMsg{Code: tea.KeyEscape}); cmd == nil || m.chosen != nil {
		t.Errorf("esc: cmd %v chosen %+v", cmd, m.chosen)
	}
}

// TestPaletteSizes renders 0 and 200 sessions at the 60x15 terminal's
// popup size (tmux 70%x60%, minus the border: 40x7) and larger.
func TestPaletteSizes(t *testing.T) {
	rec := &recorder{}
	many := rpc.Snapshot{Shown: "s-0"}
	for i := 0; i < 200; i++ {
		many.Sessions = append(many.Sessions, rpc.SessionView{
			ID: fmt.Sprintf("s-%d", i), Name: fmt.Sprintf("세션-%03d-refactor", i),
			Cwd: fmt.Sprintf("/home/u/src/p%d", i), State: "idle", Index: i + 1, Since: t0,
		})
	}
	for _, c := range []struct {
		name string
		snap rpc.Snapshot
	}{{"none", rpc.Snapshot{}}, {"200", many}} {
		for _, size := range [][2]int{{40, 7}, {40, 3}, {20, 5}, {100, 30}, {200, 50}} {
			m := testModel(t, Items(c.snap, rec.env()), size[0], size[1])
			s, _ := m.render()
			checkBox(t, s, size[0], size[1])
			typeText(m, "ㅅㅅ 019")
			s, _ = m.render()
			checkBox(t, s, size[0], size[1])
			if c.name == "200" && size[1] >= 7 && !strings.Contains(plain(s), "세션-019") {
				t.Errorf("%s %v: ㅅㅅ 019 did not surface 세션-019:\n%s", c.name, size, plain(s))
			}
		}
	}
	m := testModel(t, Items(rpc.Snapshot{}, rec.env()), 60, 12)
	press(m, tea.KeyPressMsg{Code: tea.KeyTab}) // Sessions
	s, _ := m.render()
	if !strings.Contains(plain(s), "No sessions yet") || !strings.Contains(plain(s), "M-n creates a session") {
		t.Errorf("no-sessions empty state:\n%s", plain(s))
	}
}

func TestPaletteHostileNames(t *testing.T) {
	s := rpc.Snapshot{Sessions: []rpc.SessionView{
		{ID: "x", Name: "evil\x1b]0;pwn\x07\u202e#{session_name}", Cwd: "/tmp/\x1b[2J", State: "idle", Index: 1},
	}}
	m := testModel(t, Items(s, (&recorder{}).env()), 60, 10)
	out, _ := m.render()
	checkBox(t, out, 60, 10)
	if strings.Contains(out, "\x07") || strings.Contains(out, "\u202e") || strings.Contains(out, "\x1b]") || strings.Contains(out, "\x1b[2J") {
		t.Errorf("control sequences leaked: %q", out)
	}
}

func TestRunWithReopensOnError(t *testing.T) {
	rec := &recorder{}
	env := rec.env()
	fail := true
	env.Call = func(method string, params, result any) error {
		rec.log("call %s", method)
		if method == rpc.MethodStateGet {
			*(result.(*rpc.Snapshot)) = sampleSnapshot()
			return nil
		}
		if fail {
			fail = false
			return errors.New("rpc: unknown method \"session.show\"")
		}
		return nil
	}
	var seen []string
	defer func(orig func(*model) error) { runProgram = orig }(runProgram)
	runProgram = func(m *model) error {
		m.resize(60, 12)
		seen = append(seen, m.in.Value()+"|"+m.flash)
		if len(seen) == 1 {
			typeText(m, "infra")
		}
		m.run() // choose the selected (best) item
		return nil
	}
	if err := RunWith(Options{Theme: theme.ByName(""), Icons: theme.IconSet(""), Env: env}); err != nil {
		t.Fatal(err)
	}
	want := []string{"|", `infra|unknown method "session.show"`}
	if strings.Join(seen, ";") != strings.Join(want, ";") {
		t.Errorf("palette runs = %q, want %q", seen, want)
	}
	if got := strings.Join(rec.calls, "; "); got != "call state.get; call session.show; call state.get; call session.show" {
		t.Errorf("calls = %q", got)
	}

	// Closing without a choice returns at once.
	runProgram = func(*model) error { return nil }
	rec.calls = nil
	if err := RunWith(Options{Theme: theme.ByName(""), Icons: theme.IconSet(""), Env: env}); err != nil || len(rec.calls) != 1 {
		t.Errorf("close: err %v, calls %v", err, rec.calls)
	}
}

func TestPaletteLongPaths(t *testing.T) {
	long := "/data/projects/very/deep/tree/of/folders/service-api"
	s := rpc.Snapshot{Sessions: []rpc.SessionView{{ID: "x", Name: "svc", Cwd: long, State: "idle", Index: 1, Since: t0}}}
	items := Items(s, (&recorder{}).env())
	if it := find(t, items, KindSession, "svc"); it.Subtitle != "…/tree/of/folders/service-api · idle" {
		t.Errorf("session subtitle = %q", it.Subtitle)
	}
	m := testModel(t, items, 40, 10)
	typeText(m, "deepapi")
	for range 3 { // All -> Sessions -> Actions -> Dirs
		press(m, tea.KeyPressMsg{Code: tea.KeyTab})
	}
	out, _ := m.render()
	lines := checkBox(t, out, 40, 10)
	row := lineWith(t, lines, "service-api")
	if p := plain(row); !strings.Contains(p, "⌂ …") || !strings.Contains(p, "/service-api") {
		t.Errorf("dir row should keep the path's tail: %q", p)
	}
	if got := highlighted(row, theme.ByName("tokyonight")); !strings.HasSuffix(got, "api") {
		t.Errorf("tail highlight = %q", got)
	}
}
