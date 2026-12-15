package remote

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// fsView is one check's view of the file system. The path rules (adhoc's
// sockets, the guard's input files, copies) ask about the same few
// directories over and over: every argument of every command of a followed
// script is resolved against the working directory. On a network file
// system (sshfs, NFS) one lookup takes milliseconds and a missing name is
// not cached, so asking the kernel each time, one after another, turned an
// everyday script into thousands of round trips and a timed-out check
// (field case 2026-12-15: 3.4 to 21 ms per lookup on sshfs).
//
// fsView asks once per path and remembers the answer for the rest of the
// check, which sees the file system as one snapshot anyway. It answers a
// path under a directory it already knows is missing (ENOENT) or not a
// directory (ENOTDIR) without asking, as the kernel would. And before a
// script is checked it looks up the paths the script names (prefetch) in
// parallel, up to prefetchWidth at a time, so the round trips overlap; the
// check then takes those answers as it reaches them, and a lookup it needs
// that has not started yet starts at once, ahead of the queue. Every
// answer is the kernel's, or follows from a parent the kernel reported
// missing or not a directory: nothing is inferred from a directory listing
// (a listing may lack names a lookup finds: /proc thread ids,
// case-insensitive and 8.3 names, autofs keys, a stale sshfs listing).
//
// Every call the view makes runs in its own goroutine and is waited for
// at most until the check's deadline, so a slow or hung mount cannot hold
// the check. Once the deadline has passed it asks nothing more, and a path
// resolution that is still running stops (also one that only meets
// remembered answers): a call fails with errFSDeadline and expired is set
// whenever an answer is withheld, and the check then asks (budgetFinding)
// instead of trusting answers it did not get.
//
// A nil *fsView asks the file system every time, without a deadline.
type fsView struct {
	deadline time.Time
	expired  bool
	calls    atomic.Int64  // real file system calls made (prefetch included)
	waited   time.Duration // time the check spent waiting for the file system
	ticks    int           // resolution steps since the deadline was last looked at

	lstats map[string]fsResult
	stats  map[string]fsResult
	links  map[string]linkResult
	evals  map[string]linkResult // evalSymlinks results
	dirs   map[string]dirResult  // readDir results

	flights    map[string]*flight // prefetched lookups not taken yet
	queued     int                // paths prefetched so far
	sem        chan struct{}      // prefetchWidth slots
	seenScript map[prefetchKey]bool
	pending    []pendingPrefetch // relative words waiting for their directories to resolve
}

// pendingPrefetch is relative words of a script to prefetch in dirs, once
// a rule first needs the file system (flushPending): the directories'
// symlinks are resolved then, so a command no rule looks up a path for
// makes no lookup at all.
type pendingPrefetch struct {
	dirs, words []string
}

// prefetchKey is a script prefetched for the directories a relative path
// may be resolved in.
type prefetchKey struct {
	s    *shScript
	dirs string
}

type fsResult struct {
	fi  fs.FileInfo
	err error
}

type linkResult struct {
	s     string
	links int // symlinks followed (evalSymlinks)
	// proc: the walk followed a symlink under /proc (/dev/fd/N,
	// /dev/stdin, /proc/self/…): where it leads is the open file of the
	// process that resolves it, not its text, and the hook is not the
	// process that will run the command (ownDescriptor).
	proc bool
	// fd: the walk went into the descriptors of the process resolving it
	// (/proc/self/fd, reached from /dev/fd/N, /dev/stdin, …): at run time
	// the command's own (ownDescriptor), with fdRest the path after the
	// last "fd" directory ("/9"; "" after fdinfo): see ownFD.
	fd     bool
	fdRest string
	// cwd: the walk went into the working directory of the process
	// resolving it (/proc/self/cwd), with cwdRest the path after it: at
	// run time the command's working directory (ownCwd).
	cwd     bool
	cwdRest string
	// dots: "." or ".." after a directory, on which the kernel checks
	// search permission (the walk does not).
	dots bool
	err  error
}

// exact reports whether the walk's answer is the kernel's (statByWalk).
func (r linkResult) exact() bool { return !r.proc && !r.dots }

type dirResult struct {
	ents []fs.DirEntry
	err  error
}

// flight is an lstat started ahead of the check (prefetch). Its goroutine
// waits for the flight of the parent directory (when there is one) and
// for a prefetchWidth slot; whoever takes the flight first (state: its
// goroutine, or the check when it needs the answer before the flight has
// started) writes fi and err and closes done.
type flight struct {
	done   chan struct{}
	parent *flight
	state  atomic.Int32
	fi     fs.FileInfo
	err    error
}

const (
	flightQueued  int32 = iota // not started
	flightFlying               // taken by its goroutine
	flightClaimed              // taken by the check
)

// errFSDeadline is the error of a file system call the check no longer
// had time to make.
var errFSDeadline = errors.New("guard deadline passed before the file system answered")

const (
	// maxFSWalkLinks bounds the symlinks one resolution follows, as
	// filepath.EvalSymlinks does.
	maxFSWalkLinks = 255
	// maxKernelLinks is the kernel's bound (MAXSYMLINKS): a path through
	// more symlinks fails with ELOOP.
	maxKernelLinks = 40
	// maxPrefetch bounds the paths one check prefetches.
	maxPrefetch = 4096
	// fsTick: resolution steps between looks at the deadline (a walk over
	// remembered answers makes no call that would look).
	fsTick = 256
)

// prefetchWidth is how many prefetched lookups run at once (sshfs serves
// about ten FUSE requests at a time, NFS more); a variable for the tests.
var prefetchWidth = 16

// stuckDirs are the directories in which a lookup was still running when
// its check's deadline came (a hung mount), until it returns: shared by
// the checks of a long-lived process (the flow UI runs many), which start
// no prefetch under them, so lookups stuck there do not pile up check
// after check (each check's own lookup still asks once, at its deadline).
var stuckDirs struct {
	sync.Mutex
	n    map[string]int // stuck paths
	kids map[string]int // stuck paths per parent directory
}

// watchStuck marks p stuck if the lookup of p started now is still
// running at deadline; done ends the watch (and the mark). The path, not
// its directory: a dead mount's root hangs, while its parent is on a
// healthy file system.
func watchStuck(p string, deadline time.Time) (done func()) {
	if deadline.IsZero() {
		return func() {}
	}
	d := filepath.Clean(p) // the path itself: its parent may be on a healthy file system (a mount point's)
	var mu sync.Mutex
	marked, finished := false, false
	t := time.AfterFunc(time.Until(deadline), func() {
		mu.Lock()
		defer mu.Unlock()
		if finished {
			return
		}
		marked = true
		stuckDirs.Lock()
		if stuckDirs.n == nil {
			stuckDirs.n, stuckDirs.kids = map[string]int{}, map[string]int{}
		}
		if stuckDirs.n[d]++; stuckDirs.n[d] == 1 {
			stuckDirs.kids[filepath.Dir(d)]++
		}
		stuckDirs.Unlock()
	})
	return func() {
		t.Stop()
		mu.Lock()
		defer mu.Unlock()
		finished = true
		if marked {
			stuckDirs.Lock()
			if stuckDirs.n[d]--; stuckDirs.n[d] <= 0 {
				delete(stuckDirs.n, d)
				if stuckDirs.kids[filepath.Dir(d)]--; stuckDirs.kids[filepath.Dir(d)] <= 0 {
					delete(stuckDirs.kids, filepath.Dir(d))
				}
			}
			stuckDirs.Unlock()
		}
	}
}

// underStuck reports whether p or a directory above it is stuck, or two
// names in one directory on its path are (that file system hangs: a check
// naming many new files there must not hold a thread for each).
func underStuck(p string) bool {
	stuckDirs.Lock()
	defer stuckDirs.Unlock()
	if len(stuckDirs.n) == 0 {
		return false
	}
	for d := filepath.Clean(p); ; d = filepath.Dir(d) {
		// The path or a directory above it hung; or two names in the
		// directory it is in did (that directory's file system hangs).
		if stuckDirs.n[d] > 0 || stuckDirs.kids[filepath.Dir(d)] >= 2 {
			return true
		}
		if d == "/" || d == "." {
			return false
		}
	}
}

// The file system calls fsView makes (the tests count and slow them).
var (
	osLstat    = os.Lstat
	osStat     = os.Stat
	osReadlink = os.Readlink
	osReadDir  = os.ReadDir
	osOpenFile = os.OpenFile
)

// fileRead is what readFile read of a file.
type fileRead struct {
	fi   fs.FileInfo // of the open file
	data []byte      // its start (sniffBytes) and, unless stopped there, the rest
	// stopped: only the start was read: the caller's stop said so (a
	// compiled program), or the file's size does not fit.
	stopped bool
}

// errNotSame: the open file is not the regular file looked up.
var errNotSame = errors.New("not the file looked up")

// readFile opens the file real (without following a symlink, blocking on
// a FIFO or taking a controlling terminal), checks that it is the regular
// file want, and reads it: its start first, then, unless stop(start) or
// !fits(size), the rest. All of it is one call the deadline bounds, as
// every lookup is (do), so a mount that hangs on open or read does not
// hold the check: the call is left to finish on its own, and closes the
// file. stop and fits run in that call: they must not touch shared state.
func (v *fsView) readFile(real string, want fs.FileInfo, stop func([]byte) bool, fits func(int64) bool) (fileRead, error) {
	var r fileRead
	var rerr error
	open := osOpenFile // read here: the call may outlive this check
	call := func() {
		f, err := open(real, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW|syscall.O_NOCTTY, 0)
		if err != nil {
			rerr = err
			return
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil {
			rerr = err
			return
		}
		if !fi.Mode().IsRegular() || !os.SameFile(want, fi) {
			rerr = errNotSame
			return
		}
		r.fi = fi
		head := make([]byte, min(fi.Size(), sniffBytes))
		if _, err := io.ReadFull(f, head); err != nil {
			rerr = err
			return
		}
		r.data = head
		if (stop != nil && stop(head)) || !fits(fi.Size()) {
			r.stopped = true
			return
		}
		rest, err := io.ReadAll(io.LimitReader(f, fi.Size()-int64(len(head))))
		if err != nil {
			rerr = err
			return
		}
		r.data = append(head, rest...)
	}
	if v == nil {
		call()
		return r, rerr
	}
	if err := v.do("open", real, call); err != nil {
		return fileRead{}, err
	}
	return r, rerr
}

func newFSView(deadline time.Time) *fsView {
	return &fsView{deadline: deadline, lstats: map[string]fsResult{}, stats: map[string]fsResult{},
		links: map[string]linkResult{}, evals: map[string]linkResult{}, dirs: map[string]dirResult{},
		flights: map[string]*flight{}, sem: make(chan struct{}, prefetchWidth), seenScript: map[prefetchKey]bool{}}
}

// stopped reports whether the view has withheld an answer for the
// deadline (a nil view never does): loops over many paths stop then, and
// the check asks.
func (v *fsView) stopped() bool { return v != nil && v.expired }

func deadlineErr(op, p string) error { return &fs.PathError{Op: op, Path: p, Err: errFSDeadline} }

// do makes one real file system call in its own goroutine and waits for
// it at most until the deadline (a call blocked on a hung mount does not
// hold the check). call writes its results; they may be read only when
// do returns nil.
func (v *fsView) do(op, p string, call func()) error {
	if !v.allowed() {
		return deadlineErr(op, p)
	}
	start := time.Now()
	defer func() { v.waited += time.Since(start) }()
	done := make(chan error, 1)
	run := func() {
		defer func() {
			if x := recover(); x != nil {
				done <- &fs.PathError{Op: op, Path: p, Err: fmt.Errorf("file system call failed: %v", x)}
			}
		}()
		call()
		done <- nil
	}
	if v.deadline.IsZero() {
		run()
		return <-done
	}
	stop := watchStuck(p, v.deadline)
	go func() { defer stop(); run() }()
	t := time.NewTimer(time.Until(v.deadline))
	defer t.Stop()
	select {
	case err := <-done:
		return err
	case <-t.C:
		v.expired = true
		return deadlineErr(op, p)
	}
}

// safeLstat is lstat that returns an error instead of panicking (a panic
// in a prefetch goroutine would end the hook process, and its tool call
// would go unchecked).
func safeLstat(lstat func(string) (fs.FileInfo, error), p string) (fi fs.FileInfo, err error) {
	defer func() {
		if x := recover(); x != nil {
			fi, err = nil, &fs.PathError{Op: "lstat", Path: p, Err: fmt.Errorf("file system call failed: %v", x)}
		}
	}()
	return lstat(p)
}

// late reports whether the deadline has passed, and marks the view
// expired when it has.
func (v *fsView) late() bool {
	if v.expired {
		return true
	}
	if !v.deadline.IsZero() && time.Now().After(v.deadline) {
		v.expired = true
	}
	return v.expired
}

// allowed reports whether a real file system call may still be made.
func (v *fsView) allowed() bool {
	if v.late() {
		return false
	}
	v.calls.Add(1)
	return true
}

// tick is one step of a resolution: every fsTick steps it looks at the
// deadline, so a walk that only meets remembered answers (a symlink loop
// spelled 10,000 times) still stops.
func (v *fsView) tick() bool {
	if v.ticks++; v.ticks < fsTick {
		return !v.expired
	}
	v.ticks = 0
	return !v.late()
}

// known answers p from what is already known about its parent
// directories, as written: under a missing directory every path is
// missing, under a file that is neither a directory nor a symlink every
// path fails with ENOTDIR. ok is false when nothing is known, and for a
// path of PATH_MAX bytes or more (the kernel answers ENAMETOOLONG before
// it looks at any directory).
func (v *fsView) known(op, p string) (err error, ok bool) {
	if len(p) >= syscall.PathMax {
		return nil, false // the kernel refuses the whole path (ENAMETOOLONG)
	}
	for d := p; ; {
		i := strings.LastIndexByte(d, '/')
		if i <= 0 {
			return nil, false
		}
		d = d[:i]
		r, seen := v.lstats[d]
		if !seen {
			continue
		}
		switch {
		case r.err != nil && errors.Is(r.err, fs.ErrNotExist):
			return &fs.PathError{Op: op, Path: p, Err: syscall.ENOENT}, true
		case r.err != nil && errors.Is(r.err, syscall.ENOTDIR):
			return &fs.PathError{Op: op, Path: p, Err: syscall.ENOTDIR}, true
		case r.err == nil && r.fi.Mode()&fs.ModeSymlink == 0 && !r.fi.IsDir():
			return &fs.PathError{Op: op, Path: p, Err: syscall.ENOTDIR}, true
		case r.err == nil && r.fi.Mode()&fs.ModeSymlink != 0:
			// The path goes through a symlink: nothing more is known
			// from its parents.
			return nil, false
		}
		// An existing directory: look further up.
	}
}

// prefetch starts lstat of each absolute path in paths and of every
// directory on it, prefetchWidth at a time, unless it is answered
// already. A path waits for its parent directory's lookup and is not
// looked up under a missing directory or a file (as known), so the
// lookups go level by level. It does not wait: lstat takes the answer
// when the check reaches the path. A path of PATH_MAX bytes or more is not
// looked up (the kernel fails it with ENAMETOOLONG without asking the file
// system).
func (v *fsView) prefetch(paths []string) {
	if v == nil {
		return
	}
	lstat := osLstat // the goroutines must not read the test seam later
	for _, p := range paths {
		if !filepath.IsAbs(p) {
			continue
		}
		p = filepath.Clean(p)
		for i := 1; i <= len(p); i++ {
			if i < len(p) && p[i] != '/' {
				continue
			}
			q := p[:i]
			if q == "/" {
				continue
			}
			if len(q) >= syscall.PathMax {
				break
			}
			if _, ok := v.lstats[q]; ok {
				continue
			}
			if _, ok := v.flights[q]; ok {
				continue
			}
			if _, ok := v.known("lstat", q); ok {
				break // under a missing directory or a file
			}
			if underStuck(q) {
				break // a hung mount: lstat asks itself, once
			}
			if v.queued >= maxPrefetch || !v.deadline.IsZero() && time.Now().After(v.deadline) {
				return // too late to start: lstat finds out, if it is asked
			}
			v.queued++
			f := &flight{done: make(chan struct{})}
			if j := strings.LastIndexByte(q, '/'); j > 0 {
				f.parent = v.flights[q[:j]]
			}
			v.flights[q] = f
			go v.fly(q, f, lstat)
		}
	}
}

// fly runs flight f for p: after its parent's lookup, answered from it
// when the parent is missing or not a directory (as known), else lstat'ed
// in one of the prefetchWidth slots. It leaves a flight the check has
// claimed alone.
func (v *fsView) fly(p string, f *flight, lstat func(string) (fs.FileInfo, error)) {
	var timeout <-chan time.Time // the waits end at the deadline (a hung mount)
	if !v.deadline.IsZero() {
		t := time.NewTimer(time.Until(v.deadline))
		defer t.Stop()
		timeout = t.C
	}
	giveUp := func() {
		if f.state.CompareAndSwap(flightQueued, flightFlying) {
			f.err = deadlineErr("lstat", p)
			close(f.done)
		}
	}
	if pf := f.parent; pf != nil && len(p) < syscall.PathMax {
		select {
		case <-pf.done:
		case <-timeout:
			giveUp()
			return
		}
		var err error
		switch {
		case pf.err != nil && errors.Is(pf.err, errFSDeadline):
			err = errFSDeadline
		case pf.err != nil && errors.Is(pf.err, fs.ErrNotExist):
			err = syscall.ENOENT
		case pf.err != nil && errors.Is(pf.err, syscall.ENOTDIR),
			pf.err == nil && pf.fi.Mode()&fs.ModeSymlink == 0 && !pf.fi.IsDir():
			err = syscall.ENOTDIR
		}
		if err != nil {
			if f.state.CompareAndSwap(flightQueued, flightFlying) {
				f.err = &fs.PathError{Op: "lstat", Path: p, Err: err}
				close(f.done)
			}
			return
		}
	}
	if f.state.Load() != flightQueued {
		return
	}
	select {
	case v.sem <- struct{}{}:
	case <-timeout:
		giveUp()
		return
	}
	defer func() { <-v.sem }()
	if !f.state.CompareAndSwap(flightQueued, flightFlying) {
		return // the check took it while it waited for a slot
	}
	defer close(f.done)
	if !v.deadline.IsZero() && time.Now().After(v.deadline) {
		f.err = deadlineErr("lstat", p)
		return
	}
	v.calls.Add(1)
	stop := watchStuck(p, v.deadline)
	f.fi, f.err = safeLstat(lstat, p)
	stop()
}

// land waits for the prefetched lookup of p, at most until the deadline;
// one that has not started yet (queued behind other prefetched paths, or
// waiting for its parent) the check takes and starts at once. ok is false
// when there is none or the deadline came first (expired is set then).
func (v *fsView) land(p string) (r fsResult, ok bool) {
	f := v.flights[p]
	if f == nil {
		return r, false
	}
	if f.state.CompareAndSwap(flightQueued, flightClaimed) {
		if !v.allowed() {
			f.err = deadlineErr("lstat", p)
			close(f.done) // for the flights under it
			return r, false
		}
		lstat := osLstat
		go func() {
			defer close(f.done)
			stop := watchStuck(p, v.deadline)
			f.fi, f.err = safeLstat(lstat, p)
			stop()
		}()
	}
	start := time.Now()
	defer func() { v.waited += time.Since(start) }()
	select {
	case <-f.done:
	default:
		if v.deadline.IsZero() {
			<-f.done
			break
		}
		t := time.NewTimer(time.Until(v.deadline))
		select {
		case <-f.done:
			t.Stop()
		case <-t.C:
			v.expired = true
			return r, false
		}
	}
	delete(v.flights, p)
	if errors.Is(f.err, errFSDeadline) {
		v.expired = true
		return r, false
	}
	return fsResult{fi: f.fi, err: f.err}, true
}

// flushPending prefetches the pending relative words: the first lookup a
// rule makes needs the working directory resolved anyway.
func (v *fsView) flushPending() {
	ps := v.pending
	v.pending = nil
	for _, pp := range ps {
		var paths []string
		for _, d := range pp.dirs {
			if r, err := v.evalSymlinks(d); err == nil {
				d = r // the spelling the walk asks (and stat through it)
			} else if errors.Is(err, errFSDeadline) {
				return
			}
			for _, w := range pp.words {
				paths = append(paths, joinRaw(d, w))
			}
		}
		v.prefetch(paths)
	}
}

// lstat is os.Lstat, asked once per path.
func (v *fsView) lstat(p string) (fs.FileInfo, error) {
	if v == nil {
		return os.Lstat(p)
	}
	if len(v.pending) > 0 {
		v.flushPending()
	}
	if r, ok := v.lstats[p]; ok {
		return r.fi, r.err
	}
	if err, ok := v.known("lstat", p); ok {
		if !v.expired {
			v.lstats[p] = fsResult{err: err}
		}
		return nil, err
	}
	if r, ok := v.land(p); ok {
		v.lstats[p] = r
		return r.fi, r.err
	}
	var fi fs.FileInfo
	var err error
	lstat := osLstat
	if derr := v.do("lstat", p, func() { fi, err = lstat(p) }); derr != nil {
		return nil, derr
	}
	v.lstats[p] = fsResult{fi: fi, err: err}
	return fi, err
}

// stat is os.Stat, asked once per path. A path whose lstat shows no
// symlink, or failed, has the same answer without another call.
func (v *fsView) stat(p string) (fs.FileInfo, error) {
	if v == nil {
		return os.Stat(p)
	}
	if len(v.pending) > 0 {
		v.flushPending()
	}
	if r, ok := v.stats[p]; ok {
		return r.fi, r.err
	}
	if _, ok := v.flights[p]; ok {
		if _, err := v.lstat(p); errors.Is(err, errFSDeadline) {
			return nil, deadlineErr("stat", p)
		}
	}
	if r, ok := v.lstats[p]; ok && (r.err != nil || r.fi.Mode()&fs.ModeSymlink == 0) {
		if r.err != nil {
			var pe *fs.PathError
			if errors.As(r.err, &pe) {
				r.err = &fs.PathError{Op: "stat", Path: p, Err: pe.Err}
			}
		}
		v.stats[p] = r
		return r.fi, r.err
	}
	if err, ok := v.known("stat", p); ok {
		if !v.expired {
			v.stats[p] = fsResult{err: err}
		}
		return nil, err
	}
	if r, ok := v.statByWalk(p); ok {
		v.stats[p] = r
		return r.fi, r.err
	}
	var fi fs.FileInfo
	var err error
	stat := osStat
	if derr := v.do("stat", p, func() { fi, err = stat(p) }); derr != nil {
		return nil, derr
	}
	v.stats[p] = fsResult{fi: fi, err: err}
	return fi, err
}

// statByWalk answers stat(p) from the symlink walk of p, whose lookups
// are the ones prefetched (with the symlinks of the working directory
// resolved): the lstat of the path p resolves to, or the error the walk
// met. Only where the kernel's stat gives the same answer: an absolute
// path of fewer than PATH_MAX bytes, through at most maxKernelLinks
// symlinks, none under /proc (/proc/<pid>/fd/N and the like lead to the
// open file, not to their text), without "." or ".." after a directory,
// whose walk succeeded or failed with ENOENT or ENOTDIR (other errors,
// such as EACCES or a resolved path too long for one call, are asked).
func (v *fsView) statByWalk(p string) (fsResult, bool) {
	if !filepath.IsAbs(p) || len(p) >= syscall.PathMax {
		return fsResult{}, false
	}
	w := v.evalWalk(p)
	if w.links > maxKernelLinks || !w.exact() {
		return fsResult{}, false
	}
	r, err := w.s, w.err
	switch {
	case err == nil:
		fi, err := v.lstat(r)
		if err != nil || fi.Mode()&fs.ModeSymlink != 0 {
			return fsResult{}, false
		}
		return fsResult{fi: fi}, true
	case errors.Is(err, errFSDeadline):
		return fsResult{}, false
	case errors.Is(err, fs.ErrNotExist):
		return fsResult{err: &fs.PathError{Op: "stat", Path: p, Err: syscall.ENOENT}}, true
	case errors.Is(err, syscall.ENOTDIR):
		return fsResult{err: &fs.PathError{Op: "stat", Path: p, Err: syscall.ENOTDIR}}, true
	}
	return fsResult{}, false
}

// readlink is os.Readlink, asked once per path.
func (v *fsView) readlink(p string) (string, error) {
	if v == nil {
		return os.Readlink(p)
	}
	if len(v.pending) > 0 {
		v.flushPending()
	}
	if r, ok := v.links[p]; ok {
		return r.s, r.err
	}
	var s string
	var err error
	readlink := osReadlink
	if derr := v.do("readlink", p, func() { s, err = readlink(p) }); derr != nil {
		return "", derr
	}
	v.links[p] = linkResult{s: s, err: err}
	return s, err
}

// readDir is os.ReadDir, asked once per directory.
func (v *fsView) readDir(d string) ([]fs.DirEntry, error) {
	if v == nil {
		return os.ReadDir(d)
	}
	if len(v.pending) > 0 {
		v.flushPending()
	}
	if r, ok := v.dirs[d]; ok {
		return r.ents, r.err
	}
	if err, ok := v.known("open", d); ok {
		if !v.expired {
			v.dirs[d] = dirResult{err: err}
		}
		return nil, err
	}
	var ents []fs.DirEntry
	var err error
	readDir := osReadDir
	if derr := v.do("open", d, func() { ents, err = readDir(d) }); derr != nil {
		return nil, derr
	}
	v.dirs[d] = dirResult{ents: ents, err: err}
	return ents, err
}

// evalSymlinks is filepath.EvalSymlinks for an absolute path (the Unix
// walkSymlinks of the standard library, with its lstat and readlink calls
// asked through v and its result remembered). A relative path goes to
// filepath.EvalSymlinks unchanged.
func (v *fsView) evalSymlinks(path string) (string, error) {
	r := v.evalWalk(path)
	return r.s, r.err
}

// evalWalk is evalSymlinks with what the walk saw (linkResult).
func (v *fsView) evalWalk(path string) linkResult {
	if v == nil || !filepath.IsAbs(path) {
		s, err := filepath.EvalSymlinks(path)
		return linkResult{s: s, err: err, proc: true} // not looked at: not exact
	}
	if r, ok := v.evals[path]; ok {
		return r
	}
	r := v.walkSymlinks(path)
	if errors.Is(r.err, errFSDeadline) || len(path) >= syscall.PathMax {
		// Not an answer, or a path no call takes (canon of a very deep
		// path would keep every prefix): not remembered.
		return r
	}
	v.evals[path] = r
	return r
}

// walkSymlinks follows path/filepath's walkSymlinks (Unix: no volume
// names), so it resolves exactly as filepath.EvalSymlinks does: "." is
// skipped, ".." drops the last resolved component, every other component
// is lstat'ed, a non-directory before the end fails with ENOTDIR, and a
// symlink's target is spliced in (an absolute one restarts at "/").
func (v *fsView) walkSymlinks(path string) (w linkResult) {
	volLen := 1 // path is absolute: the leading "/"
	dest := "/"
	self := "" // /proc/<pid> of the process resolving the path, once /proc/self or /proc/thread-self is followed
	fail := func(err error) linkResult {
		w.s, w.err = "", err
		return w
	}
	for start, end := volLen, volLen; start < len(path); start = end {
		if !v.tick() {
			return fail(deadlineErr("lstat", path))
		}
		for start < len(path) && path[start] == '/' {
			start++
		}
		end = start
		for end < len(path) && path[end] != '/' {
			end++
		}
		switch {
		case end == start:
			continue // no more components (the loop condition ends it)
		case path[start:end] == ".":
			w.dots = w.dots || dest != "/"
			continue
		case path[start:end] == "..":
			w.dots = w.dots || dest != "/"
			r := len(dest) - 1
			for ; r >= volLen; r-- {
				if dest[r] == '/' {
					break
				}
			}
			if r < volLen || dest[r+1:] == ".." {
				if len(dest) > volLen {
					dest += "/"
				}
				dest += ".."
			} else {
				dest = dest[:r]
			}
			if w.fd && self != "" && atProcDir(dest, self) {
				w.fd, w.fdRest = false, "" // /proc/self/fd/..: back out of the descriptors
			}
			continue
		}
		if self != "" && atProcDir(dest, self) {
			// Where the walk is, whatever the spelling (task/.., "." or a
			// symlink to /proc/self/.): the process's own entries.
			switch path[start:end] {
			case "fd":
				w.fd, w.fdRest = true, path[end:]
			case "fdinfo":
				w.fd, w.fdRest = true, ""
			case "cwd":
				if !w.cwd {
					w.cwd, w.cwdRest = true, path[end:]
				}
			}
		}
		if len(dest) > 0 && dest[len(dest)-1] != '/' {
			dest += "/"
		}
		dest += path[start:end]
		fi, err := v.lstat(dest)
		if err != nil {
			return fail(err)
		}
		if fi.Mode()&fs.ModeSymlink == 0 {
			if !fi.Mode().IsDir() && end < len(path) {
				return fail(syscall.ENOTDIR)
			}
			continue
		}
		w.links++
		if w.links > maxFSWalkLinks {
			return fail(errors.New("EvalSymlinks: too many links"))
		}
		if dest == "/proc" || strings.HasPrefix(dest, "/proc/") {
			w.proc = true // a /proc magic link leads to the open file, not its text
		}
		link, err := v.readlink(dest)
		if err != nil {
			return fail(err)
		}
		if dest == "/proc/self" || dest == "/proc/thread-self" {
			pid, _, _ := strings.Cut(link, "/") // "<pid>", or "<pid>/task/<tid>"
			self = "/proc/" + pid
		}
		path = link + path[end:]
		if len(link) > 0 && link[0] == '/' {
			dest, end, volLen = "/", 1, 1
		} else {
			r := len(dest) - 1
			for ; r >= volLen; r-- {
				if dest[r] == '/' {
					break
				}
			}
			if r < volLen {
				dest = dest[:volLen]
			} else {
				dest = dest[:r]
			}
			end = 0
		}
	}
	w.s = filepath.Clean(dest)
	return w
}

// canon is canonPath with v's lookups: the path the kernel reaches for
// the absolute path p, the longest existing prefix resolved and the rest
// joined (ok false when that rest holds ".." or p is relative, or the
// deadline came first).
func (v *fsView) canon(p string) (c string, ok bool) {
	if !filepath.IsAbs(p) {
		return filepath.Clean(p), false
	}
	var rest []string // the names taken off cur, last first
	cur := p
	for {
		if v != nil && !v.tick() {
			return filepath.Clean(p), false
		}
		r, err := v.evalSymlinks(cur)
		if err == nil {
			if slices.Contains(rest, "..") {
				return filepath.Clean(p), false
			}
			slices.Reverse(rest)
			return filepath.Join(append([]string{r}, rest...)...), true
		}
		if errors.Is(err, errFSDeadline) {
			return filepath.Clean(p), false
		}
		dir, base := filepath.Split(cur)
		if len(dir) > 1 {
			dir = strings.TrimRight(dir, "/")
			if dir == "" {
				dir = "/"
			}
		}
		if base != "" {
			rest = append(rest, base)
		}
		if dir == "" || dir == cur {
			return filepath.Clean(p), false
		}
		cur = dir
	}
}

// sameFile reports whether a and b both exist and are the same file (a
// hard link or a path through symlinks): sameSocket with v's lookups.
func (v *fsView) sameFile(a, b string) bool {
	sa, err := v.stat(a)
	if err != nil {
		return false
	}
	sb, err := v.stat(b)
	return err == nil && os.SameFile(sa, sb)
}

// samePath is sameFilePath with v's lookups: equal once cleaned or
// resolved, or the same inode.
func (v *fsView) samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ca, okA := v.canon(a)
	cb, okB := v.canon(b)
	return okA && okB && ca == cb || v.sameFile(a, b)
}

// otherDir is otherDir with v's lookups: dir exists now as a real
// directory (not a symlink) that is not own.
func (v *fsView) otherDir(dir, own string) bool {
	if dir == own {
		return false
	}
	fi, err := v.lstat(dir)
	if err != nil || !fi.IsDir() {
		return false
	}
	if oi, err := v.stat(own); err == nil && os.SameFile(fi, oi) {
		return false
	}
	return true
}

// resolve is resolvePath with v's lookups: p with symlinks resolved, of p
// itself when it exists, else where creating it puts the file: in its
// parent directory resolved, or through a dangling symlink at its target
// ("" when that does not resolve or nothing changes). A ".." in p goes up
// from where the part before it resolves, as in the kernel (lk/../x is
// not x).
func (v *fsView) resolve(p string) string {
	r, err := v.evalSymlinks(p)
	if err != nil {
		if r = v.createdAt(p); r == "" {
			return ""
		}
	}
	if r == p {
		return ""
	}
	return r
}

// createdAt is the file that creating the missing path p makes, as the
// kernel's O_CREAT open does: the last name in its parent directory
// resolved, and when that name is a dangling symlink, its target (again
// in the target's parent, up to maxKernelLinks links). "" when a
// directory on the way does not resolve.
func (v *fsView) createdAt(p string) string {
	for range maxKernelLinks {
		dir, base := rawSplit(p)
		d, err := v.evalSymlinks(dir)
		if err != nil || base == "" {
			return ""
		}
		q := filepath.Join(d, base)
		fi, err := v.lstat(q)
		if err != nil || fi.Mode()&os.ModeSymlink == 0 {
			return q
		}
		link, err := v.readlink(q)
		if err != nil || link == "" {
			return ""
		}
		if !filepath.IsAbs(link) {
			link = joinRaw(d, link)
		}
		if r, err := v.evalSymlinks(link); err == nil {
			return r
		}
		p = link
	}
	return ""
}

// rawSplit splits the absolute path p into its parent directory as
// spelled (no lexical "..": the parent of lk/../x is lk/..) and its last
// name; one that is "." or ".." stays with the parent ("p", "").
func rawSplit(p string) (dir, base string) {
	t := strings.TrimRight(p, "/")
	i := strings.LastIndex(t, "/")
	if i < 0 || t[i+1:] == "." || t[i+1:] == ".." {
		return p, ""
	}
	if i == 0 {
		return "/", t[1:]
	}
	return t[:i], t[i+1:]
}

// madeAt is the path the kernel reaches for the absolute path p once the
// directories in it that are missing now are made as real directories
// (mkdir -p): each name is followed as the kernel does while it exists, a
// missing one is a new directory, and a ".." leaves that directory again
// (lk/../nd/../x is x in lk's parent; nd/../lk/../x is x in lk's target's
// parent). ok is false when a name cannot be followed (a dangling symlink,
// no permission, the deadline).
func (v *fsView) madeAt(p string) (string, bool) {
	if !filepath.IsAbs(p) {
		return "", false
	}
	cur := "/"        // resolved, existing
	var made []string // missing names under cur, made as directories
	for _, c := range strings.Split(p, "/") {
		switch {
		case c == "" || c == ".":
		case len(made) > 0 && c == "..":
			made = made[:len(made)-1]
		case len(made) > 0:
			made = append(made, c)
		case c == "..":
			cur = filepath.Dir(cur)
		default:
			q := joinRaw(cur, c)
			r, err := v.evalSymlinks(q)
			if err == nil {
				cur = r
				continue
			}
			if _, lerr := v.lstat(q); !errors.Is(lerr, fs.ErrNotExist) {
				return "", false // there, but not followed
			}
			made = append(made, c)
		}
	}
	return filepath.Join(append([]string{cur}, made...)...), true
}

// beforeLastDotDot splits the path p at its last ".." component: the part
// before it (as spelled) and the cleaned rest after it ("x/../a/b" →
// "x", "a/b"); ok is false when p has no "..".
func beforeLastDotDot(p string) (before, rest string, ok bool) {
	parts := strings.Split(p, "/")
	for k := len(parts) - 1; k >= 0; k-- {
		if parts[k] != ".." {
			continue
		}
		before = strings.Join(parts[:k], "/")
		if before == "" && strings.HasPrefix(p, "/") {
			before = "/"
		}
		rest = strings.TrimPrefix(path.Clean("/"+strings.Join(parts[k+1:], "/")), "/")
		return before, rest, true
	}
	return "", "", false
}

// hasDotDot reports whether the path p has a ".." component.
func hasDotDot(p string) bool {
	for _, c := range strings.Split(p, "/") {
		if c == ".." {
			return true
		}
	}
	return false
}

// atProcDir reports whether dest is the process directory self
// (/proc/<pid>) or one of its threads' (/proc/<pid>/task/<tid>).
func atProcDir(dest, self string) bool {
	if dest == self {
		return true
	}
	tid, ok := strings.CutPrefix(dest, self+"/task/")
	return ok && tid != "" && !strings.Contains(tid, "/")
}

// ownCwd reports whether the absolute path p leads into the working
// directory of the process that opens it (/proc/self/cwd/x, also through
// a symlink), and the rest of the path after it (x): at run time that is
// the command's working directory, not the hook's.
func (v *fsView) ownCwd(p string) (rest string, ok bool) {
	if !filepath.IsAbs(p) {
		return "", false
	}
	if v == nil {
		v = newFSView(time.Time{})
	}
	w := v.evalWalk(p)
	return strings.TrimLeft(w.cwdRest, "/"), w.cwd
}

// ownFD reports whether the absolute path p names a file descriptor of
// the process that opens it (/dev/fd/9, /proc/self/fd/9, /dev/stdin, …
// also through symlinks), and its number ("" when the path goes on past
// it or names fdinfo): what the command reads there is what its own
// descriptor is open on (fdText), not the hook's.
func (v *fsView) ownFD(p string) (n string, ok bool) {
	if !filepath.IsAbs(p) {
		return "", false
	}
	if v == nil {
		v = newFSView(time.Time{})
	}
	w := v.evalWalk(p)
	if !w.fd {
		return "", false
	}
	n = strings.TrimLeft(w.fdRest, "/")
	if first, _, _ := strings.Cut(n, "/"); first != "" && strings.Trim(first, "0123456789") != "" {
		// /dev/fd/tests (a script's cd "$(dirname "$0")" from /dev/fd/9):
		// no such descriptor, the open fails (ENOENT).
		return "", false
	}
	if n == "" || strings.Trim(n, "0123456789") != "" {
		return "", true
	}
	return n, true
}

// ownDescriptor reports whether the absolute path p leads into the
// descriptors of the process that opens it (/dev/fd/N, /dev/stdin,
// /proc/self/fd/N, a symlink to one): at run time it is the command's
// descriptor (a heredoc on fd 9), which the hook cannot look at.
func (v *fsView) ownDescriptor(p string) bool {
	if !filepath.IsAbs(p) {
		return false
	}
	if v == nil {
		v = newFSView(time.Time{})
	}
	return v.evalWalk(p).fd
}

// prefetchScript prefetches the paths script s (and every script nested
// in it) names, the way the rules resolve them: each literal argument and
// redirection target, and each part of an argument split at ":", "," and
// "=" (mentionCandidates), joined to the directories a relative path may
// be resolved in with their symlinks resolved (the spellings the symlink
// walk asks, and stat through it), once a rule first needs the file
// system (pendingPrefetch); for a program that makes
// links, also each relative argument's first name joined to the other
// arguments' paths and directories (selfLinkMention). Words no rule
// resolves are left out: assignments before a command, a command name
// without "/", and the arguments of programs that only inspect or print
// paths (selfInspectors). It runs once per script and set of directories,
// so again after a cd (prefetchAfterCd).
func (g *guardRun) prefetchScript(s *shScript) {
	v := g.fs
	if v == nil || s == nil || v.queued >= maxPrefetch {
		return
	}
	var dirs []string
	addDir := func(d string) {
		if filepath.IsAbs(d) && !contains(dirs, filepath.Clean(d)) {
			dirs = append(dirs, filepath.Clean(d))
		}
	}
	addDir(g.cwd)
	for _, d := range g.candidateDirs() {
		if len(dirs) >= 4 {
			break
		}
		addDir(d)
	}
	key := strings.Join(dirs, "\x00")
	if v.seenScript[prefetchKey{s, key}] {
		return
	}
	home, _ := os.UserHomeDir()
	var paths, rel []string // absolute paths; relative words (pendingPrefetch)
	// spell gives w as an absolute path, or as a word relative to the
	// directories ("" when it names nothing that can be looked up).
	spell := func(w string) string {
		switch {
		case w == "" || w == "-":
			return ""
		case filepath.IsAbs(w):
			return w
		case w == "~" || strings.HasPrefix(w, "~/"):
			if home == "" {
				return ""
			}
			return filepath.Join(home, w[1:])
		case strings.HasPrefix(w, "~"):
			return ""
		}
		return w
	}
	add := func(p string) {
		switch {
		case p == "":
		case filepath.IsAbs(p):
			paths = append(paths, p)
		case len(dirs) > 0:
			rel = append(rel, p)
		}
	}
	redirs := func(rs []*shRedir) {
		for _, r := range rs {
			if t, ok := r.target.lit(); ok && !strings.HasPrefix(r.op, "<<") {
				add(spell(t))
			}
		}
	}
	var walk func(s *shScript)
	walk = func(s *shScript) {
		if s == nil || v.seenScript[prefetchKey{s, key}] || len(paths)+len(rel)*len(dirs) > maxPrefetch {
			return
		}
		v.seenScript[prefetchKey{s, key}] = true
		for _, pl := range s.pipes {
			for _, el := range pl.elems {
				redirs(el.redirs)
				walk(el.sub)
				if el.cmd == nil {
					continue
				}
				redirs(el.cmd.redirs)
				for _, w := range el.cmd.words {
					for _, p := range w.parts {
						walk(p.sub)
					}
				}
				prefetchWords(el.cmd.words, spell, add)
			}
		}
	}
	walk(s)
	v.prefetch(paths)
	if len(rel) > 0 {
		v.pending = append(v.pending, pendingPrefetch{dirs: dirs, words: rel})
	}
}

// prefetchWords adds the paths a simple command's literal words name (see
// prefetchScript), as spell gives them.
func prefetchWords(ws []shWord, spell func(string) string, add func(string)) {
	i := 0
	for ; i < len(ws); i++ { // assignments before the command
		t, ok := ws[i].lit()
		if !ok || !isAssignment(t) {
			break
		}
	}
	if i == len(ws) {
		return
	}
	name, ok := ws[i].lit()
	if !ok {
		name = ""
	}
	if strings.Contains(name, "/") {
		add(spell(name))
	}
	if selfInspectors[filepath.Base(name)] {
		return
	}
	var args, spelled []string
	for _, w := range ws[i+1:] {
		t, ok := w.lit()
		if !ok || t == "" {
			continue
		}
		args = append(args, t)
		for _, c := range mentionCandidates(t) {
			add(spell(c))
		}
		if sp := spell(t); sp != "" {
			spelled = append(spelled, sp)
		}
	}
	if !linkMakers[filepath.Base(name)] || len(args) > 32 {
		return
	}
	for _, w := range args {
		if filepath.IsAbs(w) || strings.HasPrefix(w, "~") || strings.HasPrefix(w, "-") {
			continue
		}
		// The walk of such a joined path stops at its first missing
		// name: look up the first one.
		first, _, _ := strings.Cut(w, "/")
		for _, o := range spelled {
			add(joinRaw(filepath.Dir(o), first))
			add(joinRaw(o, first))
		}
	}
}

// isAssignment reports whether word t is a shell assignment (NAME=value).
func isAssignment(t string) bool {
	name, _, ok := strings.Cut(t, "=")
	if !ok || name == "" {
		return false
	}
	for i, r := range name {
		if r != '_' && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (i == 0 || r < '0' || r > '9') {
			return false
		}
	}
	return true
}

// prefetchAfterCd prefetches the script being checked again, for the
// directories a cd has just made the relative paths' (the working
// directory, or the ones it may be).
func (g *guardRun) prefetchAfterCd() {
	if g.fs != nil && len(g.curScripts) > 0 {
		g.prefetchScript(g.curScripts[len(g.curScripts)-1])
	}
}
