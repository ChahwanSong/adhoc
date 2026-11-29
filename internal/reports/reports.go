// Package reports finds the HTML reports Claude sessions write (spec
// §6.13): files under the configured report directories ([reports] dirs,
// default ~/reports), under reports/ in each session's cwd, and single
// files the daemon registers from PostToolUse(Write/Edit) of a *.html path.
// It extracts their metadata, serves them on a 127.0.0.1-only static server
// (server.go) and picks the command that opens one in a browser (open.go).
package reports

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// DefaultDirName is the report directory under $HOME (and the
	// per-session directory under each session's cwd).
	DefaultDirName = "reports"
	// MaxScanDepth is how many directory levels below a root Scan descends.
	MaxScanDepth = 3
	// MaxFilesPerRoot caps the reports Scan collects from one root, so a
	// huge tree cannot stall the daemon.
	MaxFilesPerRoot = 1000
	// MaxRegistered caps registered paths; the oldest registration is
	// dropped first.
	MaxRegistered = 500
	// MaxTitle is the longest title kept, in runes.
	MaxTitle = 200
	// titleScanBytes is how much of a file is read to find its <title>.
	titleScanBytes = 64 << 10
	// ScanTimeout bounds how long Scan waits for the walk of one root (a
	// session cwd on a hung network mount or a stalled /mnt/c). A root
	// that does not answer in time keeps its previous listing, and no
	// second walk of it starts until the first one returns.
	ScanTimeout = 3 * time.Second
)

// ErrNotReport is returned by Register for a path that is not an absolute
// path to an .html/.htm file.
var ErrNotReport = errors.New("reports: not an absolute .html path")

// Report is one report file.
type Report struct {
	// Path is the absolute, cleaned path (raw: run it through Clean before
	// drawing it).
	Path string
	// Title is the document's <title>, or its file name without extension
	// when it has none; already sanitized for drawing.
	Title   string
	Size    int64
	ModTime time.Time
	// Session is the adhoc session id that wrote (registered) the report or
	// whose cwd holds it; "" for reports found in configured directories.
	Session string
	// Registered is true when the report came from Register rather than a
	// directory scan.
	Registered bool
}

// Root is a directory whose reports are listed and served.
type Root struct {
	Dir     string // absolute, cleaned
	Session string // "" for configured directories
}

// IsReportPath reports whether p names an HTML file (.html or .htm, any
// case).
func IsReportPath(p string) bool {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".html", ".htm":
		return true
	}
	return false
}

// reportTools are the tools whose PostToolUse registers the file they wrote.
var reportTools = map[string]bool{"Write": true, "Edit": true, "MultiEdit": true}

// PathFromTool returns the report path a PostToolUse of tool on filePath
// (tool_input.file_path) produced, resolving a relative filePath against
// cwd. ok is false when the tool does not write files or the file is not
// HTML.
func PathFromTool(tool, filePath, cwd string) (string, bool) {
	if !reportTools[tool] || filePath == "" || !IsReportPath(filePath) || strings.ContainsRune(filePath, 0) {
		return "", false
	}
	if !filepath.IsAbs(filePath) {
		if !filepath.IsAbs(cwd) {
			return "", false
		}
		filePath = filepath.Join(cwd, filePath)
	}
	return filepath.Clean(filePath), true
}

// ExpandDirs turns configured directories into absolute, cleaned roots:
// "~" and "~/x" expand against home, relative or empty entries and "/" are
// dropped, duplicates removed. An empty dirs means the default ~/reports.
func ExpandDirs(dirs []string, home string) []string {
	if len(dirs) == 0 {
		if home == "" {
			return nil
		}
		dirs = []string{filepath.Join(home, DefaultDirName)}
	}
	var out []string
	for _, d := range dirs {
		d = strings.TrimSpace(d)
		switch {
		case d == "~":
			d = home
		case strings.HasPrefix(d, "~/"):
			if home == "" {
				continue
			}
			d = filepath.Join(home, d[2:])
		}
		if d, ok := cleanRoot(d); ok && !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	return out
}

// cleanRoot returns d cleaned when it may be a root: absolute, not "/",
// no NUL.
func cleanRoot(d string) (string, bool) {
	if !filepath.IsAbs(d) || strings.ContainsRune(d, 0) {
		return "", false
	}
	d = filepath.Clean(d)
	return d, d != "/"
}

type registration struct {
	session string
	seq     uint64 // registration order, for eviction
}

// Index tracks report roots and registered report files. It is safe for
// concurrent use (the daemon registers while the server reads).
type Index struct {
	mu         sync.Mutex
	dirs       []string          // configured roots
	sessions   map[string]string // session id -> cwd
	registered map[string]registration
	seq        uint64
	walks      map[Root]chan struct{} // root walks in flight (guarded by mu)
	last       map[Root][]Report      // last finished walk of each root (guarded by mu)
	regWalk    chan struct{}          // stat of the registered files in flight (guarded by mu)
	lastReg    map[string]Report      // last finished stat of the registered files (guarded by mu)

	tmu    sync.Mutex
	titles map[string]titleEntry // title cache by path (guarded by tmu)

	// walk lists one root; nil means (*Index).scanRoot (tests replace it).
	walk func(Root) []Report
	// lstat stats a registered file; nil means os.Lstat (tests replace it).
	lstat func(string) (fs.FileInfo, error)
	// scanTimeout overrides ScanTimeout (tests).
	scanTimeout time.Duration
}

// titleEntry caches the title of a file of a given size and mtime.
type titleEntry struct {
	size  int64
	mtime time.Time
	title string
}

// NewIndex returns an Index over the configured directories (see
// ExpandDirs; entries that are not valid roots are ignored).
func NewIndex(dirs []string) *Index {
	x := &Index{
		sessions: map[string]string{}, registered: map[string]registration{},
		walks: map[Root]chan struct{}{}, last: map[Root][]Report{}, titles: map[string]titleEntry{},
		lastReg: map[string]Report{},
	}
	x.SetDirs(dirs)
	return x
}

// SetDirs replaces the configured directories (config reload).
func (x *Index) SetDirs(dirs []string) {
	var clean []string
	for _, d := range dirs {
		if d, ok := cleanRoot(d); ok && !slices.Contains(clean, d) {
			clean = append(clean, d)
		}
	}
	x.mu.Lock()
	x.dirs = clean
	x.mu.Unlock()
}

// SetSessionDirs replaces the session id -> cwd map; each cwd contributes
// <cwd>/reports as a root tagged with its session.
func (x *Index) SetSessionDirs(cwds map[string]string) {
	m := make(map[string]string, len(cwds))
	for sid, cwd := range cwds {
		if sid != "" && filepath.IsAbs(cwd) {
			m[sid] = filepath.Clean(cwd)
		}
	}
	x.mu.Lock()
	x.sessions = m
	x.mu.Unlock()
}

// Register records a report file written by session (the daemon calls it
// for PostToolUse of Write/Edit on an .html path, see PathFromTool). The
// file need not exist yet; Scan skips and forgets missing files.
// Re-registering a path updates its session.
func (x *Index) Register(path, session string) error {
	if !filepath.IsAbs(path) || !IsReportPath(path) || strings.ContainsRune(path, 0) {
		return fmt.Errorf("%w: %q", ErrNotReport, path)
	}
	path = filepath.Clean(path)
	x.mu.Lock()
	defer x.mu.Unlock()
	x.seq++
	x.registered[path] = registration{session: session, seq: x.seq}
	for len(x.registered) > MaxRegistered {
		var oldest string
		var min uint64
		for p, r := range x.registered {
			if oldest == "" || r.seq < min {
				oldest, min = p, r.seq
			}
		}
		delete(x.registered, oldest)
	}
	return nil
}

// Unregister forgets a registered path.
func (x *Index) Unregister(path string) {
	x.mu.Lock()
	delete(x.registered, filepath.Clean(path))
	x.mu.Unlock()
}

// Registered returns the registered paths, sorted.
func (x *Index) Registered() []string {
	x.mu.Lock()
	defer x.mu.Unlock()
	out := make([]string, 0, len(x.registered))
	for p := range x.registered {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

// Roots returns the configured directories followed by <cwd>/reports of
// each session (sorted by session id; a directory shared by several
// sessions is tagged with the first).
func (x *Index) Roots() []Root {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.rootsLocked()
}

func (x *Index) rootsLocked() []Root {
	roots := make([]Root, 0, len(x.dirs)+len(x.sessions))
	seen := map[string]bool{}
	for _, d := range x.dirs {
		seen[d] = true
		roots = append(roots, Root{Dir: d})
	}
	sids := make([]string, 0, len(x.sessions))
	for sid := range x.sessions {
		sids = append(sids, sid)
	}
	slices.Sort(sids)
	for _, sid := range sids {
		d, ok := cleanRoot(filepath.Join(x.sessions[sid], DefaultDirName))
		if !ok || seen[d] {
			continue
		}
		seen[d] = true
		roots = append(roots, Root{Dir: d, Session: sid})
	}
	return roots
}

// target is where a request path is opened: the file rel inside dir. A
// registered file is confined to its own directory; any other path to
// the root it lies under.
type target struct {
	dir, rel   string
	registered bool
	root       Root // the root (not for a registered file)
}

// resolve maps a clean absolute request path to the directory to confine
// the open to and the path relative to it. A registered file is confined
// to its own directory and may only open its own name; any other path must
// lie under a root, the longest matching root winning. No component of the
// relative part may start with "." (no dotfiles, no "..").
func (x *Index) resolve(p string) (target, bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if _, reg := x.registered[p]; reg {
		return target{dir: filepath.Dir(p), rel: filepath.Base(p), registered: true}, true
	}
	var t target
	for _, r := range x.rootsLocked() {
		rest, found := strings.CutPrefix(p, r.Dir+"/")
		if !found || rest == "" || len(r.Dir) <= len(t.dir) {
			continue
		}
		t = target{dir: r.Dir, rel: rest, root: r}
	}
	if t.dir == "" {
		return target{}, false
	}
	for _, seg := range strings.Split(t.rel, "/") {
		if seg == "" || strings.HasPrefix(seg, ".") {
			return target{}, false
		}
	}
	return t, true
}

// open opens the directory t is confined to as an os.Root. A root's
// directory is first resolved with realDir, so a symlinked root cannot
// widen the confinement beyond what realDir allows.
func (t target) open() (*os.Root, error) {
	dir := t.dir
	if !t.registered {
		real, ok := realDir(t.root)
		if !ok {
			return nil, fs.ErrNotExist
		}
		dir = real
	}
	return os.OpenRoot(dir)
}

// realDir returns the directory root r is scanned and served from; ok is
// false when it must not be used. A root that is not a symlink is its own
// directory. A configured root may be a symlink to a directory (the user
// chose it, e.g. ~/reports -> /mnt/c/Users/me/reports): it resolves to
// the link's target. A session root (<cwd>/reports) comes with whatever
// the repository ships, so a symlinked one is used only when it resolves
// to a directory strictly below the session's cwd and outside its dot
// directories (reports -> docs/reports), never to the cwd itself, a
// parent of it, .git or anywhere else.
func realDir(r Root) (string, bool) {
	fi, err := os.Lstat(r.Dir)
	if err != nil {
		return "", false
	}
	if fi.Mode()&fs.ModeSymlink == 0 {
		return r.Dir, fi.IsDir()
	}
	real, err := filepath.EvalSymlinks(r.Dir)
	if err != nil {
		return "", false
	}
	if st, err := os.Stat(real); err != nil || !st.IsDir() {
		return "", false
	}
	if r.Session == "" {
		return real, real != "/"
	}
	cwd, err := filepath.EvalSymlinks(filepath.Dir(r.Dir))
	if err != nil {
		return "", false
	}
	below, ok := strings.CutPrefix(real, strings.TrimSuffix(cwd, "/")+"/")
	if !ok {
		return "", false
	}
	// Not into a dot directory either (reports -> .git would serve the
	// repository's config).
	for _, seg := range strings.Split(below, "/") {
		if strings.HasPrefix(seg, ".") {
			return "", false
		}
	}
	return real, true
}

// Scan lists every report: .html/.htm files up to MaxScanDepth levels below
// each root (dot directories and files and symlinks are skipped; a
// symlinked root is followed only as realDir allows), plus the registered
// files that still exist as regular files (missing ones are forgotten).
// Titles are cached by path, size and mtime. Each root and the registered
// set are read in their own goroutine, and Scan waits at most ScanTimeout
// for all of them: one that does not answer in time keeps its previous
// listing. Each path appears once; a registered file keeps its
// registering session. The result is sorted newest first, then by path.
func (x *Index) Scan() []Report {
	x.mu.Lock()
	roots := x.rootsLocked()
	reg := make(map[string]registration, len(x.registered))
	for p, r := range x.registered {
		reg[p] = r
	}
	x.mu.Unlock()

	timeout := x.scanTimeout
	if timeout <= 0 {
		timeout = ScanTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	expired := ctx.Done()

	regDone := x.startRegistered(reg)
	byPath := map[string]Report{}
	for _, reps := range x.walkRoots(roots, expired) {
		for _, rep := range reps {
			if _, dup := byPath[rep.Path]; !dup {
				byPath[rep.Path] = rep
			}
		}
	}
	select {
	case <-regDone:
	case <-expired:
	}

	x.mu.Lock()
	for p, r := range reg {
		// Only what the latest finished stat saw as a regular file; a
		// path it found missing has also been forgotten by it.
		found, ok := x.lastReg[p]
		if !ok {
			continue
		}
		rep, ok := byPath[p]
		if !ok {
			rep = found
		}
		rep.Session, rep.Registered = r.session, true
		byPath[p] = rep
	}
	x.mu.Unlock()

	x.pruneTitles(byPath)
	out := make([]Report, 0, len(byPath))
	for _, r := range byPath {
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b Report) int {
		if c := b.ModTime.Compare(a.ModTime); c != 0 {
			return c
		}
		return strings.Compare(a.Path, b.Path)
	})
	return out
}

// startRegistered stats the registered files reg in a goroutine (a
// registered file is often on /mnt/c, which can stall) and returns a
// channel closed when it is done. When the stat of an earlier Scan is
// still running, no second one starts and its channel is returned. The
// finished stat replaces lastReg with the regular files it found and
// forgets the registrations whose files are missing.
func (x *Index) startRegistered(reg map[string]registration) <-chan struct{} {
	lstat := x.lstat
	if lstat == nil {
		lstat = os.Lstat
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.regWalk != nil {
		return x.regWalk
	}
	ch := make(chan struct{})
	x.regWalk = ch
	go func() {
		found := make(map[string]Report, len(reg))
		var gone []string
		for p := range reg {
			// Lstat: a registered symlink is neither listed nor served.
			fi, err := lstat(p)
			if err != nil || !fi.Mode().IsRegular() {
				if errors.Is(err, fs.ErrNotExist) {
					gone = append(gone, p)
				}
				continue
			}
			found[p] = x.newReport(p, fi)
		}
		x.mu.Lock()
		for _, p := range gone {
			if r, ok := x.registered[p]; ok && r.seq == reg[p].seq {
				delete(x.registered, p)
			}
		}
		x.lastReg = found
		x.regWalk = nil
		x.mu.Unlock()
		close(ch)
	}()
	return ch
}

// walkRoots lists every root, each walk in its own goroutine, and waits
// for them until expired is closed. A root whose walk has not returned by
// then (or is still running from an earlier Scan) contributes its previous
// listing; its walk finishes, or stays blocked, on its own, and no other
// walk of it starts meanwhile.
func (x *Index) walkRoots(roots []Root, expired <-chan struct{}) [][]Report {
	walk := x.walk
	if walk == nil {
		walk = x.scanRoot
	}
	x.mu.Lock()
	waits := make([]chan struct{}, len(roots))
	for i, root := range roots {
		if ch, busy := x.walks[root]; busy {
			waits[i] = ch
			continue
		}
		ch := make(chan struct{})
		x.walks[root], waits[i] = ch, ch
		go func() {
			reps := walk(root)
			x.mu.Lock()
			x.last[root] = reps
			delete(x.walks, root)
			x.mu.Unlock()
			close(ch)
		}()
	}
	x.mu.Unlock()

wait:
	for _, ch := range waits {
		select {
		case <-ch:
		case <-expired:
			break wait
		}
	}

	x.mu.Lock()
	defer x.mu.Unlock()
	keep := make(map[Root]bool, len(roots))
	out := make([][]Report, 0, len(roots))
	for _, root := range roots {
		keep[root] = true
		out = append(out, x.last[root])
	}
	for root := range x.last {
		if !keep[root] {
			delete(x.last, root)
		}
	}
	return out
}

// scanRoot walks one root without following symlinks below it. The root
// itself is resolved with realDir (a configured root may be a symlink to
// its real directory); reported paths stay under root.Dir, so they match
// what resolve accepts.
func (x *Index) scanRoot(root Root) []Report {
	real, ok := realDir(root)
	if !ok {
		return nil
	}
	var out []Report
	_ = filepath.WalkDir(real, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == real {
				return fs.SkipAll
			}
			return nil // unreadable entry: skip it, keep walking
		}
		if p == real {
			if !d.IsDir() {
				return fs.SkipAll
			}
			return nil
		}
		rel := strings.TrimPrefix(p, real+"/")
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if strings.Count(rel, "/") >= MaxScanDepth-1 {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || !IsReportPath(p) {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		rep := x.newReport(filepath.Join(root.Dir, rel), fi)
		rep.Session = root.Session
		out = append(out, rep)
		if len(out) >= MaxFilesPerRoot {
			return fs.SkipAll
		}
		return nil
	})
	return out
}

// newReport describes the report at p; its title comes from the cache
// while the file's size and mtime are unchanged.
func (x *Index) newReport(p string, fi fs.FileInfo) Report {
	size, mtime := fi.Size(), fi.ModTime()
	x.tmu.Lock()
	e, ok := x.titles[p]
	x.tmu.Unlock()
	if !ok || e.size != size || !e.mtime.Equal(mtime) {
		e = titleEntry{size: size, mtime: mtime, title: readTitle(p)}
		x.tmu.Lock()
		x.titles[p] = e
		x.tmu.Unlock()
	}
	return Report{Path: p, Title: e.title, Size: size, ModTime: mtime}
}

// pruneTitles drops cached titles of files no longer listed.
func (x *Index) pruneTitles(listed map[string]Report) {
	x.tmu.Lock()
	defer x.tmu.Unlock()
	for p := range x.titles {
		if _, ok := listed[p]; !ok {
			delete(x.titles, p)
		}
	}
}

// readTitle returns the sanitized <title> of the HTML file at p, or its
// base name without extension. The file is opened non-blocking (a FIFO
// named x.html must not hang the scan) and at most titleScanBytes are read.
func readTitle(p string) string {
	fallback := Clean(strings.TrimSuffix(filepath.Base(p), filepath.Ext(p)))
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return fallback
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return fallback
	}
	b, err := io.ReadAll(io.LimitReader(f, titleScanBytes))
	if err != nil {
		return fallback
	}
	if t := ExtractTitle(b); t != "" {
		return t
	}
	return fallback
}

// ExtractTitle returns the sanitized, entity-decoded text of the first
// <title> element in doc, clipped to MaxTitle runes; "" when there is none.
func ExtractTitle(doc []byte) string {
	// ASCII-only lowering keeps byte offsets aligned with doc (Unicode
	// lowering changes lengths, e.g. for invalid UTF-8).
	lb := make([]byte, len(doc))
	for k, c := range doc {
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		lb[k] = c
	}
	lower := string(lb)
	i := 0
	for {
		j := strings.Index(lower[i:], "<title")
		if j < 0 {
			return ""
		}
		i += j + len("<title")
		// "<title>" or "<title attr...>", not "<titles>".
		if i < len(lower) && (lower[i] == '>' || isHTMLSpace(lower[i])) {
			break
		}
	}
	gt := strings.IndexByte(lower[i:], '>')
	if gt < 0 {
		return ""
	}
	start := i + gt + 1
	end := strings.Index(lower[start:], "</title")
	if end < 0 {
		return ""
	}
	return clip(Clean(html.UnescapeString(string(doc[start:start+end]))), MaxTitle)
}

func isHTMLSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '/'
}

// Clean makes external text (titles, file paths) safe to draw in the
// terminal: invalid UTF-8 is replaced, whitespace runs (including line and
// paragraph separators) become one space, and control characters (C0, DEL,
// C1, so no escape sequences survive) and bidi/format characters that
// could reorder or hide text are dropped. The result is trimmed.
func Clean(s string) string {
	s = strings.ToValidUTF8(s, string(utf8.RuneError))
	var b strings.Builder
	b.Grow(len(s))
	space := false
	for _, r := range s {
		switch {
		case unicode.IsSpace(r) || r == '\u2028' || r == '\u2029':
			if !space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			space = true
			continue
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r):
			continue
		}
		b.WriteRune(r)
		space = false
	}
	return strings.TrimRight(b.String(), " ")
}

// clip cuts s to at most n runes, ending with "…" when it was cut.
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}
