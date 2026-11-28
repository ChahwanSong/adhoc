//go:build e2e

package e2e

// v0.2 scenarios (plan Task 6): status from the adhoc plugin's hooks, run
// by fakeclaude exactly as claude runs them (CLAUDE_CODE_PLUGIN_DIRS ->
// hooks.json -> `adhoc hook <Event>` -> daemon), plus the screen fallback,
// notifications, the events popup, the spool and the trust dialog.

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/tmux"
)

func stateIs(states ...string) func(rpc.SessionView) bool {
	return func(v rpc.SessionView) bool { return slices.Contains(states, v.State) }
}

// hasLinePrefix reports whether a line of screen starts with prefix.
func hasLinePrefix(screen, prefix string) bool {
	for _, l := range strings.Split(screen, "\n") {
		if strings.HasPrefix(l, prefix) {
			return true
		}
	}
	return false
}

// waitHooked waits until session id is up and idle (SessionStart seen).
func waitHooked(h *Harness, id string) {
	h.t.Helper()
	h.WaitSession(id, 15*time.Second, stateIs("idle"))
	h.WaitFor("the SessionStart hook in the event log", 10*time.Second, func() bool {
		return slices.ContainsFunc(h.Events(id), func(e Event) bool { return e.Kind == "SessionStart" })
	})
}

func TestHookStatusTransitions(t *testing.T) {
	h := New(t)
	other := h.NewSession("other")
	id := h.NewSession("hooks")
	waitHooked(h, id)

	// A tool call: working, with the tool on the row's second line.
	h.SessionLine(id, "/fake tool Bash 4")
	h.WaitSession(id, 5*time.Second, func(v rpc.SessionView) bool {
		return v.State == "working" && v.Tool == "Bash"
	})
	h.WaitSidebar("the running tool", 5*time.Second, func(s string) bool { return strings.Contains(s, " · Bash") })

	// Switch away while it runs: the finished turn is an unread done (✓).
	h.MustCLI("show", other)
	v := h.WaitSession(id, 10*time.Second, func(v rpc.SessionView) bool { return v.State == "done" && v.Unread })
	if v.LastMessage == "" {
		t.Errorf("done without the last assistant message: %+v", v)
	}
	h.WaitSidebar("the done mark", 5*time.Second, func(s string) bool { return strings.Contains(s, "✓ hooks") })
	h.MustCLI("show", id)
	h.WaitSession(id, 5*time.Second, func(v rpc.SessionView) bool { return v.State == "idle" && !v.Unread })

	// A permission prompt: needs_input, a chip in the attention strip
	// ("  ⚠ hooks" above the list) and the slot border label.
	h.SessionLine(id, "/fake perm Bash 3")
	v = h.WaitSession(id, 5*time.Second, stateIs("needs_input"))
	if !v.Attention || !strings.Contains(v.Detail+" "+v.Tool, "Bash") {
		t.Errorf("permission prompt view %+v", v)
	}
	h.WaitSidebar("the attention chip", 5*time.Second, func(s string) bool { return hasLinePrefix(s, "  ⚠ hooks") })
	h.WaitScreen("hooks · needs input", 5*time.Second)

	// "y" approves: working again (the tool runs), then the turn ends.
	h.SessionLine(id, "y")
	h.WaitSession(id, 5*time.Second, func(v rpc.SessionView) bool {
		return v.State == "working" && v.Tool == "Bash" && !v.Attention
	})
	h.WaitSidebar("the strip to clear", 5*time.Second, func(s string) bool { return !hasLinePrefix(s, "  ⚠ hooks") })
	h.WaitSession(id, 10*time.Second, stateIs("idle", "done"))

	// "n" denies like claude's Esc: no hook fires, yet the session leaves
	// needs_input within 3 s (sessions file idle / "Interrupted" screen).
	h.SessionLine(id, "/fake perm")
	h.WaitSession(id, 5*time.Second, stateIs("needs_input"))
	h.SessionLine(id, "n")
	h.WaitSession(id, 3*time.Second, stateIs("idle"))
	h.WaitScreen("hooks · idle", 5*time.Second)

	evs := h.Events(id)
	for _, kind := range []string{"UserPromptSubmit", "PreToolUse", "PostToolUse", "PermissionRequest", "Stop"} {
		if !slices.ContainsFunc(evs, func(e Event) bool { return e.Kind == kind }) {
			t.Errorf("no %s in the event log %+v", kind, evs)
		}
	}
}

func TestSubagentCountShown(t *testing.T) {
	h := New(t)
	id := h.NewSession("agents")
	waitHooked(h, id)

	// Three background agents: the turn's Stop leaves them running, so
	// the session stays working (background) with a ↯3 chip.
	h.SessionLine(id, "/fake subagents 3 3")
	h.WaitSession(id, 5*time.Second, func(v rpc.SessionView) bool {
		return v.Subagents == 3 && v.State == "working" && v.Detail == "background"
	})
	h.WaitSidebar("the ↯3 chip", 5*time.Second, func(s string) bool { return strings.Contains(s, "agents ↯3") })
	h.WaitScreen("agents · working · ↯3", 5*time.Second) // slot border label

	// They finish, the automatic turn ends: chip gone, turn over.
	h.WaitSession(id, 15*time.Second, func(v rpc.SessionView) bool {
		return v.Subagents == 0 && (v.State == "idle" || v.State == "done")
	})
	h.WaitSidebar("the chip to clear", 5*time.Second, func(s string) bool { return !strings.Contains(s, "↯") })
	n := 0
	for _, e := range h.Events(id) {
		if e.Kind == "SubagentStart" {
			n++
		}
	}
	if n != 3 {
		t.Errorf("%d SubagentStart events, want 3", n)
	}
}

// outerBell is the outer window's bell flag: the user's terminal saw a BEL.
func outerBell(h *Harness) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := h.Outer.Run(ctx, "display-message", "-p", "-t", h.OuterPane, "#{window_bell_flag}")
	if err != nil {
		return "error: " + err.Error()
	}
	return out
}

func TestBellOnNeedsInput(t *testing.T) {
	h := New(t)
	hidden := h.NewSession("hidden")
	h.NewSession("front")
	waitHooked(h, hidden)
	if got := outerBell(h); got != "0" {
		t.Fatalf("bell flag before anything happened = %q", got)
	}
	h.SessionLine(hidden, "/fake perm")
	h.WaitSession(hidden, 5*time.Second, stateIs("needs_input"))
	h.WaitFor("a bell in the user's terminal", 5*time.Second, func() bool { return outerBell(h) == "1" })
}

func TestEventsPopup(t *testing.T) {
	h := New(t)
	id := h.NewSession("ev")
	waitHooked(h, id)
	h.SessionLine(id, "/fake perm")
	h.WaitSession(id, 5*time.Second, stateIs("needs_input"))

	h.MustCLI("focus", "sidebar")
	h.WaitState(func(s rpc.Snapshot) bool { return s.Focus == rpc.FocusSidebar }, 5*time.Second)
	// The sidebar draws its header before its first snapshot arrives (it
	// may still be dialing the daemon) and ignores "l" with no session
	// selected: wait until it shows the row.
	h.WaitSidebar("the session row", 5*time.Second, func(s string) bool { return strings.Contains(s, "1 ⚠ ev") })
	h.Keys("l")
	h.WaitScreen(" events ev ", 10*time.Second) // popup title
	h.WaitScreen("PermissionRequest", 10*time.Second)
	h.Keys("q")
	h.WaitFor("the popup to close", 5*time.Second, func() bool {
		return !strings.Contains(h.Screen(), "PermissionRequest")
	})
}

func TestSpoolReplayAfterDaemonKill(t *testing.T) {
	h := New(t)
	other := h.NewSession("other")
	id := h.NewSession("spool")
	waitHooked(h, id)
	h.MustCLI("show", other)
	h.WaitState(shownIs(other), 5*time.Second)

	// Kill the daemon and keep it down: without the pane-died hook (which
	// respawns it within milliseconds) the daemon pane stays dead, so the
	// hooks fired meanwhile cannot connect and spool. (Freezing it with
	// SIGSTOP does not work: tmux sends SIGCONT to a stopped pane
	// process, and the job-control stops are discarded for its orphaned
	// process group.)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := h.Inner.Run(ctx, "set-hook", "-gu", "pane-died"); err != nil {
		t.Fatal(err)
	}
	pid := daemonPID(h)
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	h.WaitFor("the daemon pane to die", 5*time.Second, func() bool {
		p, ok := h.RolePane(tmux.RoleDaemon)
		return ok && p.Dead
	})

	spooled := func(event string) func() bool {
		return func() bool {
			for _, ev := range readSpool(t, h.SpoolFile()) {
				if ev == event {
					return true
				}
			}
			return false
		}
	}
	h.SessionLine(id, "/fake tool Read 0.2")
	h.WaitFor("Stop in the spool", 15*time.Second, spooled("Stop"))
	h.SessionLine(id, "/fake fail spool_boom")
	h.WaitFor("StopFailure in the spool", 15*time.Second, spooled("StopFailure"))

	// Running adhoc again re-sources tmux.conf (the hook is back) and
	// repairs the dead daemon pane; the new daemon replays the spool.
	if out, err := h.CLI("--no-attach"); err != nil {
		t.Fatalf("adhoc --no-attach: %v (%s)", err, out)
	}
	h.WaitFor("a new daemon", 5*time.Second, func() bool {
		p, ok := h.RolePane(tmux.RoleDaemon)
		return ok && !p.Dead && p.PID != pid
	})
	// The sessions file only says idle; the error comes from the replay.
	h.WaitSession(id, 10*time.Second, func(v rpc.SessionView) bool {
		return v.State == "error" && v.Detail == "spool_boom"
	})
	var kinds []string
	for _, e := range h.Events(id) {
		kinds = append(kinds, e.Kind)
	}
	want := []string{"UserPromptSubmit", "PreToolUse", "PostToolUse", "Stop", "UserPromptSubmit", "StopFailure"}
	if i := subsequence(kinds, want); i >= 0 {
		t.Errorf("event log %v lacks %s (in order %v)", kinds, want[i], want)
	}
	h.WaitFor("the spool to be drained", 5*time.Second, func() bool { return len(readSpool(t, h.SpoolFile())) == 0 })
}

// procState is the state letter of pid in /proc (R, S, T, ...), or "".
func procState(pid int) string {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return ""
	}
	s := string(data)
	i := strings.LastIndexByte(s, ')')
	if i < 0 || i+2 >= len(s) {
		return ""
	}
	return s[i+2 : i+3]
}

// readSpool returns the event names in the hook spool (missing = empty).
func readSpool(t *testing.T, path string) []string {
	t.Helper()
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		var ev struct {
			Event string `json:"event"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) == nil && ev.Event != "" {
			out = append(out, ev.Event)
		}
	}
	return out
}

// subsequence returns -1 if want occurs in order within got, else the
// index of the first element of want that is missing.
func subsequence(got, want []string) int {
	i := 0
	for _, g := range got {
		if i < len(want) && g == want[i] {
			i++
		}
	}
	if i == len(want) {
		return -1
	}
	return i
}

// trustKeys reads the keys fakeclaude's trust dialog received for session
// sid ($FAKECLAUDE_LOG.keys).
func trustKeys(t *testing.T, h *Harness, sid string) []string {
	t.Helper()
	data, err := os.ReadFile(h.FakeLog + ".keys")
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var k struct {
			AdhocSid string `json:"adhocSid"`
			Key      string `json:"key"`
		}
		if json.Unmarshal([]byte(line), &k) == nil && k.AdhocSid == sid {
			keys = append(keys, k.Key)
		}
	}
	return keys
}

func TestTrustDialogAutoAnswered(t *testing.T) {
	// Every session's claude shows the workspace trust dialog first.
	wrapper := filepath.Join(t.TempDir(), "claude-trust")
	script := "#!/bin/sh\nexec " + claude.ShellQuote([]string{FakeBin(), "--fake-trust-dialog"}) + " \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	h := New(t, WithClaude(wrapper))
	fresh := filepath.Join(h.Root, "fresh") // not trusted in claude.json
	if err := os.Mkdir(fresh, 0o755); err != nil {
		t.Fatal(err)
	}

	// The M-n form asks; "y" lets adhoc accept claude's dialog once.
	h.Keys("M-n")
	h.WaitScreen("New session", 10*time.Second)
	h.Type("trusty")
	h.Keys("Tab", "C-u")
	h.Type(fresh)
	h.Keys("Enter")
	h.WaitScreen("Trust this folder?", 10*time.Second)
	h.Keys("y")
	s := h.WaitState(func(s rpc.Snapshot) bool { return len(s.Sessions) == 1 }, 10*time.Second)
	id := s.Sessions[0].ID
	if v := s.Sessions[0]; v.Name != "trusty" || v.Cwd != fresh {
		t.Fatalf("form session %+v, want trusty in %s", v, fresh)
	}
	h.WaitSession(id, 15*time.Second, stateIs("idle"))
	h.WaitScreen("fakeclaude trusty", 10*time.Second)
	if got := trustKeys(t, h, id); !slices.Equal(got, []string{"Down", "Enter"}) {
		t.Fatalf("keys sent to the trust dialog: %v", got)
	}
	if !slices.ContainsFunc(h.Events(id), func(e Event) bool { return e.Kind == "trust" && strings.HasPrefix(e.Detail, "accepted") }) {
		t.Errorf("no trust event in %+v", h.Events(id))
	}

	// Not trusted by the user: the dialog is surfaced, never answered.
	asks := h.MustCLI("new", "--name", "asks", "--cwd", fresh)
	v := h.WaitSession(asks, 10*time.Second, func(v rpc.SessionView) bool {
		return v.State == "needs_input" && v.Detail == "trust"
	})
	if !v.Attention {
		t.Errorf("trust dialog without attention: %+v", v)
	}
	time.Sleep(3 * time.Second) // more screen-poller passes
	if got := trustKeys(t, h, asks); len(got) != 0 {
		t.Errorf("untrusted session got keys %v", got)
	}
	if got := trustKeys(t, h, id); len(got) != 2 {
		t.Errorf("trusted session got keys %v after it started", got)
	}
}
