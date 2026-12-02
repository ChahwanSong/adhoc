package sidebar

import (
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

// TestCtrlCDetachesCtrlDAsksToQuit (v0.10.5): in every tab Ctrl+C detaches
// the client and Ctrl+D opens the quit confirmation, whose yes runs
// `adhoc quit --yes`; the filter input keeps Ctrl+C = clear.
func TestCtrlCDetachesCtrlDAsksToQuit(t *testing.T) {
	m := New(nil, theme.ByName(""), theme.IconSet(""), 34).(*model)
	var ran, started [][]string
	m.pop = popupEnv{
		socket: "adhoc-test-q",
		bin:    "/usr/bin/adhoc",
		pane:   "%1",
		start:  func(argv []string) error { started = append(started, argv); return nil },
		run:    func(argv []string) error { ran = append(ran, argv); return nil },
		size:   func(string) (int, int, error) { return 120, 40, nil },
	}
	// Before the first snapshot (daemon not up yet) Ctrl+C acts at once
	// instead of waiting in the key queue.
	if _, cmd := m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}); cmd == nil {
		t.Fatal("Ctrl+C before the first snapshot gave no command")
	} else if cmd(); len(ran) != 1 || len(m.pending) != 0 {
		t.Fatalf("Ctrl+C before the first snapshot: ran %q, pending %d", ran, len(m.pending))
	}
	ran = nil
	s := sampleSnapshot()
	s.Sessions[3].Dead = true
	s.Sessions[3].State = "exited"
	s.Hosts = []rpc.HostView{{Name: "h1", Group: "g"}}
	m.apply(s)
	ctrlC := tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
	ctrlD := tea.KeyPressMsg{Code: 'd', Mod: tea.ModCtrl}
	for _, tab := range []string{rpc.TabSessions, rpc.TabHosts, rpc.TabFlows, rpc.TabReports} {
		m.setTab(tab)
		for _, k := range []tea.KeyPressMsg{ctrlC, ctrlD} {
			cmd := m.key(k)
			if cmd == nil {
				t.Fatalf("tab %s: %s gave no command", tab, k.String())
			}
			if msg := cmd(); msg != nil {
				t.Fatalf("tab %s: %s: %+v", tab, k.String(), msg)
			}
		}
	}
	if len(ran) != 4 || !slices.Equal(ran[0], []string{"tmux", "-L", "adhoc-test-q", "detach-client"}) {
		t.Errorf("Ctrl+C ran %q, want detach-client once per tab", ran)
	}
	if len(started) != 4 {
		t.Fatalf("Ctrl+D opened %d popups, want 4", len(started))
	}
	cmd := started[0][len(started[0])-1]
	for _, want := range []string{"'/usr/bin/adhoc' form confirm 'Quit adhoc and stop its 3 running sessions?'",
		"Conversations are kept; run adhoc to resume them. Flows and SSH windows stop too.", " && /usr/bin/adhoc quit --yes --hold"} {
		if !strings.Contains(strings.ReplaceAll(cmd, "'/usr/bin/adhoc'", "/usr/bin/adhoc"), strings.ReplaceAll(want, "'/usr/bin/adhoc'", "/usr/bin/adhoc")) {
			t.Errorf("quit popup command %q lacks %q", cmd, want)
		}
	}
	if !slices.Contains(started[0], " quit adhoc ") || !slices.Contains(started[0], "%1") {
		t.Errorf("quit popup argv %q", started[0])
	}

	// While the filter has the keyboard, Ctrl+C clears it (no detach).
	m.setTab(rpc.TabSessions)
	ran = nil
	m.key(tea.KeyPressMsg{Code: '/', Text: "/"})
	m.key(tea.KeyPressMsg{Code: 'a', Text: "a"})
	if cmd := m.key(ctrlC); cmd != nil {
		cmd()
	}
	if m.editing || m.query() != "" || len(ran) != 0 {
		t.Errorf("Ctrl+C in the filter: editing %v query %q ran %q", m.editing, m.query(), ran)
	}
}

// TestWidthKeys (v0.10.5): < > = send ui.sidebarWidth (2 columns narrower,
// wider, the configured width) in every tab and flash the result.
func TestWidthKeys(t *testing.T) {
	c, h := paramsDaemon(t)
	m := New(c, theme.ByName(""), theme.IconSet(""), 34).(*model)
	m.apply(sampleSnapshot())
	for _, tab := range []string{rpc.TabSessions, rpc.TabFlows} {
		m.setTab(tab)
		for _, k := range []string{"<", ">", "="} {
			cmd := m.key(tea.KeyPressMsg{Code: rune(k[0]), Text: k})
			if cmd == nil {
				t.Fatalf("tab %s: %q gave no command", tab, k)
			}
			if msg, ok := cmd().(infoMsg); !ok || !strings.HasPrefix(msg.text, "width ") {
				t.Errorf("tab %s: %q flashed %+v", tab, k, msg)
			}
		}
	}
	got := h.taken()
	want := []string{`{"delta":-2}`, `{"delta":2}`, `{"reset":true}`}
	if len(got) != 6 {
		t.Fatalf("calls = %+v", got)
	}
	for i, c := range got {
		if c.method != rpc.MethodUISidebarWidth || c.params != want[i%3] {
			t.Errorf("call %d = %+v, want %s %s", i, c, rpc.MethodUISidebarWidth, want[i%3])
		}
	}
}

func TestWidthFlash(t *testing.T) {
	r := rpc.SidebarWidthResult{Width: 40, Effective: 40, Min: 20, Max: 40, Default: 34}
	for _, c := range []struct {
		p      rpc.SidebarWidthParams
		r      rpc.SidebarWidthResult
		before int
		want   string
	}{
		{rpc.SidebarWidthParams{Delta: 2}, r, 38, "width 40 · = resets"},
		{rpc.SidebarWidthParams{Delta: 2}, r, 40, "width 40: widest for this window"},
		{rpc.SidebarWidthParams{Delta: 2}, rpc.SidebarWidthResult{Width: 80, Effective: 80, Min: 20, Max: 80}, 80, "width 80: widest"},
		{rpc.SidebarWidthParams{Delta: 2}, rpc.SidebarWidthResult{Width: 34, Effective: 28, Min: 20, Max: 28}, 28, "width 28: widest for this window"},
		{rpc.SidebarWidthParams{Delta: -2}, rpc.SidebarWidthResult{Width: 20, Effective: 20, Min: 20, Max: 70}, 20, "width 20: narrowest"},
		{rpc.SidebarWidthParams{Reset: true}, rpc.SidebarWidthResult{Width: 34, Effective: 34}, 40, "width 34 (default)"},
		{rpc.SidebarWidthParams{Reset: true}, rpc.SidebarWidthResult{Width: 34, Effective: 24}, 40, "width 24 (34 when wider)"},
	} {
		if got := widthFlash(c.p, c.r, c.before); got != c.want {
			t.Errorf("widthFlash(%+v, %+v, %d) = %q, want %q", c.p, c.r, c.before, got, c.want)
		}
		if len(c.want) > 33 {
			t.Errorf("%q does not fit the footer of a 34-column sidebar", c.want)
		}
	}
}

// TestFooterHintsFit: the footer never overflows the default width, and
// with no sessions yet it shows ^D quit at the default width (ahead of
// q back).
func TestFooterHintsFit(t *testing.T) {
	th, ic := theme.ByName(""), theme.IconSet("")
	checkBox(t, Render(sampleSnapshot(), 0, 34, 0, th, ic, 0), 34, 0)
	empty := rpc.Snapshot{}
	out := Render(empty, 0, 34, 0, th, ic, 0)
	checkBox(t, out, 34, 0)
	if !strings.Contains(plain(out), "^D quit") {
		t.Errorf("the empty footer at 34 columns lacks ^D quit:\n%s", plain(out))
	}
}
