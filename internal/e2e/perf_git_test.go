//go:build e2e

package e2e

// TestPerfGit is an opt-in measurement (ADHOC_PERF=1; about two minutes,
// so `make e2e` skips it) of the git poller's cost with many repositories,
// logged with go test -v:
//
//   - 20 sessions, each in its own temporary repository; one of them, the
//     shown session (polled every 5 s, the worst case), is a "large"
//     repository with perfGitLargeFiles tracked files;
//   - the daemon's own CPU, the CPU of the git processes it ran (cutime +
//     cstime of reaped children) and its RSS over perfGitWindow;
//   - the latency of `adhoc list` (state.get) while the poller works, to
//     show git never holds up the daemon;
//   - the hook-to-badge latency (a file changes, PostToolUse(Edit), the
//     badge turns dirty) in a small and in the large repository;
//   - the wall time of `git status` in the large repository;
//   - that no git process outlives the poller (checked during the run and
//     after the harness is torn down).
//
// With ADHOC_PERF_GITLOG=1 a logging git wrapper is put first on the
// daemon's PATH: every git call is then counted and timed (the wrapper's
// own sh and date processes inflate the child CPU, so run the CPU numbers
// without it).

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/gitx"
	"github.com/ChahwanSong/adhoc/internal/rpc"
)

const (
	perfGitRepos      = 20
	perfGitLargeFiles = 20000
	perfGitWindow     = 60 * time.Second
)

func TestPerfGit(t *testing.T) {
	if os.Getenv("ADHOC_PERF") == "" {
		t.Skip("set ADHOC_PERF=1 to run the git poller measurements")
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}

	// Registered before New, so it runs after the harness cleanup: no git
	// process may be left in the harness tree once everything is torn down.
	var root string
	t.Cleanup(func() {
		if root == "" {
			return
		}
		deadline := time.Now().Add(5 * time.Second)
		for {
			left := gitProcsUnder(root)
			if len(left) == 0 {
				t.Logf("after teardown: no git process left under the test root")
				return
			}
			if time.Now().After(deadline) {
				t.Errorf("git processes left after teardown: %v", left)
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	})

	var opts []Option
	shimDir, shimLog := "", ""
	if os.Getenv("ADHOC_PERF_GITLOG") != "" {
		tmp := t.TempDir()
		shimDir, shimLog = filepath.Join(tmp, "bin"), filepath.Join(tmp, "git.log")
		if err := os.MkdirAll(shimDir, 0o755); err != nil {
			t.Fatal(err)
		}
		shim := "#!/bin/sh\ns=$(date +%s%N)\n" + shellQuoteOne(realGit) + " \"$@\"\nrc=$?\ne=$(date +%s%N)\n" +
			"printf '%s %s\\n' \"$((e-s))\" \"$*\" >>" + shellQuoteOne(shimLog) + "\nexit $rc\n"
		if err := os.WriteFile(filepath.Join(shimDir, "git"), []byte(shim), 0o755); err != nil {
			t.Fatal(err)
		}
		opts = append(opts, WithLaunchEnv("PATH="+shimDir+":"+os.Getenv("PATH")))
	}
	h := New(t, opts...)
	root = h.Root

	// Repositories: perfGitRepos-1 small ones (half with an upstream on a
	// local bare "remote", so ahead/behind is computed) and the large one.
	git := func(dir string, args ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		argv := append([]string{"-C", dir, "-c", "user.name=adhoc perf", "-c", "user.email=perf@example.invalid",
			"-c", "commit.gpgsign=false", "-c", "init.defaultBranch=main"}, args...)
		cmd := exec.CommandContext(ctx, realGit, argv...)
		cmd.Env = append(os.Environ(), "HOME="+h.Home, "GIT_CONFIG_NOSYSTEM=1", "LC_ALL=C")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	makeRepo := func(name string, files int, remote bool) string {
		dir := filepath.Join(h.Work, name)
		for i := range files {
			write(filepath.Join(dir, fmt.Sprintf("d%03d", i/100), fmt.Sprintf("f%05d.txt", i)), fmt.Sprintf("file %d\n", i))
		}
		git(dir, "init", "-q")
		git(dir, "add", "-A")
		git(dir, "commit", "-q", "-m", "init")
		if remote {
			bare := filepath.Join(h.Root, "remotes", name+".git")
			git(h.Root, "init", "-q", "--bare", bare)
			git(dir, "remote", "add", "origin", bare)
			git(dir, "push", "-q", "-u", "origin", "main")
		}
		return dir
	}
	t0 := time.Now()
	var repos []string
	for i := range perfGitRepos - 1 {
		repos = append(repos, makeRepo(fmt.Sprintf("small%02d", i), 20, i%2 == 0))
	}
	small := repos[0]
	tSmall := time.Since(t0)
	t0 = time.Now()
	large := makeRepo("large", perfGitLargeFiles, true)
	repos = append(repos, large)
	t.Logf("setup: %d small repositories in %s, large repository (%d files) in %s",
		perfGitRepos-1, tSmall.Round(time.Millisecond), perfGitLargeFiles, time.Since(t0).Round(time.Millisecond))

	// git status in the large repository, as the poller runs it.
	var direct []time.Duration
	for range 5 {
		t0 := time.Now()
		if _, err := gitx.GetStatus(context.Background(), large); err != nil {
			t.Fatal(err)
		}
		direct = append(direct, time.Since(t0))
	}
	t.Logf("gitx.GetStatus in the large repository (rev-parse + status), 5 runs: %s", stats(direct))

	// Sessions: the large repository last, so it is the shown one.
	ids := map[string]string{} // repo -> session id
	for i, dir := range repos {
		ids[dir] = h.MustCLI("new", "--name", fmt.Sprintf("g%02d", i), "--cwd", dir)
	}
	h.WaitState(shownIs(ids[large]), 10*time.Second)
	t0 = time.Now()
	h.WaitState(func(s rpc.Snapshot) bool {
		n := 0
		for _, v := range s.Sessions {
			if v.Git != nil && v.Git.Branch == "main" {
				n++
			}
		}
		return n == perfGitRepos
	}, 60*time.Second)
	t.Logf("all %d badges present %s after the last session started", perfGitRepos, time.Since(t0).Round(time.Millisecond))
	for _, dir := range repos {
		waitHooked(h, ids[dir])
	}

	pid := h.daemonPID()
	if pid == 0 {
		t.Fatal("no daemon process")
	}
	if shimDir != "" {
		env, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
		if !strings.Contains(string(env), "PATH="+shimDir) {
			t.Fatalf("the daemon does not run with the logging git wrapper on its PATH")
		}
	}

	// The measurement window: CPU, RSS, state.get latency, git children.
	time.Sleep(2 * time.Second)
	self0, child0 := procTimes(t, pid)
	logLines0 := countLines(shimLog)
	var lists []time.Duration
	maxGit, rssMax := 0, 0
	end := time.Now().Add(perfGitWindow)
	for time.Now().Before(end) {
		t0 := time.Now()
		h.MustCLI("list", "--json")
		lists = append(lists, time.Since(t0))
		maxGit = max(maxGit, len(gitChildren(pid)))
		rssMax = max(rssMax, rssKiB(t, pid))
		time.Sleep(500 * time.Millisecond)
	}
	self1, child1 := procTimes(t, pid)
	win := perfGitWindow.Seconds()
	t.Logf("over %s with %d repositories (1 shown, large): daemon %.2f%% CPU (%.2fs), its git children %.2f%% CPU (%.2fs CPU, %.2fs per minute); daemon RSS max %d MiB, VmHWM %d MiB",
		perfGitWindow, perfGitRepos,
		float64(self1-self0)/clockTicks/win*100, float64(self1-self0)/clockTicks,
		float64(child1-child0)/clockTicks/win*100, float64(child1-child0)/clockTicks, float64(child1-child0)/clockTicks/win*60,
		rssMax/1024, hwmKiB(t, pid)/1024)
	t.Logf("`adhoc list --json` while polling, %d calls: %s", len(lists), stats(lists))
	t.Logf("most concurrent git children seen: %d (pool size 4)", maxGit)
	if shimLog != "" {
		logGitCalls(t, shimLog, logLines0, large)
	}

	// Hook-to-badge latency: change a file, report PostToolUse(Edit), wait
	// for the dirty badge (the debounce is 1 s).
	refresh := func(label, dir string) {
		id := ids[dir]
		h.WaitSession(id, 10*time.Second, func(v rpc.SessionView) bool { return v.Git != nil && !v.Git.Dirty })
		write(filepath.Join(dir, "d000", "f00000.txt"), "changed "+label+"\n")
		t0 := time.Now()
		h.SessionLine(id, "/fake tool Edit 0")
		h.WaitSession(id, 15*time.Second, func(v rpc.SessionView) bool { return v.Git != nil && v.Git.Dirty })
		t.Logf("hook-to-dirty-badge latency (%s repository): %s", label, time.Since(t0).Round(time.Millisecond))
	}
	refresh("small, not shown", small)
	refresh("large, shown", large)

	if left := gitChildren(pid); len(left) > maxGit {
		t.Logf("git children at the end of the run: %v", left)
	}
}

func shellQuoteOne(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// procTimes is utime+stime and cutime+cstime of pid in clock ticks.
func procTimes(t *testing.T, pid int) (self, children int) {
	t.Helper()
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		t.Fatal(err)
	}
	f := strings.Fields(string(data[strings.LastIndexByte(string(data), ')')+1:]))
	n := func(i int) int { v, _ := strconv.Atoi(f[i]); return v }
	return n(11) + n(12), n(13) + n(14)
}

// hwmKiB is VmHWM (peak RSS) of pid in KiB.
func hwmKiB(t *testing.T, pid int) int {
	t.Helper()
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(l, "VmHWM:"); ok {
			n, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimSpace(v), " kB"))
			return n
		}
	}
	return 0
}

// procStat returns the comm and ppid of pid.
func procStat(pid string) (comm string, ppid int, ok bool) {
	data, err := os.ReadFile("/proc/" + pid + "/stat")
	if err != nil {
		return "", 0, false
	}
	s := string(data)
	open, closing := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
	if open < 0 || closing < open {
		return "", 0, false
	}
	f := strings.Fields(s[closing+1:])
	if len(f) < 2 {
		return "", 0, false
	}
	ppid, _ = strconv.Atoi(f[1])
	return s[open+1 : closing], ppid, true
}

// gitChildren lists the git processes whose parent is pid.
func gitChildren(pid int) []int {
	ents, _ := os.ReadDir("/proc")
	var out []int
	for _, e := range ents {
		comm, ppid, ok := procStat(e.Name())
		if ok && ppid == pid && (comm == "git" || comm == "sh") {
			n, _ := strconv.Atoi(e.Name())
			out = append(out, n)
		}
	}
	return out
}

// gitProcsUnder lists git processes whose working directory is under root
// (`git -C dir` changes into dir first).
func gitProcsUnder(root string) []string {
	ents, _ := os.ReadDir("/proc")
	var out []string
	for _, e := range ents {
		comm, _, ok := procStat(e.Name())
		if !ok || !strings.HasPrefix(comm, "git") {
			continue
		}
		cwd, err := os.Readlink("/proc/" + e.Name() + "/cwd")
		if err == nil && (cwd == root || strings.HasPrefix(cwd, root+"/")) {
			out = append(out, e.Name()+":"+comm+":"+cwd)
		}
	}
	return out
}

func countLines(path string) int {
	if path == "" {
		return 0
	}
	data, _ := os.ReadFile(path)
	return strings.Count(string(data), "\n")
}

// logGitCalls summarises the logging wrapper's lines after skip: calls per
// minute by subcommand and the durations in the large and small repositories.
func logGitCalls(t *testing.T, path string, skip int, large string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if skip > len(lines) {
		skip = len(lines)
	}
	lines = lines[skip:]
	bySub := map[string]int{}
	var inLarge, inSmall []time.Duration
	for _, l := range lines {
		durS, args, _ := strings.Cut(l, " ")
		ns, _ := strconv.ParseInt(durS, 10, 64)
		d := time.Duration(ns)
		f := strings.Fields(args)
		sub := "?"
		for i := 0; i < len(f); i++ {
			if f[i] == "-C" || f[i] == "-c" {
				i++
				continue
			}
			sub = f[i]
			break
		}
		bySub[sub]++
		if sub != "status" {
			continue
		}
		if strings.Contains(args, large) {
			inLarge = append(inLarge, d)
		} else {
			inSmall = append(inSmall, d)
		}
	}
	keys := make([]string, 0, len(bySub))
	for k := range bySub {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var parts []string
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s %d", k, bySub[k]))
	}
	t.Logf("git calls in the window (%d total, %.1f per minute): %s", len(lines),
		float64(len(lines))/perfGitWindow.Minutes(), strings.Join(parts, ", "))
	if len(inLarge) > 0 {
		t.Logf("git status wall time, large repository (%d calls, via wrapper): %s", len(inLarge), stats(inLarge))
	}
	if len(inSmall) > 0 {
		t.Logf("git status wall time, small repositories (%d calls, via wrapper): %s", len(inSmall), stats(inSmall))
	}
}
