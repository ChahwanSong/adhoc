package daemon

// Tests of the record of the claudes adhoc stopped (rememberDying,
// kvDying) and of the startup restore's wait for them (awaitQuitExits).

import (
	"context"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/store"
	"github.com/ChahwanSong/adhoc/internal/tmux"
)

// startProc starts a long-lived process of the test (in its own process
// group, killed whole at cleanup) and waits until /proc shows it.
func startProc(t *testing.T, name string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); _ = cmd.Wait() })
	waitFor(t, 5*time.Second, "process started", func() bool {
		return pidStart(cmd.Process.Pid) != "" && claude.ProcExe(cmd.Process.Pid) != ""
	})
	return cmd
}

// childOf waits for a child of pid and returns it.
func childOf(t *testing.T, pid int) int {
	t.Helper()
	child := 0
	waitFor(t, 5*time.Second, "child process", func() bool {
		ents, _ := os.ReadDir("/proc")
		for _, e := range ents {
			if n, err := strconv.Atoi(e.Name()); err == nil && parentPID(n) == pid {
				child = n
				return true
			}
		}
		return false
	})
	return child
}

// signals records the signals a Daemon sends (Daemon.signal).
type sentSignals struct {
	mu   sync.Mutex
	pids []int
}

func (s *sentSignals) get() []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int(nil), s.pids...)
}

// bareDaemon is a ready Daemon with just what rememberDying, loadDying and
// awaitQuitExits touch; signals are recorded, never sent, and every wait
// times out at once.
func bareDaemon(sent *sentSignals) *Daemon {
	return &Daemon{
		log:       log.New(io.Discard, "", 0),
		ready:     true,
		procAlive: procRunning,
		after: func(time.Duration) <-chan time.Time {
			c := make(chan time.Time, 1)
			c <- time.Now()
			return c
		},
		signal: func(pid int, sig syscall.Signal) error {
			sent.mu.Lock()
			sent.pids = append(sent.pids, pid)
			sent.mu.Unlock()
			return nil
		},
	}
}

func refPIDs(refs []procRef) []int {
	var out []int
	for _, r := range refs {
		out = append(out, r.pid)
	}
	slices.Sort(out)
	return out
}

// TestRememberDyingVerifiesIdentity (v0.10.5 re-review): rememberDying
// records the pane's process and the pid the SessionStart hook gave only
// when it can tell they are the session's claude: the hook's pid must be
// the pane's process or a descendant of it (and started when this daemon
// learned it), else it may be any process that reused a stale pid, which
// the startup restore and `adhoc quit` would SIGTERM.
func TestRememberDyingVerifiesIdentity(t *testing.T) {
	// The pane's process: a shell whose child is claude (it does not
	// exec it), as with a claude_binary wrapper.
	pane := startProc(t, "sh", "-c", "sleep 60; true")
	child := childOf(t, pane.Process.Pid)
	bystander := startProc(t, "sleep", "60") // not of the session

	var sent sentSignals
	d := bareDaemon(&sent)
	// The test process stands in for the tmux server (the parent of
	// every pane process).
	d.panes = []tmux.Pane{{ID: "%1", PID: pane.Process.Pid}}
	s := &session{rec: &store.Session{ID: "s1", ClaudeSessionID: "conv-u", PaneID: "%1", ClaudePID: bystander.Process.Pid}}
	d.sessions = []*session{s}

	d.rememberDying(s)
	if got := refPIDs(d.dying["conv-u"]); !slices.Equal(got, []int{pane.Process.Pid}) {
		t.Errorf("recorded %v, want only the pane's process %d (not the unrelated pid %d of rec.ClaudePID)", got, pane.Process.Pid, bystander.Process.Pid)
	}
	for _, r := range d.dying["conv-u"] {
		if r.exe == "" {
			t.Errorf("recorded %+v without its executable", r)
		}
	}

	// The hook's claude under the pane is recorded.
	d.dying = nil
	s.rec.ClaudePID = child
	d.rememberDying(s)
	want := []int{pane.Process.Pid, child}
	slices.Sort(want)
	if got := refPIDs(d.dying["conv-u"]); !slices.Equal(got, want) {
		t.Errorf("recorded %v, want %v", got, want)
	}

	// Not when the pid started at another time than when it was learned.
	d.dying = nil
	s.claudeStart = "1"
	d.rememberDying(s)
	if got := refPIDs(d.dying["conv-u"]); !slices.Equal(got, []int{pane.Process.Pid}) {
		t.Errorf("recorded %v, want only the pane's process: rec.ClaudePID was reused", got)
	}

	// A dead or missing pane: neither its process nor the hook's pid.
	for _, mod := range []func(){func() { s.dead = true }, func() { s.missing = true }} {
		s.dead, s.missing, s.claudeStart = false, false, ""
		mod()
		d.dying = nil
		d.rememberDying(s)
		if len(d.dying) != 0 {
			t.Errorf("recorded %+v for a session whose pane is gone", d.dying)
		}
	}

	// The next daemon's startup restore signals nothing it did not
	// record: the bystander is never sent SIGTERM.
	s.dead, s.missing = false, false
	s.rec.ClaudePID = bystander.Process.Pid
	d.dying = nil
	d.rememberDying(s)
	d.awaitQuitExits(context.Background())
	if slices.Contains(sent.get(), bystander.Process.Pid) {
		t.Errorf("SIGTERM sent to pid %d, a process that is not a claude adhoc started", bystander.Process.Pid)
	}

	// A bg session's conversation belongs to Claude Code's background
	// session, which keeps running: never recorded.
	bg := &session{rec: &store.Session{ID: "s3", ClaudeSessionID: "u3", PaneID: "%1", ClaudePID: child, Kind: store.KindBG}}
	d.rememberDying(bg)
	if _, ok := d.dying["u3"]; ok {
		t.Errorf("a bg session's background claude was recorded as dying: %+v", d.dying)
	}
}

// TestDyingRecordOtherBootDropped (v0.10.5 re-review): start times count
// from boot, so a kvDying record of an earlier boot is dropped whole,
// whatever processes of this boot share its pids and start times.
func TestDyingRecordOtherBootDropped(t *testing.T) {
	by := startProc(t, "sleep", "60")
	st, err := store.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	procs := `{"conv-u":[{"pid":` + strconv.Itoa(by.Process.Pid) + `,"start":"` + pidStart(by.Process.Pid) + `"}]}`
	for _, c := range []struct {
		name, value string
		loaded      bool
	}{
		{"another boot", `{"boot":"00000000-0000-0000-0000-000000000000","procs":` + procs + `}`, false},
		{"no boot id", `{"procs":` + procs + `}`, false},
		{"an older format", procs, false},
		{"this boot", `{"boot":"` + claude.BootID() + `","procs":` + procs + `}`, true},
	} {
		if err := st.SetKV(ctx, kvDying, c.value); err != nil {
			t.Fatal(err)
		}
		var sent sentSignals
		d := bareDaemon(&sent)
		d.st = st
		d.loadDying(ctx)
		if got := len(d.dying["conv-u"]) == 1; got != c.loaded {
			t.Errorf("%s: loaded %v, want %v", c.name, d.dying, c.loaded)
		}
		v, _ := st.GetKV(ctx, kvDying)
		if (v != "") != c.loaded {
			t.Errorf("%s: %s left as %q", c.name, kvDying, v)
		}
	}
}

// TestAwaitQuitExitsCancelled (v0.10.5 re-review): a daemon stopping
// during the startup restore's wait (restart-daemon, a self-update,
// another quit) sends no SIGTERM: the record stays for the next daemon,
// whose wait gives the claudes their full grace.
func TestAwaitQuitExitsCancelled(t *testing.T) {
	by := startProc(t, "sleep", "60")
	var sent sentSignals
	d := bareDaemon(&sent)
	d.after = func(time.Duration) <-chan time.Time { return make(chan time.Time) } // never fires
	d.stillClaude = func(procRef) bool { return true }
	s := &session{rec: &store.Session{ID: "s1", ClaudeSessionID: "conv-u"}, queued: true, missing: true}
	d.sessions = []*session{s}
	d.dying = map[string][]procRef{"conv-u": {{by.Process.Pid, pidStart(by.Process.Pid), claude.ProcExe(by.Process.Pid)}}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	d.awaitQuitExits(ctx)
	if got := sent.get(); len(got) != 0 {
		t.Errorf("SIGTERM sent to %v by a restore whose daemon is stopping", got)
	}
	if len(d.dying["conv-u"]) != 1 {
		t.Errorf("the record was dropped: %+v", d.dying)
	}
}

// TestAwaitQuitExitsOnce (v0.10.5 re-review): the startup restore waits
// once, suspendWait in all, for the lingering claudes of every session in
// the list (queued for a launch or not: a quit from the sidebar or the
// palette never runs `adhoc quit`'s own wait), then sends SIGTERM to each
// that still runs the program adhoc recorded and to nothing else.
func TestAwaitQuitExitsOnce(t *testing.T) {
	a := startProc(t, "sleep", "60")
	b := startProc(t, "sleep", "61")
	c := startProc(t, "sleep", "62") // exec'd another program since
	var sent sentSignals
	d := bareDaemon(&sent)
	var mu sync.Mutex
	waits := map[time.Duration]int{}
	timeout := d.after
	d.after = func(dur time.Duration) <-chan time.Time {
		mu.Lock()
		waits[dur]++
		mu.Unlock()
		return timeout(dur)
	}
	ref := func(c *exec.Cmd) procRef {
		return procRef{c.Process.Pid, pidStart(c.Process.Pid), claude.ProcExe(c.Process.Pid)}
	}
	queued := &session{rec: &store.Session{ID: "s1", ClaudeSessionID: "conv-a"}, queued: true, missing: true}
	idle := &session{rec: &store.Session{ID: "s2", ClaudeSessionID: "conv-b"}, missing: true}
	other := &session{rec: &store.Session{ID: "s3", ClaudeSessionID: "conv-c"}, missing: true}
	bg := &session{rec: &store.Session{ID: "s4", ClaudeSessionID: "conv-d", Kind: store.KindBG}, missing: true}
	d.sessions = []*session{queued, idle, other, bg}
	changed := ref(c)
	changed.exe = "/nonexistent/claude"
	d.dying = map[string][]procRef{
		"conv-a": {ref(a)},
		"conv-b": {ref(b)},
		"conv-c": {changed},
		"conv-d": {ref(a)},
	}
	d.awaitQuitExits(context.Background())
	got := sent.get()
	slices.Sort(got)
	want := []int{a.Process.Pid, b.Process.Pid}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("SIGTERM sent to %v, want %v (not %d, which runs another program now)", got, want, c.Process.Pid)
	}
	mu.Lock()
	defer mu.Unlock()
	if waits[suspendWait] != 1 || waits[quitTermWait] != 1 {
		t.Errorf("waits %v, want one suspendWait and one quitTermWait for all sessions", waits)
	}
}
