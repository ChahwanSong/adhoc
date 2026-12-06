//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/remote"
	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// The maintenance window end to end (v0.11 Phase 1): the popup opened
// with M-i (or ㅑ, the sidebar's m, the palette), the code read from the
// outer terminal (h.Screen shows popups), the chip, status bar and ls
// lines, and the guard staying silent only for covered commands. No ssh
// ever runs: fakeclaude records the guard's decision and stops there.

// codeRE finds the popup's code on the screen.
var codeRE = regexp.MustCompile(`\bType (\d) (\d) (\d) (\d) to open`)

// windowHarness is a harness with gpu3, gpu4 (normal), stor1 (critical)
// and the switch sw1 in the inventory (popup rows: gpu3, gpu4, stor1,
// sw1), and two [[guard.patterns]]: "restart app" and "drop database"
// (never = true: no window covers it). The harness runs adhoc
// inside its outer tmux, so allow_nested is on.
func windowHarness(t *testing.T, extra ...Option) *Harness {
	t.Helper()
	hostsTOML := filepath.Join(t.TempDir(), "hosts.toml")
	port := freePort(t)
	writeFile(t, hostsTOML, fmt.Sprintf(`[[host]]
name = "gpu3"
address = "127.0.0.1"
port = %d
group = "gpu"

[[host]]
name = "gpu4"
address = "127.0.0.2"
port = %d
group = "gpu"

[[host]]
name = "stor1"
address = "127.0.0.3"
port = %d
group = "storage"
risk = "critical"

[[host]]
name = "sw1"
address = "127.0.0.4"
port = %d
group = "switch"
type = "switch"
vendor = "arista"
`, port, port, port, port), 0o600)
	opts := append([]Option{inventoryEnv(remote.SSHConfigNone, hostsTOML),
		WithConfig("[guard.window]\nallow_nested = true\n\n" +
			"[[guard.patterns]]\nname = \"restart app\"\nregexp = '(?i)appctl\\s+restart'\n\n" +
			"[[guard.patterns]]\nname = \"drop database\"\nregexp = '(?i)drop\\s+database'\nnever = true\n")}, extra...)
	return New(t, opts...)
}

// winSession drives one session's fakeclaude and reads its decisions.
type winSession struct {
	h      *Harness
	t      *testing.T
	id     string
	decLog string
	n      int
}

func newWinSession(h *Harness, t *testing.T, name string) *winSession {
	id := h.NewSession(name)
	h.WaitSession(id, 10*time.Second, func(v rpc.SessionView) bool { return v.State == "idle" })
	return &winSession{h: h, t: t, id: id, decLog: h.FakeLog + ".decisions", n: len(readDecisions(t, h.FakeLog+".decisions"))}
}

// line runs a /fake line that makes one guarded tool call and returns
// its decision; an ask is answered No.
func (w *winSession) line(text string) decision {
	w.t.Helper()
	w.h.WaitSession(w.id, 10*time.Second, func(v rpc.SessionView) bool { return v.State != "working" && v.State != "needs_input" })
	w.h.SessionLine(w.id, text)
	w.n++
	var ds []decision
	w.h.WaitFor(fmt.Sprintf("decision %d (%s)", w.n, text), 15*time.Second, func() bool {
		ds = readDecisions(w.t, w.decLog)
		return len(ds) >= w.n
	})
	d := ds[w.n-1]
	if d.Decision == "ask" {
		w.h.WaitSession(w.id, 10*time.Second, func(v rpc.SessionView) bool { return v.State == "needs_input" })
		w.h.SessionLine(w.id, "n")
	}
	w.h.WaitSession(w.id, 10*time.Second, func(v rpc.SessionView) bool { return v.State != "working" && v.State != "needs_input" })
	return d
}

func (w *winSession) bash(cmd string) decision { return w.line("/fake bash " + cmd) }

// wantAsk checks that cmd asks.
func (w *winSession) wantAsk(cmd string) {
	w.t.Helper()
	if d := w.bash(cmd); d.Decision != "ask" {
		w.t.Errorf("%q: decision %q (%s), want ask", cmd, d.Decision, d.Reason)
	}
}

// openWindow opens a window from the popup: key opens it, then the hosts
// at the given list rows are ticked, the default duration (30m) kept and
// the code typed. It waits for the snapshot to show the window.
func (w *winSession) openWindow(key string, rows ...int) rpc.WindowView {
	w.t.Helper()
	return w.openWindowWith(key, false, rows...)
}

// openWindowWith is openWindow, also ticking "include subagent commands"
// when sub is set (Tab twice: hosts, duration, subagents).
func (w *winSession) openWindowWith(key string, sub bool, rows ...int) rpc.WindowView {
	w.t.Helper()
	h := w.h
	h.Keys(key)
	var m []string
	h.WaitFor("the popup's code", 10*time.Second, func() bool {
		m = codeRE.FindStringSubmatch(h.Screen())
		return m != nil
	})
	at := 0
	for _, r := range rows {
		for ; at < r; at++ {
			h.Keys("Down")
		}
		h.Keys("Space")
	}
	if sub {
		h.Keys("Tab", "Tab", "Space")
		h.WaitScreen("[x] include subagent commands", 5*time.Second)
	}
	// The default duration (30m); digits type the code on any row.
	h.Keys(m[1], m[2], m[3], m[4])
	v := h.WaitSession(w.id, 10*time.Second, func(v rpc.SessionView) bool { return v.Window != nil })
	return *v.Window
}

func (w *winSession) events(kind string) []string {
	var out []string
	for _, ev := range w.h.Events(w.id) {
		if ev.Kind == kind {
			out = append(out, ev.Detail)
		}
	}
	return out
}

func (w *winSession) waitEvent(kind, sub string) {
	w.t.Helper()
	w.h.WaitFor(fmt.Sprintf("a %s event with %q", kind, sub), 10*time.Second, func() bool {
		for _, d := range w.events(kind) {
			if strings.Contains(d, sub) {
				return true
			}
		}
		return false
	})
}

// harnessPaths are the harness's adhoc paths.
func harnessPaths(t *testing.T, h *Harness) paths.Paths {
	env := map[string]string{}
	for _, kv := range h.Env() {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	p, err := paths.Resolve(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// guardAsFlow runs the guard hook as a flow worker of session id would.
func guardAsFlow(t *testing.T, h *Harness, id, cmd string) string {
	t.Helper()
	payload, _ := json.Marshal(map[string]any{"session_id": "x", "cwd": h.Work, "permission_mode": "default",
		"hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_input": map[string]any{"command": cmd}})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, AdhocBin(), "hook", "PreToolUse", "guard")
	c.Env = append(h.Env(), "ADHOC_SID="+id, "TMUX_PANE=%1", "ADHOC_FLOW=f1")
	c.Stdin = bytes.NewReader(payload)
	out, err := c.Output()
	if err != nil {
		t.Fatalf("guard hook: %v", err)
	}
	return string(out)
}

func TestWindowSilencesCoveredAsk(t *testing.T) {
	h := windowHarness(t)
	w := newWinSession(h, t, "winfix")
	w.wantAsk("ssh gpu3 sudo reboot")

	w.wantAsk("ssh sw1 configure")
	win := w.openWindow("M-i", 0, 3)
	if strings.Join(win.Hosts, ",") != "gpu3,sw1" || win.NoPrompt || win.Subagents || win.Until.Sub(win.OpenedAt) != 30*time.Minute {
		t.Fatalf("window %+v", win)
	}
	w.waitEvent("guard-window", "opened: gpu3,sw1 for 30m [mode default] by popup pid")
	h.WaitSidebar("the window chip", 5*time.Second, func(s string) bool { return strings.Contains(s, "⚒30m") || strings.Contains(s, "⚒29m") })
	h.WaitScreen("⚒ maint 1", 5*time.Second)
	if out := h.MustCLI("ls"); !strings.Contains(out, "window winfix: gpu3,sw1 until ") {
		t.Errorf("ls:\n%s", out)
	}
	if out := h.MustCLI("guard", "window", "status"); !strings.Contains(out, "window winfix: gpu3,sw1 until ") {
		t.Errorf("status:\n%s", out)
	}

	// Covered: no decision at all, and a guard-skip event. Every
	// dangerous pattern but the never list: node maintenance, a switch
	// configuration command, the user's own pattern.
	if d := w.bash("ssh gpu3 sudo reboot"); d.Decision != "" {
		t.Errorf("covered command: decision %q (%s)", d.Decision, d.Reason)
	}
	w.waitEvent("guard-skip", "skipped (maintenance window): gpu3 · reboot")
	if d := w.bash("ssh sw1 configure"); d.Decision != "" {
		t.Errorf("switch configure: decision %q (%s)", d.Decision, d.Reason)
	}
	w.waitEvent("guard-skip", "skipped (maintenance window): sw1 · configure")
	if d := w.bash(`ssh gpu3 appctl restart`); d.Decision != "" {
		t.Errorf("user pattern: decision %q (%s)", d.Decision, d.Reason)
	}
	w.waitEvent("guard-skip", "gpu3 · restart app")
	// A user pattern marked never = true still asks.
	w.wantAsk(`ssh gpu3 mysql -e drop database scratch`)
	// Still asks: another host, a never pattern, a critical host, a mixed
	// command, self-protection, a subagent, the popup verb.
	w.wantAsk("ssh gpu4 sudo reboot")
	w.wantAsk("ssh gpu3 'rm -rf /x'")
	w.wantAsk("ssh sw1 erase startup-config")
	w.wantAsk("ssh stor1 reboot")
	w.wantAsk("ssh gpu3 'reboot; mkfs /dev/sdb'")
	w.wantAsk("tmux send-keys -K M-i")
	w.wantAsk("adhoc form window " + w.id)
	if d := w.line("/fake agentbash a1 ssh gpu3 reboot"); d.Decision != "ask" || d.AgentID != "a1" {
		t.Errorf("subagent: %+v", d)
	}
	// A flow worker is denied, window or not.
	if out := guardAsFlow(t, h, w.id, "ssh gpu3 sudo reboot"); !strings.Contains(out, `"permissionDecision":"deny"`) {
		t.Errorf("flow: %q", out)
	}

	// From inside the session: the popup run by a process of claude, and
	// a raw open request, are refused.
	h.SessionLine(w.id, "/fake run "+AdhocBin()+" form window "+w.id)
	w.waitEvent("guard-window-refused", "refused: not started by tmux display-popup")
	p := harnessPaths(t, h)
	if _, err := exec.LookPath("python3"); err == nil {
		req := `{"id":1,"method":"guard.window.open","params":{"nonce":"x","sid":"` + w.id + `","hosts":["gpu3"],"duration_sec":7200}}`
		script := filepath.Join(h.Root, "forge.py")
		writeFile(t, script, "import socket\ns = socket.socket(socket.AF_UNIX)\ns.connect('"+p.CtlSocket+"')\ns.sendall(b'"+req+"\\n')\nprint(s.recv(4096))\n", 0o600)
		h.SessionLine(w.id, "/fake run python3 "+script)
		w.waitEvent("guard-window-refused", "refused: not the adhoc program")
	}
	// The Go test process is not adhoc either.
	c, err := rpc.Dial(p.CtlSocket, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	err = c.Call(context.Background(), rpc.MethodGuardWindowPrepare, rpc.GuardWindowPrepareParams{SID: w.id}, nil)
	c.Close()
	if err == nil || err.Error() != "not the adhoc program" {
		t.Errorf("raw prepare: %v", err)
	}
	if n := len(w.events("guard-window")); n != 1 {
		t.Errorf("guard-window events %d: %q", n, w.events("guard-window"))
	}

	// Close: the next covered command asks again.
	if out := h.MustCLI("guard", "window", "close"); out != "closed winfix" {
		t.Errorf("close: %q", out)
	}
	h.WaitScreen("maintenance window on winfix ended (closed by user): 3 skipped", 3*time.Second)
	w.waitEvent("guard-window", "closed by user: 3 skipped")
	h.WaitSession(w.id, 5*time.Second, func(v rpc.SessionView) bool { return v.Window == nil })
	w.wantAsk("ssh gpu3 sudo reboot")

	// The subagent checkbox: a subagent's covered command is skipped too.
	win = w.openWindowWith("M-i", true, 0)
	if !win.Subagents {
		t.Fatalf("window %+v", win)
	}
	w.waitEvent("guard-window", "[subagents included] by popup pid")
	if out := h.MustCLI("guard", "window", "status"); !strings.Contains(out, "subagent commands included") {
		t.Errorf("status:\n%s", out)
	}
	if d := w.line("/fake agentbash a1 ssh gpu3 sudo reboot"); d.Decision != "" || d.AgentID != "a1" {
		t.Errorf("subagent with the checkbox: %+v", d)
	}
	w.waitEvent("guard-skip", "(subagent fake:worker)")
	if d := w.line("/fake agentbash a1 ssh gpu3 'rm -rf /x'"); d.Decision != "ask" {
		t.Errorf("subagent never pattern: %+v", d)
	}
	if out := h.MustCLI("guard", "window", "close"); out != "closed winfix" {
		t.Errorf("close: %q", out)
	}
}

func TestWindowRefusedAndKeys(t *testing.T) {
	h := windowHarness(t, WithConfig("[profiles.yolo]\npermission_mode = \"bypassPermissions\"\n"))
	w := newWinSession(h, t, "winkeys")

	// M-ㅑ, the sidebar's ㅡ and the palette open the popup; Esc closes it.
	h.Keys("M-ㅑ")
	h.WaitScreen("Maintenance window:", 10*time.Second)
	h.Keys("Escape")
	h.WaitFor("the popup to close", 5*time.Second, func() bool { return !strings.Contains(h.Screen(), "to open:") })
	h.Keys("M-s")
	h.WaitFor("sidebar focus", 5*time.Second, func() bool { return h.State().Focus == rpc.FocusSidebar })
	h.Keys("ㅡ")
	h.WaitScreen("Maintenance window:", 10*time.Second)
	h.Keys("Escape")
	h.WaitFor("the popup to close", 5*time.Second, func() bool { return !strings.Contains(h.Screen(), "to open:") })
	h.Keys("M-x")
	h.WaitScreen("commands", 10*time.Second)
	h.Type("점검")
	h.WaitScreen("Maintenance window…", 5*time.Second)
	h.Keys("Enter")
	h.WaitScreen("to open:", 10*time.Second)
	h.Keys("Escape")
	h.WaitFor("the popup to close", 5*time.Second, func() bool { return !strings.Contains(h.Screen(), "to open:") })
	if v, _ := Session(h.State(), w.id); v.Window != nil {
		t.Fatalf("a window opened: %+v", v.Window)
	}

	// Outside a popup: a window's pane, run-shell.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := h.Inner.Run(ctx, "new-window", "-d", AdhocBin()+" form window "+w.id+"; sleep 2"); err != nil {
		t.Fatal(err)
	}
	w.waitEvent("guard-window-refused", "refused: terminal is a pane, not a popup")
	h.WaitScreen("maintenance window refused: terminal is a pane", 5*time.Second)
	// (Output discarded: run-shell would show it in view mode.)
	if _, err := h.Inner.Run(ctx, "run-shell", "-b", AdhocBin()+" form window "+w.id+" </dev/null >/dev/null 2>&1"); err != nil {
		t.Fatal(err)
	}
	w.waitEvent("guard-window-refused", "refused: no terminal")

	// Lifecycle: compact keeps the window, /clear ends it; suspend ends
	// it; a daemon restart forgets it.
	w.openWindow("M-i", 0, 1)
	h.SessionLine(w.id, "/fake compact")
	time.Sleep(3 * time.Second)
	if v, _ := Session(h.State(), w.id); v.Window == nil {
		t.Fatal("compact closed the window")
	}
	h.WaitSession(w.id, 10*time.Second, func(v rpc.SessionView) bool { return v.State != "working" })
	h.SessionLine(w.id, "/fake clear")
	w.waitEvent("guard-window", "ended (new conversation)")
	h.WaitSession(w.id, 10*time.Second, func(v rpc.SessionView) bool { return v.Window == nil && v.State == "idle" })
	w.openWindow("M-i", 0)
	h.NewSession("other") // a shown session cannot be suspended
	h.MustCLI("suspend", w.id)
	w.waitEvent("guard-window", "ended (suspended)")
	h.WaitSession(w.id, 15*time.Second, func(v rpc.SessionView) bool { return v.State == "suspended" })
	h.MustCLI("show", w.id)
	h.WaitState(func(s rpc.Snapshot) bool { return s.Shown == w.id }, 10*time.Second)
	h.WaitSession(w.id, 15*time.Second, func(v rpc.SessionView) bool { return v.State == "idle" && v.Window == nil })
	w.openWindow("M-i", 0)
	h.MustCLI("restart-daemon")
	h.WaitFor("the daemon to come back", 15*time.Second, func() bool {
		s, err := h.state()
		return err == nil && len(s.Sessions) > 0
	})
	if v, _ := Session(h.State(), w.id); v.Window != nil {
		t.Errorf("window after restart-daemon: %+v", v.Window)
	}
	w.n = len(readDecisions(t, w.decLog))
	w.wantAsk("ssh gpu3 sudo reboot")

	// A session whose Claude cannot prompt: red warning, the same
	// durations up to 24h (no 30-minute cap).
	yolo := h.MustCLI("new", "--name", "yolo", "--cwd", h.Work, "--profile", "yolo")
	h.WaitSession(yolo, 10*time.Second, func(v rpc.SessionView) bool { return v.State == "idle" })
	// Before any turn the mode is unknown (treated as unable to prompt).
	h.Keys("M-i")
	h.WaitScreen("unknown — treated as unable to prompt", 10*time.Second)
	h.Keys("Escape")
	h.WaitFor("the popup to close", 5*time.Second, func() bool { return !strings.Contains(h.Screen(), "to open:") })
	// A turn reports the mode (permission_mode in its hooks).
	h.SessionLine(yolo, "/fake busy")
	h.WaitSession(yolo, 10*time.Second, func(v rpc.SessionView) bool { return v.State == "working" })
	h.WaitSession(yolo, 10*time.Second, func(v rpc.SessionView) bool { return v.State != "working" })
	h.Keys("M-i")
	s := h.WaitScreen("to open:", 10*time.Second)
	if !strings.Contains(s, "Claude cannot prompt:") || !strings.Contains(s, "24h") || strings.Contains(s, "max 30m") {
		t.Errorf("no-prompt popup:\n%s", s)
	}
	h.Keys("Escape")
	_ = os.Remove(filepath.Join(h.Root, "unused"))
}
