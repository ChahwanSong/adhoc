//go:build e2e && perf

package e2e

// TestPerf20Sessions is the v0.9 resource check (plan Task 4, Review
// Focus 2), built only with the perf tag (`make perf`, about two
// minutes). The scene is the one the targets of spec §2 are about:
//
//   - 20 fakeclaude sessions, each in its own temporary git repository
//     (git badges), two hosts in the inventory (one reachable, one not)
//     and one flow with fake workers running in its hidden window;
//   - for perfLoad, hook bursts of perfBurst events every 100 ms
//     (perfRate events/s) sent like `adhoc hook` does (one connection per
//     event, rpc hook.ingest) to 14 of the sessions: prompts, tool calls
//     (Bash and Edit, so the git poller refreshes the badges), subagent
//     starts/stops and stops; five other sessions run real subagent turns
//     through fakeclaude's hooks, and the first session is the marker.
//
// It logs, and checks against the targets:
//
//   - snapshot latency: a marker PreToolUse to the first subscriber push
//     showing it (p95 < perfMaxP95), the hook delivery (what `adhoc hook`
//     waits for) and the state.get round trip;
//   - the pushes a subscriber received per second (coalesced to at most
//     20/s);
//   - CPU and RSS of the daemon, the sidebar and the inner tmux server
//     under load and idle afterwards (daemon RSS < perfMaxRSS, daemon
//     idle CPU < perfMaxIdle), the daemon's disk writes, and the PSS of
//     daemon + sidebar (spec §2: adhoc itself under 60 MB);
//   - the sidebar's render time per frame for the final snapshot at the
//     default 34-column width (p95 < perfMaxFrame).

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/hook"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/ui/sidebar"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

const (
	perfN        = 20
	perfLoad     = 60 * time.Second
	perfRate     = 100 // hook events per second
	perfBurst    = perfRate / 10
	perfIdleWin  = 20 * time.Second
	perfMaxP95   = 200 * time.Millisecond
	perfMaxRSS   = 60 << 10 // KiB
	perfMaxFrame = 16 * time.Millisecond
	perfMaxIdle  = 2.0 // % CPU of the daemon while nothing happens
	perfFrames   = 300
)

func TestPerf20Sessions(t *testing.T) {
	up, closed := listenTCP(t), freePort(t)
	dir := t.TempDir()
	sshCfg, hostsTOML := filepath.Join(dir, "ssh_config"), filepath.Join(dir, "hosts.toml")
	writeFile(t, sshCfg, fmt.Sprintf("Host perf1\n  HostName 127.0.0.1\n  Port %d\nHost perf2\n  HostName 127.0.0.1\n  Port %d\n", up, closed), 0o600)
	writeFile(t, hostsTOML, "[[host]]\nname = \"perf1\"\ngroup = \"lab\"\n\n[[host]]\nname = \"perf2\"\ngroup = \"lab\"\n", 0o600)
	h := New(t, inventoryEnv(sshCfg, hostsTOML))
	gitIdentity(h)

	setup := time.Now()
	ids := make([]string, perfN)
	repos := make([]string, perfN)
	for i := range perfN {
		repos[i] = newGitRepo(h, fmt.Sprintf("r%02d", i))
		ids[i] = h.MustCLI("new", "--name", fmt.Sprintf("p%02d", i), "--cwd", repos[i])
	}
	for _, id := range ids {
		waitHooked(h, id)
	}
	h.WaitState(func(s rpc.Snapshot) bool {
		n := 0
		for _, v := range s.Sessions {
			if v.Git != nil && v.Git.Branch == "main" {
				n++
			}
		}
		return n == perfN && probed(s, "perf1", "perf2")
	}, 60*time.Second)

	// One flow whose two fake workers outlast the measurement.
	flowRepo := newGitRepo(h, "flow")
	var tasks []planTask
	for k := range 2 {
		id := fmt.Sprintf("t%d", k)
		tasks = append(tasks, planTask{ID: id, Title: "Task " + id, Role: "explorer", Kind: "read", Deps: []string{},
			Files: []string{}, Brief: "Look.\nFAKE work sleep 600000", Acceptance: "done"})
	}
	flow := newFlow(h, flowRepo, "perf flow", testPlan{Tasks: tasks, Notes: "perf"})
	h.WaitFor("the flow's workers", 30*time.Second, func() bool { return len(fakeWorkers(flow)) == 2 })
	t.Logf("setup: %d sessions with git badges, 2 hosts probed, 1 flow running, in %s",
		perfN, time.Since(setup).Round(time.Millisecond))

	procs := map[string]int{"daemon": h.daemonPID(), "sidebar": h.sidebarPID(), "tmux": h.tmuxPID()}
	for name, pid := range procs {
		if pid == 0 {
			t.Fatalf("no %s process", name)
		}
	}
	sock := filepath.Join(h.AdhocHome, "run", "ctl.sock")
	dial := func() *rpc.Client {
		t.Helper()
		c, err := rpc.Dial(sock, 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	sub := dial()
	defer sub.Close()
	snaps, err := sub.Subscribe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// Pushes are counted by a reader that keeps the newest for the marker.
	var pushes atomic.Int64
	var latestMu sync.Mutex
	var latest rpc.Snapshot
	pushed := make(chan struct{}, 1)
	go func() {
		for s := range snaps {
			pushes.Add(1)
			latestMu.Lock()
			latest = s
			latestMu.Unlock()
			select {
			case pushed <- struct{}{}:
			default:
			}
		}
	}()

	marker, real, crafted := ids[0], ids[1:6], ids[6:]
	time.Sleep(2 * time.Second)
	idleBefore := cpuOver(t, procs, perfIdleWin)
	t.Logf("idle before the load (%d sessions idle, flow running) over %s: %s", perfN, perfIdleWin, idleBefore)

	for _, id := range real {
		h.SessionLine(id, "/fake subagents 3 20")
	}

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	var sent, failed atomic.Int64
	var errMu sync.Mutex
	var firstErr error
	fail := func(err error) {
		failed.Add(1)
		errMu.Lock()
		if firstErr == nil {
			firstErr = err
		}
		errMu.Unlock()
	}
	// send delivers ev like `adhoc hook` does: its own connection, one
	// hook.ingest call.
	var sendMu sync.Mutex
	var sends []time.Duration
	send := func(ev hook.Event) {
		t0 := time.Now()
		c, err := rpc.Dial(sock, time.Second)
		if err != nil {
			fail(err)
			return
		}
		defer c.Close()
		cctx, ccancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer ccancel()
		if err := c.Call(cctx, rpc.MethodHookIngest, ev, nil); err != nil {
			fail(err)
			return
		}
		sent.Add(1)
		sendMu.Lock()
		sends = append(sends, time.Since(t0))
		sendMu.Unlock()
	}
	// The load: a turn per crafted session, perfBurst events per 100 ms.
	wg.Go(func() {
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		step := 0
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			for range perfBurst {
				i := step % len(crafted)
				ev := turnEvent(crafted[i], repos[6+i], step/len(crafted))
				send(ev)
				step++
			}
		}
	})
	// state.get latency every 100 ms.
	var getMu sync.Mutex
	var gets []time.Duration
	wg.Go(func() {
		c, err := rpc.Dial(sock, 2*time.Second)
		if err != nil {
			fail(err)
			return
		}
		defer c.Close()
		for ctx.Err() == nil {
			var s rpc.Snapshot
			t0 := time.Now()
			if err := c.Call(ctx, rpc.MethodStateGet, nil, &s); err == nil {
				getMu.Lock()
				gets = append(gets, time.Since(t0))
				getMu.Unlock()
			}
			select {
			case <-ctx.Done():
			case <-time.After(100 * time.Millisecond):
			}
		}
	})

	before := map[string]int{}
	for name, pid := range procs {
		before[name] = cpuTicks(t, pid)
	}
	wb0 := writeBytes(procs["daemon"])
	push0 := pushes.Load()
	start := time.Now()
	rssMax := map[string]int{}
	var marks []time.Duration
	missed := 0
	for n := 0; time.Since(start) < perfLoad; n++ {
		tool := "PerfMark" + strconv.Itoa(n)
		send(hook.Event{Event: hook.PreToolUse, TS: time.Now().UnixNano(), SID: marker, ToolName: tool})
		if d, ok := waitPush(&latestMu, &latest, pushed, marker, tool, 5*time.Second); ok {
			marks = append(marks, d)
		} else {
			missed++
		}
		for name, p := range procs {
			if kb, ok := rssKiBOK(p); ok {
				rssMax[name] = max(rssMax[name], kb)
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	win := time.Since(start)
	cancel()
	wg.Wait()

	var parts []string
	for _, name := range []string{"daemon", "sidebar", "tmux"} {
		p := procs[name]
		ticks := cpuTicks(t, p) - before[name]
		parts = append(parts, fmt.Sprintf("%s %.2f%% CPU, RSS max %d MiB", name,
			float64(ticks)/clockTicks/win.Seconds()*100, rssMax[name]/1024))
	}
	t.Logf("under load (%d hook events/s for %s, %d sent, %d failed): %s",
		perfRate, win.Round(time.Second), sent.Load(), failed.Load(), strings.Join(parts, "; "))
	if n := failed.Load(); n > 0 {
		errMu.Lock()
		t.Errorf("%d hook deliveries failed (first: %v)", n, firstErr)
		errMu.Unlock()
	}
	t.Logf("daemon VmHWM %d MiB, disk writes %d KiB (%.1f KiB/s)", hwmKiB(t, procs["daemon"])/1024,
		(writeBytes(procs["daemon"])-wb0)/1024, float64(writeBytes(procs["daemon"])-wb0)/1024/win.Seconds())
	npush := pushes.Load() - push0
	t.Logf("snapshot pushes to one subscriber: %d in %s (%.1f/s)", npush, win.Round(time.Second), float64(npush)/win.Seconds())
	if len(marks) == 0 {
		t.Fatalf("no marker made it into a pushed snapshot (%d missed)", missed)
	}
	t.Logf("hook-to-snapshot latency (marker PreToolUse to the push showing it), %d samples, %d missed: %s",
		len(marks), missed, stats(marks))
	sendMu.Lock()
	t.Logf("hook delivery (dial + hook.ingest, what `adhoc hook` waits for; its budget is 300 ms), %d events: %s",
		len(sends), stats(sends))
	sendP95 := pctl(sends, 0.95)
	sendMu.Unlock()
	getMu.Lock()
	t.Logf("state.get round trip, %d calls: %s", len(gets), stats(gets))
	getP95 := pctl(gets, 0.95)
	getMu.Unlock()

	// Render time per frame of the final snapshot (the sidebar's layout
	// and styling at the default 34x49 pane).
	final := h.State()
	th, ic := theme.ByName(final.Theme), theme.IconSet("unicode")
	var frames []time.Duration
	for i := range perfFrames {
		t0 := time.Now()
		_ = sidebar.Render(final, i%perfN, 34, OuterHeight-1, th, ic, i)
		frames = append(frames, time.Since(t0))
	}
	t.Logf("sidebar render per frame (%d sessions, %d frames): %s", len(final.Sessions), perfFrames, stats(frames))

	// Idle: the turns end, the flow is cancelled, nothing happens.
	for i, id := range crafted {
		send(hook.Event{Event: hook.Stop, TS: time.Now().UnixNano(), SID: id, LastMessage: "perf done " + strconv.Itoa(i)})
	}
	send(hook.Event{Event: hook.Stop, TS: time.Now().UnixNano(), SID: marker, LastMessage: "perf done"})
	h.MustCLI("flow", "cancel", flow)
	h.WaitFor("the flow's workers to stop", 30*time.Second, func() bool { return len(fakeWorkers(flow)) == 0 })
	h.WaitState(func(s rpc.Snapshot) bool {
		for _, v := range s.Sessions {
			if v.State == "working" || v.Subagents > 0 {
				return false
			}
		}
		return true
	}, 60*time.Second)
	time.Sleep(3 * time.Second)
	idle0 := map[string]int{}
	for name, p := range procs {
		idle0[name] = cpuTicks(t, p)
	}
	time.Sleep(perfIdleWin)
	idlePct := map[string]float64{}
	parts = parts[:0]
	for _, name := range []string{"daemon", "sidebar", "tmux"} {
		idlePct[name] = float64(cpuTicks(t, procs[name])-idle0[name]) / clockTicks / perfIdleWin.Seconds() * 100
		parts = append(parts, fmt.Sprintf("%s %.2f%% CPU, %d MiB RSS", name, idlePct[name], rssKiB(t, procs[name])/1024))
	}
	t.Logf("idle after the load (%d sessions idle, no flow) over %s: %s", perfN, perfIdleWin, strings.Join(parts, "; "))
	var rss, pss int
	for _, name := range []string{"daemon", "sidebar"} {
		r, p := rssKiB(t, procs[name]), pssKiB(procs[name])
		rss, pss = rss+r, pss+p
		t.Logf("%s memory: RSS %d MiB, PSS %d MiB (pages of the shared adhoc binary split between the two)", name, r/1024, p/1024)
	}
	t.Logf("adhoc itself (daemon + sidebar): RSS %d MiB, PSS %d MiB", rss/1024, pss/1024)

	// The targets (spec §2, plan Review Focus 2).
	if p := pctl(marks, 0.95); p > perfMaxP95 {
		t.Errorf("hook-to-snapshot p95 %s > %s", p, perfMaxP95)
	}
	if sendP95 > perfMaxP95 {
		t.Errorf("hook delivery p95 %s > %s", sendP95, perfMaxP95)
	}
	if getP95 > perfMaxP95 {
		t.Errorf("state.get p95 %s > %s", getP95, perfMaxP95)
	}
	if kb := rssMax["daemon"]; kb > perfMaxRSS {
		t.Errorf("daemon RSS max %d MiB > %d MiB", kb/1024, perfMaxRSS>>10)
	}
	if p := pctl(frames, 0.95); p > perfMaxFrame {
		t.Errorf("render p95 %s > %s", p, perfMaxFrame)
	}
	if idlePct["daemon"] > perfMaxIdle {
		t.Errorf("daemon idle CPU %.2f%% > %.1f%%", idlePct["daemon"], perfMaxIdle)
	}
	if rate := float64(npush) / win.Seconds(); rate > 21 {
		t.Errorf("%.1f snapshot pushes/s > 20", rate)
	}
}

// turnEvent is event n of a fake turn in session id (cwd repo): a prompt,
// a Bash call, an Edit call (git refresh), a subagent and the stop.
func turnEvent(id, repo string, n int) hook.Event {
	ev := hook.Event{TS: time.Now().UnixNano(), SID: id, Cwd: repo}
	agent := fmt.Sprintf("agent-%d", n/8)
	switch n % 8 {
	case 0:
		ev.Event, ev.PromptHead = hook.UserPromptSubmit, "perf turn "+strconv.Itoa(n/8)
	case 1:
		ev.Event, ev.ToolName = hook.PreToolUse, "Bash"
	case 2:
		ev.Event, ev.ToolName = hook.PostToolUse, "Bash"
	case 3:
		ev.Event, ev.ToolName, ev.FilePath = hook.PreToolUse, "Edit", filepath.Join(repo, "main.go")
	case 4:
		ev.Event, ev.ToolName, ev.FilePath = hook.PostToolUse, "Edit", filepath.Join(repo, "main.go")
	case 5:
		ev.Event, ev.AgentID, ev.AgentType = hook.SubagentStart, agent, "perf:worker"
	case 6:
		ev.Event, ev.AgentID, ev.AgentType, ev.LastMessage = hook.SubagentStop, agent, "perf:worker", "worker done"
	default:
		ev.Event, ev.LastMessage = hook.Stop, "perf turn done"
	}
	return ev
}

// waitPush waits for a pushed snapshot in which session id shows tool,
// returning the time since the call.
func waitPush(mu *sync.Mutex, latest *rpc.Snapshot, pushed <-chan struct{}, id, tool string, d time.Duration) (time.Duration, bool) {
	t0 := time.Now()
	timeout := time.After(d)
	for {
		mu.Lock()
		v, ok := Session(*latest, id)
		mu.Unlock()
		if ok && v.Tool == tool {
			return time.Since(t0), true
		}
		select {
		case <-pushed:
		case <-timeout:
			return 0, false
		}
	}
}

// pctl is the p quantile of ds (0 for none).
func pctl(ds []time.Duration, p float64) time.Duration {
	if len(ds) == 0 {
		return 0
	}
	s := slices.Clone(ds)
	slices.Sort(s)
	return s[min(int(p*float64(len(s))), len(s)-1)]
}

// writeBytes is write_bytes of /proc/pid/io (bytes the process caused to
// be written to storage), 0 when unreadable.
func writeBytes(pid int) int {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/io")
	if err != nil {
		return 0
	}
	for _, l := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(l, "write_bytes:"); ok {
			n, _ := strconv.Atoi(strings.TrimSpace(v))
			return n
		}
	}
	return 0
}

// pssKiB is the proportional set size of pid (/proc/pid/smaps_rollup):
// shared pages are divided among the processes mapping them, so daemon
// and sidebar (one binary) can be added up. 0 when unreadable.
func pssKiB(pid int) int {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/smaps_rollup")
	if err != nil {
		return 0
	}
	for _, l := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(l, "Pss:"); ok {
			n, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimSpace(v), " kB"))
			return n
		}
	}
	return 0
}
