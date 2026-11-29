package doctor

import (
	"fmt"
	"testing"
)

// TestMemoryLiveRSS (v0.9): the per-session estimate is the live RSS of
// the running sessions' process trees (a tree counted once, children
// included, dead roots ignored), floored at minSessionMemory; past
// limits.max_sessions_warn the check warns.
func TestMemoryLiveRSS(t *testing.T) {
	f := newFake(false)
	proc := func(pid, ppid int, comm string, rssKB int) {
		f.files[fmt.Sprintf("/proc/%d/stat", pid)] = fmt.Sprintf("%d (%s) S %d 1 1 0", pid, comm, ppid)
		f.files[fmt.Sprintf("/proc/%d/status", pid)] = fmt.Sprintf("Name:\t%s\nVmRSS:\t   %d kB\n", comm, rssKB)
	}
	// Two sessions: claude 100 (a node MCP server below it, and a tool
	// below that) and claude 200 alone; pid 300 is someone else's.
	proc(100, 1, "claude", 400_000)
	proc(101, 100, "node (mcp)", 150_000)
	proc(102, 101, "sh", 50_000)
	proc(200, 1, "claude", 600_000)
	proc(300, 1, "other", 9_000_000)
	f.sess = []Session{
		{Name: "a", Cwd: "/w", Running: true, PID: 100},
		{Name: "b", Cwd: "/w", Running: true, PID: 200},
		{Name: "gone", Cwd: "/w", Running: true, PID: 999}, // exited since the snapshot
		{Name: "c", Cwd: "/w"},
	}
	got := run(t, f.env(), false)
	// (400+150+50+600) MB over 2 live trees = 600 000 kB each;
	// 12 000 000 kB available -> room for 20.
	expect(t, got, "memory", LevelOK, "3 running, 1 stopped/suspended sessions (the running ones use 1.1 GB, live RSS)")
	expect(t, got, "memory", LevelOK, "room for ~20 more at 0.6 GB each")

	// Tiny trees (a fresh start) are floored.
	proc(100, 1, "claude", 1_000)
	proc(101, 100, "node (mcp)", 1_000)
	proc(102, 101, "sh", 1_000)
	proc(200, 1, "claude", 1_000)
	got = run(t, f.env(), false)
	expect(t, got, "memory", LevelOK, "at 0.1 GB each")

	// More sessions than limits.max_sessions_warn.
	env := f.env()
	env.Config.Limits.MaxSessionsWarn = 3
	got = run(t, env, false)
	expect(t, got, "memory", LevelWarn, "4 sessions, more than limits.max_sessions_warn = 3")
	expect(t, got, "memory", LevelWarn, "raise [limits] max_sessions_warn")
	env.Config.Limits.MaxSessionsWarn = 0 // off
	got = run(t, env, false)
	expect(t, got, "memory", LevelOK, "room for")
}

func TestStatPIDs(t *testing.T) {
	cases := []struct {
		in        string
		pid, ppid int
		ok        bool
	}{
		{"42 (claude) S 7 42 42 0", 42, 7, true},
		{"43 (a (b) c) R 1 2 3", 43, 1, true},
		{"x (y) S 1", 0, 0, false},
		{"44 (z)", 0, 0, false},
		{"", 0, 0, false},
	}
	for _, c := range cases {
		pid, ppid, ok := statPIDs(c.in)
		if pid != c.pid || ppid != c.ppid || ok != c.ok {
			t.Errorf("statPIDs(%q) = %d, %d, %v", c.in, pid, ppid, ok)
		}
	}
}
