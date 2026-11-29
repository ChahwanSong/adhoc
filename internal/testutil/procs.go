package testutil

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// WaitEnvGone waits until no live process other than this one carries the
// environment entry kv ("KEY=value") and returns how many still do once
// timeout has passed (0 on success). Tests give every tmux server a unique
// socket name, so waiting on ADHOC_SOCKET=<name> after kill-server covers
// pane processes and their children (hooks), which otherwise may still
// write into a temp directory that t.TempDir's cleanup is removing.
func WaitEnvGone(t testing.TB, kv string, timeout time.Duration) int {
	t.Helper()
	want := []byte(kv)
	deadline := time.Now().Add(timeout)
	for {
		n := countEnv(want)
		if n == 0 || time.Now().After(deadline) {
			return n
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func countEnv(kv []byte) int {
	self := os.Getpid()
	dirs, _ := filepath.Glob("/proc/[0-9]*")
	n := 0
	for _, d := range dirs {
		pid, err := strconv.Atoi(filepath.Base(d))
		if err != nil || pid == self {
			continue
		}
		env, err := os.ReadFile(filepath.Join(d, "environ"))
		if err != nil || isZombie(d) {
			continue // gone, not ours, or exited
		}
		for _, e := range bytes.Split(env, []byte{0}) {
			if bytes.Equal(e, kv) {
				n++
				break
			}
		}
	}
	return n
}

// isZombie reports whether the process has exited and only awaits its
// parent's wait; it no longer writes anything.
func isZombie(procDir string) bool {
	b, err := os.ReadFile(filepath.Join(procDir, "stat"))
	if err != nil {
		return true
	}
	// stat is "pid (comm) S ..."; comm may contain spaces or parentheses.
	i := bytes.LastIndexByte(b, ')')
	return i < 0 || i+2 >= len(b) || b[i+2] == 'Z' || b[i+2] == 'X'
}
