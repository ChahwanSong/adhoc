//go:build e2e

package e2e

// TestRestoreStress is an opt-in load check of the restore reconciler
// (ADHOC_STRESS=1; it takes about a minute, so `make e2e` skips it): 20
// sessions, 8 of them mid-turn, survive two simulated reboots with
// claude.stagger_restore_seconds = 0.2. The second reboot SIGKILLs the
// daemon in the middle of the restore; the pane-died hook respawns it and
// the new daemon must finish the restore without launching any session
// twice. Timings are logged (go test -v).

import (
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/rpc"
)

const (
	stressSessions = 20
	stressBusy     = 8
	stressPrompted = 16 // sessions 0..15 have a transcript; 16..19 were never prompted
	stressStagger  = 0.2
	// stressKillAfter is how many resume-prompt launches the second reboot
	// lets the first daemon make before killing it.
	stressKillAfter = 3
)

// daemonPID returns the pid of the running `adhoc daemon`, or 0.
func (h *Harness) daemonPID() int {
	for _, pid := range h.ourProcs() {
		cmdline, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
		if err != nil {
			continue
		}
		argv := strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00")
		if len(argv) == 2 && argv[0] == adhocBin && argv[1] == "daemon" {
			return pid
		}
	}
	return 0
}

// relaunch re-runs the launcher in the outer pane without waiting for it.
func (h *Harness) relaunch() {
	h.t.Helper()
	ctx, cancel := h.ctx()
	defer cancel()
	if _, err := h.Outer.Run(ctx, "respawn-pane", "-k", "-t", h.OuterPane, h.launchCommand()); err != nil {
		h.t.Fatalf("respawn outer pane: %v", err)
	}
}

// restoreRun is what one simulated reboot measured.
type restoreRun struct {
	firstLaunch, lastLaunch time.Duration // resume-prompt starts, from the relaunch
	restoreDone             time.Duration // snapshot restore progress gone
	settled                 time.Duration // every interrupted session idle again
	killedAt                int           // resume-prompt starts when the daemon was killed (0: not killed)
	oldDaemon, newDaemon    int
}

func TestRestoreStress(t *testing.T) {
	if os.Getenv("ADHOC_STRESS") == "" {
		t.Skip("set ADHOC_STRESS=1 to run the restore stress check")
	}
	h := New(t, WithConfig(fmt.Sprintf("[claude]\nstagger_restore_seconds = %g\n", stressStagger)))

	setupStart := time.Now()
	var ids []string
	for i := range stressSessions {
		id := h.NewSession(fmt.Sprintf("s%02d", i))
		waitHooked(h, id)
		ids = append(ids, id)
	}
	for _, id := range ids[:stressPrompted] {
		prompt(h, id)
	}
	// Even sessions among the prompted ones are the busy ones.
	var busy, rest []string
	for i, id := range ids {
		if i < stressPrompted && i%2 == 0 {
			busy = append(busy, id)
		} else {
			rest = append(rest, id)
		}
	}
	if len(busy) != stressBusy {
		t.Fatalf("%d busy sessions, want %d", len(busy), stressBusy)
	}
	t.Logf("setup: %d sessions created and %d prompted in %s", stressSessions, stressPrompted,
		time.Since(setupStart).Round(time.Millisecond))

	// makeBusy starts a long turn in every busy session and shows the last
	// one, so the last shown session is an interrupted one and nothing but
	// the 8 is launched.
	makeBusy := func() {
		for _, id := range busy {
			h.SessionLine(id, "/fake busy 600")
		}
		for _, id := range busy {
			h.WaitSession(id, 10*time.Second, stateIs("working"))
		}
		h.MustCLI("show", busy[len(busy)-1])
		h.WaitState(shownIs(busy[len(busy)-1]), 5*time.Second)
	}

	isPromptStart := func(s Start) bool {
		return resumedWith(s.Argv, s.AdhocSid) && lastArg(s.Argv) == config.DefaultResumePrompt
	}

	// reboot kills the inner server, re-runs the launcher and waits for the
	// restore to finish; with kill set it SIGKILLs the daemon once
	// stressKillAfter resume-prompt launches have happened. It then checks
	// that every busy session was launched exactly once more (with the
	// resume prompt) and no other session at all.
	reboot := func(kill bool) restoreRun {
		h.t.Helper()
		makeBusy()
		h.KillInner()
		before := map[string]int{}
		for _, id := range ids {
			before[id] = len(h.StartsFor(id))
		}
		newStarts := func() []Start {
			var out []Start
			seen := map[string]int{}
			for _, s := range h.Starts() {
				seen[s.AdhocSid]++
				if seen[s.AdhocSid] > before[s.AdhocSid] {
					out = append(out, s)
				}
			}
			return out
		}
		countPrompt := func() int {
			n := 0
			for _, s := range newStarts() {
				if isPromptStart(s) {
					n++
				}
			}
			return n
		}

		var run restoreRun
		t0 := time.Now()
		h.relaunch()
		if kill {
			deadline := time.Now().Add(20 * time.Second)
			for {
				if n := countPrompt(); n >= stressKillAfter {
					if n >= stressBusy {
						t.Fatalf("the restore finished before the daemon could be killed")
					}
					run.oldDaemon = h.daemonPID()
					if run.oldDaemon == 0 {
						t.Fatal("no daemon process to kill")
					}
					if err := syscall.Kill(run.oldDaemon, syscall.SIGKILL); err != nil {
						t.Fatalf("kill daemon %d: %v", run.oldDaemon, err)
					}
					run.killedAt = countPrompt()
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("timed out waiting for %d resume-prompt launches", stressKillAfter)
				}
				time.Sleep(10 * time.Millisecond)
			}
			h.WaitFor("the daemon to be respawned", 15*time.Second, func() bool {
				pid := h.daemonPID()
				run.newDaemon = pid
				return pid != 0 && pid != run.oldDaemon
			})
		}
		h.WaitAttached()
		h.WaitFor("every busy session relaunched", 30*time.Second, func() bool { return countPrompt() >= stressBusy })
		h.WaitState(func(s rpc.Snapshot) bool { return s.Restore == nil }, 30*time.Second)
		run.restoreDone = time.Since(t0)
		for _, id := range busy {
			h.WaitSession(id, 30*time.Second, func(v rpc.SessionView) bool {
				return (v.State == "idle" || v.State == "done") && !v.Dead
			})
		}
		run.settled = time.Since(t0)

		// Late duplicates would show up within a few staggers.
		time.Sleep(time.Duration(5 * stressStagger * float64(time.Second)))
		starts := newStarts()
		var first, last time.Time
		perSession := map[string]int{}
		for _, s := range starts {
			perSession[s.AdhocSid]++
			if !slices.Contains(busy, s.AdhocSid) {
				t.Errorf("session %s (not interrupted) was launched: %q", s.AdhocSid[:8], s.Argv)
				continue
			}
			if !isPromptStart(s) {
				t.Errorf("session %s relaunched without --resume and the resume prompt: %q", s.AdhocSid[:8], s.Argv)
			}
			if first.IsZero() || s.Time().Before(first) {
				first = s.Time()
			}
			if s.Time().After(last) {
				last = s.Time()
			}
		}
		for _, id := range busy {
			if n := perSession[id]; n != 1 {
				t.Errorf("busy session %s launched %d times, want once", id[:8], n)
			}
		}
		run.firstLaunch, run.lastLaunch = first.Sub(t0), last.Sub(t0)

		s := h.State()
		suspended := 0
		for _, v := range s.Sessions {
			switch {
			case slices.Contains(busy, v.ID):
				if v.Dead || v.State == "suspended" {
					t.Errorf("busy session %s after the restore: %+v", v.Name, v)
				}
			case v.State == "suspended" && v.Dead:
				suspended++
			default:
				t.Errorf("session %s after the restore: %+v, want suspended", v.Name, v)
			}
		}
		if suspended != len(rest) {
			t.Errorf("%d suspended sessions, want %d", suspended, len(rest))
		}
		// One pane per running session, one window per name, no orphans.
		panesOf := map[string]int{}
		windows := map[string]int{}
		for _, p := range h.Panes() {
			if p.SID != "" {
				panesOf[p.SID]++
			}
			if strings.HasPrefix(p.WindowName, "s-") {
				windows[p.WindowName]++
				// The shown session's window holds the placeholder.
				if p.SID == "" && p.Role == "" {
					t.Errorf("untagged session window %s (pane %s)", p.WindowName, p.ID)
				}
			}
		}
		for _, id := range ids {
			want := 0
			if slices.Contains(busy, id) {
				want = 1
			}
			if panesOf[id] != want {
				t.Errorf("session %s has %d panes, want %d", id[:8], panesOf[id], want)
			}
		}
		for name, n := range windows {
			if n != 1 {
				t.Errorf("window %s has %d panes", name, n)
			}
		}
		if s.Counts["suspended"] != len(rest) {
			t.Errorf("counts %v, want %d suspended", s.Counts, len(rest))
		}
		return run
	}

	a := reboot(false)
	t.Logf("reboot 1 (no daemon kill): first relaunch %s, 8th relaunch %s, restore done %s, all 8 idle %s after the launcher ran",
		a.firstLaunch.Round(time.Millisecond), a.lastLaunch.Round(time.Millisecond),
		a.restoreDone.Round(time.Millisecond), a.settled.Round(time.Millisecond))

	b := reboot(true)
	t.Logf("reboot 2 (daemon %d SIGKILLed after %d relaunches, respawned as %d): first relaunch %s, 8th relaunch %s, restore done %s, all 8 idle %s",
		b.oldDaemon, b.killedAt, b.newDaemon, b.firstLaunch.Round(time.Millisecond), b.lastLaunch.Round(time.Millisecond),
		b.restoreDone.Round(time.Millisecond), b.settled.Round(time.Millisecond))

	// Totals over both reboots: busy sessions started 3 times (create +
	// two restores), the rest once.
	for _, id := range ids {
		want := 1
		if slices.Contains(busy, id) {
			want = 3
		}
		if n := len(h.StartsFor(id)); n != want {
			t.Errorf("session %s: %d starts in total, want %d", id[:8], n, want)
		}
	}
	if data, err := os.ReadFile(h.AdhocHome + "/state/logs/daemon.log"); err == nil {
		for _, l := range strings.Split(string(data), "\n") {
			if strings.Contains(l, "restore") || strings.Contains(l, "adopted") || strings.Contains(l, "started (pid") {
				t.Log(l)
			}
		}
	}
}
