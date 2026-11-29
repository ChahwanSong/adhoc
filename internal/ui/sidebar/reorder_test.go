package sidebar

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

// daemonMove applies session.move as the daemon does (internal/daemon
// ux.go move): within the pinned or unpinned group of the stable order,
// the session is taken out and put back delta places away, clamped.
func daemonMove(t *testing.T, s rpc.Snapshot, params string) rpc.Snapshot {
	t.Helper()
	var p rpc.MoveParams
	if err := json.Unmarshal([]byte(params), &p); err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(s.Sessions, func(v rpc.SessionView) bool { return v.ID == p.ID })
	var group []int
	for k, v := range s.Sessions {
		if v.Pinned == s.Sessions[i].Pinned {
			group = append(group, k)
		}
	}
	gi := slices.Index(group, i)
	gj := min(max(gi+p.Delta, 0), len(group)-1)
	members := make([]rpc.SessionView, len(group))
	for k, idx := range group {
		members[k] = s.Sessions[idx]
	}
	moved := members[gi]
	members = slices.Insert(slices.Delete(members, gi, gi+1), gj, moved)
	out := s
	out.Sessions = slices.Clone(s.Sessions)
	for k, idx := range group {
		out.Sessions[idx] = members[k]
	}
	for k := range out.Sessions {
		out.Sessions[k].Index = k + 1
	}
	return out
}

func displayed(m *model) string {
	order, _ := m.visible()
	names := make([]string, len(order))
	for i, idx := range order {
		names[i] = m.snap.Sessions[idx].Name
	}
	return strings.Join(names, ",")
}

// TestReorderFollowsDisplay: J/K move the selected row past its displayed
// neighbour in the group-by-status view and under a filter (hidden rows are
// stepped over), so one press always changes what is on screen; at the end
// of a status group nothing is sent.
func TestReorderFollowsDisplay(t *testing.T) {
	c, h := paramsDaemon(t)
	press1 := func(m *model, key string) string {
		t.Helper()
		run(press(m, key))
		calls := h.taken()
		if len(calls) != 1 || calls[0].method != rpc.MethodSessionMove {
			t.Fatalf("%s: calls %+v, want one session.move", key, calls)
		}
		m.apply(daemonMove(t, m.snap, calls[0].params))
		return displayed(m)
	}

	t.Run("groups", func(t *testing.T) {
		m := newModel(t, c, 34, 40)
		m.apply(rpc.Snapshot{Sessions: []rpc.SessionView{
			{ID: "11111111-1", Name: "one", State: "idle", Index: 1},
			{ID: "22222222-2", Name: "two", State: "working", Index: 2},
			{ID: "33333333-3", Name: "three", State: "idle", Index: 3},
		}})
		press(m, "o")
		if got := displayed(m); got != "two,one,three" {
			t.Fatalf("grouped display = %q", got)
		}
		m.move(0) // one
		if got := press1(m, "J"); got != "two,three,one" {
			t.Errorf("J on one: display %q, want two,three,one", got)
		}
		if got := press1(m, "K"); got != "two,one,three" {
			t.Errorf("K on one: display %q, want two,one,three", got)
		}
		// two is alone in WORKING, one is first in IDLE: nothing to pass.
		for _, k := range []string{"J", "K"} {
			m.move(slices.IndexFunc(m.snap.Sessions, func(v rpc.SessionView) bool { return v.Name == "two" }))
			run(press(m, k))
		}
		m.move(slices.IndexFunc(m.snap.Sessions, func(v rpc.SessionView) bool { return v.Name == "one" }))
		run(press(m, "K"))
		if calls := h.taken(); len(calls) != 0 {
			t.Errorf("moves across a status group: %+v", calls)
		}
	})

	t.Run("filter", func(t *testing.T) {
		m := newModel(t, c, 34, 40)
		m.apply(rpc.Snapshot{Sessions: []rpc.SessionView{
			{ID: "aaaaaaaa-1", Name: "alpha-x", State: "idle", Index: 1},
			{ID: "bbbbbbbb-2", Name: "beta", State: "idle", Index: 2},
			{ID: "cccccccc-3", Name: "alpha-y", State: "idle", Index: 3},
		}})
		press(m, "/")
		typeText(m, "alpha")
		press(m, "enter")
		if got := displayed(m); got != "alpha-x,alpha-y" {
			t.Fatalf("filtered display = %q", got)
		}
		m.move(0)
		if got := press1(m, "J"); got != "alpha-y,alpha-x" {
			t.Errorf("J on alpha-x: display %q, want alpha-y,alpha-x", got)
		}
		if got := press1(m, "K"); got != "alpha-x,alpha-y" {
			t.Errorf("K on alpha-x: display %q, want alpha-x,alpha-y", got)
		}
	})
}

// TestFilterTermsMatchNameOrFolder: every whitespace-separated term may
// match the name or the folder, as in the palette.
func TestFilterTermsMatchNameOrFolder(t *testing.T) {
	m := newModel(t, nil, 34, 30)
	m.apply(sampleSnapshot())
	press(m, "/")
	typeText(m, "api ops")
	if got := displayed(m); got != "" {
		t.Errorf("api ops = %q, want no session (api-refactor is in ~/src/api)", got)
	}
	press(m, "esc")
	press(m, "/")
	typeText(m, "infra ops")
	order, match := m.visible()
	if got := displayed(m); got != "infra-check" || len(match[order[0]]) != len("infra") {
		t.Errorf("infra ops = %q (match %v), want infra-check with infra highlighted", got, match)
	}
}

// TestKillKeepsDisplayPosition: when the selected session goes, the cursor
// lands on the row now at its place on screen, not on its neighbour in the
// stable order (another status group, or a filtered-out row).
func TestKillKeepsDisplayPosition(t *testing.T) {
	m := newModel(t, nil, 34, 40)
	s := rpc.Snapshot{Sessions: []rpc.SessionView{
		{ID: "aaaaaaaa-1", Name: "a", State: "idle", Index: 1},
		{ID: "bbbbbbbb-2", Name: "b", State: "working", Index: 2},
		{ID: "cccccccc-3", Name: "c", State: "idle", Index: 3},
		{ID: "dddddddd-4", Name: "d", State: "working", Index: 4},
	}}
	m.apply(s)
	press(m, "o") // b, d | a, c
	m.move(3)     // d, displayed second
	s.Sessions = slices.Delete(slices.Clone(s.Sessions), 3, 4)
	m.apply(s)
	if m.cursorID != "aaaaaaaa-1" {
		t.Errorf("cursor after the kill on %q, want a (now second on screen)", m.cursorID)
	}
}

// TestAnimationTicks: a spinner ticks every frame, a lone needs_input pulse
// only when its shade changes, and nothing ticks while the grid hides the
// sidebar or nothing animates.
func TestAnimationTicks(t *testing.T) {
	s := sampleSnapshot()
	if got := animSteps(s); got != 1 {
		t.Errorf("working session: %d frames per tick", got)
	}
	s.Sessions[0].State = "idle"
	if got := animSteps(s); got != pulseFrames {
		t.Errorf("needs_input only: %d frames per tick", got)
	}
	s.Grid = []string{s.Sessions[0].ID}
	if got := animSteps(s); got != 0 {
		t.Errorf("behind the grid: %d", got)
	}
	s.Grid = nil
	s.Sessions[1].State = "idle"
	if got := animSteps(s); got != 0 {
		t.Errorf("nothing animates: %d", got)
	}
	// The pulse alternates shades on every slow tick.
	p := painter{th: theme.ByName(""), pulseAlt: theme.ByName("").PulseShade()}
	a := p.pulse()
	p.frame += pulseFrames
	if p.pulse() == a {
		t.Error("the pulse did not change shade after one slow tick")
	}
}

// TestFooterFollowsKeys: with the slot focused, the footer names the keys in
// effect ([keys] remaps, unbound actions left out); with no sessions the
// sidebar footer offers only what works.
func TestFooterFollowsKeys(t *testing.T) {
	th, ic := theme.ByName(""), theme.IconSet("unicode")
	s := sampleSnapshot()
	s.Focus = rpc.FocusSlot
	s.Keys = map[string]string{"focus": "M-s", "palette": "M-l", "next": "M-j", "prev": "M-k", "help": "M-/"}
	foot := plain(strings.Join(strings.Split(render(s, 0, 60, 30, th, ic, 0, renderOpts{}), "\n")[28:], "\n"))
	if !strings.Contains(foot, "M-l cmds") || strings.Contains(foot, "M-x") || strings.Contains(foot, "next!") ||
		!strings.Contains(foot, "M-j/k switch") {
		t.Errorf("slot footer with remapped keys = %q", foot)
	}
	empty := rpc.Snapshot{Focus: rpc.FocusSidebar}
	out := plain(render(empty, 0, 34, 30, th, ic, 0, renderOpts{}))
	lines := strings.Split(out, "\n")
	if foot := lines[len(lines)-1]; strings.Contains(foot, "filter") || strings.Contains(foot, "show") || !strings.Contains(foot, "n new") {
		t.Errorf("empty sidebar footer = %q", foot)
	}
	// The compact header reserves no cell for counters it does not have.
	compact := strings.Split(plain(render(empty, 0, 34, 12, th, ic, 0, renderOpts{})), "\n")[0]
	if strings.Contains(compact, " ╮") {
		t.Errorf("compact empty header has a stray space: %q", compact)
	}
}

// TestShiftArrowsInHangulMode: Shift+↓ reorders even when the IME turns
// Shift+j into a plain ㅓ (which moves the cursor like j).
func TestShiftArrowsInHangulMode(t *testing.T) {
	c, h := paramsDaemon(t)
	m := newModel(t, c, 34, 30)
	m.apply(sampleSnapshot())
	m.move(0)
	press(m, "ㅓ")
	if m.cursorID != "bbbbbbbb-2" || len(h.taken()) != 0 {
		t.Fatalf("ㅓ without Shift: cursor %q", m.cursorID)
	}
	run(m.key(tea.KeyPressMsg{Code: tea.KeyDown, Mod: tea.ModShift}))
	if calls := h.taken(); len(calls) != 1 || calls[0].params != `{"id":"bbbbbbbb-2","delta":1}` {
		t.Errorf("shift+down: %+v", calls)
	}
}

// BenchmarkRender200 is a frame with 200 sessions: only the rows that fit
// are drawn, so it costs about what 20 do.
func BenchmarkRender200(b *testing.B) {
	s := benchSnapshot(200)
	th, ic := theme.ByName("tokyonight"), theme.IconSet("unicode")
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		_ = render(s, 3, 34, 48, th, ic, i, renderOpts{})
	}
}
