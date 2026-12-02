package placeholder

import (
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// TestPlaceholderCtrlCD (v0.10.5): Ctrl+C on the placeholder detaches the
// client, Ctrl+D opens the quit confirmation (counting the running
// sessions of the last snapshot), other keys do nothing; without a tmux
// socket neither acts.
func TestPlaceholderCtrlCD(t *testing.T) {
	type run struct {
		argv []string
		wait bool
	}
	var runs []run
	saved, savedSize, savedSock := runTmux, clientSize, tmuxSocket
	t.Cleanup(func() { runTmux, clientSize, tmuxSocket = saved, savedSize, savedSock })
	runTmux = func(argv []string, wait bool) error { runs = append(runs, run{argv, wait}); return nil }
	clientSize = func(string) (int, int) { return 50, 6 }
	t.Setenv("TMUX_PANE", "%7")

	m := newModel("", false, nil)
	if cmd := m.key(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}); cmd != nil {
		t.Error("Ctrl+C acted without a tmux socket")
	}
	UseTmux("adhoc-test-ph")
	// Before the first snapshot the question cannot count the sessions.
	if cmd := m.key(tea.KeyPressMsg{Code: 'd', Mod: tea.ModCtrl}); cmd != nil {
		cmd()
	}
	if len(runs) != 1 || !strings.Contains(runs[0].argv[len(runs[0].argv)-1], "'Quit adhoc and stop all its sessions?'") {
		t.Fatalf("Ctrl+D before a snapshot ran %+v", runs)
	}
	runs = nil
	next, _ := m.Update(snapMsg{snap: rpc.Snapshot{Sessions: []rpc.SessionView{
		{ID: "a", State: "idle"}, {ID: "b", State: "suspended", Dead: true}, {ID: "c", State: "working"},
	}}, ch: make(chan rpc.Snapshot)})
	m = next.(model)
	if m.running != 2 {
		t.Fatalf("running = %d, want 2", m.running)
	}
	for _, k := range []tea.KeyPressMsg{{Code: 'c', Mod: tea.ModCtrl}, {Code: 'd', Mod: tea.ModCtrl}, {Code: 'x', Text: "x"}} {
		_, cmd := m.Update(k)
		if cmd != nil {
			cmd()
		}
	}
	if len(runs) != 2 {
		t.Fatalf("tmux runs = %+v, want detach and the popup", runs)
	}
	if !runs[0].wait || !slices.Equal(runs[0].argv, []string{"tmux", "-L", "adhoc-test-ph", "detach-client"}) {
		t.Errorf("Ctrl+C ran %+v", runs[0])
	}
	pop := runs[1].argv
	if runs[1].wait || !slices.Contains(pop, "display-popup") || !slices.Contains(pop, "%7") {
		t.Errorf("Ctrl+D ran %+v", runs[1])
	}
	// Clamped to the 50x6 client.
	if i := slices.Index(pop, "-w"); i < 0 || pop[i+1] != "48" || pop[i+3] != "4" {
		t.Errorf("popup size in %q", pop)
	}
	cmd := pop[len(pop)-1]
	if !strings.Contains(cmd, "form confirm 'Quit adhoc and stop its 2 running sessions?'") || !strings.HasSuffix(cmd, " quit --yes --hold") {
		t.Errorf("popup command %q", cmd)
	}
}

func TestQuitPopupArgvUnknownClient(t *testing.T) {
	argv := quitPopupArgv("s", "/opt/a#b/adhoc", "", 1, 0, 0)
	if slices.Contains(argv, "-t") {
		t.Errorf("no pane but -t in %q", argv)
	}
	cmd := argv[len(argv)-1]
	// The '#' is escaped for tmux's format expansion of the popup command.
	if !strings.Contains(cmd, "##") || !strings.Contains(cmd, "stop its 1 running session") {
		t.Errorf("command %q", cmd)
	}
}
