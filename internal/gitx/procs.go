package gitx

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// IdleWait is how long RemoveWorktree waits for the processes working in
// a worktree (claude after its SIGHUP, the tools and background tasks it
// started) to exit before it gives up and keeps the worktree.
var IdleWait = 10 * time.Second

// idlePoll is how often RemoveWorktree looks again while it waits.
const idlePoll = 100 * time.Millisecond

// procRoot is where process information lives (a variable for tests).
var procRoot = "/proc"

// ErrBusy is matched (errors.Is) by the *BusyError RemoveWorktree returns
// when processes still work inside the worktree.
var ErrBusy = errors.New("processes are still running in the worktree")

// BusyError is why RemoveWorktree kept a worktree even with force:
// processes (other sessions' claude, a shell, an editor, a background task
// of the killed session) still have their working directory inside it.
// Removing the directory under them would lose whatever they write next.
type BusyError struct {
	Path  string
	Procs []string // "name (pid N)", at most maxListed
}

func (e *BusyError) Error() string {
	return fmt.Sprintf("worktree %s not removed: still in use by %s; stop them, then remove it again",
		e.Path, strings.Join(e.Procs, ", "))
}

// Is makes errors.Is(err, ErrBusy) true.
func (e *BusyError) Is(target error) bool { return target == ErrBusy }

// ProcessesIn lists the processes whose working directory is dir or lies
// inside it, as "name (pid N)", leaving out this process, its ancestors
// (they wait for it) and other processes of the same executable (adhoc's
// daemon, sidebar and forms never write there). Processes of other users,
// which cannot be inspected, are not listed. Without /proc (not Linux) it
// returns nil.
func ProcessesIn(dir string) []string {
	ents, err := os.ReadDir(procRoot)
	if err != nil {
		return nil
	}
	target := resolve(dir)
	skip := map[int]bool{}
	for pid := os.Getpid(); pid > 1 && !skip[pid]; pid = parentPID(pid) {
		skip[pid] = true
	}
	self, _ := os.Executable()
	if self != "" {
		self = resolve(self)
	}
	var found []string
	var pids []int
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || skip[pid] {
			continue
		}
		cwd, err := os.Readlink(filepath.Join(procRoot, e.Name(), "cwd"))
		if err != nil {
			continue
		}
		// A deleted directory reads as "<path> (deleted)": not ours.
		if strings.HasSuffix(cwd, " (deleted)") || (cwd != target && !strings.HasPrefix(cwd, target+string(filepath.Separator))) {
			continue
		}
		if self != "" {
			if exe, err := os.Readlink(filepath.Join(procRoot, e.Name(), "exe")); err == nil && exe == self {
				continue
			}
		}
		pids = append(pids, pid)
	}
	sort.Ints(pids)
	for _, pid := range pids {
		if len(found) == maxListed {
			found = append(found, fmt.Sprintf("and %d more", len(pids)-maxListed))
			break
		}
		name := "?"
		if b, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "comm")); err == nil {
			name = strings.TrimSpace(string(b))
		}
		found = append(found, fmt.Sprintf("%s (pid %d)", name, pid))
	}
	return found
}

// parentPID is pid's parent from /proc/<pid>/stat (0 when unknown).
func parentPID(pid int) int {
	b, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0
	}
	// "pid (comm) state ppid ...": comm may hold spaces and parentheses.
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return 0
	}
	f := strings.Fields(s[i+1:])
	if len(f) < 2 {
		return 0
	}
	ppid, _ := strconv.Atoi(f[1])
	return ppid
}

// waitIdle waits up to IdleWait (or ctx's end) for ProcessesIn(dir) to be
// empty and returns what is still there.
func waitIdle(ctx context.Context, dir string) []string {
	deadline := time.Now().Add(IdleWait)
	for {
		procs := ProcessesIn(dir)
		if len(procs) == 0 || !time.Now().Before(deadline) {
			return procs
		}
		select {
		case <-ctx.Done():
			return procs
		case <-time.After(idlePoll):
		}
	}
}
