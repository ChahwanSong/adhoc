//go:build e2e

package e2e

// v0.10.5 sidebar width and quit: < > = change the sidebar width, which
// the daemon persists across a daemon restart and a reboot; a mouse click
// focuses the sidebar; Ctrl+C detaches in the sidebar and the placeholder
// but reaches claude in a session pane; Ctrl+D asks to quit adhoc (No
// keeps everything) and a yes stops every session, which the next adhoc
// restores.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/tmux"
)

// sidebarPaneWidth is the sidebar pane's width (0 if there is none).
func sidebarPaneWidth(h *Harness) int {
	sb, ok := h.RolePane(tmux.RoleSidebar)
	if !ok {
		return 0
	}
	return sb.Width
}

// waitSidebarWidth waits until the sidebar pane is w columns wide and the
// sidebar draws at that width (its footer rule spans the pane).
func waitSidebarWidth(h *Harness, w int, what string) {
	h.t.Helper()
	h.WaitFor(fmt.Sprintf("sidebar %d columns wide (%s)", w, what), 10*time.Second, func() bool {
		return sidebarPaneWidth(h) == w
	})
	rule := strings.Repeat("─", w)
	h.WaitSidebar(fmt.Sprintf("a %d-column footer rule", w), 10*time.Second, func(s string) bool {
		for _, l := range strings.Split(s, "\n") {
			if strings.TrimRight(l, " ") == rule {
				return true
			}
		}
		return false
	})
}

func focusIs(f string) func(rpc.Snapshot) bool {
	return func(s rpc.Snapshot) bool { return s.Focus == f }
}

func TestSidebarWidthKeysPersist(t *testing.T) {
	h := New(t)
	a := h.NewSession("a")
	waitHooked(h, a)
	h.MustCLI("focus", "sidebar")
	h.WaitState(focusIs(rpc.FocusSidebar), 5*time.Second)
	waitSidebarWidth(h, sidebarWidth, "default")

	h.Type(">")
	h.Type(">")
	waitSidebarWidth(h, sidebarWidth+4, "> twice")
	h.WaitSidebar("the width flash", 5*time.Second, func(s string) bool { return strings.Contains(s, "width 38") })
	h.Type("<")
	waitSidebarWidth(h, sidebarWidth+2, "<")
	// The shown session's pane takes the rest of the window.
	h.WaitFor("the slot to follow", 10*time.Second, func() bool {
		p, ok := h.SessionPane(a)
		return ok && p.Width == OuterWidth-(sidebarWidth+2)-1
	})

	// A daemon restart keeps it.
	h.MustCLI("restart-daemon")
	time.Sleep(time.Second) // a few resize-sync passes of the new daemon
	waitSidebarWidth(h, sidebarWidth+2, "after restart-daemon")

	// So does a reboot (the tmux server dies; the store survives).
	h.KillInner()
	h.Reattach()
	waitSidebarWidth(h, sidebarWidth+2, "after a reboot")

	// = goes back to [ui] sidebar_width.
	h.MustCLI("focus", "sidebar")
	h.WaitState(focusIs(rpc.FocusSidebar), 5*time.Second)
	h.Type("=")
	waitSidebarWidth(h, sidebarWidth, "=")
}

// mouseClick clicks the left button at the outer terminal's column x and
// row y (1-based) with SGR mouse sequences, as a terminal reports them.
func mouseClick(h *Harness, x, y int) {
	h.t.Helper()
	ctx, cancel := h.ctx()
	defer cancel()
	seq := fmt.Sprintf("\x1b[<0;%d;%dM\x1b[<0;%d;%dm", x, y, x, y)
	if _, err := h.Outer.Run(ctx, "send-keys", "-t", h.OuterPane, "-l", seq); err != nil {
		h.t.Fatalf("mouse click: %v", err)
	}
}

func TestMouseClickFocusesSidebar(t *testing.T) {
	h := New(t)
	a := h.NewSession("a")
	waitHooked(h, a)
	h.MustCLI("focus", "slot")
	h.WaitState(focusIs(rpc.FocusSlot), 5*time.Second)
	if out := strings.TrimSpace(h.MustCLIInner("show-options", "-gv", "mouse")); out != "on" {
		t.Fatalf("mouse = %q, want on", out)
	}
	mouseClick(h, 5, 12)
	h.WaitState(focusIs(rpc.FocusSidebar), 5*time.Second)
	// And a click on the session pane gives it the focus back.
	mouseClick(h, sidebarWidth+20, 12)
	h.WaitState(focusIs(rpc.FocusSlot), 5*time.Second)

	// Dragging the sidebar/slot border resizes the sidebar, and the daemon
	// keeps the new width (also after a restart) instead of snapping back.
	border := sidebarWidth + 1
	ctx, cancel := h.ctx()
	defer cancel()
	seq := fmt.Sprintf("\x1b[<0;%d;12M", border)
	for x := border + 1; x <= border+10; x++ {
		seq += fmt.Sprintf("\x1b[<32;%d;12M", x)
	}
	seq += fmt.Sprintf("\x1b[<0;%d;12m", border+10)
	if _, err := h.Outer.Run(ctx, "send-keys", "-t", h.OuterPane, "-l", seq); err != nil {
		t.Fatalf("mouse drag: %v", err)
	}
	waitSidebarWidth(h, sidebarWidth+10, "dragged")
	time.Sleep(time.Second)
	if w := sidebarPaneWidth(h); w != sidebarWidth+10 {
		t.Fatalf("the dragged width snapped back to %d", w)
	}
	h.MustCLI("restart-daemon")
	time.Sleep(time.Second)
	waitSidebarWidth(h, sidebarWidth+10, "dragged, after restart-daemon")
}

// MustCLIInner runs a tmux command on the inner server.
func (h *Harness) MustCLIInner(args ...string) string {
	h.t.Helper()
	ctx, cancel := h.ctx()
	defer cancel()
	out, err := h.Inner.Run(ctx, args...)
	if err != nil {
		h.t.Fatalf("tmux %q: %v", args, err)
	}
	return out
}

// claudeKeys lists the keys fakeclaude logged for session id
// ($FAKECLAUDE_LOG.keys) in mode.
func claudeKeys(h *Harness, id, mode string) []string {
	f, err := os.Open(h.FakeLog + ".keys")
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var l struct {
			AdhocSid string `json:"adhocSid"`
			Mode     string `json:"mode"`
			Key      string `json:"key"`
		}
		if json.Unmarshal(sc.Bytes(), &l) == nil && l.AdhocSid == id && l.Mode == mode {
			out = append(out, l.Key)
		}
	}
	return out
}

func TestCtrlCDetachesOnlyInAdhocPanes(t *testing.T) {
	h := New(t)
	// The placeholder (no session yet) with the focus: Ctrl+C detaches.
	h.MustCLI("focus", "slot")
	h.WaitState(focusIs(rpc.FocusSlot), 5*time.Second)
	h.Keys("C-c")
	h.WaitFor("Ctrl+C on the placeholder to detach", 10*time.Second, h.OuterDead)
	h.Reattach()

	a := h.NewSession("a")
	waitHooked(h, a)
	// In the session pane Ctrl+C is claude's: it reaches fakeclaude and
	// the client stays attached.
	h.MustCLI("focus", "slot")
	h.WaitState(focusIs(rpc.FocusSlot), 5*time.Second)
	h.Keys("C-c")
	h.WaitFor("fakeclaude to get Ctrl+C", 5*time.Second, func() bool {
		return strings.Join(claudeKeys(h, a, "input"), ",") == "C-c"
	})
	time.Sleep(500 * time.Millisecond)
	if h.OuterDead() {
		t.Fatal("Ctrl+C in the session pane detached the client")
	}

	// In the sidebar (any tab) it detaches; the session keeps running.
	h.MustCLI("focus", "hosts")
	h.WaitState(focusIs(rpc.FocusSidebar), 5*time.Second)
	h.Keys("C-c")
	h.WaitFor("Ctrl+C in the sidebar to detach", 10*time.Second, h.OuterDead)
	if keys := claudeKeys(h, a, "input"); len(keys) != 1 {
		t.Errorf("fakeclaude got %q, want only the first Ctrl+C", keys)
	}
	h.Reattach()
	if v, ok := Session(h.State(), a); !ok || v.Dead {
		t.Errorf("session after the detach: %+v", v)
	}

	// A form popup (the new-session form) keeps Ctrl+C = cancel: the
	// popup closes, the client stays attached, adhoc keeps running.
	h.Keys("M-n")
	h.WaitScreen("New session", 10*time.Second)
	h.Keys("C-c")
	h.WaitFor("Ctrl+C to cancel the form", 10*time.Second, func() bool {
		return !strings.Contains(h.Screen(), "New session")
	})
	time.Sleep(500 * time.Millisecond)
	if h.OuterDead() {
		t.Fatal("Ctrl+C in a form popup detached the client")
	}

	// Ctrl+D in the session pane is claude's too (on an empty prompt
	// claude exits): it never opens the quit question.
	h.MustCLI("show", a)
	h.MustCLI("focus", "slot")
	h.WaitState(focusIs(rpc.FocusSlot), 5*time.Second)
	h.Keys("C-d")
	h.WaitFor("fakeclaude to get Ctrl+D", 5*time.Second, func() bool {
		return slices.Contains(claudeKeys(h, a, "input"), "C-d")
	})
	time.Sleep(time.Second)
	if strings.Contains(h.Screen(), "Quit adhoc") || h.OuterDead() {
		t.Fatalf("Ctrl+D in the session pane reached adhoc:\n%s", h.Screen())
	}
	ctx, cancel := h.ctx()
	defer cancel()
	if !h.Inner.HasServer(ctx) {
		t.Fatal("Ctrl+D in the session pane stopped adhoc")
	}
}

// TestCtrlCDInSSHAndExec (v0.10.5 review): in an SSH window Ctrl+C
// interrupts the remote command and Ctrl+D reaches the remote shell, and
// in the quick-exec popup Ctrl+C cancels: none of them detaches the
// client or stops adhoc.
func TestCtrlCDInSSHAndExec(t *testing.T) {
	sshd := startSSHD(t, "e2e1")
	hostsTOML := filepath.Join(t.TempDir(), "hosts.toml")
	writeFile(t, hostsTOML, "[[host]]\nname = \"e2e1\"\ngroup = \"lab\"\n", 0o600)
	h := New(t, ShortRoot(), inventoryEnv(sshd.SSHConfig, hostsTOML))
	runDir := filepath.Join(h.AdhocHome, "run")
	t.Cleanup(func() { killSSHLeftovers(t, sshd.SSHConfig, runDir) })
	h.WaitState(func(s rpc.Snapshot) bool { return probed(s, "e2e1") }, 20*time.Second)
	attached := func(what string) {
		t.Helper()
		time.Sleep(500 * time.Millisecond)
		ctx, cancel := h.ctx()
		defer cancel()
		if h.OuterDead() || !h.Inner.HasServer(ctx) {
			t.Fatalf("%s detached the client or stopped adhoc", what)
		}
	}

	// The quick-exec popup: Ctrl+C cancels it.
	h.Keys("M-h")
	h.WaitSidebar("the lab group", 10*time.Second, func(sb string) bool { return strings.Contains(sb, "lab") })
	h.Keys("Home", "x")
	h.WaitScreen("group lab", 10*time.Second)
	h.Keys("C-c")
	h.WaitFor("Ctrl+C to close the exec popup", 10*time.Second, func() bool {
		return !strings.Contains(h.Screen(), "group lab")
	})
	attached("Ctrl+C in the exec popup")

	// The SSH window: Ctrl+C interrupts the remote sleep.
	h.Keys("Home", "j", "Enter")
	h.WaitState(func(s rpc.Snapshot) bool {
		return s.ShownSSH == "e2e1" && sshState("e2e1", rpc.SSHConnected)(s)
	}, 10*time.Second)
	h.waitSSHPane("e2e1", "e2e1@e2e$", 15*time.Second)
	h.Type("sleep 30; echo slept-$((6*7))")
	h.Keys("Enter")
	time.Sleep(500 * time.Millisecond)
	h.Keys("C-c")
	h.WaitFor("a second remote prompt after Ctrl+C", 10*time.Second, func() bool {
		return strings.Count(h.sshPaneScreen("e2e1"), "e2e1@e2e$") >= 2
	})
	if strings.Contains(h.sshPaneScreen("e2e1"), "slept-42") {
		t.Error("Ctrl+C did not interrupt the remote command")
	}
	attached("Ctrl+C in the SSH window")

	// Ctrl+D at the remote prompt ends the remote shell, not adhoc.
	h.Keys("C-d")
	h.waitSSHPane("e2e1", "disconnected from e2e1", 10*time.Second) // the remote shell exited
	attached("Ctrl+D in the SSH window")
}

// exitsOf returns the time fakeclaude pid logged what ($FAKECLAUDE_LOG.exits:
// "hup" when a delayed hangup began, "exit" at its exit), zero if never.
func exitsOf(h *Harness, pid int, what string) time.Time {
	f, err := os.Open(h.FakeLog + ".exits")
	if err != nil {
		return time.Time{}
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var l struct {
			PID  int    `json:"pid"`
			What string `json:"what"`
			TS   int64  `json:"ts"`
		}
		if json.Unmarshal(sc.Bytes(), &l) == nil && l.PID == pid && l.What == what {
			return time.Unix(0, l.TS)
		}
	}
	return time.Time{}
}

// TestQuitThenAdhocNeverTwoClaudes (v0.10.5 review): with claude slow to
// exit on the hangup (its SessionEnd hooks), neither `adhoc quit` nor a
// Ctrl+D quit followed at once by adhoc starts a second claude on a
// conversation whose old claude still runs.
func TestQuitThenAdhocNeverTwoClaudes(t *testing.T) {
	h := New(t, WithEnv("FAKECLAUDE_HUP_DELAY=3"), WithConfig("[claude]\nstagger_restore_seconds = 1\n"))
	a := h.NewSession("a")
	waitHooked(h, a)
	prompt(h, a)
	h.MustCLI("show", a)
	h.WaitState(shownIs(a), 5*time.Second)
	checkOrder := func(round string, n int) {
		t.Helper()
		h.WaitFor(round+": a to start again", 20*time.Second, func() bool { return len(h.StartsFor(a)) == n })
		starts := h.StartsFor(a)
		old, next := starts[n-2], starts[n-1]
		gone := exitsOf(h, old.PID, "exit")
		if exitsOf(h, old.PID, "hup").IsZero() || gone.IsZero() {
			t.Fatalf("%s: the old claude %d logged no delayed hangup and exit", round, old.PID)
		}
		if started := time.Unix(0, next.TS); started.Before(gone) {
			t.Errorf("%s: the new claude started at %v, before the old one exited at %v", round, started, gone)
		}
	}

	// `adhoc quit --yes` returns once the old claude is gone; adhoc then
	// restores the shown session.
	h.MustCLI("quit", "--yes")
	pid := h.StartsFor(a)[0].PID
	if exitsOf(h, pid, "exit").IsZero() {
		t.Errorf("adhoc quit returned before claude %d exited", pid)
	}
	h.Reattach()
	checkOrder("adhoc quit", 2)

	// Ctrl+D, y: the quit's own CLI dies with the server, so only the
	// next daemon can wait; adhoc runs at once.
	h.WaitState(shownIs(a), 10*time.Second)
	h.MustCLI("focus", "sidebar")
	h.WaitState(focusIs(rpc.FocusSidebar), 5*time.Second)
	// The sidebar has its first snapshot (before it, the question cannot
	// count the sessions: "stop all its sessions?").
	h.WaitSidebar("the sidebar connected", 10*time.Second, func(s string) bool { return strings.Contains(s, "Sessions 1") })
	h.Keys("C-d")
	h.WaitScreen("Quit adhoc and stop its 1 running session?", 10*time.Second)
	h.Keys("y")
	h.WaitFor("the inner server to stop", 15*time.Second, func() bool {
		ctx, cancel := h.ctx()
		defer cancel()
		return !h.Inner.HasServer(ctx)
	})
	h.WaitFor("the attached client to exit", 10*time.Second, h.OuterDead)
	h.Reattach()
	checkOrder("Ctrl+D", 3)
}

func TestCtrlDQuitsAndRestores(t *testing.T) {
	h := New(t, WithConfig("[claude]\nstagger_restore_seconds = 1\n"))
	idle := h.NewSession("idle")
	waitHooked(h, idle)
	prompt(h, idle)
	busy := h.NewSession("busy")
	waitHooked(h, busy)
	prompt(h, busy)
	h.SessionLine(busy, "/fake busy 30")
	h.WaitSession(busy, 5*time.Second, stateIs("working"))
	h.WaitState(shownIs(busy), 5*time.Second)

	// Ctrl+D in the sidebar asks; Enter takes the default No.
	h.MustCLI("focus", "sidebar")
	h.WaitState(focusIs(rpc.FocusSidebar), 5*time.Second)
	h.Keys("C-d")
	h.WaitScreen("Quit adhoc and stop its 2 running sessions?", 10*time.Second)
	h.WaitScreen("Conversations are kept", 5*time.Second)
	h.Keys("Enter")
	h.WaitFor("the popup to close", 10*time.Second, func() bool {
		return !strings.Contains(h.Screen(), "Quit adhoc and stop")
	})
	time.Sleep(time.Second)
	if h.OuterDead() {
		t.Fatal("No quit adhoc")
	}
	s := h.State()
	for _, id := range []string{idle, busy} {
		if v, ok := Session(s, id); !ok || v.Dead {
			t.Errorf("session %s after No: %+v", id[:8], v)
		}
	}

	// Ctrl+D, y: every session stops with the server and the client.
	h.Keys("C-d")
	h.WaitScreen("Quit adhoc and stop its 2 running sessions?", 10*time.Second)
	h.Keys("y")
	h.WaitFor("the inner server to stop", 15*time.Second, func() bool {
		ctx, cancel := h.ctx()
		defer cancel()
		return !h.Inner.HasServer(ctx)
	})
	h.WaitFor("the attached client to exit", 10*time.Second, h.OuterDead)
	h.WaitFor("every adhoc and fakeclaude process to exit", 15*time.Second, func() bool {
		return len(h.ourProcs()) == 0
	})

	// The next adhoc restores them like after a reboot.
	h.Reattach()
	h.WaitFor("busy to start again", 15*time.Second, func() bool { return len(h.StartsFor(busy)) == 2 })
	argv := h.StartsFor(busy)[1].Argv
	if !resumedWith(argv, busy) || lastArg(argv) != config.DefaultResumePrompt {
		t.Errorf("busy restart argv %q, want --resume with the resume prompt", argv)
	}
	h.WaitSession(idle, 15*time.Second, stateIs("suspended"))
	h.WaitState(shownIs(busy), 10*time.Second)
	h.MustCLI("show", idle)
	h.WaitFor("idle to start again", 10*time.Second, func() bool { return len(h.StartsFor(idle)) == 2 })
	if argv := h.StartsFor(idle)[1].Argv; !resumedWith(argv, idle) || lastArg(argv) != "idle" {
		t.Errorf("idle restart argv %q, want --resume and no prompt", argv)
	}
}
