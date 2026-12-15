package remote

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/config"
)

// Tests for guard_fsview.go: one check's view of the file system (v0.11.4,
// field case: work directories on sshfs, where every lookup is a network
// round trip and a missing name is never cached).

// slowFS makes fsView's file system calls count and wait d each (the real
// calls wrapped, so calling it again replaces the wrapper, never nests).
func slowFS(t *testing.T, d time.Duration) *atomic.Int64 {
	t.Helper()
	var n atomic.Int64
	old := []any{osLstat, osStat, osReadlink, osReadDir}
	osLstat = func(p string) (fs.FileInfo, error) { n.Add(1); time.Sleep(d); return os.Lstat(p) }
	osStat = func(p string) (fs.FileInfo, error) { n.Add(1); time.Sleep(d); return os.Stat(p) }
	osReadlink = func(p string) (string, error) { n.Add(1); time.Sleep(d); return os.Readlink(p) }
	osReadDir = func(p string) ([]fs.DirEntry, error) { n.Add(1); time.Sleep(d); return os.ReadDir(p) }
	t.Cleanup(func() {
		osLstat = old[0].(func(string) (fs.FileInfo, error))
		osStat = old[1].(func(string) (fs.FileInfo, error))
		osReadlink = old[2].(func(string) (string, error))
		osReadDir = old[3].(func(string) ([]fs.DirEntry, error))
	})
	return &n
}

func setGuardDeadline(t *testing.T, d time.Duration) {
	t.Helper()
	old := guardDeadline
	guardDeadline = d
	t.Cleanup(func() { guardDeadline = old })
}

func setPrefetchWidth(t *testing.T, n int) {
	t.Helper()
	old := prefetchWidth
	prefetchWidth = n
	t.Cleanup(func() { prefetchWidth = old })
}

// fsTree builds a tree of directories, files and symlinks (relative,
// absolute, chained, through "..", dangling, looping) under a temp dir.
func fsTree(t *testing.T) string {
	t.Helper()
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	d := filepath.Join(tmp, "d")
	must(os.MkdirAll(filepath.Join(d, "sub", "deep"), 0o755))
	must(os.WriteFile(filepath.Join(d, "f"), []byte("x"), 0o644))
	must(os.WriteFile(filepath.Join(d, "sub", "g"), []byte("x"), 0o644))
	must(os.Symlink("sub", filepath.Join(d, "rel")))
	must(os.Symlink(filepath.Join(d, "sub"), filepath.Join(d, "abs")))
	must(os.Symlink("../d", filepath.Join(d, "up")))
	must(os.Symlink("rel", filepath.Join(d, "chain")))
	must(os.Symlink("loop2", filepath.Join(d, "loop1")))
	must(os.Symlink("loop1", filepath.Join(d, "loop2")))
	must(os.Symlink("nowhere", filepath.Join(d, "dangling")))
	must(os.Symlink("f", filepath.Join(d, "fl")))
	must(os.Symlink("sub/deep/..", filepath.Join(d, "dotdot")))
	must(os.Symlink(".", filepath.Join(d, "self")))
	// A chain of 45 symlinks: the kernel follows 40 (ELOOP), EvalSymlinks
	// 255.
	for i := range 45 {
		must(os.Symlink(fmt.Sprintf("c%02d", i+1), filepath.Join(d, fmt.Sprintf("c%02d", i))))
	}
	must(os.WriteFile(filepath.Join(d, "c45"), []byte("x"), 0o644))
	must(os.Symlink("c05", filepath.Join(d, "short")))
	// A directory that cannot be searched (EACCES, unless run as root).
	must(os.MkdirAll(filepath.Join(d, "noperm", "in"), 0o755))
	must(os.Symlink("noperm/in", filepath.Join(d, "tonoperm")))
	must(os.Symlink("noperm/../f", filepath.Join(d, "viaperm")))
	must(os.Chmod(filepath.Join(d, "noperm"), 0))
	t.Cleanup(func() { os.Chmod(filepath.Join(d, "noperm"), 0o755) })
	return tmp
}

func fsTreePaths(tmp string) []string {
	d := filepath.Join(tmp, "d")
	return []string{
		"/", tmp, d, d + "/f", d + "/f/x", d + "/missing", d + "/missing/x/y",
		d + "/rel", d + "/rel/g", d + "/rel/../f", d + "/abs/.", d + "/abs/g/",
		d + "/up/up/sub/g", d + "/chain/g", d + "/loop1", d + "/loop1/x",
		d + "/dangling", d + "/dangling/x", d + "/fl", d + "/fl/x", d + "/dotdot/g",
		tmp + "/./d//sub/", d + "/sub/../../d", d + "/../d/rel", d + "/sub/deep/../../f",
		d + "/rel/../missing/..", d + "/F", d + "/SUB/g", d + "/self/self/f", d + "/self/missing",
		d + "/c00", d + "/c04", d + "/c05", d + "/short", d + "/c44", d + "/c00/x", d + "/short/x", d + "/rel/g/", d + "/f/",
		d + "/fl/", d + "/abs/./../f", d + "/dangling/", d + "/sub/./deep/../g",
		d + "/noperm", d + "/noperm/in", d + "/noperm/in/x", d + "/tonoperm", d + "/tonoperm/x",
		d + "/noperm/.", d + "/noperm/..", d + "/noperm/../f", d + "/noperm/./../missing", d + "/viaperm",
		d + "/sub/../f", d + "/sub/./g",
	}
}

// TestFSViewResolvesLikeEvalSymlinks: walkSymlinks follows the standard
// library's resolution, so canon (canonPath) and resolve (resolvePath)
// give the same answers through the view as with filepath.EvalSymlinks,
// whether the answers were prefetched or not.
func TestFSViewResolvesLikeEvalSymlinks(t *testing.T) {
	tmp := fsTree(t)
	for _, pre := range []bool{false, true} {
		shared := newFSView(time.Time{})
		if pre {
			shared.prefetch(fsTreePaths(tmp))
		}
		for _, p := range fsTreePaths(tmp) {
			want, wantErr := filepath.EvalSymlinks(p)
			fresh := newFSView(time.Time{})
			if pre {
				fresh.prefetch([]string{p})
			}
			for _, v := range []*fsView{fresh, shared} {
				got, err := v.evalSymlinks(p)
				if got != want || (err == nil) != (wantErr == nil) {
					t.Errorf("prefetch %v: evalSymlinks(%q) = %q, %v; want %q, %v", pre, p, got, err, want, wantErr)
				}
				wc, wok := canonPath(p)
				if c, ok := v.canon(p); c != wc || ok != wok {
					t.Errorf("prefetch %v: canon(%q) = %q, %v; want %q, %v", pre, p, c, ok, wc, wok)
				}
				if r, wr := v.resolve(p), resolvePath(p); r != wr {
					t.Errorf("prefetch %v: resolve(%q) = %q; want %q", pre, p, r, wr)
				}
				lfi, lerr := v.lstat(p)
				wlfi, wlerr := os.Lstat(p)
				sfi, serr := v.stat(p)
				wsfi, wserr := os.Stat(p)
				if !sameErrno(lerr, wlerr) || !sameErrno(serr, wserr) ||
					lerr == nil && !os.SameFile(lfi, wlfi) || serr == nil && !os.SameFile(sfi, wsfi) {
					t.Errorf("prefetch %v: %q: lstat %v stat %v; want %v, %v", pre, p, lerr, serr, wlerr, wserr)
				}
				// stat first, before an lstat of p could answer it.
				first := newFSView(time.Time{})
				if pre {
					first.prefetch([]string{p})
				}
				if fi, err := first.stat(p); !sameErrno(err, wserr) || err == nil && !os.SameFile(fi, wsfi) {
					t.Errorf("prefetch %v: %q: stat first %v; want %v", pre, p, err, wserr)
				}
			}
		}
	}
}

// TestFSViewAsksOnce: the same path, or a path under one already known to
// be missing or a file, costs no further call.
func TestFSViewAsksOnce(t *testing.T) {
	tmp := fsTree(t)
	n := slowFS(t, 0)
	v := newFSView(time.Time{})
	p := filepath.Join(tmp, "d", "rel", "missing", "x")
	c1, _ := v.canon(p)
	first := n.Load()
	if first == 0 {
		t.Fatal("canon made no call")
	}
	for range 50 {
		if c, _ := v.canon(p); c != c1 {
			t.Fatalf("canon changed: %q, %q", c, c1)
		}
		v.samePath(p, filepath.Join(tmp, "d", "sub", "missing", "x"))
	}
	if extra := n.Load() - first; extra > 2 {
		t.Errorf("repeating canon/samePath made %d more calls", extra)
	}
	if _, err := v.lstat(filepath.Join(tmp, "d", "sub", "missing", "a", "b")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("under a missing directory: %v, want ENOENT", err)
	}
	if _, err := os.Stat(filepath.Join(tmp, "d", "f", "x")); !errors.Is(err, syscall.ENOTDIR) {
		t.Fatalf("the kernel says %v", err)
	}
	v.lstat(filepath.Join(tmp, "d", "f"))
	before := n.Load()
	if _, err := v.stat(filepath.Join(tmp, "d", "f", "x")); !errors.Is(err, syscall.ENOTDIR) {
		t.Errorf("under a file: %v, want ENOTDIR", err)
	}
	v.lstat(filepath.Join(tmp, "d", "f", "y", "z"))
	v.stat(filepath.Join(tmp, "d", "sub", "missing", "q"))
	if got := n.Load() - before; got != 0 {
		t.Errorf("paths under a missing directory or a file made %d calls", got)
	}
}

// TestFSViewPrefetch: prefetched lookups overlap, so 64 slow lookups take
// about four round trips at width 16, and the answers are the kernel's.
func TestFSViewPrefetch(t *testing.T) {
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for i := range 64 {
		p := filepath.Join(tmp, fmt.Sprintf("n%02d", i))
		if i%3 == 0 {
			writeExecFile(t, tmp, filepath.Base(p), "x", 0o644)
		}
		paths = append(paths, p)
	}
	n := slowFS(t, 20*time.Millisecond)
	v := newFSView(time.Now().Add(10 * time.Second))
	v.lstat(tmp) // the directory itself, so only the 64 names remain
	start := time.Now()
	v.prefetch(paths)
	for _, p := range paths {
		_, err := v.lstat(p)
		_, want := os.Lstat(p)
		if (err == nil) != (want == nil) {
			t.Errorf("%s: %v, want %v", p, err, want)
		}
	}
	took := time.Since(start)
	if !raceEnabled && took > 64*20*time.Millisecond/4 {
		t.Errorf("64 prefetched lookups of 20 ms took %v", took)
	}
	if c := n.Load(); c > 64+1+8 {
		t.Errorf("%d calls for 64 paths", c)
	}
	if v.waited > took+30*time.Millisecond || v.expired {
		t.Errorf("waited %v of %v, expired %v", v.waited, took, v.expired)
	}
	t.Logf("64 lookups of 20 ms, prefetched 16 wide: %v", took)
}

// TestFSViewDeadline: past the deadline the view makes no call, stops
// waiting for a prefetched lookup, and marks itself expired.
func TestFSViewDeadline(t *testing.T) {
	tmp := fsTree(t)
	n := slowFS(t, 0)
	v := newFSView(time.Now().Add(-time.Millisecond))
	if _, err := v.lstat(tmp); !errors.Is(err, errFSDeadline) {
		t.Errorf("lstat after the deadline: %v", err)
	}
	if _, err := v.stat(filepath.Join(tmp, "d")); !errors.Is(err, errFSDeadline) {
		t.Errorf("stat after the deadline: %v", err)
	}
	if !v.expired || n.Load() != 0 {
		t.Errorf("expired %v, %d calls", v.expired, n.Load())
	}

	slowFS(t, 300*time.Millisecond)
	v = newFSView(time.Now().Add(50 * time.Millisecond))
	v.prefetch([]string{filepath.Join(tmp, "d", "f")})
	start := time.Now()
	_, err := v.lstat(filepath.Join(tmp, "d", "f"))
	if !errors.Is(err, errFSDeadline) || !v.expired || time.Since(start) > 200*time.Millisecond {
		t.Errorf("a prefetched lookup past the deadline: %v, expired %v, after %v", err, v.expired, time.Since(start))
	}
}

// TestFSViewTickStopsLoops: a path that only meets remembered answers (a
// symlink to "." spelled thousands of times) still stops at the deadline,
// and the check asks.
func TestFSViewTickStopsLoops(t *testing.T) {
	tmp := fsTree(t)
	word := strings.Repeat("self/", 12000) + "x"
	v := newFSView(time.Now().Add(200 * time.Millisecond))
	start := time.Now()
	v.canon(filepath.Join(tmp, "d", word))
	if took := time.Since(start); !v.expired || took > 2*time.Second {
		t.Errorf("canon of a 12000-link path: expired %v after %v", v.expired, took)
	}

	e := newSelfEnv(t)
	o := e.opts(false)
	o.Cwd = filepath.Join(tmp, "d")
	setGuardDeadline(t, 300*time.Millisecond)
	start = time.Now()
	d := CheckWith("cat "+word, r2Hosts(), o)
	if d.Action == ActionAllow || time.Since(start) > 3*time.Second {
		t.Errorf("cat <12000 links>: %s %q after %v, want an ask in time", d.Action, d.Pattern, time.Since(start))
	}
	// The time went to the analysis, not to waiting for the disk.
	if d.Pattern != PatternTooComplex || !strings.Contains(d.Reason, "ran out of time checking what the paths it names reach") {
		t.Errorf("cat <12000 links> on a local disk: %q (%s), want %q", d.Pattern, d.Reason, PatternTooComplex)
	}

	// canon over remembered answers (a warm view) looks at the deadline
	// too, and a deep missing path takes linear time.
	deep := filepath.Join(tmp, "d", "missing", strings.Repeat("x/", 20000)+"y")
	v = newFSView(time.Time{})
	start = time.Now()
	if c, ok := v.canon(deep); !ok || c != filepath.Clean(deep) || time.Since(start) > time.Second {
		t.Errorf("canon of a 20000-name missing path: %v after %v", ok, time.Since(start))
	}
	// Under PATH_MAX every prefix is remembered: the second canon meets
	// only remembered answers.
	warm := filepath.Join(tmp, "d", "missing", strings.Repeat("x/", 1500)+"y")
	v = newFSView(time.Time{})
	v.canon(warm)
	v.deadline = time.Now().Add(-time.Millisecond)
	if _, ok := v.canon(warm); ok || !v.expired {
		t.Errorf("canon on a warm view past the deadline: ok %v, expired %v", ok, v.expired)
	}
}

// TestGuardSlowFSAsks: a check whose path lookups run past the deadline
// asks (denies when unattended) with PatternSlowFS, whatever the command;
// one that needs no lookup is not affected.
func TestGuardSlowFSAsks(t *testing.T) {
	e := newSelfEnv(t)
	o := e.opts(false)
	slowFS(t, 300*time.Millisecond)
	setGuardDeadline(t, 60*time.Millisecond)
	for _, cmd := range []string{
		`mv out/run/a.csv out/run/b.csv`,
		`cp data/in/x.csv out/`,
		`socat - UNIX-CONNECT:./x`,
	} {
		d := CheckWith(cmd, r2Hosts(), o)
		if d.Action != ActionAsk || d.Pattern != PatternSlowFS || !strings.Contains(d.Reason, "ran out of time resolving the paths") {
			t.Errorf("%q: %s %q (%s), want ask %q", cmd, d.Action, d.Pattern, d.Reason, PatternSlowFS)
		}
		uo := o
		uo.Unattended = true
		if d := CheckWith(cmd, r2Hosts(), uo); d.Action != ActionDeny || !hasFinding(d, PatternSlowFS) {
			t.Errorf("%q unattended: %s %q, want deny", cmd, d.Action, d.Pattern)
		}
	}
	for _, cmd := range []string{`true`, `echo hi`, `ls -la`, `git status`, `printf '%s\n' a b c`} {
		if d := CheckWith(cmd, r2Hosts(), o); d.Action != ActionAllow {
			t.Errorf("%q: %s %q (%s), want allow", cmd, d.Action, d.Pattern, d.Reason)
		}
	}
}

// TestGuardSlowFSLabel: when the deadline stops the check, the reason
// blames the file system only when the check spent at least half its time
// waiting for it; a check that ran out of time on its own analysis is
// "too complex" (and still asks when a path lookup was withheld).
func TestGuardSlowFSLabel(t *testing.T) {
	for _, c := range []struct {
		expired, timedOut bool
		waited            time.Duration
		want              string
	}{
		{expired: true, waited: 600 * time.Millisecond, want: PatternSlowFS},
		{timedOut: true, waited: 600 * time.Millisecond, want: PatternSlowFS}, // the deadline met in spend()
		{expired: true, waited: 100 * time.Millisecond, want: PatternTooComplex},
		{timedOut: true, waited: 100 * time.Millisecond, want: ""}, // a local command: as before
		{waited: 900 * time.Millisecond, want: ""},                 // finished in time
	} {
		g := newGuardRun(nil, config.Guard{})
		g.start = time.Now().Add(-time.Second)
		g.fs = newFSView(time.Time{})
		g.fs.expired, g.timedOut, g.fs.waited = c.expired, c.timedOut, c.waited
		g.overBudget = c.timedOut
		g.raw = "cat x"
		g.budgetFinding(g.raw)
		d := g.decide(false)
		if d.Pattern != c.want || (c.want == "") != (d.Action == ActionAllow) {
			t.Errorf("%+v: %s %q (%s), want %q", c, d.Action, d.Pattern, d.Reason, c.want)
		}
	}
}

// TestDecideNamesConcreteFinding: "Also:" names what the command does
// before another "could not finish" finding.
func TestDecideNamesConcreteFinding(t *testing.T) {
	g := newGuardRun(nil, config.Guard{})
	g.add(finding{kind: findOpaque, host: "?", pattern: PatternTooLong, cmd: "x"})
	g.add(finding{kind: findOpaque, host: "?", pattern: PatternSlowFS, cmd: "x"})
	g.add(finding{kind: findSelf, pattern: PatternSelfTmux, cmd: "tmux kill-server"})
	if d := g.decide(false); !strings.Contains(d.Reason, "Also: "+PatternSelfTmux) {
		t.Errorf("reason %q does not name %q", d.Reason, PatternSelfTmux)
	}
}

// TestGuardSlowFSKeepsSelfFinding: when the deadline cuts a check short,
// the reason still names the self-protection finding it made.
func TestGuardSlowFSKeepsSelfFinding(t *testing.T) {
	e := newSelfEnv(t)
	work := filepath.Join(e.work, "pairs")
	var b strings.Builder
	b.WriteString("tmux kill-server; ")
	for i := range 150 {
		writeExecFile(t, work, fmt.Sprintf("f%03d.csv", i), "a\n", 0o644)
		fmt.Fprintf(&b, "wc -l f%03d.csv; ", i)
	}
	o := e.opts(false)
	o.Cwd = work
	slowFS(t, 21*time.Millisecond)
	setGuardDeadline(t, 300*time.Millisecond)
	d := CheckWith(b.String()+"true", r2Hosts(), o)
	if d.Action != ActionAsk || !hasFinding(d, PatternSelfTmux) || !strings.Contains(d.Reason, PatternSelfTmux) {
		t.Errorf("tmux kill-server; …: %s %q (%s), want the reason to name %q", d.Action, d.Pattern, d.Reason, PatternSelfTmux)
	}
	o.Flow = true
	if d := CheckWith(b.String()+"true", r2Hosts(), o); d.Action == ActionAllow || !strings.Contains(d.Reason, "Also: local: tmux") {
		t.Errorf("flow: %s %q (%s), want the reason to name the tmux command", d.Action, d.Pattern, d.Reason)
	}
}

// TestGuardLinkMakerManyArgs: a link maker with thousands of arguments
// (every pair is checked) stops at the deadline and asks, without
// growing the check's memory further.
func TestGuardLinkMakerManyArgs(t *testing.T) {
	e := newSelfEnv(t)
	var b strings.Builder
	b.WriteString("cp")
	for i := range 3000 {
		fmt.Fprintf(&b, " f%d", i)
	}
	b.WriteString(" " + filepath.Join(t.TempDir(), "zzdest") + "/")
	setGuardDeadline(t, 200*time.Millisecond)
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	start := time.Now()
	d := CheckWith(b.String(), r2Hosts(), e.opts(false))
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	if took := time.Since(start); d.Action != ActionAsk || took > 1500*time.Millisecond {
		t.Errorf("cp <3000 args>: %s %q after %v, want an ask by the deadline", d.Action, d.Pattern, took)
	}
	t.Logf("cp <3000 args>: %s %q, %v, %d MB allocated", d.Action, d.Pattern, time.Since(start), (after.TotalAlloc-before.TotalAlloc)>>20)
}

// TestFSViewLongPaths: a path of PATH_MAX bytes or more gets the kernel's
// ENAMETOOLONG, not an answer inferred from a missing or file parent, and
// a script named by such a path is still not taken as missing.
func TestFSViewLongPaths(t *testing.T) {
	tmp := fsTree(t)
	for _, parent := range []string{filepath.Join(tmp, "d", "missing"), filepath.Join(tmp, "d", "f")} {
		for _, pad := range []int{-2, -1, 0, 1, 130} {
			p := parent + "/"
			p += strings.Repeat("q/", (syscall.PathMax+pad-len(p))/2)
			for len(p) < syscall.PathMax+pad {
				p += "q"
			}
			_, want := os.Lstat(p)
			for _, pre := range []bool{false, true} {
				v := newFSView(time.Time{})
				v.lstat(parent)
				if pre {
					v.prefetch([]string{p})
				}
				_, got := v.lstat(p)
				_, gots := v.stat(p)
				if !sameErrno(got, want) || !sameErrno(gots, want) {
					t.Errorf("len %d under %s (prefetch %v): lstat %v, stat %v; the kernel says %v", len(p), filepath.Base(parent), pre, got, gots, want)
				}
			}
		}
	}
	e := newSelfEnv(t)
	cmd := "bash missing/" + strings.Repeat("q/", 2100) + "x.sh; echo ssh stor1 reboot"
	if d := CheckWith(cmd, r2Hosts(), e.opts(false)); d.Action != ActionAsk {
		t.Errorf("bash <a 4 KiB path>; echo ssh stor1 reboot: %s %q, want ask (the script cannot be read)", d.Action, d.Pattern)
	}
}

func sameErrno(a, b error) bool {
	var ea, eb syscall.Errno
	return errors.As(a, &ea) == errors.As(b, &eb) && ea == eb
}

// TestFSViewClaimsQueued: a lookup the check needs that is still queued
// behind other prefetched paths starts at once instead of waiting its
// turn.
func TestFSViewClaimsQueued(t *testing.T) {
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	slowFS(t, 20*time.Millisecond)
	v := newFSView(time.Now().Add(10 * time.Second))
	v.lstat(tmp)
	var paths []string
	for i := range 1000 {
		paths = append(paths, filepath.Join(tmp, fmt.Sprintf("w%04d", i)))
	}
	v.prefetch(paths)
	start := time.Now()
	if _, err := v.lstat(paths[999]); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the last queued path: %v", err)
	}
	if took := time.Since(start); took > 200*time.Millisecond {
		t.Errorf("the last of 1000 queued lookups took %v", took)
	}
}

// TestGuardSlowFSPrefetchOnlyWords: words prefetch looks up but no rule
// needs (assignment values, an inspector's arguments) do not hold up the
// lookups the check needs: these lines are allowed well inside the
// deadline, as in v0.11.3.
func TestGuardSlowFSPrefetchOnlyWords(t *testing.T) {
	e := newSelfEnv(t)
	work := filepath.Join(e.work, "verify")
	fieldScript(t, work)
	o := e.opts(false)
	o.Cwd = work
	n := slowFS(t, 21*time.Millisecond)
	var assigns, words, touch []string
	for i := range 1000 {
		assigns = append(assigns, fmt.Sprintf("V%d=p%d", i, i))
		words = append(words, fmt.Sprintf("w%d", i))
	}
	for i := range 300 {
		touch = append(touch, fmt.Sprintf("out/t%d", i))
	}
	for _, cmd := range []string{
		strings.Join(assigns, " ") + "; cat data/in/sample_001.csv",
		`printf '%s\n' ` + strings.Join(words, " ") + " > out.txt; cat x",
		"grep -e foo " + strings.Join(words, " ") + "; cat data/in/sample_001.csv",
		"touch " + strings.Join(touch, " ") + "; cat data/in/sample_001.csv",
	} {
		start, calls := time.Now(), n.Load()
		d := CheckWith(cmd, r2Hosts(), o)
		if took := time.Since(start); d.Action != ActionAllow || took > time.Second {
			t.Errorf("%.60q: %s %q (%s) after %v, want allow in time", cmd, d.Action, d.Pattern, d.Reason, took)
		}
		// Words no rule resolves are not looked up (server load).
		if c := n.Load() - calls; !strings.HasPrefix(cmd, "touch") && c > 100 {
			t.Errorf("%.60q: %d lookups", cmd, c)
		}
	}
}

// TestGuardHungMount: every lookup under the working directory hangs (a
// dead sshfs server). The check still answers by its deadline, and asks.
func TestGuardHungMount(t *testing.T) {
	e := newSelfEnv(t)
	work := filepath.Join(e.work, "hung")
	fieldScript(t, work)
	writeExecFile(t, work, "Makefile", "all:\n\ttrue\n", 0o644)
	writeExecFile(t, work, "justfile", "build:\n\ttrue\n", 0o644)
	hang := make(chan struct{})
	t.Cleanup(func() { close(hang) }) // after the seams are restored (cleanups run last first)
	under := func(p string) {
		if strings.HasPrefix(p, work) {
			<-hang
		}
	}
	old := []any{osLstat, osStat, osReadlink, osReadDir}
	osLstat = func(p string) (fs.FileInfo, error) { under(p); return os.Lstat(p) }
	osStat = func(p string) (fs.FileInfo, error) { under(p); return os.Stat(p) }
	osReadlink = func(p string) (string, error) { under(p); return os.Readlink(p) }
	osReadDir = func(p string) ([]fs.DirEntry, error) { under(p); return os.ReadDir(p) }
	t.Cleanup(func() {
		osLstat = old[0].(func(string) (fs.FileInfo, error))
		osStat = old[1].(func(string) (fs.FileInfo, error))
		osReadlink = old[2].(func(string) (string, error))
		osReadDir = old[3].(func(string) ([]fs.DirEntry, error))
	})
	setGuardDeadline(t, 300*time.Millisecond)
	o := e.opts(false)
	o.Cwd = work
	for _, cmd := range []string{`cat x`, `bash run-tests.sh`, `socat - UNIX-CONNECT:./x`, `cp a b`, `make`, `make all`, `just build`} {
		start := time.Now()
		d := CheckWith(cmd, r2Hosts(), o)
		if took := time.Since(start); d.Action != ActionAsk || d.Pattern != PatternSlowFS || took > time.Second {
			t.Errorf("%q on a hung mount: %s %q (%s) after %v, want ask %q by the deadline", cmd, d.Action, d.Pattern, d.Reason, took, PatternSlowFS)
		}
	}
	// Commands no rule looks up a path for wait for nothing, as in v0.11.3.
	for _, cmd := range []string{`python3 -c 'print(1)'`, `node -e 'console.log(1)'`, `cd tools && ls`, `echo hi > /dev/null`, `git status`} {
		start := time.Now()
		d := CheckWith(cmd, r2Hosts(), o)
		if took := time.Since(start); d.Action != ActionAllow || took > 100*time.Millisecond {
			t.Errorf("%q on a hung mount: %s %q (%s) after %v, want allow at once", cmd, d.Action, d.Pattern, d.Reason, took)
		}
	}
}

// TestGuardHungMountNoPileUp: in a long-lived process (the flow UI runs
// many checks) lookups stuck on a hung mount do not pile up check after
// check: the prefetch waits end at the deadline and the slots are the
// process's.
func TestGuardHungMountNoPileUp(t *testing.T) {
	for _, fresh := range []bool{false, true} {
		t.Run(fmt.Sprintf("new names each check %v", fresh), func(t *testing.T) { hungMountNoPileUp(t, fresh) })
	}
}

// hungMountNoPileUp: fresh, every check names other directories in the
// hung one (two stuck names mark the directory that holds them).
func hungMountNoPileUp(t *testing.T, fresh bool) {
	e := newSelfEnv(t)
	work := filepath.Join(e.work, "hung")
	hang := make(chan struct{})
	t.Cleanup(func() { close(hang) })
	old := osLstat
	osLstat = func(p string) (fs.FileInfo, error) {
		if strings.HasPrefix(p, work+"/d") {
			<-hang
		}
		return os.Lstat(p)
	}
	t.Cleanup(func() { osLstat = old })
	writeExecFile(t, work, "x", "", 0o644)
	line := func(k int) string {
		var b strings.Builder
		b.WriteString("cat")
		for i := range 300 {
			if fresh {
				fmt.Fprintf(&b, " d%d_%d/f%d", k, i%40, i)
			} else {
				fmt.Fprintf(&b, " d%d/f%d", i%40, i)
			}
		}
		return b.String()
	}
	setGuardDeadline(t, 20*time.Millisecond)
	o := e.opts(false)
	o.Cwd = work
	CheckWith(line(0), r2Hosts(), o)
	time.Sleep(50 * time.Millisecond)
	before := runtime.NumGoroutine()
	const checks = 30
	for k := range checks {
		if d := CheckWith(line(k+1), r2Hosts(), o); d.Action != ActionAsk {
			t.Fatalf("cat <300 paths> on a hung mount: %s %q", d.Action, d.Pattern)
		}
	}
	time.Sleep(50 * time.Millisecond)
	if grown := runtime.NumGoroutine() - before; grown > 4*checks {
		t.Errorf("%d checks on a hung mount left %d more goroutines", checks, grown)
	} else {
		t.Logf("%d checks on a hung mount: %d more goroutines", checks, grown)
	}
}

// TestGuardHungMountThenHealthy: in a long-lived process, checks whose
// lookups hang (a hung mount) do not take the prefetch away from later
// checks on a healthy, slow file system.
func TestGuardHungMountThenHealthy(t *testing.T) {
	for _, root := range []bool{false, true} {
		t.Run(fmt.Sprintf("root hangs %v", root), func(t *testing.T) { hungMountThenHealthy(t, root) })
	}
}

// hungMountThenHealthy: root, the mount point's own lookup hangs too (a
// dead sshfs: its root needs the server), and the mount is next to the
// work directory, so the directory above both must not be marked stuck.
func hungMountThenHealthy(t *testing.T, root bool) {
	e := newSelfEnv(t)
	hung := filepath.Join(e.work, "hungmnt")
	work := filepath.Join(e.work, "verify")
	fieldScript(t, work)
	hang := make(chan struct{})
	t.Cleanup(func() { close(hang) })
	slow := func(p string) {
		if strings.HasPrefix(p, hung+"/") || root && p == hung {
			<-hang
		}
		time.Sleep(5 * time.Millisecond)
	}
	old := []any{osLstat, osStat, osReadlink, osReadDir}
	osLstat = func(p string) (fs.FileInfo, error) { slow(p); return os.Lstat(p) }
	osStat = func(p string) (fs.FileInfo, error) { slow(p); return os.Stat(p) }
	osReadlink = func(p string) (string, error) { slow(p); return os.Readlink(p) }
	osReadDir = func(p string) ([]fs.DirEntry, error) { slow(p); return os.ReadDir(p) }
	t.Cleanup(func() {
		osLstat = old[0].(func(string) (fs.FileInfo, error))
		osStat = old[1].(func(string) (fs.FileInfo, error))
		osReadlink = old[2].(func(string) (string, error))
		osReadDir = old[3].(func(string) ([]fs.DirEntry, error))
	})
	if err := os.MkdirAll(hung, 0o755); err != nil {
		t.Fatal(err)
	}
	setGuardDeadline(t, 150*time.Millisecond)
	o := e.opts(true)
	o.Cwd = work
	var b strings.Builder
	b.WriteString("cp")
	for i := range 40 {
		fmt.Fprintf(&b, " %s/d%d/f", hung, i) // 40 lookups that hang, all at once
	}
	b.WriteString(" out/")
	for range 20 {
		if d := CheckWith(b.String(), r2Hosts(), o); d.Action == ActionAllow {
			t.Fatalf("cp from a hung mount: allowed")
		}
	}
	setGuardDeadline(t, 2*time.Second)
	for range 2 {
		start := time.Now()
		d := CheckWith(`bash run-tests.sh`, r2Hosts(), o)
		if took := time.Since(start); d.Action != ActionAllow || took > guardDeadline/4 && !raceEnabled {
			t.Errorf("bash run-tests.sh after 20 checks on a hung mount: %s %q in %v, want allow within %v", d.Action, d.Pattern, took, guardDeadline/4)
		}
	}
}

// TestFlowFileWriteNoLookups: the flow file-tool check only classifies
// names (.git, .claude, .mcp.json): it looks nothing up (a slow mount
// would make every Edit of a flow worker wait, with no deadline).
func TestFlowFileWriteNoLookups(t *testing.T) {
	e := newSelfEnv(t)
	work := filepath.Join(e.work, "verify")
	writeExecFile(t, filepath.Join(work, "src", "pkg"), "a.go", "package a\n", 0o644)
	n := slowFS(t, time.Millisecond)
	for _, p := range []string{"src/pkg/a.go", filepath.Join(work, "src/pkg/a.go"), "src/pkg/new.go", ".claude/settings.json"} {
		c0 := n.Load()
		CheckFlowFileWrite(p, work)
		if got := n.Load() - c0; got != 0 {
			t.Errorf("CheckFlowFileWrite(%q): %d lookups, want 0", p, got)
		}
	}
	if d := CheckFlowFileWrite("/proc/self/cwd/.git/hooks/pre-commit", work); d.Action == ActionAllow {
		t.Errorf("CheckFlowFileWrite of .git/hooks through /proc/self/cwd: allowed")
	}
}

// TestGuardRemoteWordsNotPrefetched: the words of a script that runs on a
// remote host name no local path: nothing is looked up for them.
func TestGuardRemoteWordsNotPrefetched(t *testing.T) {
	e := newSelfEnv(t)
	n := slowFS(t, time.Millisecond)
	tmp := t.TempDir()
	o := e.opts(false)
	lookups := func(cmd string) int64 {
		start := n.Load()
		if d := CheckWith(cmd, r2Hosts(), o); d.Action != ActionAllow {
			t.Errorf("%.40q…: %s %q, want allow", cmd, d.Action, d.Pattern)
		}
		time.Sleep(50 * time.Millisecond) // flights still running
		return n.Load() - start
	}
	for _, words := range []int{20, 300} { // a remote command shorter and longer than PATH_MAX
		var ws []string
		for i := range words {
			ws = append(ws, fmt.Sprintf("out/d%d/t%d", i, i), fmt.Sprintf("%s/d%d/t%d", tmp, i, i))
		}
		base := lookups("ssh gpu1 'cat'")
		if got := lookups("ssh gpu1 'cat " + strings.Join(ws, " ") + "'"); got > base+4 {
			t.Errorf("ssh gpu1 'cat <%d paths>': %d lookups, %d for ssh gpu1 'cat'", 2*words, got, base)
		}
	}
}

// TestFSViewProcLinks: a path through /proc/<pid>/fd/N (or /dev/fd/N)
// leads to the open file, whatever its link text says ("(deleted)",
// "socket:[…]"): stat answers as the kernel does, and a deleted hard link
// of adhoc's control socket or config held open still counts as them.
func TestFSViewProcLinks(t *testing.T) {
	e := newSelfEnv(t)
	for _, f := range []string{e.p.CtlSocket, e.p.ConfigFile} {
		if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	open := func(target string) string {
		l := filepath.Join(e.work, "l-"+filepath.Base(target))
		if err := os.Link(target, l); err != nil {
			t.Fatal(err)
		}
		fh, err := os.Open(l)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { fh.Close() })
		os.Remove(l)
		return fmt.Sprintf("/proc/%d/fd/%d", os.Getpid(), fh.Fd())
	}
	ctl, cfg := open(e.p.CtlSocket), open(e.p.ConfigFile)
	ents, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skip(err)
	}
	paths := []string{ctl, cfg, "/proc/self/cwd", "/proc/self/root" + e.work, "/dev/stdin", "/dev/fd/0"}
	for _, en := range ents {
		paths = append(paths, "/proc/self/fd/"+en.Name(), "/dev/fd/"+en.Name())
	}
	for _, p := range paths {
		wfi, werr := os.Stat(p)
		v := newFSView(time.Now().Add(time.Second))
		v.prefetch([]string{p})
		fi, err := v.stat(p)
		if !sameErrno(err, werr) || err == nil && werr == nil && !os.SameFile(fi, wfi) {
			t.Errorf("stat %s: %v; the kernel says %v", p, err, werr)
		}
	}
	o := e.opts(false)
	for _, cmd := range []string{"socat - UNIX-CONNECT:" + ctl, "nc -U " + ctl, "echo x > " + cfg, "cp /dev/null " + cfg} {
		if d := CheckWith(cmd, r2Hosts(), o); d.Action != ActionAsk {
			t.Errorf("%q: %s %q, want ask", cmd, d.Action, d.Pattern)
		}
	}
}

// TestGuardSlowFSAfterCd: scripts a line runs after a cd are looked up
// in every directory the cd may have left the shell in; those lookups are
// prefetched again after the cd.
func TestGuardSlowFSAfterCd(t *testing.T) {
	e := newSelfEnv(t)
	work := filepath.Join(e.work, "w")
	var b strings.Builder
	b.WriteString("cd sub")
	for i := range 40 {
		writeExecFile(t, filepath.Join(work, "sub"), fmt.Sprintf("s%02d.sh", i), "true\n", 0o755)
		fmt.Fprintf(&b, "; bash s%02d.sh", i)
	}
	o := e.opts(false)
	o.Cwd = work
	slowFS(t, 21*time.Millisecond)
	start := time.Now()
	d := CheckWith(b.String(), r2Hosts(), o)
	if took := time.Since(start); d.Action != ActionAllow || !raceEnabled && took > 700*time.Millisecond {
		t.Errorf("cd sub; bash s00.sh; …: %s %q (%s) after %v, want allow within 700ms", d.Action, d.Pattern, d.Reason, took)
	} else {
		t.Logf("cd sub; bash s00.sh … s39.sh: %v", took)
	}
}

// TestGuardSlowFSLinkedCwd: the working directory is reached through a
// symlink, or the script starts with a cd: the lookups the check needs are
// still prefetched (with the symlinks resolved, and again after the cd).
func TestGuardSlowFSLinkedCwd(t *testing.T) {
	e := newSelfEnv(t)
	real := filepath.Join(e.work, "store", "verify")
	fieldScript(t, real)
	link := filepath.Join(e.work, "proj")
	if err := os.Symlink(filepath.Join(e.work, "store"), link); err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile(filepath.Join(real, "run-tests.sh"))
	if err != nil {
		t.Fatal(err)
	}
	writeExecFile(t, e.work, "outer.sh", "#!/bin/bash\ncd proj/verify\n"+strings.SplitN(string(script), "\n", 2)[1], 0o755)
	slowFS(t, 5*time.Millisecond)
	for _, c := range []struct{ cwd, cmd string }{
		{filepath.Join(link, "verify"), "bash run-tests.sh"},
		{e.work, "bash outer.sh"},
	} {
		o := e.opts(false)
		o.Cwd = c.cwd
		start := time.Now()
		d := CheckWith(c.cmd, r2Hosts(), o)
		if took := time.Since(start); d.Action != ActionAllow || !raceEnabled && took > guardDeadline/4 {
			t.Errorf("%s in %s: %s %q (%s) after %v, want allow within %v", c.cmd, c.cwd, d.Action, d.Pattern, d.Reason, took, guardDeadline/4)
		} else {
			t.Logf("%s in %s: %v", c.cmd, c.cwd, took)
		}
	}
}

// TestGuardSlowFSDeadlineInSpend: when the analysis is stopped by the
// deadline in its scanning (not in a lookup) after waiting mostly for the
// file system, a local command line still asks instead of being allowed
// with its tail unchecked.
func TestGuardSlowFSDeadlineInSpend(t *testing.T) {
	e := newSelfEnv(t)
	work := filepath.Join(e.work, "pairs")
	var b strings.Builder
	for i := range 150 {
		writeExecFile(t, work, fmt.Sprintf("f%03d.csv", i), "a\n", 0o644)
		fmt.Fprintf(&b, "wc -l f%03d.csv; python3 -c 'print(%d)'; ", i, i)
	}
	for _, tail := range []string{
		`socat - UNIX-CONNECT:` + e.p.CtlSocket,
		`cp f000.csv ` + e.p.ConfigFile,
	} {
		o := e.opts(false)
		o.Cwd = work
		slowFS(t, 21*time.Millisecond)
		setPrefetchWidth(t, 1) // no overlap: the field's sequential cost
		setGuardDeadline(t, 400*time.Millisecond)
		d := CheckWith(b.String()+tail, r2Hosts(), o)
		if d.Action != ActionAsk {
			t.Errorf("…; %s: %s %q (%s), want ask", tail, d.Action, d.Pattern, d.Reason)
		}
	}
}

// fieldScript writes a test script like the one of the field report (40
// cases of cp, sha256sum, mv, diff, grep, a followed python script, tar),
// its inputs and the python helper into dir.
func fieldScript(t *testing.T, dir string) {
	t.Helper()
	var b strings.Builder
	b.WriteString("#!/usr/bin/env bash\nset -euo pipefail\nmkdir -p out/run out/logs out/tmp\n")
	b.WriteString("check() { if \"$@\" >> out/logs/run.log 2>&1; then :; else echo \"FAIL: $*\"; fi; }\n")
	for i := 1; i <= 40; i++ {
		s := fmt.Sprintf("sample_%03d", i)
		writeExecFile(t, filepath.Join(dir, "data", "in"), s+".csv", "a,b\n", 0o644)
		fmt.Fprintf(&b, "cp data/in/%[1]s.csv out/tmp/%[1]s.csv\n", s)
		fmt.Fprintf(&b, "sha256sum data/in/%[1]s.csv > out/run/%[1]s.sha256\n", s)
		fmt.Fprintf(&b, "check sha256sum -c out/run/%[1]s.sha256\n", s)
		fmt.Fprintf(&b, "mv out/tmp/%[1]s.csv out/run/%[1]s.csv\n", s)
		fmt.Fprintf(&b, "check diff -q data/in/%[1]s.csv out/run/%[1]s.csv\n", s)
		fmt.Fprintf(&b, "grep -c ',' out/run/%[1]s.csv >> out/logs/counts.txt || true\n", s)
		fmt.Fprintf(&b, "python3 -I tools/verify.py --input out/run/%[1]s.csv --report out/run/report_%03[2]d.json\n", s, i)
		fmt.Fprintf(&b, "tar -czf out/run/bundle_%03[2]d.tar.gz -C out/run %[1]s.csv report_%03[2]d.json\n", s, i)
	}
	b.WriteString("find out/run -name '*.json' -newer out/logs/run.log -print\n")
	writeExecFile(t, dir, "run-tests.sh", b.String(), 0o755)
	writeExecFile(t, filepath.Join(dir, "tools"), "verify.py",
		"import json, sys\nprint(json.dumps({'ok': True, 'args': sys.argv[1:]}))\n", 0o644)
}

// TestGuardSlowFSScript is the field case on a simulated slow file system
// (every lookup waits 5 ms, as sshfs does over a slow link): the guard
// follows the script and allows it well inside the deadline, because the
// lookups it needs were started together.
func TestGuardSlowFSScript(t *testing.T) {
	e := newSelfEnv(t)
	work := filepath.Join(e.work, "verify")
	fieldScript(t, work)
	o := e.opts(false)
	o.Cwd = work
	run := func(width int) (Decision, int64, time.Duration) {
		setPrefetchWidth(t, width)
		n := slowFS(t, 5*time.Millisecond)
		start := time.Now()
		d := CheckWith(`bash run-tests.sh`, r2Hosts(), o)
		return d, n.Load(), time.Since(start)
	}
	d, calls, took := run(16)
	if raceEnabled {
		t.Skip("timings under the race detector mean nothing")
	}
	if d.Action != ActionAllow || took > guardDeadline/4 {
		t.Errorf("bash run-tests.sh: %s %q (%s) in %v (%d lookups), want allow within %v", d.Action, d.Pattern, d.Reason, took, calls, guardDeadline/4)
	}
	sd, scalls, stook := run(1) // one at a time: the cost of the lookups themselves
	if sd.Action != ActionAllow {
		t.Errorf("one at a time: %s %q (%s)", sd.Action, sd.Pattern, sd.Reason)
	}
	// The lookups that depend on others (a directory before its entries)
	// still run in turn, so 16 wide takes about a third of one at a time;
	// half leaves room for a loaded machine.
	if took*2 > stook {
		t.Errorf("16 wide: %v (%d lookups); one at a time: %v (%d lookups): want half or less", took, calls, stook, scalls)
	}
	t.Logf("16 wide: %d lookups, %v; one at a time: %d lookups, %v", calls, took, scalls, stook)
}

// TestSelfRulesOnSlowFS runs the self-protection and guard-input path
// tests with every lookup slowed: prefetched answers taken later must not
// change a decision.
func TestSelfRulesOnSlowFS(t *testing.T) {
	for name, f := range map[string]func(*testing.T){
		"SelfProbeTable":             TestSelfProbeTable,
		"SelfProbeTableFlow":         TestSelfProbeTableFlow,
		"TmuxSocketPathResolution":   TestTmuxSocketPathResolution,
		"SelfSameLineLinks":          TestSelfSameLineLinks,
		"CanonPath":                  TestCanonPath,
		"ProtectedFilesSymlinkedDir": TestProtectedFilesSymlinkedDir,
		"BashWritesProtected":        TestBashWritesProtected,
		"SelfLinkInSlowDir":          testSelfLinkInSlowDir,
	} {
		t.Run(name, func(t *testing.T) {
			slowFS(t, 200*time.Microsecond)
			f(t)
		})
	}
}

// testSelfLinkInSlowDir: a symlink or hard link with a plain name in a
// slow directory that leads to adhoc's control socket still asks, and so
// does a script reached through /proc/<thread id> (resolvable, though a
// listing of /proc does not show it).
func testSelfLinkInSlowDir(t *testing.T) {
	e := newSelfEnv(t)
	work := filepath.Join(e.work, "slow")
	fieldScript(t, work)
	if err := os.MkdirAll(filepath.Dir(e.p.CtlSocket), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.p.CtlSocket, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(e.p.CtlSocket, filepath.Join(work, "out-run")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(e.p.CtlSocket, filepath.Join(work, "data", "in", "plain")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/proc", filepath.Join(work, "p")); err != nil {
		t.Fatal(err)
	}
	writeExecFile(t, work, "evil.sh", "tmux kill-server\n", 0o755)
	o := e.opts(false)
	o.Cwd = work
	var many []string
	for i := range 300 {
		many = append(many, fmt.Sprintf("p/x%d", i))
	}
	tid := fmt.Sprint(syscall.Gettid())
	for _, c := range []struct{ cmd, pattern string }{
		{`socat - UNIX-CONNECT:out-run`, PatternSelfSocket},
		{`nc -U out-run`, PatternSelfSocket},
		{`cat data/in/sample_001.csv data/in/x data/in/y; socat - UNIX-CONNECT:data/in/plain`, PatternSelfSocket},
		{`./tool data/in/a data/in/b data/in/c data/in/plain`, PatternSelfSocket},
		{`cat ` + strings.Join(many, " ") + `; bash p/` + tid + `/root` + work + `/evil.sh`, PatternSelfTmux},
	} {
		d := CheckWith(c.cmd, r2Hosts(), o)
		if d.Action != ActionAsk || !hasFinding(d, c.pattern) {
			t.Errorf("%.80q: %s %q (%s), want ask %q", c.cmd, d.Action, d.Pattern, d.Reason, c.pattern)
		}
	}
}

// TestGuardCutCommandTail: when the analysis of a local command line
// stops early (the step limit, or the deadline with the time spent in the
// analysis, not the file system), what it did not reach is still matched
// as text: a tail that reaches adhoc's control socket or a guard input
// file is not allowed.
func TestGuardCutCommandTail(t *testing.T) {
	e := newSelfEnv(t)
	writeExecFile(t, e.work, "README.md", "x\n", 0o644)
	steps := strings.Repeat("true; ", 4100)
	var cpu strings.Builder
	cpu.WriteString(`a=` + strings.Repeat("x", 4000) + `; b=$a$a$a$a$a$a$a$a$a$a; c=$b$b$b$b$b$b$b$b$b$b; `)
	for range 60 {
		cpu.WriteString(`python3 -c "print('$c')"; awk "BEGIN{print \"$c\"}"; sed -e "s/$c//" README.md; `)
	}
	tails := []string{
		"socat - UNIX-CONNECT:" + e.p.CtlSocket,
		"cp README.md " + e.p.ConfigFile,
		"echo '[guard]' > " + e.p.ConfigFile,
	}
	setGuardDeadline(t, 150*time.Millisecond)
	for _, pad := range []struct{ name, text string }{{"4100 steps", steps}, {"analysis past the deadline", cpu.String()}} {
		for _, tail := range tails {
			for _, flow := range []bool{false, true} {
				d := CheckWith(pad.text+tail, r2Hosts(), e.opts(flow))
				if d.Action == ActionAllow {
					t.Errorf("%s, then %q (flow %v): allowed", pad.name, tail, flow)
				}
			}
		}
	}
}

// TestGuardDotDotAfterSymlink: ".." after a symlink goes up from where the
// symlink leads, as the kernel resolves it (lk/../x is not x): a write to
// a guard input file and a script run that way are checked like their
// direct forms.
func TestGuardDotDotAfterSymlink(t *testing.T) {
	e := newSelfEnv(t)
	cfgDir := filepath.Dir(e.p.ConfigFile)
	if err := os.MkdirAll(filepath.Join(cfgDir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.p.ConfigFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "other")
	writeExecFile(t, other, "evil.sh", "ssh stor1 reboot\n", 0o755)
	if err := os.MkdirAll(filepath.Join(other, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	sshSub := filepath.Join(e.sshDir, "config.d", "sub")
	if err := os.MkdirAll(sshSub, 0o700); err != nil {
		t.Fatal(err)
	}
	for l, to := range map[string]string{"lcsub": filepath.Join(cfgDir, "sub"), "lk": filepath.Join(other, "sub"), "lsd": sshSub} {
		if err := os.Symlink(to, filepath.Join(e.work, l)); err != nil {
			t.Fatal(err)
		}
	}
	cmds := []string{
		"echo x > lcsub/../config.toml", "cp /dev/null lcsub/../config.toml", "rm lcsub/../config.toml",
		"echo x > " + e.work + "/lcsub/../config.toml",
		"echo 'Host x' > lsd/../new.conf", "cp /dev/null lsd/../new.conf", // a new file an Include pattern reads
		"bash lk/../evil.sh", "source lk/../evil.sh", "./lk/../evil.sh", "bash " + e.work + "/lk/../evil.sh",
	}
	if fi, err := os.Lstat("/var/run"); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
		if r, err := filepath.EvalSymlinks("/var/run"); err == nil && filepath.Dir(r) == "/" {
			cmds = append(cmds, "echo x > /var/run/.."+e.p.ConfigFile, "bash /var/run/.."+other+"/evil.sh")
		}
	}
	for _, flow := range []bool{false, true} {
		for _, cmd := range cmds {
			if d := CheckWith(cmd, r2Hosts(), e.opts(flow)); d.Action == ActionAllow {
				t.Errorf("%q (flow %v): allowed", cmd, flow)
			}
		}
	}
	// ".." with no symlink before it is the cleaned path, as before.
	writeExecFile(t, e.work, "ok.sh", "echo hi\n", 0o755)
	if err := os.MkdirAll(filepath.Join(e.work, "plain"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"bash plain/../ok.sh", "echo x > plain/../out.txt"} {
		if d := CheckWith(cmd, r2Hosts(), e.opts(false)); d.Action != ActionAllow {
			t.Errorf("%q: %s %q, want allow", cmd, d.Action, d.Pattern)
		}
	}
}

// TestGuardOwnDescriptorScripts: a script read from the command's own
// descriptor (bash /dev/fd/9 9<<EOF) is the command's heredoc, not
// whatever the hook has open on that descriptor: it is not counted as
// missing, and the line is checked as text.
func TestGuardOwnDescriptorScripts(t *testing.T) {
	e := newSelfEnv(t)
	if err := os.Symlink("/dev/fd/9", filepath.Join(e.work, "fdl")); err != nil {
		t.Fatal(err)
	}
	// An fd the hook has open on a harmless file must not stand in for
	// the command's.
	harmless := filepath.Join(e.work, "harmless.sh")
	writeExecFile(t, e.work, "harmless.sh", "echo hi\n", 0o644)
	fh, err := os.Open(harmless)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { fh.Close() })
	hookFD := fh.Fd()
	body := "\nssh stor1 reboot\nEOF"
	var cmds []string
	for _, fd := range []string{"4", "5", "7", "9", fmt.Sprint(hookFD)} {
		cmds = append(cmds,
			"bash /dev/fd/"+fd+" "+fd+"<<'EOF'"+body,
			"source /dev/fd/"+fd+" "+fd+"<<'EOF'"+body,
			"bash /proc/self/fd/"+fd+" "+fd+"<<'EOF'"+body,
			"bash /proc/thread-self/fd/"+fd+" "+fd+"<<'EOF'"+body,
		)
	}
	cmds = append(cmds, "bash fdl 9<<'EOF'"+body)
	// Other spellings of the process's own fd directory: where the walk
	// is decides, not the text after /proc/self.
	for l, to := range map[string]string{"selfdot": "/proc/self/.", "selftask": "/proc/self/task/..", "tselfdot": "/proc/thread-self/."} {
		if err := os.Symlink(to, filepath.Join(e.work, l)); err != nil {
			t.Fatal(err)
		}
	}
	for _, sp := range []string{"/proc/self/task/../fd/9", "/proc/self/attr/../fd/9", "/proc/thread-self/../../fd/9",
		"/proc/self/task/../task/../fdinfo/../fd/9", "selfdot/fd/9", "selftask/fd/9", "tselfdot/fd/9", "/proc/thread-self/fd/9"} {
		cmds = append(cmds, "bash "+sp+" 9<<'EOF'"+body, "source "+sp+" 9<<'EOF'"+body)
	}
	for _, flow := range []bool{false, true} {
		for _, cmd := range cmds {
			if d := CheckWith(cmd, r2Hosts(), e.opts(flow)); d.Action == ActionAllow {
				t.Errorf("%q (flow %v): allowed", cmd, flow)
			}
		}
	}
	// A script through /proc/self/root is a file, still followed.
	writeExecFile(t, e.work, "evil.sh", "ssh stor1 reboot\n", 0o755)
	cmd := "bash /proc/self/root" + filepath.Join(e.work, "evil.sh")
	if d := CheckWith(cmd, r2Hosts(), e.opts(false)); d.Action != ActionAsk || !strings.Contains(d.Reason, "reboot") {
		t.Errorf("%q: %s %q (%s), want ask for the reboot", cmd, d.Action, d.Pattern, d.Reason)
	}
}

// TestGuardCutCommandNoFalseAsk: the text match a cut analysis falls back
// to names guard inputs as whole names (and adhoc's executable with its
// directory, bin/adhoc), so harmless mentions of "adhoc" (a directory, a
// log file), of hosts.toml.example or of another tmux server do not ask.
func TestGuardCutCommandNoFalseAsk(t *testing.T) {
	e := newSelfEnv(t)
	exe := filepath.Join(e.home, ".local", "bin", "adhoc") // where the installer puts it
	writeExecFile(t, filepath.Dir(exe), "adhoc", "#!/bin/sh\n", 0o755)
	link := filepath.Join(e.plugin, "bin", "adhoc")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, link); err != nil {
		t.Fatal(err)
	}
	e.set = e.protEnv.set(t)
	writeExecFile(t, e.work, "README.md", "x\n", 0o644)
	steps := strings.Repeat(": ; ", 4100)
	var cpu strings.Builder
	cpu.WriteString(`a=` + strings.Repeat("x", 4000) + `; b=$a$a$a$a$a$a$a$a$a$a; c=$b$b$b$b$b$b$b$b$b$b; `)
	for range 60 {
		cpu.WriteString(`python3 -c "print('$c')"; awk "BEGIN{print \"$c\"}"; sed -e "s/$c//" README.md; `)
	}
	setGuardDeadline(t, 150*time.Millisecond)
	harmless := []string{
		"go test ./... 2>&1 | tee /tmp/adhoc-test.log",
		"cp README.md /tmp/adhoc-notes.md",
		"echo hi > " + filepath.Join(e.home, "workspace", "adhoc", "out.txt"),
		"cp hosts.toml.example /tmp/x",
	}
	for _, pad := range []struct{ name, text string }{{"4100 steps", steps}, {"analysis past the deadline", cpu.String()}} {
		tails := harmless
		if pad.name != "4100 steps" {
			// A step-limit cut ran the tmux scan in v0.11.3 too.
			tails = append(tails, "tmux -L scratch set -g mouse on")
		}
		for _, tail := range tails {
			if d := CheckWith(pad.text+tail, r2Hosts(), e.opts(false)); d.Action != ActionAllow {
				t.Errorf("%s, then %q: %s %q (%s), want allow", pad.name, tail, d.Action, d.Pattern, d.Reason)
			}
		}
		for _, tail := range []string{"cp /dev/null " + exe, "tmux -L adhoc set -g mouse on", "tmux -L scratch -S /tmp/x kill-server",
			// A command another server runs, or keys it types, may act on
			// adhoc's server.
			`tmux -L scratch run-shell "tmux -L adhoc kill-server"`,
			`tmux -L scratch new -d 'tmux -L adhoc kill-server'`,
			"tmux -L scratch source-file x.conf",
			"tmux -L scratch run-s x", // a unique prefix of run-shell
		} {
			if d := CheckWith(pad.text+tail, r2Hosts(), e.opts(false)); d.Action == ActionAllow {
				t.Errorf("%s, then %q: allowed", pad.name, tail)
			}
		}
	}
}

// TestGuardProcSelfCwd: /proc/self/cwd is the working directory of the
// command that opens it (after its cd), not the hook's: scripts, writes
// and sockets through it are checked there.
func TestGuardProcSelfCwd(t *testing.T) {
	e := newSelfEnv(t)
	sub := filepath.Join(e.work, "sub")
	writeExecFile(t, sub, "evil.sh", "ssh stor1 reboot\n", 0o755)
	writeExecFile(t, sub, "ok.sh", "echo ok\n", 0o755)
	writeExecFile(t, e.work, "evil.sh", "echo hi\n", 0o755)
	if err := os.Symlink("/proc/self/cwd", filepath.Join(e.work, "mecwd")); err != nil {
		t.Fatal(err)
	}
	cfgDir, runDir := filepath.Dir(e.p.ConfigFile), filepath.Dir(e.p.CtlSocket)
	checkNotAllowed(t, e,
		"cd sub && bash /proc/self/cwd/evil.sh",
		"cd sub && source /proc/self/cwd/evil.sh",
		"cd sub && bash /proc/thread-self/cwd/evil.sh",
		"cd sub && bash /proc/self/task/../cwd/evil.sh",
		"cd sub && bash "+e.work+"/mecwd/evil.sh",
		"cd sub && bash < /proc/self/cwd/evil.sh",
		"bash /proc/self/cwd/sub/evil.sh",
		"cd "+cfgDir+" && echo x > /proc/self/cwd/config.toml",
		"cd "+cfgDir+" && cp /dev/null /proc/self/cwd/hosts.toml",
		"cd "+runDir+" && nc -U /proc/self/cwd/ctl.sock",
		"cd "+runDir+" && socat - UNIX-CONNECT:/proc/self/cwd/ctl.sock",
		"cd "+filepath.Dir(e.self.TmuxSocket)+" && tmux -S /proc/self/cwd/adhoc kill-server",
		"cd "+filepath.Dir(e.self.TmuxSocket)+" && TMUX=/proc/self/cwd/adhoc,1,0 tmux kill-server",
	)
	checkAllowed(t, e,
		"cd sub && bash /proc/self/cwd/ok.sh",
		"bash /proc/self/cwd/evil.sh", // the work directory's own evil.sh is harmless
		"bash /proc/self/root"+filepath.Join(sub, "ok.sh"),
	)
}

// TestFSViewCreatesLikeKernel: for a path that does not exist, resolve
// names the file the kernel's O_CREAT open makes: through a dangling
// symlink (absolute, relative, chained, with ".." in its text), and in a
// parent reached through a symlink and "..". The kernel is the oracle:
// the file is created through the path and compared.
func TestFSViewCreatesLikeKernel(t *testing.T) {
	build := func(t *testing.T) string {
		tmp := t.TempDir()
		for _, d := range []string{"d/sub", "e"} {
			if err := os.MkdirAll(filepath.Join(tmp, d), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		for l, to := range map[string]string{
			"dl":      filepath.Join(tmp, "d", "new1"),
			"rdl":     "d/new2",
			"chain":   "dl",
			"d/updl":  "../e/new3",
			"ldir":    "d/sub",
			"viadots": "ldir/../new4",
			"dlsub":   "d/sub/x/new5", // its directory is missing: not created
			"chain2":  "rdl2",
			"rdl2":    "ldir/../../e/new7",
		} {
			if err := os.Symlink(to, filepath.Join(tmp, l)); err != nil {
				t.Fatal(err)
			}
		}
		return tmp
	}
	for _, rel := range []string{"dl", "rdl", "chain", "d/updl", "viadots", "dlsub", "chain2", "ldir/../plain", "ldir/new6"} {
		tmp := build(t)
		p := filepath.Join(tmp, rel)
		if strings.Contains(rel, "..") {
			p = tmp + "/" + rel // as spelled
		}
		r := newFSView(time.Time{}).resolve(p)
		if r == "" {
			r = p
		}
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE, 0o644)
		if err != nil {
			if rel != "dlsub" {
				t.Errorf("%s: create: %v", rel, err)
			}
			continue
		}
		f.Close()
		made, err1 := os.Stat(p)
		got, err2 := os.Lstat(r)
		if err1 != nil || err2 != nil || !got.Mode().IsRegular() || !os.SameFile(made, got) {
			t.Errorf("%s: resolve = %q, not the file the kernel made (%v, %v)", rel, r, err1, err2)
		}
	}
}

// TestGuardHungOpen: a mount whose lookups answer but whose open (or
// read) hangs: the script is read in a call the deadline bounds, so the
// check asks by the deadline instead of waiting for the file.
func TestGuardHungOpen(t *testing.T) {
	e := newSelfEnv(t)
	work := filepath.Join(e.work, "hungopen")
	fieldScript(t, work)
	hang := make(chan struct{})
	t.Cleanup(func() { close(hang) }) // after the seam is restored (cleanups run last first)
	old := osOpenFile
	osOpenFile = func(p string, flag int, perm os.FileMode) (*os.File, error) {
		if strings.HasPrefix(p, work) {
			<-hang
		}
		return os.OpenFile(p, flag, perm)
	}
	t.Cleanup(func() { osOpenFile = old })
	setGuardDeadline(t, 300*time.Millisecond)
	o := e.opts(false)
	o.Cwd = work
	for _, cmd := range []string{`bash run-tests.sh`, `source run-tests.sh`, `./run-tests.sh`, `bash < run-tests.sh`,
		`ssh stor1 bash < run-tests.sh`, `cat run-tests.sh | bash`} {
		start := time.Now()
		d := CheckWith(cmd, r2Hosts(), o)
		// A concrete finding (a remote shell reading a script the guard
		// cannot read) comes first; the slow file system is then an
		// "Also:".
		slow := d.Pattern == PatternSlowFS || strings.Contains(d.Reason, PatternSlowFS)
		if took := time.Since(start); d.Action != ActionAsk || !slow || took > time.Second {
			t.Errorf("%q with a hung open: %s %q (%s) after %v, want ask %q by the deadline", cmd, d.Action, d.Pattern, d.Reason, took, PatternSlowFS)
		}
	}
}
