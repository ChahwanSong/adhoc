package sidebar

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

func windowModel(t *testing.T) (*model, *[][]string) {
	t.Helper()
	m := New(nil, theme.ByName(""), theme.IconSet(""), 34).(*model)
	var started [][]string
	m.pop = popupEnv{
		socket: "adhoc-test-x",
		bin:    "/usr/bin/adhoc",
		start:  func(argv []string) error { started = append(started, argv); return nil },
		size:   func(string) (int, int, error) { return 120, 40, nil },
	}
	s := sampleSnapshot()
	s.Sessions[2].Kind = rpc.KindBG
	m.apply(s)
	return m, &started
}

func TestWindowSidebarKeyFree(t *testing.T) {
	m, started := windowModel(t)
	m.move(1)
	for _, k := range []tea.KeyPressMsg{{Code: 'm', Text: "m"}, {Code: 'ㅡ', Text: "ㅡ"}} {
		if cmd := m.key(k); cmd == nil {
			t.Fatalf("%q: no command", k.Text)
		} else {
			cmd()
		}
	}
	if len(*started) != 2 {
		t.Fatalf("started %d popups", len(*started))
	}
	for _, argv := range *started {
		if last := argv[len(argv)-1]; last != "/usr/bin/adhoc form window bbbbbbbb-2" {
			t.Errorf("popup command %q", last)
		}
	}
	// A background session's row: nothing.
	m.cursor = 2
	if v, ok := m.selected(); !ok || v.Kind != rpc.KindBG {
		t.Fatalf("selected %+v", v)
	}
	if cmd := m.key(tea.KeyPressMsg{Code: 'm', Text: "m"}); cmd != nil {
		t.Error("m on a bg row")
	}
	// The other tabs: m does nothing.
	for _, tab := range []string{rpc.TabHosts, rpc.TabFlows, rpc.TabReports} {
		m.tab = tab
		if cmd := m.key(tea.KeyPressMsg{Code: 'm', Text: "m"}); cmd != nil {
			if msg := cmd(); msg != nil {
				t.Errorf("%s: m gave %+v", tab, msg)
			}
		}
	}
	if len(*started) != 2 {
		t.Errorf("popups after the no-op cases: %d", len(*started))
	}
}

func withWindowNow(t *testing.T, now time.Time) {
	prev := windowNow
	windowNow = func() time.Time { return now }
	t.Cleanup(func() { windowNow = prev })
}

func TestWindowChip(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	withWindowNow(t, now)
	th := theme.ByName("")
	p := painter{th: th, ic: theme.IconSet(""), w: 34}
	for _, c := range []struct {
		w    rpc.WindowView
		text string
		red  bool
	}{
		{rpc.WindowView{Until: now.Add(22*time.Minute + time.Second)}, "⚒23m", false},
		{rpc.WindowView{Until: now.Add(90 * time.Second)}, "⚒2m", true},
		{rpc.WindowView{Until: now.Add(40 * time.Second)}, "⚒<1m", true},
		{rpc.WindowView{Until: now.Add(20 * time.Minute), NoPrompt: true}, "⚒20m", true},
		// v0.11.0: windows up to 24h count down in hours; "+" marks one
		// that includes subagent commands; no-prompt stays red all along.
		{rpc.WindowView{Until: now.Add(5*time.Hour + 11*time.Minute + time.Second)}, "⚒5h12m", false},
		{rpc.WindowView{Until: now.Add(24 * time.Hour), NoPrompt: true}, "⚒24h", true},
		{rpc.WindowView{Until: now.Add(30 * time.Minute), Subagents: true}, "⚒30m+", false},
	} {
		text, col := p.windowChip(&c.w)
		if text != c.text || (col == th.Error) != c.red {
			t.Errorf("%+v: %q red=%v", c.w, text, col == th.Error)
		}
	}
	a := painter{th: th, ic: theme.IconSet("ascii")}
	if text, _ := a.windowChip(&rpc.WindowView{Until: now.Add(5 * time.Minute)}); text != "M!5m" {
		t.Errorf("ascii %q", text)
	}
	// The chip is drawn on the session row.
	s := sampleSnapshot()
	s.Sessions[1].Window = &rpc.WindowView{Hosts: []string{"gpu3"}, Until: now.Add(23 * time.Minute)}
	out := plain(Render(s, 0, 40, 30, th, theme.IconSet(""), 0))
	found := false
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "infra-check") && strings.Contains(l, "⚒23m") {
			found = true
		}
	}
	if !found {
		t.Errorf("no chip:\n%s", out)
	}
}

func TestWindowCounter(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	withWindowNow(t, now)
	th := theme.ByName("")
	p := painter{th: th, ic: theme.IconSet("")}
	s := sampleSnapshot()
	if p.windowCount(s) != nil {
		t.Error("counter with no window")
	}
	s.Sessions[0].Window = &rpc.WindowView{Until: now.Add(time.Hour)}
	s.Sessions[2].Window = &rpc.WindowView{Until: now.Add(time.Hour), NoPrompt: true}
	segs := p.windowCount(s)
	if len(segs) != 2 || segs[0].text != " ⚒" || segs[1].text != "2" || segs[0].fg != th.Error {
		t.Errorf("counter %+v", segs)
	}
	var b strings.Builder
	for _, sg := range p.counts(s) {
		b.WriteString(sg.text)
	}
	if !strings.Contains(b.String(), "⚒2") {
		t.Errorf("header counts %q", b.String())
	}
}

func TestHostsWindowNote(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	withWindowNow(t, now)
	th := theme.ByName("")
	p := painter{th: th, ic: theme.IconSet(""), w: 34}
	s := rpc.Snapshot{Sessions: []rpc.SessionView{{ID: "a", Name: "storage-fix-long-name", Window: &rpc.WindowView{Hosts: []string{"GPU3"},
		Until: now.Add(23 * time.Minute)}}}}
	w, ok := hostWindow(s, "gpu3")
	if !ok {
		t.Fatal("gpu3 not covered")
	}
	if note := p.hostWindowNote(w); note != "⚒ storage-f… 23m" {
		t.Errorf("note %q", note)
	}
	if note := p.hostWindowNote(&rpc.WindowView{Name: "fix", Until: now.Add(3 * time.Hour), Subagents: true}); note != "⚒ fix 3h +subagents" {
		t.Errorf("subagents note %q", note)
	}
	if _, ok := hostWindow(s, "gpu4"); ok {
		t.Error("gpu4 covered")
	}
	line := plain(p.hostLine(s, rpc.HostView{Name: "gpu3", Risk: "normal", Type: "linux"}, false, nil))
	if !strings.Contains(line, "⚒23m") {
		t.Errorf("host row %q", line)
	}
}
