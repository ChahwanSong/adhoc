//go:build e2e

package e2e

// v0.10 idle-session suspend (plan Task 5): `adhoc suspend` stops an idle
// session's claude (SIGTERM, then the pane goes), the session stays
// Suspended across a daemon restart, a busy session is refused, showing a
// suspended session resumes it with --resume and no prompt, and
// [limits] suspend_idle_after suspends idle sessions by itself.

import (
	"bytes"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/status"
)

// procGone reports whether pid has exited (no /proc entry, or a zombie).
func procGone(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return true
	}
	i := bytes.LastIndexByte(b, ')')
	f := strings.Fields(string(b[i+1:]))
	return len(f) == 0 || f[0] == "Z" || f[0] == "X"
}

func suspendedView(v rpc.SessionView) bool {
	return v.State == "suspended" && v.Detail == status.DetailSuspended && v.Dead
}

func hasEvent(evs []Event, kind, detail string) bool {
	return slices.ContainsFunc(evs, func(e Event) bool { return e.Kind == kind && strings.Contains(e.Detail, detail) })
}

func TestSuspendResumeE2E(t *testing.T) {
	h := New(t)
	a := h.NewSession("a")
	waitHooked(h, a)
	prompt(h, a)
	c := h.NewSession("c")
	waitHooked(h, c)
	b := h.NewSession("b") // shown
	waitHooked(h, b)
	pid := h.StartsFor(a)[0].PID

	// adhoc suspend: SIGTERM to claude, then the pane goes; Suspended,
	// and no exit is recorded.
	if out := h.MustCLI("suspend", "a"); out != "suspended a" {
		t.Errorf("adhoc suspend a: %q", out)
	}
	h.WaitSession(a, 10*time.Second, suspendedView)
	h.WaitFor("a's claude to exit", 10*time.Second, func() bool { return procGone(pid) })
	if _, ok := h.SessionPane(a); ok {
		t.Error("a's pane is still there")
	}
	evs := h.Events(a)
	// fakeclaude's SessionEnd says why it ended: "other" for a fatal
	// signal (the SIGTERM), not prompt_input_exit.
	if !hasEvent(evs, "SessionEnd", "other") {
		t.Errorf("no SessionEnd (other) from the SIGTERM: %+v", evs)
	}
	if !hasEvent(evs, "suspend", "suspended (by the user)") {
		t.Errorf("no suspend event: %+v", evs)
	}
	for _, e := range evs {
		if e.Kind == "status" && strings.Contains(e.Detail, "exited") {
			t.Errorf("an exit was recorded: %+v", e)
		}
	}
	if out := h.MustCLI("suspend", "a"); out != "already suspended a" {
		t.Errorf("suspend again: %q", out)
	}

	// A busy session is refused (exit 1, the reason on stderr).
	h.SessionLine(c, "/fake busy 30")
	h.WaitSession(c, 5*time.Second, stateIs("working"))
	if _, err := h.CLI("suspend", "c"); err == nil || !strings.Contains(err.Error(), `session "c" is working; only an idle or done session can be suspended`) {
		t.Errorf("suspend of a busy session: %v", err)
	}
	if v, _ := Session(h.State(), c); v.State != "working" || v.Dead {
		t.Errorf("c after the refusal: %+v", v)
	}

	// The daemon restarts: a stays Suspended, nothing is launched.
	h.MustCLI("restart-daemon")
	if v := h.WaitSession(a, 10*time.Second, func(rpc.SessionView) bool { return true }); !suspendedView(v) {
		t.Errorf("a after restart-daemon: %+v", v)
	}
	if n := len(h.StartsFor(a)); n != 1 {
		t.Errorf("a started %d times after restart-daemon, want 1", n)
	}

	// Showing a resumes it: --resume <uuid>, no prompt.
	h.MustCLI("show", "a")
	h.WaitState(shownIs(a), 10*time.Second)
	h.WaitFor("a to start again", 10*time.Second, func() bool { return len(h.StartsFor(a)) == 2 })
	argv := h.StartsFor(a)[1].Argv
	if !resumedWith(argv, a) || lastArg(argv) != "a" {
		t.Errorf("resume argv %q, want --resume %s -n a and no prompt", argv, a)
	}
	h.WaitSession(a, 15*time.Second, func(v rpc.SessionView) bool { return v.State == "idle" && !v.Dead })
	if slices.ContainsFunc(h.Events(a), func(e Event) bool {
		return e.Kind == "UserPromptSubmit" && strings.Contains(e.Detail, "시스템 재시작")
	}) {
		t.Error("the resumed session got the resume prompt")
	}
	// The shown session cannot be suspended.
	if _, err := h.CLI("suspend", "a"); err == nil || !strings.Contains(err.Error(), "is shown") {
		t.Errorf("suspend of the shown session: %v", err)
	}
}

// TestAutoSuspendE2E: with [limits] suspend_idle_after = "1m" an idle
// session off screen is suspended once it has been idle a minute; the
// restarted daemon checks at once (it checks once a minute after that).
func TestAutoSuspendE2E(t *testing.T) {
	h := New(t, WithConfig("[limits]\nsuspend_idle_after = \"1m\"\n"))
	idle := h.NewSession("idle")
	waitHooked(h, idle)
	front := h.NewSession("front") // shown: never suspended
	waitHooked(h, front)
	since := h.WaitSession(idle, 5*time.Second, stateIs("idle")).Since
	// The threshold is wall-clock time: wait until idle has been idle a
	// minute, then restart the daemon so its first tick runs the check.
	time.Sleep(time.Until(since.Add(time.Minute + time.Second)))
	h.MustCLI("restart-daemon")
	h.WaitSession(idle, 15*time.Second, suspendedView)
	if !hasEvent(h.Events(idle), "suspend", "suspended (idle 1m)") {
		t.Errorf("no auto-suspend event: %+v", h.Events(idle))
	}
	if v, _ := Session(h.State(), front); v.Dead || v.State == "suspended" {
		t.Errorf("the shown session was suspended: %+v", v)
	}
}
