//go:build e2e

package e2e

// TestPerfFlows is an opt-in measurement (ADHOC_PERF=1, about 40 s, so
// `make e2e` skips it), logged with go test -v: two flows of 12 fake
// tasks each (8 read, 4 write, max workers 8) run in the daemon's hidden
// flow windows while the Flows tab is shown. It logs
//
//   - the CPU and RSS of the daemon, the sidebar, the inner tmux server
//     and both `adhoc flow run` runners over a window with both flows
//     working, next to the daemon's idle baseline;
//   - how many workers ran at once (the per-flow max workers and the global
//     cap across runners, NumCPU/2 by default);
//
// and checks that `adhoc flow cancel` of one flow mid-run leaves no
// process of that flow behind and no worktree the journal does not know
// (queued tasks get none), and that the other flow still finishes with
// nothing of it left running.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	perfFlowWrites = 4
	perfFlowWorkMS = 3000 // + 250 ms per task index, so the flows interleave
)

// perfFlowTasks is the number of tasks of flow a and flow b: b has more,
// so it is still mid-run (tasks running and queued) when it is cancelled.
var perfFlowTasks = [2]int{12, 20}

func TestPerfFlows(t *testing.T) {
	if os.Getenv("ADHOC_PERF") == "" {
		t.Skip("set ADHOC_PERF=1 to run the flow resource measurements")
	}
	h := New(t)
	gitIdentity(h)
	h.MustCLI("focus", "flows")
	daemon, sidebar, tmuxPID := h.daemonPID(), h.sidebarPID(), h.tmuxPID()
	if daemon == 0 || sidebar == 0 || tmuxPID == 0 {
		t.Fatalf("pids: daemon %d sidebar %d tmux %d", daemon, sidebar, tmuxPID)
	}

	time.Sleep(2 * time.Second)
	idle := cpuOver(t, map[string]int{"daemon": daemon, "sidebar": sidebar, "tmux": tmuxPID}, 5*time.Second)
	t.Logf("idle, no flows, over 5s: %s", idle)

	repos := map[string]string{}
	ids := make([]string, 2)
	for i, name := range []string{"fa", "fb"} {
		repo := newGitRepo(h, name)
		var tasks []planTask
		for k := range perfFlowTasks[i] {
			id := fmt.Sprintf("t%02d", k)
			ms := perfFlowWorkMS + 250*k
			tk := planTask{ID: id, Title: "Task " + id, Role: "explorer", Kind: "read", Deps: []string{}, Files: []string{},
				Brief: fmt.Sprintf("Look.\nFAKE work sleep %d", ms), Acceptance: "done"}
			if k < perfFlowWrites {
				tk.Role, tk.Kind, tk.Files = "implementer", "write", []string{id + ".txt"}
				tk.Brief = fmt.Sprintf("Write %s.txt.\nFAKE work sleep %d\nFAKE work write %s.txt %s", id, ms, id, id)
			}
			tasks = append(tasks, tk)
		}
		data := string(mustJSON(t, testPlan{Tasks: tasks, Notes: "perf"}))
		planFile := filepath.Join(h.Root, "plan-"+name+".json")
		h.writeFile(planFile, data)
		out := h.MustCLI("flow", "new", "perf flow "+name+"\nFAKE plan file "+planFile, "--cwd", repo, "--max-workers", "8")
		if _, err := fmt.Sscanf(out, "flow %s created", &ids[i]); err != nil {
			t.Fatalf("flow new: %q", out)
		}
		repos[ids[i]] = repo
	}
	a, b := ids[0], ids[1]

	// Sample CPU ticks and worker counts every 250 ms from here until flow
	// b is mid-run (some of its tasks done, some queued), the window in
	// which both flows run.
	h.WaitFor("both runners", 20*time.Second, func() bool { return runnerPID(a) != 0 && runnerPID(b) != 0 })
	procs := map[string]int{"daemon": daemon, "sidebar": sidebar, "tmux": tmuxPID,
		"runner-a": runnerPID(a), "runner-b": runnerPID(b)}
	type span struct{ first, last, t0, t1 int64 }
	spans := map[string]*span{}
	sample := func() {
		now := time.Now().UnixNano()
		for name, pid := range procs {
			ticks, ok := cpuTicksOK(pid)
			if !ok {
				continue // exited
			}
			if sp := spans[name]; sp == nil {
				spans[name] = &span{first: int64(ticks), last: int64(ticks), t0: now, t1: now}
			} else {
				sp.last, sp.t1 = int64(ticks), now
			}
		}
	}
	sample()
	start := time.Now()
	peak, peakA, peakB, both, samples := 0, 0, 0, 0, 0
	for {
		time.Sleep(250 * time.Millisecond)
		sample()
		na, nb := len(fakeWorkers(a)), len(fakeWorkers(b))
		peak, peakA, peakB = max(peak, na+nb), max(peakA, na), max(peakB, nb)
		samples++
		if na > 0 && nb > 0 {
			both++
		}
		fb, err := h.showFlowWT(b)
		if err != nil {
			t.Fatal(err)
		}
		done, pending := 0, 0
		for _, tk := range fb.Tasks {
			switch tk.State {
			case "done":
				done++
			case "pending":
				pending++
			}
		}
		if done >= 2 && pending > 0 {
			break
		}
		if time.Since(start) > 90*time.Second {
			t.Fatalf("flow b never got under way: %+v", fb)
		}
	}
	window := time.Since(start)
	var parts []string
	for _, name := range []string{"daemon", "sidebar", "tmux", "runner-a", "runner-b"} {
		sp := spans[name]
		if sp == nil || sp.t1 == sp.t0 {
			continue
		}
		secs := float64(sp.t1-sp.t0) / 1e9
		parts = append(parts, fmt.Sprintf("%s %.2f%% CPU (%.0fs)", name, float64(sp.last-sp.first)/clockTicks/secs*100, secs))
	}
	t.Logf("flows running, over %s (workers of both flows at once in %d of %d samples): %s",
		window.Round(time.Second), both, samples, strings.Join(parts, "; "))
	var rss []string
	for _, name := range []string{"daemon", "sidebar", "tmux", "runner-a", "runner-b"} {
		if kb, ok := rssKiBOK(procs[name]); ok {
			rss = append(rss, fmt.Sprintf("%s %d MiB", name, kb/1024))
		}
	}
	t.Logf("RSS at the end of the window: %s", strings.Join(rss, "; "))
	t.Logf("peak concurrent fake workers: %d (flow a %d, flow b %d; max workers 8 each, global cap NumCPU/2 = %d)",
		peak, peakA, peakB, max(1, runtime.NumCPU()/2))
	if both == 0 {
		t.Errorf("the flows never had workers at the same time (a peak %d, b peak %d)", peakA, peakB)
	}
	if peak > max(1, runtime.NumCPU()/2) {
		t.Errorf("%d workers at once, over the global cap", peak)
	}

	// Cancel flow b mid-run.
	t0 := time.Now()
	out := h.MustCLI("flow", "cancel", b)
	t.Logf("adhoc flow cancel %s: %s (%s)", b, strings.TrimSpace(out), time.Since(t0).Round(time.Millisecond))
	h.WaitFor("no process of the cancelled flow", 5*time.Second, func() bool { return len(flowProcs(b)) == 0 })
	t.Logf("cancelled flow: no processes left %s after the cancel started", time.Since(t0).Round(time.Millisecond))
	fb, err := h.showFlowWT(b)
	if err != nil {
		t.Fatal(err)
	}
	if fb.State != "cancelled" {
		t.Errorf("flow %s state %s after cancel", b, fb.State)
	}
	var queued, running int
	for _, tk := range fb.Tasks {
		switch tk.State {
		case "pending":
			queued++
			if tk.SessionUUID != "" || tk.Worktree != "" {
				t.Errorf("queued task %s has session %q worktree %q", tk.ID, tk.SessionUUID, tk.Worktree)
			}
		case "running":
			running++
		}
	}
	t.Logf("cancelled flow tasks: %d running (resumable), %d queued, %d other", running, queued, len(fb.Tasks)-running-queued)
	checkWorktrees(h, repos[b], fb)

	// Flow a finishes and leaves nothing running.
	fa := h.waitFlow(a, 90*time.Second, "flow a done", func(f flowShow) bool { return f.State == "done" })
	if fa.Done != perfFlowTasks[0] {
		t.Errorf("flow a %d/%d done", fa.Done, fa.Total)
	}
	h.WaitFor("no process of the finished flow", 10*time.Second, func() bool { return len(flowProcs(a)) == 0 })
	faw, err := h.showFlowWT(a)
	if err != nil {
		t.Fatal(err)
	}
	checkWorktrees(h, repos[a], faw)
	if n := len(fakeAll()); n != 0 {
		t.Errorf("%d fakeclaude processes left after both flows", n)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// cpuOver measures each process's CPU share and RSS over d.
func cpuOver(t *testing.T, procs map[string]int, d time.Duration) string {
	t.Helper()
	before := map[string]int{}
	for name, pid := range procs {
		before[name] = cpuTicks(t, pid)
	}
	time.Sleep(d)
	var parts []string
	for _, name := range []string{"daemon", "sidebar", "tmux", "runner-a", "runner-b"} {
		pid, ok := procs[name]
		if !ok {
			continue
		}
		ticks := cpuTicks(t, pid) - before[name]
		parts = append(parts, fmt.Sprintf("%s %.2f%% CPU, %d MiB RSS", name,
			float64(ticks)/clockTicks/d.Seconds()*100, rssKiB(t, pid)/1024))
	}
	return strings.Join(parts, "; ")
}

// cpuTicksOK is utime+stime of pid, false once it has exited.
func cpuTicksOK(pid int) (int, bool) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, false
	}
	f := strings.Fields(string(data[strings.LastIndexByte(string(data), ')')+1:]))
	u, _ := strconv.Atoi(f[11])
	st, _ := strconv.Atoi(f[12])
	return u + st, true
}

// rssKiBOK is VmRSS of pid in KiB, false once it has exited.
func rssKiBOK(pid int) (int, bool) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	if err != nil {
		return 0, false
	}
	for _, l := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(l, "VmRSS:"); ok {
			n, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimSpace(v), " kB"))
			return n, true
		}
	}
	return 0, false
}

// flowEnv reports whether pid runs with $ADHOC_FLOW=id.
func flowEnv(pid int, id string) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
	return err == nil && bytes.Contains(append([]byte{0}, b...), []byte("\x00ADHOC_FLOW="+id+"\x00"))
}

// procsWhere lists live, non-zombie pids for which keep holds.
func procsWhere(keep func(pid int, argv []string) bool) []int {
	ents, _ := os.ReadDir("/proc")
	var out []int
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		cmdline, err := os.ReadFile("/proc/" + e.Name() + "/cmdline")
		if err != nil || len(cmdline) == 0 {
			continue // gone, or a zombie
		}
		if keep(pid, strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00")) {
			out = append(out, pid)
		}
	}
	return out
}

// flowProcs: every live process of flow id's workers (any binary).
func flowProcs(id string) []int {
	return procsWhere(func(pid int, _ []string) bool { return flowEnv(pid, id) })
}

// fakeWorkers: flow id's fakeclaude processes.
func fakeWorkers(id string) []int {
	return procsWhere(func(pid int, argv []string) bool { return argv[0] == fakeBin && flowEnv(pid, id) })
}

// fakeAll: every fakeclaude process of this test's build.
func fakeAll() []int {
	return procsWhere(func(_ int, argv []string) bool { return argv[0] == fakeBin })
}

// runnerPID is the pid of `adhoc flow run id`, or 0.
func runnerPID(id string) int {
	pids := procsWhere(func(_ int, argv []string) bool {
		return len(argv) == 4 && argv[0] == adhocBin && argv[1] == "flow" && argv[2] == "run" && argv[3] == id
	})
	if len(pids) == 0 {
		return 0
	}
	return pids[0]
}

// flowShowWT is flowShow plus the worktrees.
type flowShowWT struct {
	State    string `json:"state"`
	Worktree string `json:"worktree"`
	Tasks    []struct {
		ID          string `json:"id"`
		State       string `json:"state"`
		SessionUUID string `json:"sessionUuid"`
		Worktree    string `json:"worktree"`
	} `json:"tasks"`
}

func (h *Harness) showFlowWT(id string) (flowShowWT, error) {
	out, err := h.CLI("flow", "show", id, "--json")
	if err != nil {
		return flowShowWT{}, err
	}
	var f flowShowWT
	if err := json.Unmarshal([]byte(out), &f); err != nil {
		return flowShowWT{}, fmt.Errorf("flow show --json: %v: %q", err, out)
	}
	return f, nil
}

// checkWorktrees: the repository's worktrees are the base checkout and
// the ones the journal records, none locked or prunable.
func checkWorktrees(h *Harness, repo string, f flowShowWT) {
	h.t.Helper()
	known := map[string]bool{repo: true}
	if f.Worktree != "" {
		known[f.Worktree] = true
	}
	for _, tk := range f.Tasks {
		if tk.Worktree != "" {
			known[tk.Worktree] = true
		}
	}
	n := 0
	for _, l := range strings.Split(gitH(h, repo, "worktree", "list", "--porcelain"), "\n") {
		if p, ok := strings.CutPrefix(l, "worktree "); ok {
			n++
			if !known[p] {
				h.t.Errorf("worktree %s is not in the journal", p)
			}
		}
		if strings.HasPrefix(l, "locked") || strings.HasPrefix(l, "prunable") {
			h.t.Errorf("%s: worktree state %q", repo, l)
		}
	}
	h.t.Logf("%s: %d worktrees (base + %d journaled)", filepath.Base(repo), n, n-1)
}
