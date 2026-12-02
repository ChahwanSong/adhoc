package sidebar

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/testutil"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

var ansiRE = regexp.MustCompile(`\x1b\[[0-9;:]*[A-Za-z]`)

func plain(s string) string { return ansiRE.ReplaceAllString(s, "") }

var t0 = time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

func init() {
	now = func() time.Time { return t0 }
	homeDir = "/home/u"
}

func sampleSnapshot() rpc.Snapshot {
	return rpc.Snapshot{
		Shown: "aaaaaaaa-1",
		Focus: rpc.FocusSidebar,
		Sessions: []rpc.SessionView{
			{ID: "aaaaaaaa-1", Short: "aaaaaaaa", Name: "api-refactor", Cwd: "/home/u/src/api", State: "working", Detail: "Bash", Index: 1, Since: t0.Add(-12 * time.Minute)},
			{ID: "bbbbbbbb-2", Short: "bbbbbbbb", Name: "infra-check", Cwd: "/home/u/ops", State: "needs_input", Detail: "permission prompt", Index: 2, Since: t0.Add(-2 * time.Minute)},
			{ID: "cccccccc-3", Short: "cccccccc", Name: "report-gpu", Cwd: "/srv/reports", State: "done", Unread: true, Index: 3, Since: t0.Add(-10 * time.Second)},
			{ID: "dddddddd-4", Short: "dddddddd", Name: "notes", Cwd: "/home/u", State: "idle", Index: 4, Since: t0.Add(-90 * time.Minute)},
		},
		Counts: map[string]int{"working": 1, "needs_input": 1, "done": 1, "idle": 1},
	}
}

func checkBox(t *testing.T, out string, width, height int) []string {
	t.Helper()
	lines := strings.Split(out, "\n")
	if height > 0 && len(lines) != height {
		t.Errorf("got %d lines, want %d", len(lines), height)
	}
	for i, l := range lines {
		if w := lipgloss.Width(l); w > width {
			t.Errorf("line %d is %d cells wide (> %d): %q", i, w, width, plain(l))
		}
	}
	return lines
}

// listLine returns the first line containing sub after the attention strip
// (the strip repeats names as chips).
func listLine(t *testing.T, lines []string, sub string) (int, string) {
	t.Helper()
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.Contains(plain(lines[i]), sub) {
			// walk up to the first occurrence within the list block
			j := i
			for j > 0 && strings.Contains(plain(lines[j-1]), sub) {
				j--
			}
			return j, plain(lines[j])
		}
	}
	t.Fatalf("no line contains %q", sub)
	return 0, ""
}

func TestRenderSnapshot(t *testing.T) {
	th, ic := theme.ByName("tokyonight"), theme.IconSet("unicode")
	out := Render(sampleSnapshot(), 1, 34, 24, th, ic, 2)
	lines := checkBox(t, out, 34, 24)
	text := plain(out)

	for _, want := range []string{"adhoc", "api-refactor", "infra-check", "report-gpu", "notes", "⚡1", "⚠1", "✓1", "⠹", "12m", "now", "1h", "~/src/api", "permission prompt"} {
		if !strings.Contains(text, want) {
			t.Errorf("render lacks %q:\n%s", want, text)
		}
	}
	if !strings.HasPrefix(plain(lines[0]), "╭") || !strings.HasPrefix(plain(lines[2]), "╰") {
		t.Errorf("header is not a rounded box:\n%s", text)
	}
	// Attention strip: needs_input chip before the unread done chip.
	strip := plain(lines[3])
	if i, j := strings.Index(strip, "infra-check"), strings.Index(strip, "report-gpu"); i < 0 || j < 0 || i > j {
		t.Errorf("attention strip %q should list infra-check then report-gpu", strip)
	}
	// Selection bar on both lines of the selected (2nd) row only.
	i, sel := listLine(t, lines[4:], "infra-check")
	if !strings.HasPrefix(sel, "▌") || !strings.HasPrefix(plain(lines[4+i+1]), "▌") {
		t.Errorf("selected row lacks the bar: %q / %q", sel, plain(lines[4+i+1]))
	}
	if _, row := listLine(t, lines[4:], "api-refactor"); strings.HasPrefix(row, "▌") {
		t.Errorf("unselected row has the bar: %q", row)
	}
	if strings.Count(text, "▌") != 2 {
		t.Errorf("want exactly 2 bar glyphs, got %d", strings.Count(text, "▌"))
	}
	if !strings.Contains(plain(lines[len(lines)-1]), "enter show") {
		t.Errorf("footer hints missing: %q", plain(lines[len(lines)-1]))
	}
	// Stable order: list rows follow snapshot order regardless of state.
	a, _ := listLine(t, lines[4:], "api-refactor")
	n, _ := listLine(t, lines[4:], "notes")
	if a > i || i > n {
		t.Errorf("rows reordered: api=%d infra=%d notes=%d", a, i, n)
	}
}

func TestRenderSpinnerAndPulseAnimate(t *testing.T) {
	th, ic := theme.ByName(""), theme.IconSet("unicode")
	s := sampleSnapshot()
	f0, f1 := plain(Render(s, 0, 34, 24, th, ic, 0)), plain(Render(s, 0, 34, 24, th, ic, 1))
	if !strings.Contains(f0, "⠋") || !strings.Contains(f1, "⠙") {
		t.Error("spinner frame does not follow frame")
	}
	// The pulse changes only colour, so compare styled output 4 frames apart.
	if Render(s, 0, 34, 24, th, ic, 0) == Render(s, 0, 34, 24, th, ic, 4+10*4) {
		t.Error("needs_input pulse did not change between shades")
	}
}

func TestRenderNarrow(t *testing.T) {
	th, ic := theme.ByName("tokyonight"), theme.IconSet("unicode")
	s := sampleSnapshot()
	s.Sessions[0].Name = "한글로-된-아주-긴-세션-이름입니다"
	s.Sessions[1].Name = "an-extremely-long-session-name-that-cannot-fit"
	s.Sessions[2].Cwd = "/very/long/path/that/goes/on/and/on/forever"
	for _, h := range []int{0, 24, 9, 4} {
		out := Render(s, 0, 20, h, th, ic, 0)
		checkBox(t, out, 20, h)
		if h == 0 || h == 24 {
			if !strings.Contains(plain(out), "…") {
				t.Errorf("height %d: no ellipsis in narrow render:\n%s", h, plain(out))
			}
			if !strings.Contains(plain(out), "한글") {
				t.Errorf("height %d: korean name dropped entirely", h)
			}
		}
	}
	for w := 1; w <= 40; w++ {
		checkBox(t, Render(s, 3, w, 30, th, ic, 7), w, 30)
	}
	// Many attention chips overflow into "+N".
	for i := range s.Sessions {
		s.Sessions[i].State = "needs_input"
	}
	for w := 1; w <= 60; w++ {
		checkBox(t, Render(s, 0, w, 30, th, ic, 0), w, 30)
	}
	if out := plain(Render(s, 0, 34, 30, th, ic, 0)); !strings.Contains(out, "+") {
		t.Errorf("no +N overflow chip:\n%s", out)
	}
}

func TestRenderASCII(t *testing.T) {
	th, ic := theme.ByName("tokyonight"), theme.IconSet("ascii")
	s := sampleSnapshot()
	s.Sessions[3].Name = "메모"
	for _, w := range []int{20, 34} {
		text := plain(Render(s, 1, w, 24, th, ic, 3))
		text = strings.ReplaceAll(text, "메모", "")
		for _, r := range text {
			if r > 127 {
				t.Fatalf("width %d: non-ASCII %q in ascii render:\n%s", w, r, text)
			}
		}
	}
}

func TestRenderEmptyAndScroll(t *testing.T) {
	th, ic := theme.ByName("tokyonight"), theme.IconSet("unicode")
	empty := plain(Render(rpc.Snapshot{Focus: rpc.FocusSidebar}, 0, 34, 20, th, ic, 0))
	if !strings.Contains(empty, "no sessions yet") {
		t.Errorf("empty state missing:\n%s", empty)
	}

	s := rpc.Snapshot{Focus: rpc.FocusSidebar}
	for i := 0; i < 30; i++ {
		id := strings.Repeat(string(rune('a'+i%26)), 8) + "-x"
		s.Sessions = append(s.Sessions, rpc.SessionView{ID: id, Name: "sess-" + string(rune('A'+i%26)) + "z", State: "idle", Index: i + 1})
	}
	out := Render(s, 25, 34, 16, th, ic, 0)
	checkBox(t, out, 34, 16)
	if !strings.Contains(plain(out), "▌") || !strings.Contains(plain(out), "sess-Zz") {
		t.Errorf("cursor row not scrolled into view:\n%s", plain(out))
	}
	if !strings.Contains(plain(out), "below") {
		t.Errorf("no overflow indicator:\n%s", plain(out))
	}
}

func TestKeyNameMapsJamo(t *testing.T) {
	cases := []struct {
		msg  tea.KeyPressMsg
		want string
	}{
		{tea.KeyPressMsg{Code: 'ㅓ', Text: "ㅓ"}, "j"},
		{tea.KeyPressMsg{Code: 'ㄲ', Text: "ㄲ", Mod: tea.ModShift}, "R"},
		{tea.KeyPressMsg{Code: 'r', Text: "R", Mod: tea.ModShift}, "R"},
		{tea.KeyPressMsg{Code: 'ㅓ', Text: "ㅓ", Mod: tea.ModShift}, "J"}, // Shift+j in Hangul mode: move down
		{tea.KeyPressMsg{Code: '/', Text: "/"}, "/"},
		{tea.KeyPressMsg{Code: tea.KeyEnter}, "enter"},
		{tea.KeyPressMsg{Code: tea.KeyDown}, "down"},
		{tea.KeyPressMsg{Code: tea.KeyEscape}, "esc"},
	}
	for _, c := range cases {
		if got := keyName(c.msg); got != c.want {
			t.Errorf("keyName(%+v) = %q, want %q", c.msg, got, c.want)
		}
	}
}

func TestApplyKeepsCursorOnSession(t *testing.T) {
	m := New(nil, theme.ByName(""), theme.IconSet(""), 34).(*model)
	s := sampleSnapshot()
	m.apply(s) // first snapshot: cursor jumps to the shown session
	if m.cursorID != "aaaaaaaa-1" {
		t.Fatalf("cursor starts on %q, want shown session", m.cursorID)
	}
	m.move(2)
	s.Sessions = append([]rpc.SessionView{{ID: "zzzzzzzz-0", Name: "new"}}, s.Sessions...)
	m.apply(s)
	if m.cursorID != "cccccccc-3" || m.cursor != 3 {
		t.Errorf("cursor = %d/%q, want 3/cccccccc-3", m.cursor, m.cursorID)
	}
	s.Sessions = s.Sessions[:2]
	m.apply(s)
	if m.cursor != 1 {
		t.Errorf("cursor not clamped after removal: %d", m.cursor)
	}
}

// TestApplyFollowsShown: the selection bar follows the shown session when
// it changes (M-j, M-1, new session) but not on unrelated snapshots.
func TestApplyFollowsShown(t *testing.T) {
	m := New(nil, theme.ByName(""), theme.IconSet(""), 34).(*model)
	s := sampleSnapshot()
	m.apply(s)
	m.move(3) // the user browses in the sidebar
	s.Counts = map[string]int{"idle": 4}
	m.apply(s)
	if m.cursorID != "dddddddd-4" {
		t.Errorf("status-only snapshot moved the cursor to %q", m.cursorID)
	}
	s.Shown = "bbbbbbbb-2"
	m.apply(s)
	if m.cursorID != "bbbbbbbb-2" || m.cursor != 1 {
		t.Errorf("cursor = %d/%q after the shown session changed, want 1/bbbbbbbb-2", m.cursor, m.cursorID)
	}
	s.Shown = "" // shown session killed: the cursor stays put
	m.apply(s)
	if m.cursorID != "bbbbbbbb-2" {
		t.Errorf("cursor moved to %q when nothing is shown", m.cursorID)
	}
}

// TestEnterResumesExited: Enter on an exited row resumes it (resume shows
// it); show alone would be refused for a session without a pane.
func TestEnterResumesExited(t *testing.T) {
	var got []string
	srv := fakeDaemon(t, func(method string) { got = append(got, method) })
	m := New(srv, theme.ByName(""), theme.IconSet(""), 34).(*model)
	s := sampleSnapshot()
	s.Sessions[3].State, s.Sessions[3].Dead, s.Sessions[3].Detail = "exited", true, "not running"
	m.apply(s)
	for _, row := range []int{0, 3} {
		m.move(row)
		if cmd := m.key(tea.KeyPressMsg{Code: tea.KeyEnter}); cmd != nil {
			if msg := cmd(); msg != nil {
				t.Fatalf("enter on row %d: %+v", row, msg)
			}
		}
	}
	want := []string{rpc.MethodSessionShow, rpc.MethodSessionResume}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("calls = %v, want %v", got, want)
	}
}

// TestHeaderIdleExcludesExited: with nothing active the header counts idle
// and exited sessions separately.
func TestHeaderIdleExcludesExited(t *testing.T) {
	th, ic := theme.ByName(""), theme.IconSet("unicode")
	s := rpc.Snapshot{
		Sessions: []rpc.SessionView{
			{ID: "a", Name: "a", State: "idle", Index: 1},
			{ID: "b", Name: "b", State: "exited", Dead: true, Index: 2},
			{ID: "c", Name: "c", State: "exited", Dead: true, Index: 3},
		},
		Counts: map[string]int{"idle": 1, "exited": 2},
	}
	head := plain(strings.Join(strings.Split(Render(s, 0, 34, 20, th, ic, 0), "\n")[:3], "\n"))
	if !strings.Contains(head, ic.Idle+"1") || !strings.Contains(head, ic.Exited+"2") {
		t.Errorf("header = %q, want %s1 and %s2", head, ic.Idle, ic.Exited)
	}
}

// TestSuspendedAndRestoreBadge: a suspended session shows the pause icon
// and "suspended", the idle header counts it apart, and a running restore
// adds "restoring n/m" to the header (just "n/m" when narrow). Enter on a
// suspended row resumes it.
func TestSuspendedAndRestoreBadge(t *testing.T) {
	th := theme.ByName("")
	for _, kind := range []string{"unicode", "ascii"} {
		ic := theme.IconSet(kind)
		s := rpc.Snapshot{
			Sessions: []rpc.SessionView{
				{ID: "a", Name: "alpha", State: "idle", Index: 1},
				{ID: "b", Name: "beta", State: "suspended", Dead: true, Index: 2, Cwd: "/w"},
				{ID: "c", Name: "gamma", State: "restoring", Detail: "queued", Dead: true, Index: 3},
			},
			Counts: map[string]int{"idle": 1, "suspended": 1, "restoring": 1},
		}
		out := plain(Render(s, 0, 34, 30, th, ic, 0))
		lines := strings.Split(out, "\n")
		head := strings.Join(lines[:3], "\n")
		if !strings.Contains(head, ic.Suspended+"1") || !strings.Contains(head, ic.Idle+"2") {
			t.Errorf("%s header = %q, want %s1 and %s2", kind, head, ic.Suspended, ic.Idle)
		}
		if !strings.Contains(out, ic.Suspended+" beta") {
			t.Errorf("%s suspended row missing:\n%s", kind, out)
		}
		// The word repeats the unicode pause icon: only ascii rows and the
		// selected row spell it out.
		if got := strings.Contains(out, "suspended"); got != ic.ASCII {
			t.Errorf("%s unselected suspended row says suspended = %v:\n%s", kind, got, out)
		}
		if sel := plain(Render(s, 1, 34, 30, th, ic, 0)); !strings.Contains(sel, "/w · suspended") && !strings.Contains(sel, "/w - suspended") {
			t.Errorf("%s selected suspended row lacks the state word:\n%s", kind, sel)
		}
		// An unread suspended session (a result the restore suspended before
		// the user saw it) is in the attention strip with the row's paused
		// icon (in the done colour), so chip, row and header agree.
		s.Sessions[1].Unread = true
		raw := Render(s, 0, 34, 30, th, ic, 0)
		uout := strings.Split(plain(raw), "\n")
		if strip := uout[3]; !strings.Contains(strip, ic.Suspended+" beta") {
			t.Errorf("%s attention strip lacks the unread suspended session: %q", kind, strip)
		}
		if strip := strings.Split(raw, "\n")[3]; !strings.Contains(strip, paint(" "+ic.Suspended+" ", th.Done, th.SelBg, false, false)) {
			t.Errorf("%s suspended chip not in the done colour: %q", kind, strip)
		}
		s.Sessions[1].Unread = false
		if !strings.Contains(out, "queued") {
			t.Errorf("%s queued detail missing:\n%s", kind, out)
		}
		if strings.Contains(out, "restoring 1/3") {
			t.Errorf("%s badge without a running restore", kind)
		}
		s.Restore = &rpc.RestoreStatus{Running: true, Done: 1, Total: 3}
		head = strings.Join(strings.Split(plain(Render(s, 0, 34, 30, th, ic, 0)), "\n")[:3], "\n")
		if !strings.Contains(head, "adhoc restoring 1/3") {
			t.Errorf("%s header while restoring = %q", kind, head)
		}
		for _, w := range []int{34, 22, 14, 8} {
			for _, l := range strings.Split(plain(Render(s, 0, w, 30, th, ic, 0)), "\n") {
				if lipgloss.Width(l) > w {
					t.Errorf("%s width %d: line %q is %d wide", kind, w, l, lipgloss.Width(l))
				}
			}
		}
		narrow := strings.Split(plain(Render(s, 0, 16, 30, th, ic, 0)), "\n")[1]
		if !strings.Contains(narrow, "adhoc 1/3") {
			t.Errorf("%s narrow header = %q, want the short badge", kind, narrow)
		}
	}

	var got []string
	srv := fakeDaemon(t, func(method string) { got = append(got, method) })
	m := New(srv, th, theme.IconSet(""), 34).(*model)
	snap := sampleSnapshot()
	snap.Sessions[2].State, snap.Sessions[2].Dead = "suspended", true
	m.apply(snap)
	m.move(2)
	if cmd := m.key(tea.KeyPressMsg{Code: tea.KeyEnter}); cmd != nil {
		if msg := cmd(); msg != nil {
			t.Fatalf("enter: %+v", msg)
		}
	}
	if strings.Join(got, ",") != rpc.MethodSessionResume {
		t.Errorf("enter on a suspended row called %v, want resume", got)
	}
}

// TestViewBeforeFirstSnapshot: before the daemon's first snapshot the
// sidebar draws one short line, not a full-width frame or a reconnect
// banner.
func TestViewBeforeFirstSnapshot(t *testing.T) {
	m := New(nil, theme.ByName(""), theme.IconSet("unicode"), 34).(*model)
	m.width, m.height = 200, 50
	m.lostAt = time.Now()
	if got := plain(m.View().Content); strings.Contains(got, "\n") || !strings.Contains(got, "starting") {
		t.Errorf("view before the first snapshot = %q", got)
	}
	m.lostAt = time.Now().Add(-2 * startGrace)
	if got := plain(m.View().Content); !strings.Contains(got, "reconnecting") {
		t.Errorf("no reconnect banner after the start grace:\n%s", got)
	}
	m.lostAt = time.Time{}
	m.online = true
	m.apply(sampleSnapshot())
	if got := plain(m.View().Content); !strings.Contains(got, "api-refactor") {
		t.Errorf("snapshot not rendered:\n%s", got)
	}
}

type recordingHandler struct{ record func(string) }

func (h recordingHandler) Handle(_ context.Context, method string, _ json.RawMessage) (any, error) {
	h.record(method)
	return nil, nil
}

func (h recordingHandler) Subscribe() (<-chan rpc.Snapshot, func()) {
	ch := make(chan rpc.Snapshot)
	return ch, func() {}
}

// fakeDaemon serves an RPC socket that records every called method and
// returns a client connected to it.
func fakeDaemon(t *testing.T, record func(string)) *rpc.Client {
	t.Helper()
	var mu sync.Mutex
	sock := filepath.Join(testutil.ShortTempDir(t), "ctl.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = rpc.Serve(ctx, sock, recordingHandler{func(m string) { mu.Lock(); defer mu.Unlock(); record(m) }})
	}()
	t.Cleanup(func() { cancel(); <-done })
	deadline := time.Now().Add(5 * time.Second)
	for {
		c, err := rpc.Dial(sock, time.Second)
		if err == nil {
			t.Cleanup(func() { c.Close() })
			return c
		}
		if time.Now().After(deadline) {
			t.Fatalf("dial fake daemon: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestPopupArgv(t *testing.T) {
	e := popupEnv{socket: "adhoc-test-x", bin: "/opt/my bin/adhoc", pane: "%3"}
	v := rpc.SessionView{ID: "id-1", Name: "it's", Cwd: "/srv/x", LastMessage: "done"}
	got := e.argv(popupKill(v), 200, 50)
	want := []string{"tmux", "-L", "adhoc-test-x", "display-popup", "-E", "-w", "56", "-h", "12", "-T", " kill session ", "-t", "%3",
		`'/opt/my bin/adhoc' form confirm 'Kill it'\''s?' 'id-1 · /srv/x` + "\nStops claude and removes the session from the list.\n" +
			"The conversation is kept. Bring it back with\n" +
			`"Restore killed session" or adhoc restore id-1' && '/opt/my bin/adhoc' kill id-1 --yes`}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Errorf("argv =\n%q\nwant\n%q", got, want)
	}
	small := e.argv(popupNew(), 40, 10)
	if small[6] != "38" || small[8] != "8" {
		t.Errorf("popup not clamped to client: %q", small)
	}
	unknown := e.argv(popupNew(), 0, 0)
	if unknown[6] != "60%" || unknown[8] != "50%" {
		t.Errorf("unknown client size should use percentages: %q", unknown)
	}
}

// TestPopupCommandSurvivesFormatExpansion pins the fix for tmux format
// injection: a session named "#(touch …)" must reach the shell verbatim and
// never be executed by tmux. It expands the popup command the same way
// display-popup does (format expansion) on a private tmux server.
func TestPopupCommandSurvivesFormatExpansion(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	dir := t.TempDir()
	marker := filepath.Join(dir, "PWN")
	e := popupEnv{socket: "adhoc-test-popfmt", bin: "/opt/a#b/adhoc"}
	v := rpc.SessionView{ID: "id-1", Name: "#(touch " + marker + ")#[fg=red]x"}
	argv := e.argv(popupKill(v), 200, 50)
	cmd := argv[len(argv)-1]
	if !strings.Contains(cmd, "##(touch") {
		t.Fatalf("popup command not escaped: %q", cmd)
	}

	sock := fmt.Sprintf("adhoc-test-popfmt-%d", os.Getpid())
	tm := func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "tmux", append([]string{"-L", sock, "-f", "/dev/null"}, args...)...).Output()
		return strings.TrimRight(string(out), "\n"), err
	}
	if _, err := tm("new-session", "-d", "-s", "p", "sleep 30"); err != nil {
		t.Fatalf("start tmux: %v", err)
	}
	t.Cleanup(func() {
		// tmux 3.4 does not always unlink the socket on kill-server.
		path, _ := tm("display-message", "-p", "#{socket_path}")
		_, _ = tm("kill-server")
		if strings.HasSuffix(path, "/"+sock) {
			_ = os.Remove(path)
		}
	})
	got, err := tm("display-message", "-p", cmd)
	if err != nil {
		t.Fatalf("expand: %v", err)
	}
	want := shellQuote(append([]string{e.bin, "form", "confirm"}, killQuestion(v)...)) + " && " +
		shellQuote([]string{e.bin, "kill", v.ID, "--yes"})
	if got != want {
		t.Errorf("expanded command =\n%q\nwant\n%q", got, want)
	}
	time.Sleep(300 * time.Millisecond) // #() jobs run asynchronously
	if _, err := os.Stat(marker); err == nil {
		t.Fatalf("tmux executed the #() in the session name")
	}
}
