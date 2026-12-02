package flow

// Scale and leak tests: 20 fake tasks at max-par 8. They assert what is
// deterministic (the concurrency cap, every task done, no processes,
// goroutines or stray worktrees left) and log the engine's overhead
// (go test -v -run TestEngineScale ./internal/flow): the time from a
// worker's exit to the next worker's start, the wall time over the ideal,
// and the test process's peak RSS and heap while the flow runs.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const (
	scaleTasks  = 20
	scaleMaxPar = 8
	scaleWorkMS = 250
)

// TestEngineScaleRead runs 20 independent read tasks at max-par 8, with
// the in-process global cap (a test engine) and with the flock'ed slot
// files `adhoc flow run` uses, both at the cap 8 and below it (6, the
// default on a 12-CPU machine), where waiters poll for a slot.
func TestEngineScaleRead(t *testing.T) {
	for _, tc := range []struct {
		name   string
		global int
		files  bool
	}{
		{"chan-slots", 64, false},
		{"file-slots-8", 8, true},
		{"file-slots-6", 6, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.engine.GlobalSlots = tc.global
			if tc.files {
				h.engine.SlotDir = filepath.Join(t.TempDir(), "slots")
			}
			par := min(scaleMaxPar, tc.global)
			var tasks []Task
			for i := range scaleTasks {
				tasks = append(tasks, ptask(fmt.Sprintf("r%02d", i), "explorer", KindRead,
					fmt.Sprintf("look\nFAKE work sleep %d", scaleWorkMS), nil))
			}
			h.fake.setPlan(t, 0, Plan{Tasks: tasks})
			h.newFlow("scr", Options{MaxWorkers: scaleMaxPar})

			m := measure(t, func() {
				if err, _ := h.run(context.Background(), "scr"); err != nil {
					t.Fatal(err)
				}
			})
			h.wantFlowState("scr", FlowDone)
			calls := h.fake.calls(t)
			work := stageCalls(calls, StageWork, "")
			if len(work) != scaleTasks {
				t.Fatalf("%d work calls, want %d", len(work), scaleTasks)
			}
			if got := maxOverlap(work); got != par {
				t.Errorf("max concurrent workers = %d, want %d", got, par)
			}
			ho := handoffs(work, par)
			waves := (scaleTasks + par - 1) / par
			ideal := time.Duration(waves*scaleWorkMS) * time.Millisecond
			span := time.Duration(work[len(work)-1].End - work[0].Start)
			t.Logf("read x%d @%d (global %d): wall %s (work span %s, ideal %s, overhead %s)",
				scaleTasks, scaleMaxPar, tc.global, m.wall.Round(time.Millisecond), span.Round(time.Millisecond), ideal,
				(span - ideal).Round(time.Millisecond))
			t.Logf("handoff (worker exit -> next worker start, incl. fake process start): %s", ho)
			t.Logf("first wave start spread: %s", time.Duration(work[par-1].Start-work[0].Start).Round(time.Millisecond))
			t.Logf("%s", m)
			if ho.max > 5*time.Second {
				t.Errorf("a freed slot took %s to be reused", ho.max)
			}
			m.check(t)
			wantNoFlowProcs(t, "scr")
		})
	}
}

// TestEngineScaleWrite runs 20 independent write tasks at max-par 8:
// 20 worktrees, 20 merges onto the flow branch, 20 reviews.
func TestEngineScaleWrite(t *testing.T) {
	if testing.Short() {
		t.Skip("short")
	}
	h := newHarness(t)
	var tasks []Task
	for i := range scaleTasks {
		id := fmt.Sprintf("w%02d", i)
		tasks = append(tasks, ptask(id, "implementer", KindWrite,
			fmt.Sprintf("FAKE work sleep %d\nFAKE work write %s.txt %s", scaleWorkMS, id, id), nil, id+".txt"))
	}
	h.fake.setPlan(t, 0, Plan{Tasks: tasks})
	h.newFlow("scw", Options{MaxWorkers: scaleMaxPar})

	m := measure(t, func() {
		if err, _ := h.run(context.Background(), "scw"); err != nil {
			t.Fatal(err)
		}
	})
	f := h.wantFlowState("scw", FlowDone)
	calls := h.fake.calls(t)
	work := stageCalls(calls, StageWork, "")
	verify := stageCalls(calls, StageVerify, "")
	if len(work) != scaleTasks || len(verify) != scaleTasks {
		t.Fatalf("%d work and %d verify calls, want %d each", len(work), len(verify), scaleTasks)
	}
	if got := maxOverlap(work); got != scaleMaxPar {
		t.Errorf("max concurrent workers = %d, want max-par %d", got, scaleMaxPar)
	}
	if got := maxOverlap(verify); got > scaleMaxPar {
		t.Errorf("max concurrent reviewers = %d, over max-par %d", got, scaleMaxPar)
	}
	merges := strings.Fields(git(t, f.Worktree, "rev-list", "--merges", f.Branch))
	if len(merges) != scaleTasks {
		t.Errorf("%d merges on %s, want %d", len(merges), f.Branch, scaleTasks)
	}
	for i := range scaleTasks {
		if _, err := os.Stat(filepath.Join(f.Worktree, fmt.Sprintf("w%02d.txt", i))); err != nil {
			t.Errorf("flow branch misses w%02d.txt", i)
		}
	}
	lastWork, firstVerify := work[len(work)-1].End, verify[0].Start
	t.Logf("write x%d @%d: wall %s; work span %s; integrate (last worker exit -> first reviewer start) %s; verify span %s",
		scaleTasks, scaleMaxPar, m.wall.Round(time.Millisecond),
		time.Duration(lastWork-work[0].Start).Round(time.Millisecond),
		time.Duration(firstVerify-lastWork).Round(time.Millisecond),
		time.Duration(verify[len(verify)-1].End-firstVerify).Round(time.Millisecond))
	t.Logf("work handoff: %s", handoffs(work, scaleMaxPar))
	t.Logf("%s", m)
	m.check(t)
	wantNoFlowProcs(t, "scw")
	// The done flow removed its merged task worktrees: the flow worktree
	// is left.
	wantWorktrees(t, h, "scw", 1)
}

// TestEngineScaleCancel cancels a flow of 20 write tasks while 8 workers
// (each with a child process) hang: no flow process survives, the
// runner's goroutines end, and the only worktrees are the journaled ones
// (kept for a resume) with no git lock left behind.
func TestEngineScaleCancel(t *testing.T) {
	h := newHarness(t)
	var tasks []Task
	for i := range scaleTasks {
		id := fmt.Sprintf("c%02d", i)
		tasks = append(tasks, ptask(id, "implementer", KindWrite, "FAKE work spawn-sleep", nil, id+".txt"))
	}
	h.fake.setPlan(t, 0, Plan{Tasks: tasks})
	h.newFlow("scc", Options{MaxWorkers: scaleMaxPar})

	m := measure(t, func() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		errc := make(chan error, 1)
		go func() {
			err, _ := h.run(ctx, "scc")
			errc <- err
		}()
		deadline := time.Now().Add(30 * time.Second)
		for countPidFiles(h.fake.dir) < scaleMaxPar {
			if time.Now().After(deadline) {
				cancel()
				<-errc
				t.Fatalf("only %d workers started", countPidFiles(h.fake.dir))
			}
			time.Sleep(20 * time.Millisecond)
		}
		time.Sleep(100 * time.Millisecond) // no ninth worker may start
		if n := countPidFiles(h.fake.dir); n != scaleMaxPar {
			t.Errorf("%d workers running, want max-par %d", n, scaleMaxPar)
		}
		if n := len(flowProcs("scc")); n != 2*scaleMaxPar {
			t.Errorf("%d flow processes before the cancel, want %d (worker + child each)", n, 2*scaleMaxPar)
		}
		start := time.Now()
		cancel()
		if err := <-errc; !errors.Is(err, context.Canceled) {
			t.Fatalf("Run = %v, want context.Canceled", err)
		}
		t.Logf("cancel: Run returned %s after the cancel", time.Since(start).Round(time.Millisecond))
	})
	t.Logf("%s", m)
	m.check(t)
	wantNoFlowProcs(t, "scc")
	running := 0
	for _, tk := range h.tasks("scc") {
		switch tk.State {
		case TaskRunning:
			running++
			if tk.SessionUUID == "" || tk.Worktree == "" {
				t.Errorf("running task %s lost its session or worktree: %+v", tk.ID, tk)
			}
		case TaskPending:
			// Still queued: nothing claude could resume, no worktree.
			if tk.SessionUUID != "" || tk.Worktree != "" || tk.Attempt != 0 {
				t.Errorf("queued task %s = %+v", tk.ID, tk)
			}
		default:
			t.Errorf("task %s is %s after the cancel", tk.ID, tk.State)
		}
	}
	if running != scaleMaxPar {
		t.Errorf("%d tasks left running for a resume, want %d", running, scaleMaxPar)
	}
	wantWorktrees(t, h, "scc", scaleMaxPar+1)

	// A second run resumes exactly the 8 started sessions and starts the
	// other 12 fresh, none of them hanging this time.
	os.Remove(filepath.Join(h.fake.dir, "calls.jsonl"))
	if err := os.WriteFile(filepath.Join(h.fake.dir, "no-hang"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err, _ := h.run(context.Background(), "scc"); err != nil {
		t.Fatal(err)
	}
	h.wantFlowState("scc", FlowDone)
	resumed, fresh := 0, 0
	for _, c := range stageCalls(h.fake.calls(t), StageWork, "") {
		if c.Resume {
			resumed++
		} else {
			fresh++
		}
	}
	if resumed != scaleMaxPar || fresh != scaleTasks-scaleMaxPar {
		t.Errorf("second run: %d resumed, %d fresh workers; want %d and %d", resumed, fresh, scaleMaxPar, scaleTasks-scaleMaxPar)
	}
	wantNoFlowProcs(t, "scc")
	wantWorktrees(t, h, "scc", 1)
}

// metrics is what measure saw while fn ran.
type metrics struct {
	wall                  time.Duration
	rssBefore, rssPeak    int64 // kB
	heapBefore, heapAfter uint64
	heapPeak              uint64
	gBefore, gAfter       int
	sampleErr             error
}

func (m metrics) String() string {
	return fmt.Sprintf("engine process: RSS %d kB -> peak %d kB (+%d kB); Go heap in use %s -> peak %s -> %s after GC; goroutines %d -> %d",
		m.rssBefore, m.rssPeak, m.rssPeak-m.rssBefore, mib(m.heapBefore), mib(m.heapPeak), mib(m.heapAfter), m.gBefore, m.gAfter)
}

// check fails on goroutines the run left behind.
func (m metrics) check(t *testing.T) {
	t.Helper()
	if m.sampleErr != nil {
		t.Logf("rss sampling: %v", m.sampleErr)
	}
	if m.gAfter > m.gBefore+2 {
		buf := make([]byte, 1<<20)
		t.Errorf("goroutines %d -> %d after the run:\n%s", m.gBefore, m.gAfter, buf[:runtime.Stack(buf, true)])
	}
}

func mib(b uint64) string { return fmt.Sprintf("%.1f MiB", float64(b)/(1<<20)) }

// measure runs fn while sampling the process's RSS and heap every 10 ms.
func measure(t *testing.T, fn func()) metrics {
	t.Helper()
	var m metrics
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	m.heapBefore = ms.HeapInuse
	m.rssBefore, m.sampleErr = rssKB()
	m.rssPeak = m.rssBefore
	m.gBefore = runtime.NumGoroutine()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
			}
			if kb, err := rssKB(); err == nil {
				m.rssPeak = max(m.rssPeak, kb)
			}
			var s runtime.MemStats
			runtime.ReadMemStats(&s)
			m.heapPeak = max(m.heapPeak, s.HeapInuse)
		}
	})
	start := time.Now()
	fn()
	m.wall = time.Since(start)
	close(stop)
	wg.Wait()
	// Goroutines of finished workers (pipe copiers, cmd.Wait) end shortly
	// after Run returns.
	deadline := time.Now().Add(3 * time.Second)
	for {
		m.gAfter = runtime.NumGoroutine()
		if m.gAfter <= m.gBefore || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	runtime.GC()
	runtime.ReadMemStats(&ms)
	m.heapAfter = ms.HeapInuse
	return m
}

// rssKB is the process's resident set size (VmRSS) in kB.
func rssKB() (int64, error) {
	f, err := os.Open("/proc/self/status")
	if err != nil {
		return 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "VmRSS:"); ok {
			return strconv.ParseInt(strings.TrimSuffix(strings.TrimSpace(v), " kB"), 10, 64)
		}
	}
	return 0, errors.New("no VmRSS")
}

// latency summarises slot handoff times.
type latency struct {
	n                  int
	min, p50, p90, max time.Duration
}

func (l latency) String() string {
	return fmt.Sprintf("n=%d min %s p50 %s p90 %s max %s", l.n, l.min, l.p50, l.p90, l.max)
}

// handoffs pairs the k-th worker exit with the (par+k)-th worker start:
// the time a freed slot stayed idle, including the next fake claude's
// process start (sh + the test binary).
func handoffs(cs []call, par int) latency {
	var starts, ends []int64
	for _, c := range cs {
		starts = append(starts, c.Start)
		ends = append(ends, c.End)
	}
	slices.Sort(starts)
	slices.Sort(ends)
	var ds []time.Duration
	for k := 0; par+k < len(starts); k++ {
		ds = append(ds, time.Duration(starts[par+k]-ends[k]))
	}
	if len(ds) == 0 {
		return latency{}
	}
	sort.Slice(ds, func(i, j int) bool { return ds[i] < ds[j] })
	r := func(d time.Duration) time.Duration { return d.Round(100 * time.Microsecond) }
	return latency{n: len(ds), min: r(ds[0]), p50: r(ds[len(ds)/2]), p90: r(ds[len(ds)*9/10]), max: r(ds[len(ds)-1])}
}

func countPidFiles(dir string) int {
	m, _ := filepath.Glob(filepath.Join(dir, "pid-*.pid"))
	return len(m)
}

// flowProcs lists the live (non-zombie) processes with $ADHOC_FLOW=id.
func flowProcs(id string) []int {
	entries, _ := os.ReadDir("/proc")
	var out []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || !hasFlowEnv(pid, id) {
			continue
		}
		if b, err := os.ReadFile("/proc/" + e.Name() + "/stat"); err == nil {
			s := string(b)
			if f := strings.Fields(s[strings.LastIndexByte(s, ')')+1:]); len(f) > 0 && f[0] == "Z" {
				continue
			}
		}
		out = append(out, pid)
	}
	return out
}

// wantNoFlowProcs fails when a process of flow id is still alive 2 s
// after the run.
func wantNoFlowProcs(t *testing.T, id string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		left := flowProcs(id)
		if len(left) == 0 {
			return
		}
		if time.Now().After(deadline) {
			for _, pid := range left {
				cmd, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
				t.Errorf("flow %s process %d survived: %q", id, pid, strings.ReplaceAll(string(cmd), "\x00", " "))
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// wantWorktrees checks that the repository's worktrees are the base
// checkout plus exactly the journaled ones (want in all, the flow
// worktree included), none locked or prunable, and no index.lock.
func wantWorktrees(t *testing.T, h *harness, id string, want int) {
	t.Helper()
	f := h.flow(id)
	journaled := map[string]bool{h.repo: true}
	if f.Worktree != "" {
		journaled[f.Worktree] = true
	}
	for _, tk := range h.tasks(id) {
		if tk.Worktree != "" {
			journaled[tk.Worktree] = true
		}
	}
	// A done flow removes its task worktrees (their paths stay in the
	// journal).
	out := git(t, h.repo, "worktree", "list", "--porcelain")
	var paths []string
	for _, l := range strings.Split(out, "\n") {
		if p, ok := strings.CutPrefix(l, "worktree "); ok {
			paths = append(paths, p)
			if !journaled[p] {
				t.Errorf("worktree %s is not in the journal", p)
			}
		}
		if strings.HasPrefix(l, "locked") || strings.HasPrefix(l, "prunable") {
			t.Errorf("worktree state %q", l)
		}
	}
	if len(paths) != want+1 {
		t.Errorf("%d worktrees, want %d (+ the base checkout):\n%s", len(paths), want, out)
	}
	locks, _ := filepath.Glob(filepath.Join(h.repo, ".git", "worktrees", "*", "index.lock"))
	if l, err := os.Stat(filepath.Join(h.repo, ".git", "index.lock")); err == nil {
		locks = append(locks, l.Name())
	}
	if len(locks) > 0 {
		t.Errorf("git locks left: %v", locks)
	}
}
