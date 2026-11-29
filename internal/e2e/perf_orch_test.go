//go:build e2e

package e2e

// TestPerfOrchestration is the v0.5 opt-in measurement (ADHOC_PERF=1,
// about 2 minutes; `make e2e` skips it), logged with go test -v:
//
//   - wall time of the real `adhoc hook UserPromptSubmit` process (what
//     claude waits for before it sends a prompt) for a session with
//     orchestration off (no context) and on (the protocol printed as hook
//     JSON): with the daemon idle; busy (its tmux server stopped, so d.mu
//     is held by hanging tmux calls); with 50 fake subagents running;
//     with no daemon (no socket file, or a crashed daemon's stale one: the
//     hook spools at once); and hung (a socket that never accepts: the
//     hook gives up after rpc.ContextTimeout and spools);
//   - CPU and RSS of the daemon, the sidebar and the inner tmux server
//     while 10 sessions each launch 5 background subagents, keep them
//     running and collect their results.
//
// The hook runs as a child of the test, so it matches its session by the
// claude session id in the payload (the one adhoc launched fakeclaude
// with), as a real claude's hook does when its pid is not the pane's.
//
// The daemon-less cases point the hook at a scratch ADHOC_HOME instead of
// killing or stopping the harness's daemon: adhoc restarts a killed daemon
// at once, and the daemon is a child of the inner tmux server, which
// resumes (SIGCONT) a stopped child at once.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/orchestrate"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/testutil"
)

const (
	perfHookRuns   = 100 // prompts per variant with a live daemon
	perfHookSlow   = 30  // prompts per variant with a dead or hung daemon
	perfAgents     = 5   // fake subagents per session
	perfAgentSecs  = 45  // how long they run
	perfSteadySecs = 20  // CPU window while they all run
)

func TestPerfOrchestration(t *testing.T) {
	if os.Getenv("ADHOC_PERF") == "" {
		t.Skip("set ADHOC_PERF=1 to run the orchestration latency and resource measurements")
	}
	h := New(t)
	ids := make([]string, perfSessions)
	for i := range ids {
		ids[i] = h.NewSession(fmt.Sprintf("o%02d", i))
		waitHooked(h, ids[i])
	}
	off, on := ids[0], ids[1]
	h.MustCLI("orchestrate", "on", on)
	h.WaitSession(on, 5*time.Second, func(v rpc.SessionView) bool { return v.Orchestrate })
	proto := orchestrate.Protocol(6, "") // the default config's protocol
	t.Logf("loadavg at start: %.2f (%d sessions)", loadAvg(), perfSessions)

	// hook runs `adhoc hook <event>` once for session id as its claude
	// would, returning the wall time and stdout. A non-empty hookHome
	// points the hook at another ADHOC_HOME (its socket and spool).
	var hookHome string
	hook := func(id, event string, extra map[string]any) (time.Duration, string) {
		t.Helper()
		payload := map[string]any{"session_id": claudeSessionID(h, id), "transcript_path": "/dev/null",
			"cwd": h.Work, "hook_event_name": event}
		for k, v := range extra {
			payload[k] = v
		}
		in, _ := json.Marshal(payload)
		cmd := exec.Command(adhocBin, "hook", event)
		cmd.Env = append(h.Env(), "ADHOC_SID="+id)
		if hookHome != "" { // exec keeps the last value of a duplicate key
			cmd.Env = append(cmd.Env, "ADHOC_HOME="+hookHome)
		}
		cmd.Stdin = bytes.NewReader(in)
		var out bytes.Buffer
		cmd.Stdout = &out
		t0 := time.Now()
		if err := cmd.Run(); err != nil {
			t.Fatalf("adhoc hook %s: %v", event, err)
		}
		return time.Since(t0), out.String()
	}
	prompt := func(id string) (time.Duration, string) {
		return hook(id, "UserPromptSubmit", map[string]any{"prompt": "perf prompt"})
	}
	// endTurns sends the Stop that ends the measured prompts' turns and
	// waits until both sessions have left "working".
	endTurns := func() {
		t.Helper()
		for _, id := range []string{on, off} {
			hook(id, "Stop", map[string]any{"stop_hook_active": false, "last_assistant_message": "perf",
				"background_tasks": []any{}})
			h.WaitSession(id, 10*time.Second, stateIs("idle", "done"))
		}
	}
	wantContext := func(label, out string, want bool) {
		t.Helper()
		var o struct {
			HookSpecificOutput struct{ AdditionalContext string } `json:"hookSpecificOutput"`
		}
		got := out != "" && json.Unmarshal([]byte(out), &o) == nil && o.HookSpecificOutput.AdditionalContext == proto
		if got != want {
			t.Fatalf("%s: stdout %.120q, want protocol=%v", label, out, want)
		}
	}
	// measure runs n prompts for each session, interleaved so drift hits
	// both alike.
	measure := func(label string, n int) {
		t.Helper()
		var dOn, dOff []time.Duration
		for range n {
			d, out := prompt(on)
			wantContext(label+", on", out, true)
			dOn = append(dOn, d)
			d, out = prompt(off)
			wantContext(label+", off", out, false)
			dOff = append(dOff, d)
		}
		t.Logf("UserPromptSubmit hook, %s, orchestrate off (%d runs): %s", label, n, stats(dOff))
		t.Logf("UserPromptSubmit hook, %s, orchestrate on  (%d runs): %s", label, n, stats(dOn))
	}

	// 1. Daemon up and idle.
	for range 3 { // warm the page cache
		prompt(on)
		prompt(off)
	}
	measure("daemon idle", perfHookRuns)
	endTurns()

	// 2. Daemon busy: with the inner tmux server stopped every tmux call
	// of the daemon hangs (until its timeout) with d.mu held. Neither
	// hook.ingest nor session.context takes d.mu, so the hook must not
	// notice. No harness call may touch tmux until SIGCONT.
	srv := h.tmuxPID()
	if srv == 0 {
		t.Fatal("no inner tmux server")
	}
	if err := syscall.Kill(srv, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	cliDone := make(chan time.Time, 1)
	var resumed time.Time
	func() {
		defer func() { _ = syscall.Kill(srv, syscall.SIGCONT); resumed = time.Now() }()
		h.WaitFor("the tmux server to stop", 5*time.Second, func() bool { return procState(srv) == "T" })
		// A call that takes d.mu and then talks to tmux (the flash), so
		// d.mu is surely held while the prompts are measured.
		go func() { _, _ = h.CLI("orchestrate", "off", off); cliDone <- time.Now() }()
		time.Sleep(200 * time.Millisecond)
		measure("daemon busy (tmux server stopped, d.mu held)", perfHookRuns/2)
	}()
	if done := <-cliDone; done.Before(resumed) {
		t.Logf("note: the d.mu call returned %s before tmux resumed (its tmux timeout), so d.mu was free for part of the window", resumed.Sub(done).Round(time.Millisecond))
	} else {
		t.Logf("the d.mu call returned %s after tmux resumed: d.mu was held for the whole window", done.Sub(resumed).Round(time.Millisecond))
	}
	h.WaitState(func(rpc.Snapshot) bool { return true }, 10*time.Second)
	endTurns()

	// 3. 10 sessions x 5 background subagents.
	procs := map[string]int{"daemon": h.daemonPID(), "sidebar": h.sidebarPID(), "tmux": h.tmuxPID()}
	names := []string{"daemon", "sidebar", "tmux"}
	for _, n := range names {
		if procs[n] == 0 {
			t.Fatalf("no %s process", n)
		}
	}
	ticks := func() map[string]int {
		m := map[string]int{}
		for _, n := range names {
			m[n] = cpuTicks(t, procs[n])
		}
		return m
	}
	report := func(label string, from map[string]int, d time.Duration) {
		now := ticks()
		var parts []string
		for _, n := range names {
			ms := float64(now[n]-from[n]) * 1000 / clockTicks
			parts = append(parts, fmt.Sprintf("%s %.0fms CPU (%.2f%%), %d MiB RSS", n, ms, ms/10/d.Seconds(), rssKiB(t, procs[n])/1024))
		}
		t.Logf("%s over %s: %s", label, d.Round(10*time.Millisecond), strings.Join(parts, "; "))
	}
	time.Sleep(2 * time.Second)
	base, t0 := ticks(), time.Now()
	time.Sleep(perfIdle)
	report(fmt.Sprintf("baseline, %d sessions idle", perfSessions), base, time.Since(t0))

	total := perfSessions * perfAgents
	fan, tFan := ticks(), time.Now()
	for _, id := range ids {
		h.SessionLine(id, fmt.Sprintf("/fake subagents %d %d", perfAgents, perfAgentSecs))
	}
	h.WaitState(func(s rpc.Snapshot) bool {
		n := 0
		for _, v := range s.Sessions {
			n += v.Subagents
		}
		return n == total
	}, 30*time.Second)
	report(fmt.Sprintf("fan-out: %d sessions launch %d subagents each, until all %d run", perfSessions, perfAgents, total), fan, time.Since(tFan))
	if sb := h.SidebarScreen(); !strings.Contains(sb, fmt.Sprintf("↯%d", perfAgents)) {
		t.Errorf("sidebar does not show ↯%d:\n%s", perfAgents, sb)
	}

	time.Sleep(time.Second)
	steady, t0 := ticks(), time.Now()
	time.Sleep(perfSteadySecs * time.Second)
	report(fmt.Sprintf("steady: %d subagents running", total), steady, time.Since(t0))

	// 4. Hook latency with all of them still running.
	measure(fmt.Sprintf("daemon idle, %d subagents running", total), perfHookRuns/2)

	finish, t0 := ticks(), time.Now()
	h.WaitState(func(s rpc.Snapshot) bool {
		for _, v := range s.Sessions {
			if v.Subagents != 0 || (v.State != "idle" && v.State != "done") {
				return false
			}
		}
		return true
	}, time.Duration(perfAgentSecs+60)*time.Second)
	report("finish: results collected, every session idle or done", finish, time.Since(t0))
	report("whole run (fan-out to the end, with the latency probe)", fan, time.Since(tFan))

	// 5-7. No daemon behind the socket. The harness's daemon cannot be
	// used: adhoc restarts a killed daemon within milliseconds (and a
	// stopped one is resumed by tmux), so the hook is pointed at a scratch
	// ADHOC_HOME whose socket is in the state to measure. The hook only
	// uses ADHOC_HOME for its socket and spool paths.
	hookHome = testutil.ShortTempDir(t)
	sock := filepath.Join(hookHome, "run", "ctl.sock")
	spool := filepath.Join(hookHome, "state", "spool.jsonl")
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}
	spooled := func() int {
		data, _ := os.ReadFile(spool)
		return bytes.Count(data, []byte("\n"))
	}
	slow := func(label string) {
		t.Helper()
		before := spooled()
		var ds []time.Duration
		for range perfHookSlow {
			d, out := prompt(on)
			wantContext(label, out, false)
			ds = append(ds, d)
		}
		t.Logf("UserPromptSubmit hook, %s, orchestrate on (%d runs): %s", label, perfHookSlow, stats(ds))
		if got := spooled() - before; got != perfHookSlow {
			t.Errorf("%s: %d events spooled, want %d", label, got, perfHookSlow)
		}
	}
	slow("daemon not running (no socket file)")

	// A crashed daemon leaves its socket file: connect is refused.
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close()
	slow("daemon down (crashed, stale socket)")

	// A hung daemon: the socket listens but nothing accepts, which is what
	// a stopped daemon looks like (connect completes into the kernel's
	// backlog, the request is never read).
	if err := os.Remove(sock); err != nil {
		t.Fatal(err)
	}
	if ln, err = net.Listen("unix", sock); err != nil {
		t.Fatal(err)
	}
	slow("daemon hung (socket never accepts)")
	ln.Close()
	t.Logf("loadavg at end: %.2f", loadAvg())
}

// claudeSessionID is the --session-id adhoc launched session id's
// fakeclaude with (its first start).
func claudeSessionID(h *Harness, id string) string {
	h.t.Helper()
	for _, s := range h.StartsFor(id) {
		if i := slices.Index(s.Argv, "--session-id"); i >= 0 && i+1 < len(s.Argv) {
			return s.Argv[i+1]
		}
	}
	h.t.Fatalf("no --session-id in the starts of %s", id)
	return ""
}

// loadAvg is the 1-minute load average, or 0 when unknown.
func loadAvg() float64 {
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return 0
	}
	var v float64
	_, _ = fmt.Sscan(string(b), &v)
	return v
}
