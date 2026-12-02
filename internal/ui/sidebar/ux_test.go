package sidebar

import (
	"context"
	"encoding/json"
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

// underlineRE matches an SGR sequence that turns underline on (the filter
// match highlight).
var underlineRE = regexp.MustCompile(`\x1b\[(?:[0-9:]+;)*4(?:;[0-9:;]+)?m`)

// call is one RPC the fake daemon received.
type call struct {
	method string
	params string
}

type paramsHandler struct {
	mu    sync.Mutex
	calls []call
}

func (h *paramsHandler) Handle(_ context.Context, method string, params json.RawMessage) (any, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, call{method, string(params)})
	return nil, nil
}

func (h *paramsHandler) Subscribe() (<-chan rpc.Snapshot, func()) {
	return make(chan rpc.Snapshot), func() {}
}

func (h *paramsHandler) taken() []call {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := h.calls
	h.calls = nil
	return out
}

// paramsDaemon serves a fake daemon recording methods and params.
func paramsDaemon(t *testing.T) (*rpc.Client, *paramsHandler) {
	t.Helper()
	h := &paramsHandler{}
	sock := filepath.Join(testutil.ShortTempDir(t), "ctl.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = rpc.Serve(ctx, sock, h)
	}()
	t.Cleanup(func() { cancel(); <-done })
	deadline := time.Now().Add(5 * time.Second)
	for {
		c, err := rpc.Dial(sock, time.Second)
		if err == nil {
			t.Cleanup(func() { c.Close() })
			return c, h
		}
		if time.Now().After(deadline) {
			t.Fatalf("dial fake daemon: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func press(m *model, keys ...string) tea.Cmd {
	var cmds []tea.Cmd
	for _, k := range keys {
		var msg tea.KeyPressMsg
		switch k {
		case "enter":
			msg = tea.KeyPressMsg{Code: tea.KeyEnter}
		case "esc":
			msg = tea.KeyPressMsg{Code: tea.KeyEscape}
		case "down":
			msg = tea.KeyPressMsg{Code: tea.KeyDown}
		case "backspace":
			msg = tea.KeyPressMsg{Code: tea.KeyBackspace}
		default:
			r := []rune(k)[0]
			msg = tea.KeyPressMsg{Code: r, Text: k}
		}
		_, cmd := m.Update(msg)
		cmds = append(cmds, cmd)
	}
	return tea.Batch(cmds...)
}

func typeText(m *model, s string) {
	for _, r := range s {
		press(m, string(r))
	}
}

// run executes cmd and every command it batches (in parallel, so ticks
// do not serialise), returning once all have finished.
func run(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	var wg sync.WaitGroup
	var exec func(c tea.Cmd)
	exec = func(c tea.Cmd) {
		defer wg.Done()
		msg := c()
		if b, ok := msg.(tea.BatchMsg); ok {
			for _, sub := range b {
				if sub != nil {
					wg.Add(1)
					go exec(sub)
				}
			}
		}
	}
	wg.Add(1)
	exec(cmd)
	wg.Wait()
}

func newModel(t *testing.T, client *rpc.Client, w, h int) *model {
	t.Helper()
	m := New(client, theme.ByName(""), theme.IconSet("unicode"), w).(*model)
	m.width, m.height, m.online = w, h, true
	return m
}

// TestFilterRows: '/' opens the filter; typing fuzzy-filters rows by name
// (highlighted, 초성 included) or folder and puts the cursor on the first
// match; Enter keeps the filter, Esc clears it and the cursor stays.
// Jamo typed into the filter are text, not sidebar keys.
func TestFilterRows(t *testing.T) {
	m := newModel(t, nil, 34, 30)
	s := sampleSnapshot()
	s.Sessions = append(s.Sessions, rpc.SessionView{ID: "eeeeeeee-5", Name: "리포트-정리", Cwd: "/home/u/문서", State: "idle", Index: 5, Since: t0})
	m.apply(s)

	press(m, "/")
	if !m.editing {
		t.Fatal("'/' did not open the filter")
	}
	typeText(m, "gpu")
	order, match := m.visible()
	if len(order) != 1 || order[0] != 2 || len(match[2]) != 3 {
		t.Fatalf("filter gpu: order %v match %v", order, match)
	}
	if m.cursorID != "cccccccc-3" {
		t.Errorf("cursor on %q, want the first match", m.cursorID)
	}
	v := m.View()
	out := plain(v.Content)
	lines := checkBox(t, v.Content, 34, 30)
	if !strings.Contains(out, "report-gpu") || strings.Contains(strings.Join(strings.Split(out, "\n")[6:], "\n"), "api-refactor") {
		t.Errorf("filtered list:\n%s", out)
	}
	// Line 3 is the tab line (Flows is always in it), the filter under it.
	if !strings.Contains(plain(lines[4]), "/ gpu") || !strings.Contains(plain(lines[4]), "1/5") {
		t.Errorf("filter line = %q", plain(lines[4]))
	}
	if v.Cursor == nil || v.Cursor.Y != 4 || v.Cursor.X != 6 {
		t.Errorf("IME cursor = %+v, want (6,4) after \" / gpu\"", v.Cursor)
	}
	if !underlineRE.MatchString(v.Content) {
		t.Errorf("no underlined match highlight in %q", v.Content)
	}

	// Enter keeps the filter; Esc then clears it, the cursor stays put.
	press(m, "enter")
	if m.editing || m.query() != "gpu" {
		t.Fatalf("enter: editing %v query %q", m.editing, m.query())
	}
	if v := m.View(); v.Cursor != nil {
		t.Error("terminal cursor shown while not editing")
	}
	press(m, "esc")
	if m.query() != "" || m.cursorID != "cccccccc-3" {
		t.Errorf("esc: query %q cursor %q", m.query(), m.cursorID)
	}
	if order, _ := m.visible(); len(order) != 5 {
		t.Errorf("rows after clearing: %v", order)
	}

	// 초성 search, and jamo are text while editing (ㅓ is not 'j').
	press(m, "/")
	typeText(m, "ㄹㅍ")
	if order, _ := m.visible(); len(order) != 1 || order[0] != 4 {
		t.Errorf("초성 filter ㄹㅍ: %v", order)
	}
	typeText(m, "ㅓ")
	if m.query() != "ㄹㅍㅓ" {
		t.Errorf("query = %q", m.query())
	}
	press(m, "esc")

	// By folder: "ops" finds infra-check (~/ops).
	press(m, "/")
	typeText(m, "ops")
	if order, _ := m.visible(); len(order) != 1 || order[0] != 1 {
		t.Errorf("folder filter: %v", order)
	}
	// No match: nothing is selected, Enter does nothing.
	typeText(m, "zzz")
	press(m, "enter")
	if _, ok := m.selected(); ok {
		t.Error("a row is selected while the filter matches nothing")
	}
	if cmd := m.key(tea.KeyPressMsg{Code: tea.KeyEnter}); cmd != nil {
		t.Error("enter with no match returned a command")
	}
	if out := plain(m.View().Content); !strings.Contains(out, "no session matches") || !strings.Contains(out, "0/5") {
		t.Errorf("no-match view:\n%s", out)
	}
}

// TestPinAndMoveKeys: p toggles the pin of the selected row (session.pin),
// J/K move it down/up (session.move), Shift+jamo (when the terminal reports
// Shift) and Shift+↓/↑ (which work in Hangul IME mode) included; the pinned
// row carries the pin marker. Pinned rows come first, as the daemon orders
// them.
func TestPinAndMoveKeys(t *testing.T) {
	c, h := paramsDaemon(t)
	m := newModel(t, c, 34, 30)
	s := sampleSnapshot()
	s.Sessions[1].Pinned = true
	s.Sessions[0], s.Sessions[1] = s.Sessions[1], s.Sessions[0] // infra-check (pinned), api-refactor, ...
	m.apply(s)
	m.move(1)
	run(press(m, "p"))
	m.move(0)
	run(press(m, "p"))
	m.move(2)
	run(press(m, "J"))
	run(press(m, "K"))
	if _, cmd := m.Update(tea.KeyPressMsg{Code: 'ㅓ', Text: "ㅓ", Mod: tea.ModShift}); cmd != nil {
		run(cmd)
	}
	run(m.key(tea.KeyPressMsg{Code: tea.KeyDown, Mod: tea.ModShift}))
	run(m.key(tea.KeyPressMsg{Code: tea.KeyUp, Mod: tea.ModShift}))
	// K on the first unpinned row would cross into the pinned group:
	// nothing moves.
	m.move(1)
	run(press(m, "K"))
	want := []call{
		{rpc.MethodSessionPin, `{"id":"aaaaaaaa-1","pinned":true}`},
		{rpc.MethodSessionPin, `{"id":"bbbbbbbb-2","pinned":false}`},
		{rpc.MethodSessionMove, `{"id":"cccccccc-3","delta":1}`},
		{rpc.MethodSessionMove, `{"id":"cccccccc-3","delta":-1}`},
		{rpc.MethodSessionMove, `{"id":"cccccccc-3","delta":1}`},
		{rpc.MethodSessionMove, `{"id":"cccccccc-3","delta":1}`},
		{rpc.MethodSessionMove, `{"id":"cccccccc-3","delta":-1}`},
	}
	got := h.taken()
	if len(got) != len(want) {
		t.Fatalf("calls = %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("call %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	_, line := listLine(t, strings.Split(plain(m.View().Content), "\n"), "infra-check ")
	if !strings.Contains(line, "infra-check "+theme.IconSet("unicode").Pin) {
		t.Errorf("pinned row lacks the marker: %q", line)
	}
	if _, line := listLine(t, strings.Split(plain(m.View().Content), "\n"), "notes"); strings.Contains(line, theme.IconSet("unicode").Pin) {
		t.Errorf("unpinned row has the marker: %q", line)
	}
}

// TestOrchestrateKeyAndMarker: 'a' (and its jamo ㅁ) sets the selected
// row's orchestrate flag to the opposite of what the snapshot shows
// (session.orchestrate); orchestrated rows carry ⚙ and the header counts
// them.
func TestOrchestrateKeyAndMarker(t *testing.T) {
	c, h := paramsDaemon(t)
	m := newModel(t, c, 34, 30)
	s := sampleSnapshot()
	s.Sessions[0].Orchestrate = true
	m.apply(s)
	m.move(0)
	run(press(m, "a"))
	m.move(1)
	run(press(m, "ㅁ"))
	want := []call{
		{rpc.MethodSessionOrchestrate, `{"id":"` + s.Sessions[0].ID + `","on":false}`},
		{rpc.MethodSessionOrchestrate, `{"id":"` + s.Sessions[1].ID + `","on":true}`},
	}
	if got := h.taken(); len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("calls = %+v, want %+v", got, want)
	}
	gear := theme.IconSet("unicode").Orchestrate
	lines := strings.Split(plain(m.View().Content), "\n")
	name := s.Sessions[0].Name
	if _, line := listLine(t, lines, name+" "); !strings.Contains(line, name+" "+gear) {
		t.Errorf("orchestrated row lacks %s: %q", gear, line)
	}
	if _, line := listLine(t, lines, s.Sessions[1].Name+" "); strings.Contains(line, gear) {
		t.Errorf("plain row has %s: %q", gear, line)
	}
	if !strings.Contains(lines[1], gear+"1") {
		t.Errorf("header lacks the orchestration count: %q", lines[1])
	}
	s.Sessions[1].Orchestrate = true
	m.apply(s)
	if lines := strings.Split(plain(m.View().Content), "\n"); !strings.Contains(lines[1], gear+"2") {
		t.Errorf("header after a second toggle: %q", lines[1])
	}
}

// TestGroupByStatusView: 'o' groups rows under status headers (needs you,
// working, done, idle, exited) and j/k follow the displayed order.
func TestGroupByStatusView(t *testing.T) {
	m := newModel(t, nil, 34, 40)
	s := sampleSnapshot()
	s.Sessions = append(s.Sessions, rpc.SessionView{ID: "ffffffff-6", Name: "gone", State: "exited", Dead: true, Index: 5})
	m.apply(s)
	press(m, "o")
	if !m.groups {
		t.Fatal("o did not turn grouping on")
	}
	out := plain(m.View().Content)
	var heads []string
	for _, l := range strings.Split(out, "\n") {
		if f := strings.Fields(l); len(f) > 1 && f[0][0] >= 'A' && f[0][0] <= 'Z' && strings.ToUpper(f[0]) == f[0] && strings.Contains(l, "──") {
			heads = append(heads, strings.Join(f[:len(f)-1], " "))
		}
	}
	if got := strings.Join(heads, " | "); got != "NEEDS YOU 1 | WORKING 1 | DONE 1 | IDLE 1 | EXITED 1" {
		t.Errorf("group headers = %q\n%s", got, out)
	}
	m.move(1) // infra-check, first in NEEDS YOU
	press(m, "j")
	if m.cursorID != "aaaaaaaa-1" {
		t.Errorf("j from infra-check went to %q, want api-refactor (next displayed)", m.cursorID)
	}
	press(m, "G")
	if m.cursorID != "ffffffff-6" {
		t.Errorf("G went to %q", m.cursorID)
	}
	press(m, "o")
	if out := plain(m.View().Content); strings.Contains(out, "NEEDS YOU") {
		t.Error("o did not turn grouping off")
	}
	if m := New(nil, theme.ByName(""), theme.IconSet(""), 34, GroupByStatus(true)).(*model); !m.groups {
		t.Error("GroupByStatus option ignored")
	}
}

// TestCompactSidebar: under 20 rows (a 60x15 terminal) the sidebar uses one
// header line, no footer rule, one line per session (two for the selected
// one) and no last-message panel; a long list scrolls with the cursor.
func TestCompactSidebar(t *testing.T) {
	th, ic := theme.ByName(""), theme.IconSet("unicode")
	s := sampleSnapshot()
	s.Sessions[0].LastMessage = "a long last message that would take the panel"
	out := render(s, 0, 34, 15, th, ic, 0, renderOpts{})
	lines := checkBox(t, out, 34, 15)
	p := make([]string, len(lines))
	for i, l := range lines {
		p[i] = plain(l)
	}
	if !strings.HasPrefix(p[0], "╭ adhoc ") || !strings.HasSuffix(p[0], "╮") {
		t.Errorf("compact header = %q", p[0])
	}
	if strings.Contains(out, "last message") {
		t.Error("compact mode drew the detail panel")
	}
	for _, name := range []string{"api-refactor", "infra-check", "report-gpu", "notes"} {
		i, _ := listLine(t, p, name)
		next := ""
		if i+1 < len(p) {
			next = p[i+1]
		}
		hasDetail := strings.Contains(next, "~/") || strings.Contains(next, "/srv")
		if name == "api-refactor" != hasDetail {
			t.Errorf("%s: detail line = %v (only the selected row has one)\n%s", name, hasDetail, strings.Join(p, "\n"))
		}
	}
	if !strings.Contains(p[14], "enter") || strings.Contains(p[13], "────") {
		t.Errorf("compact footer: %q / %q", p[13], p[14])
	}
	// 20 rows and more: the full layout.
	if full := strings.Split(plain(render(s, 0, 34, 20, th, ic, 0, renderOpts{})), "\n"); !strings.HasPrefix(full[0], "╭───") {
		t.Errorf("height 20 header = %q", full[0])
	}

	// Many sessions: scrolls, cursor visible, every line fits.
	big := rpc.Snapshot{Focus: rpc.FocusSidebar}
	for i := range 30 {
		big.Sessions = append(big.Sessions, rpc.SessionView{ID: string(rune('a'+i%26)) + "-" + string(rune('0'+i/26)),
			Name: "세션-" + string(rune('a'+i%26)), State: "idle", Index: i + 1, Cwd: "/w"})
	}
	for _, cur := range []int{0, 17, 29} {
		out := render(big, cur, 34, 15, th, ic, 0, renderOpts{})
		lines := checkBox(t, out, 34, 15)
		if !strings.Contains(plain(out), big.Sessions[cur].Name) || !strings.Contains(plain(out), "below") && cur != 29 {
			t.Errorf("cursor %d not visible or no indicator:\n%s", cur, plain(out))
		}
		for _, l := range lines {
			if w := lipgloss.Width(l); w != 34 {
				t.Errorf("line width %d: %q", w, plain(l))
			}
		}
	}
	// The 48x12 popup size and a tiny pane stay in bounds.
	for _, sz := range [][2]int{{48, 12}, {20, 6}, {12, 3}} {
		checkBox(t, render(big, 5, sz[0], sz[1], th, ic, 0, renderOpts{groups: true}), sz[0], sz[1])
	}
}

// TestEarlyKeysQueued: keys pressed before the first snapshot are queued
// and applied to it (not dropped).
func TestEarlyKeysQueued(t *testing.T) {
	c, h := paramsDaemon(t)
	m := newModel(t, c, 34, 30)
	for _, k := range []tea.KeyPressMsg{{Code: 'j', Text: "j"}, {Code: 'ㅓ', Text: "ㅓ"}, {Code: tea.KeyEnter}} {
		if _, cmd := m.Update(k); cmd != nil {
			t.Fatalf("key %v acted before the first snapshot", k)
		}
	}
	if len(m.pending) != 3 || len(h.taken()) != 0 {
		t.Fatalf("pending %d", len(m.pending))
	}
	ch := make(chan rpc.Snapshot)
	close(ch) // the next wait returns at once
	snap := sampleSnapshot()
	snap.Counts = map[string]int{"idle": 4}
	for i := range snap.Sessions {
		snap.Sessions[i].State = "idle" // nothing animates
	}
	_, cmd := m.Update(snapMsg{snap, ch})
	run(cmd)
	if m.cursorID != "cccccccc-3" {
		t.Errorf("cursor = %q, want two rows below the shown session", m.cursorID)
	}
	got := h.taken()
	if len(got) != 1 || got[0].method != rpc.MethodSessionShow || !strings.Contains(got[0].params, "cccccccc-3") {
		t.Errorf("queued enter sent %+v", got)
	}
	if len(m.pending) != 0 {
		t.Errorf("queue not emptied: %d", len(m.pending))
	}
	// Keys older than maxPendingAge (a daemon that was down for long) are
	// dropped rather than acted on out of the blue.
	stale := newModel(t, c, 34, 30)
	press(stale, "j", "enter")
	stale.pendingAt = t0.Add(-2 * maxPendingAge)
	_, cmd = stale.Update(snapMsg{snap, ch})
	run(cmd)
	if stale.cursorID != snap.Shown || len(h.taken()) != 0 || len(stale.pending) != 0 {
		t.Errorf("stale keys applied: cursor %q", stale.cursorID)
	}

	// The queue is bounded.
	m2 := newModel(t, nil, 34, 30)
	for range maxPending + 10 {
		press(m2, "j")
	}
	if len(m2.pending) != maxPending {
		t.Errorf("queue length %d, want %d", len(m2.pending), maxPending)
	}
}

// TestMouseClickSelects: a click selects the row under it, a second click
// on the same row shows it, a click on an attention chip shows that
// session, and the wheel moves the selection.
func TestMouseClickSelects(t *testing.T) {
	c, h := paramsDaemon(t)
	m := newModel(t, c, 34, 30)
	m.apply(sampleSnapshot())
	lines := strings.Split(plain(m.View().Content), "\n")
	y, _ := listLine(t, lines, "notes")

	_, cmd := m.Update(tea.MouseClickMsg{X: 10, Y: y + 1, Button: tea.MouseLeft}) // its detail line
	if m.cursorID != "dddddddd-4" {
		t.Fatalf("click selected %q, want notes", m.cursorID)
	}
	if cmd != nil {
		t.Fatal("a single click ran a command")
	}
	_, cmd = m.Update(tea.MouseClickMsg{X: 3, Y: y, Button: tea.MouseLeft})
	run(cmd)
	if got := h.taken(); len(got) != 1 || got[0].method != rpc.MethodSessionShow || !strings.Contains(got[0].params, "dddddddd-4") {
		t.Errorf("double click sent %+v", got)
	}
	// Right clicks and clicks outside rows do nothing.
	if _, cmd := m.Update(tea.MouseClickMsg{X: 3, Y: y, Button: tea.MouseRight}); cmd != nil {
		t.Error("right click ran a command")
	}
	if _, cmd := m.Update(tea.MouseClickMsg{X: 3, Y: 0, Button: tea.MouseLeft}); cmd != nil {
		t.Error("click on the header ran a command")
	}

	// The attention strip (line 4, under the tab line): the report-gpu
	// chip shows it.
	strip := lines[4]
	x := strings.Index(strip, "report-gpu")
	x = lipgloss.Width(strip[:x])
	_, cmd = m.Update(tea.MouseClickMsg{X: x, Y: 4, Button: tea.MouseLeft})
	run(cmd)
	if got := h.taken(); len(got) != 1 || !strings.Contains(got[0].params, "cccccccc-3") {
		t.Errorf("chip click sent %+v", got)
	}

	m.move(0)
	m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelDown})
	m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelDown})
	m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp})
	if m.cursor != 1 {
		t.Errorf("wheel: cursor %d, want 1", m.cursor)
	}
	if v := m.View(); v.MouseMode != tea.MouseModeCellMotion {
		t.Errorf("mouse mode %v", v.MouseMode)
	}
}

// TestSnapshotTheme: the snapshot's theme (ui.theme at runtime) restyles
// the sidebar; an empty one keeps the configured theme.
func TestSnapshotTheme(t *testing.T) {
	m := newModel(t, nil, 34, 30)
	s := sampleSnapshot()
	m.apply(s)
	if m.th.Name != "tokyonight" {
		t.Fatalf("theme %s", m.th.Name)
	}
	s.Theme = "light"
	m.apply(s)
	if m.th.Name != "light" {
		t.Errorf("theme after a light snapshot = %s", m.th.Name)
	}
	light := lipgloss.NewStyle().Foreground(theme.ByName("light").Fg).Render("x")
	code := light[:strings.Index(light, "x")]
	if !strings.Contains(m.View().Content, code) {
		t.Errorf("view not drawn in the light theme (want %q)", code)
	}
	s.Theme = ""
	m.apply(s)
	if m.th.Name != "light" {
		t.Errorf("an empty snapshot theme changed it to %s", m.th.Name)
	}
}
