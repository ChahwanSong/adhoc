//go:build e2e

package e2e

// TestPerf is an opt-in measurement (ADHOC_PERF=1; about 30 s, so `make
// e2e` skips it) of what the user feels with 10 sessions, logged with
// go test -v:
//
//   - key-to-screen latency of M-j: from send-keys on the outer terminal to
//     the outer screen showing the next session (30 switches), next to the
//     cost of the `adhoc nav next` the binding runs;
//   - palette open latency: M-x to tmux's popup frame and to the palette's
//     prompt on screen (15 opens);
//   - idle CPU and RSS of the daemon, the sidebar and the inner tmux
//     server over a quiet window, with every session idle and again with
//     one session working (the sidebar's spinner animates).
//
// Latencies include the harness's own capture-pane polling (a few ms).

import (
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

const (
	perfSessions = 10
	perfSwitches = 30
	perfPalettes = 15
	perfIdle     = 10 * time.Second
	clockTicks   = 100 // USER_HZ (getconf CLK_TCK) on Linux
)

func TestPerf(t *testing.T) {
	if os.Getenv("ADHOC_PERF") == "" {
		t.Skip("set ADHOC_PERF=1 to run the latency and resource measurements")
	}
	h := New(t)
	for i := range perfSessions {
		waitHooked(h, h.NewSession(fmt.Sprintf("p%02d", i)))
	}

	// M-j: the next session in sidebar order, wrapping.
	var switches []time.Duration
	for range perfSwitches {
		s := h.State()
		i := slices.IndexFunc(s.Sessions, func(v rpc.SessionView) bool { return v.ID == s.Shown })
		next := s.Sessions[(i+1)%len(s.Sessions)]
		want := "fakeclaude " + next.Name + " "
		t0 := time.Now()
		h.Keys("M-j")
		switches = append(switches, pollScreen(h, t0, want, 5*time.Second))
		h.WaitState(shownIs(next.ID), 5*time.Second)
	}
	t.Logf("M-j key-to-screen over %d switches: %s", perfSwitches, stats(switches))

	// Where the time goes: M-j runs `adhoc nav next` from tmux, i.e. a
	// process start (adhoc version alone) plus the RPC the daemon serves.
	timeCLI := func(args ...string) string {
		var ds []time.Duration
		for range perfSwitches {
			t0 := time.Now()
			h.MustCLI(args...)
			ds = append(ds, time.Since(t0))
		}
		return stats(ds)
	}
	t.Logf("`adhoc version` (process start): %s", timeCLI("version"))
	t.Logf("`adhoc nav next` (start + RPC + swap): %s", timeCLI("nav", "next"))

	// M-x: the palette's prompt drawn, then Esc closes it.
	var frames, opens []time.Duration
	for range perfPalettes {
		t0 := time.Now()
		h.Keys("M-x")
		frames = append(frames, pollScreen(h, t0, " commands ", 10*time.Second))
		opens = append(opens, pollScreen(h, t0, palettePrompt, 10*time.Second))
		h.Keys("Escape")
		waitGone(h, " commands ")
	}
	t.Logf("palette popup frame (M-x to tmux's popup border) over %d opens: %s", perfPalettes, stats(frames))
	t.Logf("palette open (M-x to the palette's prompt) over %d opens: %s", perfPalettes, stats(opens))

	procs := map[string]int{"daemon": h.daemonPID(), "sidebar": h.sidebarPID(), "tmux": h.tmuxPID()}
	for name, pid := range procs {
		if pid == 0 {
			t.Fatalf("no %s process", name)
		}
	}
	measure := func(label string) {
		time.Sleep(2 * time.Second) // let the last redraws settle
		before := map[string]int{}
		for name, pid := range procs {
			before[name] = cpuTicks(t, pid)
		}
		time.Sleep(perfIdle)
		var parts []string
		for _, name := range []string{"daemon", "sidebar", "tmux"} {
			pid := procs[name]
			ticks := cpuTicks(t, pid) - before[name]
			pct := float64(ticks) / clockTicks / perfIdle.Seconds() * 100
			parts = append(parts, fmt.Sprintf("%s %.2f%% CPU, %d MiB RSS", name, pct, rssKiB(t, pid)/1024))
		}
		t.Logf("%s over %s: %s", label, perfIdle, strings.Join(parts, "; "))
	}
	measure(fmt.Sprintf("idle (%d sessions, all idle)", perfSessions))

	busy := h.State().Sessions[0].ID
	h.SessionLine(busy, "/fake busy 600")
	h.WaitSession(busy, 10*time.Second, stateIs("working"))
	measure(fmt.Sprintf("one of %d sessions working", perfSessions))
}

// pollScreen polls the outer screen as fast as capture-pane allows until
// it contains substr, returning the time since t0 (when the key was sent).
func pollScreen(h *Harness, t0 time.Time, substr string, d time.Duration) time.Duration {
	h.t.Helper()
	for !strings.Contains(h.Screen(), substr) {
		if time.Since(t0) > d {
			h.t.Fatalf("timed out after %s waiting for %q\nscreen:\n%s", d, substr, h.Screen())
		}
	}
	return time.Since(t0)
}

// stats formats min, p50, p95 and max of ds.
func stats(ds []time.Duration) string {
	s := slices.Clone(ds)
	slices.Sort(s)
	pct := func(p float64) time.Duration { return s[min(int(p*float64(len(s))), len(s)-1)] }
	ms := func(d time.Duration) string { return fmt.Sprintf("%.1fms", float64(d.Microseconds())/1000) }
	return fmt.Sprintf("min %s  p50 %s  p95 %s  max %s", ms(s[0]), ms(pct(0.5)), ms(pct(0.95)), ms(s[len(s)-1]))
}

// sidebarPID is the pid of `adhoc sidebar`, or 0.
func (h *Harness) sidebarPID() int {
	for _, pid := range h.ourProcs() {
		cmdline, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
		if err != nil {
			continue
		}
		argv := strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00")
		if len(argv) >= 2 && argv[0] == adhocBin && argv[1] == "sidebar" {
			return pid
		}
	}
	return 0
}

// tmuxPID is the inner tmux server's pid, or 0.
func (h *Harness) tmuxPID() int {
	ctx, cancel := h.ctx()
	defer cancel()
	out, err := h.Inner.Run(ctx, "display-message", "-p", "#{pid}")
	if err != nil {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(out))
	return pid
}

// cpuTicks is utime+stime of pid in clock ticks (/proc/pid/stat).
func cpuTicks(t *testing.T, pid int) int {
	t.Helper()
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		t.Fatal(err)
	}
	// Fields after the parenthesised command name; utime and stime are
	// fields 14 and 15 overall, 12 and 13 here.
	f := strings.Fields(string(data[strings.LastIndexByte(string(data), ')')+1:]))
	u, _ := strconv.Atoi(f[11])
	s, _ := strconv.Atoi(f[12])
	return u + s
}

// rssKiB is VmRSS of pid in KiB.
func rssKiB(t *testing.T, pid int) int {
	t.Helper()
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(l, "VmRSS:"); ok {
			n, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimSpace(v), " kB"))
			return n
		}
	}
	return 0
}
