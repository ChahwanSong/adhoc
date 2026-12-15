package remote

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"
)

// This file makes the guard follow local files a command line runs (plan
// v0.10 Task 1, D1): `bash fix.sh`, `./fix.sh`, `source fix.sh`, `.
// fix.sh`, `python3 fix.py`, also behind the wrappers run() unwraps. A
// shell script is evaluated with the same rules as a typed command line,
// up to maxScriptDepth files deep; an interpreter script, an oversized
// shell script or one nested deeper gets a text scan (textScan). Reasons
// name where a finding is ("fix.sh:3 → lib/inner.sh:7"), never what the
// line says.

const (
	// maxScriptDepth bounds how many local script files deep the guard
	// evaluates (a script running a script running a script); a deeper
	// file gets the text scan instead.
	maxScriptDepth = 3
	// maxScanFile is the largest local script the guard scans as text
	// (larger than maxLocalScript, which is evaluated); larger files keep
	// the policy for programs the guard cannot read.
	maxScanFile = 1 << 20
	// maxScanFileBytes bounds the bytes read for text scans per check.
	maxScanFileBytes = 2 << 20
	// maxExecDirs bounds the candidate working directories tracked
	// through cd (execDirs); more make relative script names unknown.
	maxExecDirs = 8
	// sniffBytes is how much of a file decides whether it is binary.
	sniffBytes = 8 << 10
)

// scriptKind is how the guard treats a local file that is run.
type scriptKind uint8

const (
	scriptShell  scriptKind = iota // evaluated like a typed command line
	scriptInterp                   // python, perl, ...: text scan
	scriptBinary                   // a program: left to the rules for its name
)

// execVia says how a local file is started.
type execVia uint8

const (
	viaPath   execVia = iota // ./x, dir/x, /abs/x: the kernel picks the interpreter (shebang)
	viaShell                 // bash FILE: a new shell reads it
	viaSource                // source FILE, . FILE: the current shell reads it
	viaInterp                // python3 FILE, perl FILE, ...
)

// scriptFrame is a local script being evaluated or scanned.
type scriptFrame struct {
	abs     string // symlink-resolved path (cycle detection)
	path    string // the path it was run by ("" for a process substitution): its $0
	shown   string // how reasons name it
	text    string
	root    *shScript // the parsed script (nil for a text scan)
	line    int       // line of the command being evaluated (1-based, 0 = unknown)
	lineOff int       // byte offset line was computed for
	args    string    // an interpreter script's arguments (hosts named there count for textScan)
	interp  bool      // an interpreter script (findings: finding.interp)
	lang    string    // the interpreter family it was run by (python3 x: "python"; "" = its shebang decides)
	// safePath: run by python -I (pySafePath), so neither its
	// directory nor the cwd is on sys.path (pyResolver).
	safePath bool

	funcs       []string // functions this script defined (defineFunc)
	unnamedCall bool     // it ran a program the guard cannot name: its functions count as called
}

// python reports an interpreter script that is Python program text: run
// by python, or (run by path) with a python shebang.
func (f *scriptFrame) python() bool {
	if f.lang != "" {
		return f.lang == "python"
	}
	return strings.HasPrefix(f.text, "#!") && strings.Contains(firstLine(f.text), "python") && !pyShebangInteractive(f.text)
}

// setOff moves the frame's current line to the byte offset off of its
// text (pipelines are visited in order, so this counts incrementally).
func (f *scriptFrame) setOff(off int) {
	off = min(max(off, 0), len(f.text))
	if off < f.lineOff || f.line == 0 {
		f.line, f.lineOff = 1, 0
	}
	f.line += strings.Count(f.text[f.lineOff:off], "\n")
	f.lineOff = off
}

// scriptLoc is the location of the command being evaluated inside
// followed local scripts ("" on the command line itself).
func (g *guardRun) scriptLoc() string {
	if len(g.scripts) == 0 {
		return ""
	}
	parts := make([]string, 0, len(g.scripts))
	for _, f := range g.scripts {
		if f.line > 0 {
			parts = append(parts, fmt.Sprintf("%s:%d", f.shown, f.line))
		} else {
			parts = append(parts, f.shown)
		}
	}
	return strings.Join(parts, " → ")
}

// frameFor returns the innermost script frame when s is its root script.
func (g *guardRun) frameFor(s *shScript) *scriptFrame {
	if n := len(g.scripts); n > 0 && g.scripts[n-1].root == s {
		return g.scripts[n-1]
	}
	return nil
}

// readKind is what reading a local file for execution gave.
type readKind uint8

const (
	readText    readKind = iota // content to evaluate (at most maxLocalScript bytes)
	readScan                    // a larger text file: text scan only
	readBinary                  // an ELF header (a compiled program)
	readMissing                 // no such file
	readBudget                  // the per-check byte budget ran out
	readUnknown                 // anything else (why says what)
)

type execRead struct {
	text  string
	kind  readKind
	why   string
	real  string // symlink-resolved path
	stale bool   // an earlier command on the line may have changed the file
	// opaque: what is read is chosen when the command runs (a descriptor
	// the guard cannot resolve, a path through a link the line makes).
	opaque bool
}

// readExec reads the local file abs that the command line runs: what the
// line itself wrote there (recordWrites), else the file on disk. Unlike
// readLocalWhy, disk content is used even after an earlier command may
// have changed the file (stale): asking about the current content can
// only add prompts, and the caller also applies the unknown-script policy.
func (g *guardRun) readExec(abs string) execRead {
	if n, own := g.fs.ownFD(abs); own {
		// /dev/fd/9: what the command's descriptor is open on; after a
		// cd the guard cannot pin down, the file in each directory it
		// may be in (partialReads), as for a script named directly.
		mark := len(g.partialReads)
		text, ok, why, key := g.fdText(n)
		if !ok && len(g.partialReads) > mark {
			text, ok, key = joinTexts(g.partialReads[mark:]), true, "partial"
		}
		g.partialReads = g.partialReads[:mark]
		switch {
		case ok:
			return execRead{kind: readText, text: text, real: "/dev/fd/" + n + "\x00" + key}
		case why == whyMissing:
			return execRead{kind: readMissing}
		}
		// A descriptor the guard cannot resolve asks; one open on a known
		// source whose text is unknown (a program's output, a dynamic
		// here-string or file name) is like that source read on stdin.
		return execRead{kind: readUnknown, why: why, opaque: why == whyFDUnknown}
	}
	spelled := abs
	m, unknown := g.mapDotDot(abs)
	if unknown {
		return execRead{kind: readUnknown, why: whyUnreadable, opaque: true}
	}
	abs = m // where the kernel opens it (made on the line: mkdir -p out && bash out/../x)
	stale := g.fsGen != 0
	// alts: what the line may have put at the name instead of what is on
	// disk; both are read when the guard cannot tell which one runs.
	var alts []execRead
	if ft, ok := g.written[filepath.Clean(spelled)]; ok {
		same := g.spellingOf(ft.path, spelled)
		switch {
		case same != spellOther && ft.gen == g.fsGen && !ft.known && ft.text != "":
			// cat x > y.sh after a cd the guard cannot name: x as read in
			// the directories it knows, and the disk file.
			alts = append(alts, execRead{text: ft.text, kind: readText, real: abs})
			stale = true
		case same == spellOther || ft.gen != g.fsGen || !ft.known:
			stale = true // another file of the same cleaned name, or changed since
		default:
			if ft.tainted {
				g.noteLocal(abs)
			}
			r := execRead{text: ft.text, kind: readText, real: abs}
			if same == spellSame && !ft.maybe {
				return r
			}
			alts = append(alts, r) // written there, or the name is another file: both
		}
	}
	visited := map[string]bool{}
	for hops := 0; len(alts) == 0; hops++ {
		key := filepath.Clean(spelled)
		src, ok := g.copies[key]
		if !ok || visited[key] {
			break // no copy, or a cycle (cp x x.bak && cp x.bak x): the file on disk
		}
		visited[key] = true
		if hops >= 64 {
			return execRead{kind: readBudget, why: whyBudget, stale: true}
		}
		same := g.spellingOf(g.copySpell[key], spelled)
		if same == spellOther {
			stale = true
			break
		}
		if alt := g.copyAlt[key]; len(alt) > 1 || same == spellMaybe {
			// One of several sources (a cd the guard cannot pin down),
			// or the name may be another file: each source, and the file
			// on disk.
			if len(alt) <= 1 {
				alt = []string{src}
			}
			alts = append(alts, g.readExecAlt(alt))
			stale = true
			break
		}
		abs, stale = src, true // copied earlier on the line: its source is what runs
		spelled = src
		m, unknown := g.mapDotDot(src)
		if unknown {
			// ln -s X lk && cp lk/../x.sh y.sh: chosen when cp runs.
			return execRead{kind: readUnknown, why: whyUnreadable, opaque: true, stale: true}
		}
		abs = m
	}
	if len(alts) == 0 {
		// ln -sfn releases/v2 current && ./current/run.sh, cp -r src dst
		// && bash dst/x.sh: the file in what the line puts above the
		// path, and the one there now (the copy may fail).
		if srcs := g.underMade(spelled, abs); len(srcs) > 0 {
			alts = append(alts, g.readExecAlt(srcs))
			stale = true
		}
	}
	r, ok := g.execCache[abs]
	if !ok {
		r = g.readExecDisk(abs)
		if g.execCache == nil {
			g.execCache = map[string]execRead{}
		}
		g.execCache[abs] = r
	}
	if r.kind == readText || r.kind == readScan {
		g.noteLocal(abs)
	}
	r.stale = stale
	if len(alts) > 0 {
		return joinReads(append(alts, r))
	}
	return r
}

// joinReads is one read of the texts of rs, any of which may be what
// runs: missing and binary files add nothing; one that cannot be read
// makes the result stale (the caller applies the unknown-script policy
// too), or is the result when nothing can be read.
func joinReads(rs []execRead) execRead {
	var texts, reals []string
	out := execRead{kind: readMissing}
	var other *execRead
	seen := map[string]bool{} // a chain of copies reaches the same file many times
	for i := range rs {
		r := rs[i]
		out.stale = out.stale || r.stale
		switch r.kind {
		case readText, readScan:
			if out.kind != readScan {
				out.kind = r.kind
			}
			if k := r.real + "\x00" + r.text; seen[k] {
				continue
			} else {
				seen[k] = true
			}
			texts = append(texts, r.text)
			reals = append(reals, r.real)
		case readMissing, readBinary:
		default:
			// One that was not checked, or is chosen at run time, wins.
			if other == nil || r.strong() && !other.strong() {
				other = &rs[i]
			}
		}
	}
	if other != nil && other.strong() {
		o := *other
		o.stale = true
		return o
	}
	if len(texts) == 0 {
		if other != nil {
			o := *other
			o.stale = o.stale || out.stale
			return o
		}
		return out
	}
	if other != nil {
		out.stale = true
	}
	out.text = strings.Join(texts, "\n")
	out.real = strings.Join(reals, "\x00")
	return out
}

// strong reports whether r stands for the whole of a joined read: a
// file not checked (budget) or one chosen when the command runs.
func (r execRead) strong() bool { return r.kind == readBudget || r.opaque }

// spelling tells whether a name the line recorded (a written or copies
// entry, keyed by the cleaned path) is the file another spelling names.
type spelling int

const (
	spellSame  spelling = iota
	spellOther          // both resolve, to different files
	spellMaybe          // cannot tell (a part before a ".." does not exist yet)
)

// spellingOf compares the recorded spelling sp with abs: without a ".."
// the cleaned names are the files; with one, both must lead to the same
// path (canon), which the kernel resolves symlink first (lk/../x is not
// x). When a part before a ".." does not exist (out/../x before mkdir
// out), the guard cannot tell: the write may have failed, so the record
// is not used in place of the file on disk.
func (g *guardRun) spellingOf(sp, abs string) spelling {
	if sp == abs || !hasDotDot(sp) && !hasDotDot(abs) {
		return spellSame
	}
	ca, okA := g.fs.canon(sp)
	cb, okB := g.fs.canon(abs)
	switch {
	case okA && okB && ca == cb:
		return spellSame
	case okA && okB:
		return spellOther
	}
	return spellMaybe
}

// sameSpelling reports whether sp and abs are known to name one file.
func (g *guardRun) sameSpelling(sp, abs string) bool { return g.spellingOf(sp, abs) == spellSame }

// mapDotDot is the path a reader opens for abs: made when the part
// before the last ".." is made on the line as a directory; unknown when
// the line may make it a symlink.
func (g *guardRun) mapDotDot(abs string) (string, bool) {
	if !hasDotDot(abs) {
		return abs, false
	}
	_, made, unknown := g.dotDotTarget(abs)
	if unknown {
		g.runTimeRead = true // read when the command runs, through what the line makes
		return abs, true
	}
	if made != "" {
		return made, false
	}
	return abs, false
}

// readExecAlt reads a file the line copied from one of several sources
// (cp x.sh /tmp/y.sh after a cd the guard cannot pin down): the text of
// every one that can be read, as one.
func (g *guardRun) readExecAlt(srcs []string) execRead {
	if g.altDepth > 4 {
		// Copies of copies after cds the guard cannot pin down: too many
		// files the script may be to check.
		return execRead{kind: readBudget, why: whyBudget, stale: true}
	}
	g.altDepth++
	defer func() { g.altDepth-- }()
	rs := make([]execRead, 0, len(srcs))
	for _, s := range srcs {
		rs = append(rs, g.readExec(s))
	}
	out := joinReads(rs)
	out.stale = true
	return out
}

// readExecDisk reads a local file with readDisk's safety rules (stat and
// symlink resolution first, regular files outside /dev, /proc and /sys
// only, opened non-blocking without following a swapped-in symlink): the
// first sniffBytes decide whether it is binary; a text file of at most
// maxLocalScript bytes counts against maxLocalBytes, a larger one (up to
// maxScanFile) against maxScanFileBytes.
func (g *guardRun) readExecDisk(abs string) execRead {
	if _, own := g.fs.ownCwd(abs); own || g.fs.ownDescriptor(abs) {
		// bash /dev/fd/9 9<<EOF: the command's descriptor, not the hook's.
		return execRead{kind: readUnknown, why: whySystem}
	}
	st, err := g.fs.stat(abs)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return execRead{kind: readMissing, why: whyMissing}
	case err != nil:
		return execRead{kind: readUnknown, why: whyUnreadable}
	case !st.Mode().IsRegular():
		return execRead{kind: readUnknown, why: whyNotRegular}
	case st.Size() > maxScanFile:
		return execRead{kind: readUnknown, why: "larger than 1 MB"}
	}
	real, err := g.fs.evalSymlinks(abs)
	if err != nil {
		return execRead{kind: readUnknown, why: whyUnreadable}
	}
	for _, pre := range []string{"/dev/", "/proc/", "/sys/"} {
		if strings.HasPrefix(real, pre) {
			return execRead{kind: readUnknown, why: whySystem, real: real}
		}
	}
	scanLeft, localLeft := int64(maxScanFileBytes-g.scanFileBytes), int64(maxLocalBytes-g.localBytes)
	fits := func(size int64) bool { // the byte budget for a file of its size
		if size > maxLocalScript {
			return size <= maxScanFile && size <= scanLeft
		}
		return size <= localLeft
	}
	fr, err := g.fs.readFile(real, st, isBinary, fits)
	if err != nil {
		// Unreadable, or the deadline came first (the view is expired
		// then, so the check asks: budgetFinding).
		return execRead{kind: readUnknown, why: whyUnreadable, real: real}
	}
	size := fr.fi.Size()
	switch {
	case size > maxScanFile:
		return execRead{kind: readUnknown, why: whyUnreadable, real: real}
	case isBinary(fr.data):
		return execRead{kind: readBinary, real: real}
	case fr.stopped:
		return execRead{kind: readBudget, why: whyBudget, real: real}
	}
	kind := readText
	if size > maxLocalScript {
		kind = readScan
		g.scanFileBytes += len(fr.data)
	} else {
		g.localBytes += len(fr.data)
	}
	// Shells skip NUL bytes (dash) or refuse only a NUL on the first line
	// (bash): a NUL anywhere must not hide the rest of the script, so the
	// text is evaluated without them.
	text := strings.ReplaceAll(string(fr.data), "\x00", "")
	return execRead{text: text, kind: kind, real: real}
}

// isBinary reports whether the start of a file is a compiled program (an
// ELF header). NUL bytes alone do not count: a script padded with them
// still runs.
func isBinary(head []byte) bool {
	return bytes.HasPrefix(head, []byte("\x7fELF"))
}

// parseShebang splits a "#!" line into the interpreter and its arguments,
// looking through /usr/bin/env (its options, -S and NAME=VALUE words).
func parseShebang(line string) (interp string, args []string) {
	line, _, _ = strings.Cut(line, "\n")
	fields := strings.Fields(strings.TrimPrefix(strings.TrimSpace(line), "#!"))
	if len(fields) == 0 {
		return "", nil
	}
	if cmdName(fields[0]) != "env" {
		return fields[0], fields[1:]
	}
	rest := fields[1:]
	for len(rest) > 0 {
		a := rest[0]
		switch {
		case a == "-S" || a == "--split-string" || a == "-i" || a == "-" || a == "--ignore-environment" || a == "--":
			rest = rest[1:]
			continue
		case strings.HasPrefix(a, "-S"):
			rest[0] = a[2:]
		case a == "-u" || a == "--unset" || a == "-C" || a == "--chdir":
			rest = rest[min(2, len(rest)):]
			continue
		case strings.HasPrefix(a, "-"), strings.Contains(a, "="):
			rest = rest[1:]
			continue
		}
		break
	}
	if len(rest) == 0 {
		return "", nil
	}
	return rest[0], rest[1:]
}

// classifyScript tells a shell script from an interpreter script or a
// program by its shebang, else by its first bytes (a text file without a
// shebang is run by the shell that started it).
func classifyScript(text string) scriptKind {
	if strings.HasPrefix(text, "#!") {
		interp, _ := parseShebang(text)
		if n := cmdName(interp); n == "" || shells[n] {
			return scriptShell
		}
		return scriptInterp
	}
	if isBinary([]byte(text[:min(len(text), sniffBytes)])) {
		return scriptBinary
	}
	return scriptShell
}

// execCandidates returns the absolute paths a script name may refer to:
// itself when absolute (or ~/...), else joined to every candidate working
// directory (candidateDirs). known is false when the name is relative and
// the directory may be one the guard does not know: the caller then
// applies the unknown-script policy as well as following the candidates.
func (g *guardRun) execCandidates(p string) (cands []string, known bool) {
	cands, known = g.spelledCandidates(p)
	if g.fs == nil || strings.ContainsAny(p, "*?[") {
		// No view (CheckFlowFileWrite, which only classifies names): no
		// lookups without a deadline. A pattern: not looked up.
		return cands, known
	}
	var out []string
	for _, c := range cands {
		if rest, own := g.fs.ownCwd(c); own {
			// /proc/self/cwd/x: x in the command's working directory.
			dirs := g.candidateDirs()
			known = known && !g.dirsUnknown && len(dirs) > 0
			for _, d := range dirs {
				if oc := joinFile(d, rest); !contains(out, oc) {
					out = append(out, oc)
				}
			}
			continue
		}
		if !contains(out, c) {
			out = append(out, c)
		}
	}
	return out, known
}

// spelledCandidates are execCandidates as spelled.
func (g *guardRun) spelledCandidates(p string) (cands []string, known bool) {
	switch {
	case p == "":
		return nil, true
	case p == "~" || strings.HasPrefix(p, "~/"):
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return nil, false
		}
		return []string{joinFile(home, strings.TrimPrefix(p[1:], "/"))}, true
	case filepath.IsAbs(p):
		if hasDotDot(p) {
			return []string{p}, true // see joinFile
		}
		return []string{filepath.Clean(p)}, true
	case p == "~-" || strings.HasPrefix(p, "~-/"):
		return nil, false // $OLDPWD
	case p == "~+" || strings.HasPrefix(p, "~+/"):
		p = "." + p[2:] // $PWD
	}
	for _, d := range g.candidateDirs() {
		if c := joinFile(d, p); !contains(cands, c) {
			cands = append(cands, c)
		}
	}
	return cands, !g.dirsUnknown
}

// joinFile joins the relative path p to directory d for a file the
// command opens: cleaned, unless d or p has a ".." (the kernel goes up
// from where the part before it resolves: lk/../x is not x when lk is a
// symlink), which is then left to the lookups.
func joinFile(d, p string) string {
	if hasDotDot(d) || hasDotDot(p) {
		return joinRaw(d, p)
	}
	return filepath.Join(d, p)
}

// cdJoin is the directory a cd to dir (relative to base, or absolute)
// changes to: see chdir.
func (g *guardRun) cdJoin(base, dir string, physical bool) string {
	if !physical || !hasDotDot(dir) {
		return filepath.Join(base, dir)
	}
	return g.physicalDir(joinFile(base, dir))
}

// physicalDir is the directory d as the kernel resolves it when d has a
// "..", d cleaned when it has none or does not resolve (a chdir there
// fails).
func (g *guardRun) physicalDir(d string) string {
	if !hasDotDot(d) {
		return filepath.Clean(d)
	}
	if r, err := g.fs.evalSymlinks(d); err == nil {
		return r
	}
	return filepath.Clean(d)
}

// candidateDirs are the directories a relative local path may be resolved
// in: execDirs, and when the directory may be one the guard cannot name,
// also the hook's cwd and the directories of the scripts being followed
// (variants of a script's cd "$(dirname "$0")").
func (g *guardRun) candidateDirs() []string {
	if !g.dirsUnknown {
		return g.execDirs
	}
	dirs := append([]string(nil), g.execDirs...)
	add := func(d string) {
		if d != "" && filepath.IsAbs(d) && !contains(dirs, d) {
			dirs = append(dirs, d)
		}
	}
	add(g.hookCwd)
	for _, f := range g.scripts {
		if f.path != "" {
			add(filepath.Dir(f.path))
		}
	}
	return dirs
}

// dirState is what a cd changes (a child shell's cd does not last).
type dirState struct {
	cwd                 string
	cdSeen, dirsUnknown bool
	execDirs            []string
}

func (g *guardRun) saveDirs() dirState {
	return dirState{cwd: g.cwd, cdSeen: g.cdSeen, dirsUnknown: g.dirsUnknown, execDirs: append([]string(nil), g.execDirs...)}
}

func (g *guardRun) restoreDirs(s dirState) {
	g.cwd, g.cdSeen, g.dirsUnknown = s.cwd, s.cdSeen, s.dirsUnknown
	g.execDirs = append([]string(nil), s.execDirs...)
}

// singleDir is the working directory when the guard knows it exactly.
func (g *guardRun) singleDir() (string, bool) {
	if g.dirsUnknown || len(g.execDirs) != 1 {
		return "", false
	}
	return g.execDirs[0], true
}

// noteCd follows cd/pushd/popd for execDirs: a literal directory is added
// to the candidates (a cd that may not run, or that runs in a subshell,
// only adds candidates, so the union stays conservative); a directory the
// guard cannot know ($d, -, popd, pushd +N) keeps the candidates but marks
// the directory as possibly unknown (dirsUnknown).
func (g *guardRun) noteCd(name string, args []eword) {
	if name == "popd" {
		g.dirsUnknown = true
		return
	}
	rest := args
	physical := false // cd -P: the directory as the kernel resolves it (cd -L, the default: as spelled)
	for len(rest) > 0 && !rest[0].dynamic && len(rest[0].text) > 1 && rest[0].text[0] == '-' {
		if rest[0].text == "--" {
			rest = rest[1:]
			break
		}
		for _, c := range rest[0].text[1:] {
			switch c {
			case 'P':
				physical = true
			case 'L':
				physical = false
			}
		}
		rest = rest[1:]
	}
	if len(rest) == 0 {
		if name == "pushd" {
			g.dirsUnknown = true // swaps the top two directories
			return
		}
		g.chdir(eword{text: "~"}, physical)
		return
	}
	dir := rest[0].text
	if !rest[0].dynamic && (dir == "-" || strings.HasPrefix(dir, "+") || (name == "pushd" && strings.HasPrefix(dir, "-"))) {
		g.dirsUnknown = true
		return
	}
	g.chdir(rest[0], physical)
}

// chdir adds the directory w (as cd, env -C or sudo -D names it) to the
// candidate working directories. A directory the guard cannot resolve
// marks the directory as possibly unknown and keeps its literal tail
// ("adhoc" of "$XDG_CONFIG_HOME/adhoc") for protected-file matching.
// physical: the process changes to the directory the kernel resolves
// (chdir(2): env -C, sudo -D, make -C, cd -P), so a ".." goes up from
// where the part before it leads; else (cd, cd -L) the shell cleans the
// spelling first.
func (g *guardRun) chdir(w eword, physical bool) {
	if w.dynamic {
		g.dirsUnknown = true
		if tail := literalTail(w.text); tail != "" && !contains(g.dirTails, tail) && len(g.dirTails) < maxExecDirs {
			g.dirTails = append(g.dirTails, tail)
		}
		return
	}
	dir := w.text
	var add []string
	switch {
	case dir == "~" || strings.HasPrefix(dir, "~/"):
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			g.dirsUnknown = true
			return
		}
		add = []string{g.cdJoin(home, strings.TrimPrefix(dir[1:], "/"), physical)}
	case filepath.IsAbs(dir):
		add = []string{g.cdJoin("/", dir, physical)}
	default:
		for _, d := range g.candidateDirs() {
			add = append(add, g.cdJoin(d, dir, physical))
		}
		if len(add) == 0 {
			g.dirsUnknown = true
			if c := filepath.Clean(dir); !contains(g.dirTails, c) && len(g.dirTails) < maxExecDirs {
				g.dirTails = append(g.dirTails, c)
			}
		}
	}
	for _, d := range add {
		if !contains(g.execDirs, d) {
			g.execDirs = append(g.execDirs, d)
		}
	}
	if len(g.execDirs) > maxExecDirs {
		g.execDirs = g.execDirs[:maxExecDirs]
		g.dirsUnknown = true
	}
}

// dotDotTarget is, for the absolute path p with a "..", the file the
// kernel opens when the part before the last ".." does not resolve now:
//   - unknown when the line may make that part a symlink (ln -s /mnt lk &&
//     x lk/../y: fsRisk) or it cannot be looked up (no permission, too
//     slow); rest is then the literal path after the last "..";
//   - else made, the path with the missing directories taken as real ones
//     (mkdir -p lk/../nd && x lk/../nd/../y is y in lk's parent).
//
// All are empty when the part before the last ".." resolves (the walk
// then follows p as the kernel does) or p has no "..".
func (g *guardRun) dotDotTarget(p string) (rest, made string, unknown bool) {
	if !filepath.IsAbs(p) {
		return "", "", false
	}
	before, rest, ok := beforeLastDotDot(p)
	if !ok {
		return "", "", false
	}
	if g.mayBeLink(before) {
		// ln -sfn /mnt lk && x lk/../y, mv d d.old && ln -s /mnt d: the
		// entry the line puts there decides, whatever is there now.
		return rest, "", true
	}
	_, err := g.fs.evalSymlinks(before)
	switch {
	case err == nil:
		return "", "", false
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR):
		if c, ok := g.fs.madeAt(p); ok {
			return rest, c, false
		}
		return "", "", false
	}
	return rest, "", true
}

// unknownScript applies the policy for a local program the guard cannot
// read: the conservative text scan of the whole command line (it asks
// only when the line itself names a remote tool), and in a flow worker
// the destructive-command scan.
func (g *guardRun) unknownScript() {
	g.rawFallback()
	if g.flowMode {
		g.flowFallback(g.raw)
	}
}

// execFile follows a local file the command line runs (w as written).
// For viaPath it reports whether the file was handled as a script (run()
// applies the rules for the command's name either way: /usr/bin/ssh is
// still ssh). Every other way of running a file is always handled here.
func (g *guardRun) execFile(w eword, via execVia, env *evalEnv, depth int) bool {
	if w.dynamic && via != viaPath && strings.HasPrefix(w.text, "<(") && strings.HasSuffix(w.text, ")") {
		g.execProcSubst(w.text[2:len(w.text)-1], via, env, depth)
		return true
	}
	if w.placeholder {
		// find -exec bash {} or xargs -I{} bash {}: the file is chosen at
		// run time, so the guard cannot tell what runs.
		if len(g.hosts) > 0 {
			g.add(finding{kind: findOpaque, host: "?", pattern: PatternTooComplex, note: noteRunTime, cmd: g.raw})
		}
		g.unknownScript()
		return via != viaPath
	}
	if w.dynamic {
		// "$D/cleanup.sh": what runs is unknown, but a file with the
		// literal tail in a candidate directory may be it.
		g.unknownScript()
		handled := false
		if tail := literalTail(w.text); tail != "" {
			// Also in the directories of the scripts being followed and
			// the hook's cwd: "${BASH_SOURCE%/*}/lib.sh", "${0%/*}/lib.sh",
			// "$SCRIPT_DIR/lib.sh" name the script's own directory.
			dirs := g.candidateDirs()
			for _, f := range g.scripts {
				if f.path != "" {
					dirs = append(dirs, filepath.Dir(f.path))
				}
			}
			if g.hookCwd != "" {
				dirs = append(dirs, g.hookCwd)
			}
			var cands []string
			for _, d := range dirs {
				if c := filepath.Join(d, tail); !contains(cands, c) {
					cands = append(cands, c)
				}
			}
			handled = g.followCandidates(cands, w, via, env, depth)
		}
		return handled || via != viaPath
	}
	cands, known := g.execCandidates(w.text)
	if !known {
		g.unknownScript()
	}
	handled := g.followCandidates(cands, w, via, env, depth)
	return handled || via != viaPath
}

// followCandidates reads and follows each existing candidate path of the
// script word w; it reports whether one was handled as a script.
func (g *guardRun) followCandidates(cands []string, w eword, via execVia, env *evalEnv, depth int) bool {
	handled := false
	args, lang, safe := g.scriptArgs, g.scriptLang, g.scriptSafe // for this script only, not the ones it runs
	g.scriptArgs, g.scriptLang, g.scriptSafe = "", "", false
	if via != viaInterp {
		lang, safe = "", false
	}
	// The candidates are alternatives (the directories a cd may have led
	// to): each file is what is there when the command opens it, before
	// any of them runs, so all are read first. Following one (its ssh, a
	// file it writes) does not change what another would read.
	type candRead struct {
		unknown bool
		r       execRead
	}
	reads := make([]candRead, len(cands))
	for i, abs := range cands {
		if g.exhausted {
			break
		}
		_, made, unknown := g.dotDotTarget(abs)
		if unknown {
			reads[i].unknown = true
			continue
		}
		// readExec reads the file the kernel opens: made on the line
		// (mkdir -p out && cd out && ../configure) when made != "".
		// A program on the line may have made a part of it something
		// else than a directory (tar x, python3 -c): as for any file it
		// may have changed, the line is scanned too.
		madeRisk := made != "" && g.dotDotLinkRisk()
		r := g.readExec(abs)
		r.stale = r.stale || madeRisk
		reads[i].r = r
	}
	for i, abs := range cands {
		if g.exhausted {
			break
		}
		if reads[i].unknown {
			// The file is chosen when the command runs (lk/../x after the
			// line makes lk), as for find -exec bash {}.
			if len(g.hosts) > 0 {
				g.add(finding{kind: findOpaque, host: "?", pattern: PatternTooComplex, note: noteRunTime, cmd: g.raw})
			}
			g.unknownScript()
			handled = true
			continue
		}
		r := reads[i].r
		switch r.kind {
		case readMissing:
			if r.stale {
				g.unknownScript() // an earlier command may create it
			}
			continue
		case readBinary:
			continue
		case readBudget:
			if len(g.hosts) > 0 {
				g.add(finding{kind: findOpaque, host: "?", pattern: PatternTooComplex, cmd: g.raw})
			}
			g.unknownScript()
			handled = true
			continue
		case readUnknown:
			if r.opaque {
				// What the descriptor is open on is not known.
				if len(g.hosts) > 0 {
					g.add(finding{kind: findOpaque, host: "?", pattern: PatternTooComplex, note: noteRunTime, cmd: g.raw})
				}
				g.unknownScript()
				handled = true
				continue
			}
			if via != viaPath {
				g.unknownScript()
			}
			continue
		}
		kind := scriptShell
		switch via {
		case viaInterp:
			kind = scriptInterp
		case viaPath:
			kind = classifyScript(r.text)
		}
		if kind == scriptBinary {
			continue
		}
		handled = true
		if r.stale {
			g.unknownScript()
		}
		real := r.real
		if real == "" {
			real = abs
		}
		if g.onStack(real) {
			continue // a cycle: the file is already being evaluated
		}
		frame := &scriptFrame{abs: real, path: abs, shown: g.shownScript(w.text, abs), text: r.text, line: 1, args: args,
			interp: kind == scriptInterp, lang: lang, safePath: safe}
		g.followed++
		switch {
		case kind == scriptInterp && r.kind == readText && len(g.scripts) < maxScriptDepth:
			g.withFrame(frame, func() { g.interpScript(frame, env, depth) })
		case kind == scriptInterp, r.kind == readScan, len(g.scripts) >= maxScriptDepth:
			g.withFrame(frame, func() { g.textScan(frame); g.deepFinding(frame.text) })
		default:
			g.evalScript(frame, via, env, depth)
		}
	}
	return handled
}

// execProcSubst follows a script given as a process substitution (bash
// <(cat fix.sh), source <(...)): its output, when the guard can compute
// it, is evaluated like a script file.
func (g *guardRun) execProcSubst(inner string, via execVia, env *evalEnv, depth int) {
	s, err := parseShellDepth(inner, depth/2)
	if err != nil {
		g.unknownScript()
		return
	}
	saved := g.fdScopes
	if b := g.cmdScopeBase; b <= len(saved) {
		g.fdScopes = saved[:b:b] // expanded before the command's redirections
	}
	out, kind := g.staticScript(s, env, depth+1, true)
	g.fdScopes = saved
	if kind != stStatic {
		g.unknownScript()
		return
	}
	shown := "<(" + inner + ")"
	if g.onStack(shown) {
		return
	}
	frame := &scriptFrame{abs: shown, shown: sanitizeText(excerpt(shown)), text: out, line: 1}
	g.followed++
	if via == viaInterp || len(g.scripts) >= maxScriptDepth {
		g.withFrame(frame, func() { g.textScan(frame) })
		return
	}
	g.evalScript(frame, via, env, depth)
}

// noteCopy remembers that cp, mv, ln or install with one literal source
// and destination puts the source at the destination, so a script run
// from there later on the line is read from the source; scp and rsync to
// a host: noteRemoteCopy.
func (g *guardRun) noteCopy(name string, args []eword) {
	var ops []eword
	switch name {
	case "scp":
		g.noteRemoteCopy(operands(args, "cDFiJlloPSX", nil, true))
		return
	case "rsync":
		g.noteRemoteCopy(operands(args, "eBTfM", rsyncArgLong, true))
		return
	case "mkdir":
		g.noteMkdir(args)
		return
	case "rm", "unlink", "rmdir":
		// rm -f cur && ln -s rel cur: cur is gone when ln runs.
		if g.movedAway == nil {
			g.madeEntries, g.movedAway = map[string]madeEntry{}, map[string]bool{}
		}
		for _, op := range operandsWith(args, "", nil) {
			if op.dynamic {
				continue
			}
			if cands, ok := g.execCandidates(op.text); ok {
				for _, c := range cands {
					g.movedAway[filepath.Clean(c)] = true
				}
			}
		}
		return
	case "cp", "mv", "ln":
		ops = operandsWith(args, "St", []string{"--suffix", "--target-directory"})
	case "install":
		ops = operandsWith(args, "gmoSt", []string{"--group", "--mode", "--owner", "--suffix", "--target-directory", "--strip-program"})
	default:
		return
	}
	if targetDirOpt(name, args) != nil || len(ops) != 2 || ops[0].dynamic || ops[1].dynamic {
		if name == "ln" {
			g.noteUnpairedLinks(args, ops)
		}
		return
	}
	src, dst := ops[0].text, ops[1].text
	// ln -n/-T, cp/mv -T: a destination that is a directory (or a link to
	// one) now is replaced, not entered.
	noDeref := hasOpt(args, "--no-dereference", "--no-target-directory") || shortFlag(args, 'T') || name == "ln" && shortFlag(args, 'n')
	symlink := name == "ln" && hasOpt(args, "-s", "--symbolic") || name == "ln" && shortFlag(args, 's')
	relative := name == "ln" && (hasOpt(args, "-r", "--relative") || shortFlag(args, 'r'))
	isRel := func(p string) bool { return !filepath.IsAbs(p) && !strings.HasPrefix(p, "~") }
	// Each destination with the sources it may be: a relative source and
	// destination are in the same directory, whichever of the candidate
	// directories the command runs in; otherwise every source candidate.
	type pair struct {
		d    string
		srcs []string
	}
	var pairs []pair
	if g.madeEntries == nil {
		g.madeEntries, g.movedAway = map[string]madeEntry{}, map[string]bool{}
	}
	if isRel(src) && isRel(dst) && !strings.ContainsAny(src+dst, "*?[") {
		// After a cd to a directory the guard cannot name, in each one it
		// reads a later script in (candidateDirs): the source is in the
		// same directory as the copy, whichever that is.
		for _, d := range g.candidateDirs() {
			pairs = append(pairs, pair{joinFile(d, dst), []string{joinFile(d, src)}})
		}
	} else {
		dsts, ok := g.execCandidates(dst)
		if !ok {
			return
		}
		srcs, sok := g.execCandidates(src)
		for _, d := range dsts {
			pairs = append(pairs, pair{d, srcs})
		}
		if !sok && !(symlink && !relative && isRel(src)) {
			pairs = nil
		}
	}
	// out/, . and ..: a directory, entered, never replaced; when it is
	// not there now the line makes it first (mkdir), or the copy fails.
	// So is a missing name mkdir on the line makes.
	db := filepath.Base(dst)
	dirSpelled := strings.HasSuffix(dst, "/") || db == "." || db == ".."
	for _, pr := range pairs {
		d, srcs := pr.d, pr.srcs
		st, err := g.fs.stat(d)
		dirSpelled := dirSpelled || err != nil && g.madeDirs[filepath.Clean(d)]
		switch {
		case err == nil && st.IsDir() && !noDeref:
			if symlink && g.movedAway[filepath.Clean(d)] {
				// mv d d.old && ln -s /mnt d, rm -f cur && ln -s rel cur:
				// d is no longer there when ln runs, so the link may be d
				// itself, to the source.
				ls := srcs
				if !relative && isRel(src) {
					ls = []string{joinFile(filepath.Dir(d), src)}
				}
				g.madeEntries[filepath.Clean(d)] = madeEntry{symlink: true, srcs: ls}
			}
			d = joinFile(d, filepath.Base(src))
		case err != nil && dirSpelled:
			if !symlink && db != "." && db != ".." && !g.madeDirs[filepath.Clean(d)] && g.mayBeRealDir(srcs) {
				// cp -r d out/, mv d out/ with no out: out is the copy.
				g.madeEntries[filepath.Clean(d)] = madeEntry{srcs: srcs}
			}
			d = joinFile(d, filepath.Base(src))
		}
		if symlink && !relative && isRel(src) {
			// Relative to the link's directory, a ".." resolved by the
			// lookups as the kernel does (lk/x -> ../y is lk's target's
			// parent's y).
			srcs = []string{joinFile(filepath.Dir(d), src)}
		}
		if len(srcs) == 0 {
			continue
		}
		if g.copies == nil {
			g.copies, g.copySpell, g.copyAlt = map[string]string{}, map[string]string{}, map[string][]string{}
		}
		key := filepath.Clean(d) // one entry per file, as recordWrites: the last copy wins
		if len(srcs) == 1 && g.copiedFrom(srcs[0], key) {
			// cp t u && cp u t: t is what it was (its first source).
		} else {
			g.copies[key], g.copySpell[key] = srcs[0], d
			if len(srcs) > 1 {
				g.copyAlt[key] = srcs
			} else {
				delete(g.copyAlt, key)
			}
		}
		g.madeEntries[key] = madeEntry{symlink: symlink, srcs: srcs}
		if name == "mv" {
			for _, sc := range srcs {
				g.movedAway[filepath.Clean(sc)] = true
			}
		}
	}
}

// noteUnpairedLinks records where an ln the guard cannot pair with its
// sources puts its links (copyDests: one operand -> here, -t DIR or
// several sources -> DIR/<base>), for mayBeLink. Only a destination the
// guard cannot name may be any path (linkDestDyn); one in a directory it
// cannot name but with a literal last name ("$ROOT/config.local.yaml") is
// a link of that name anywhere (linkDestTails).
func (g *guardRun) noteUnpairedLinks(args, ops []eword) {
	if shortFlag(args, 't') && targetDirOpt("ln", args) == nil {
		g.linkDestDyn = true // ln -st DIR: a -t the option parser does not see
		return
	}
	if g.madeEntries == nil {
		g.madeEntries, g.movedAway = map[string]madeEntry{}, map[string]bool{}
	}
	dests := g.copyDests("ln", args, ops)
	if len(ops) == 1 && targetDirOpt("ln", args) == nil {
		// ln -s "$ROOT/config.yaml": a link named config.yaml, here.
		base := path.Base(ops[0].text)
		if ops[0].dynamic {
			base = path.Base(literalTail(ops[0].text))
		}
		dests = []eword{{text: base}}
	}
	if len(dests) == 0 {
		g.linkDestDyn = true
		return
	}
	for _, d := range dests {
		if d.dynamic {
			t := path.Base(literalTail(d.text))
			if t == "" || t == "." || t == ".." || t == "/" || strings.HasSuffix(d.text, "/") || strings.ContainsAny(t, "*?[") {
				g.linkDestDyn = true
				continue
			}
			g.linkDestTails = append(g.linkDestTails, t)
			continue
		}
		b := path.Base(d.text)
		if d.text == "" || b == "." || b == ".." || b == "/" || strings.ContainsAny(d.text, "*?[") {
			g.linkDestDyn = true // a glob source names no one link
			continue
		}
		cands, ok := g.execCandidates(d.text)
		if !ok || len(cands) == 0 {
			g.linkDestDyn = true
			continue
		}
		for _, c := range cands {
			g.madeEntries[filepath.Clean(c)] = madeEntry{symlink: true}
		}
	}
}

// copiedFrom reports whether src is, through the line's copies, a copy of
// key itself.
func (g *guardRun) copiedFrom(src, key string) bool {
	seen := map[string]bool{}
	for c := filepath.Clean(src); !seen[c]; {
		if c == key {
			return true
		}
		seen[c] = true
		next, ok := g.copies[c]
		if !ok {
			return false
		}
		c = filepath.Clean(next)
	}
	return false
}

// noteMkdir records the directories mkdir on the line may make (mkdir -p
// a/b: a and a/b), for a cp, mv or ln into one later (noteCopy).
func (g *guardRun) noteMkdir(args []eword) {
	if g.dirsUnknown {
		return
	}
	for _, op := range operandsWith(args, "mZ", []string{"--mode", "--context"}) {
		if op.dynamic || strings.ContainsAny(op.text, "*?[") {
			continue
		}
		cands, ok := g.execCandidates(op.text)
		if !ok {
			continue
		}
		if g.madeDirs == nil {
			g.madeDirs = map[string]bool{}
		}
		for _, c := range cands {
			for d := filepath.Clean(c); d != "/" && d != "."; d = filepath.Dir(d) {
				g.madeDirs[d] = true
			}
		}
	}
}

// underMade returns, for a path under an entry the line copies, moves or
// links (cp -r src dst, mv a b, ln -sfn releases/v2 current), the same
// path in each source.
func (g *guardRun) underMade(paths ...string) []string {
	var out []string
	seen := map[string]bool{}
	for _, p := range paths {
		b := filepath.Clean(p)
		for k, e := range g.madeEntries {
			if !strings.HasPrefix(b, k+"/") {
				continue
			}
			for _, s := range e.srcs {
				if c := joinFile(s, b[len(k)+1:]); !seen[c] {
					seen[c] = true
					out = append(out, c)
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

// mayBeRealDir reports whether one of the sources may be a directory (not
// a symlink to one): a copy or move of it to a missing DIR/ makes DIR.
func (g *guardRun) mayBeRealDir(srcs []string) bool {
	for _, s := range srcs {
		fi, err := g.fs.lstat(s)
		if err != nil && hasDotDot(s) {
			if m, ok := g.fs.madeAt(filepath.Dir(s)); ok {
				fi, err = g.fs.lstat(joinRaw(m, filepath.Base(s)))
			}
		}
		switch {
		case errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR):
		case err != nil || fi.IsDir():
			return true
		}
	}
	return false
}

// madeEntry is what a cp, mv, ln or install on the line puts at its
// destination: a symlink (ln -s), or what its sources are.
type madeEntry struct {
	symlink bool
	srcs    []string
}

// mayBeLink reports whether the line may have made the path p, or a
// directory above it, a symlink by the time a later command opens it:
// an ln -s destination, a copy, move or hard link of an entry that is a
// symlink or cannot be looked up, or any ln the guard cannot place.
func (g *guardRun) mayBeLink(p string) bool { return g.mayBeLinkDepth(p, 0) }

func (g *guardRun) mayBeLinkDepth(p string, depth int) bool {
	if g.linkDestDyn || depth > 4 {
		return g.linkDestDyn || len(g.madeEntries) > 0 || len(g.linkDestTails) > 0
	}
	b := filepath.Clean(p)
	for a := b; len(g.linkDestTails) > 0; a = filepath.Dir(a) {
		// ln -sf X "$ROOT/lk": any lk may be that link.
		if slices.Contains(g.linkDestTails, filepath.Base(a)) {
			return true
		}
		if a == "/" || a == "." {
			break
		}
	}
	for k, e := range g.madeEntries {
		if kb := filepath.Base(k); strings.ContainsAny(kb, "*?[") {
			// ln -s OTHER/* . : a link for every name the glob matches.
			if dir := filepath.Dir(k); strings.HasPrefix(b, dir+"/") {
				first, _, _ := strings.Cut(b[len(dir)+1:], "/")
				if ok, err := filepath.Match(kb, first); ok || err != nil {
					return true
				}
			}
			continue
		}
		if b != k && !strings.HasPrefix(b, k+"/") {
			continue
		}
		if e.symlink {
			return true
		}
		sub := strings.TrimPrefix(b, k)
		for _, s := range e.srcs {
			// s itself, and each entry under it down to the one at p
			// (spelled as given: the kernel resolves a ".." in it).
			cur := s
			parts := strings.Split(strings.Trim(sub, "/"), "/")
		walk:
			for i := -1; i < len(parts); i++ {
				if i >= 0 {
					if parts[i] == "" {
						continue
					}
					cur = joinFile(cur, parts[i])
				}
				if g.mayBeLinkDepth(cur, depth+1) {
					return true
				}
				fi, err := g.fs.lstat(cur)
				if err != nil && hasDotDot(cur) {
					// cd newd && cp ../x . after mkdir newd: the source is
					// where the kernel finds it once newd is made. The
					// entry itself is not followed (it may be the link).
					dir, base := filepath.Dir(cur), filepath.Base(cur)
					if base == ".." || base == "." {
						dir, base = cur, ""
					}
					if m, ok := g.fs.madeAt(dir); ok {
						fi, err = g.fs.lstat(joinRaw(m, base))
					}
				}
				switch {
				case errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR):
					// No such source (and nothing on the line makes it):
					// the copy fails there, nothing is made.
					break walk
				case err != nil || fi.Mode()&os.ModeSymlink != 0:
					return true
				}
			}
		}
	}
	return false
}

// noteRemoteCopy remembers the local files scp or rsync puts on a host
// (host:path, or host:DIR/ + the source's base name), so a command run
// there later on the line that runs that path (ssh h bash /tmp/w.sh, ssh
// h /tmp/w.sh) is checked against the local file's text.
func (g *guardRun) noteRemoteCopy(ops []eword) {
	if len(ops) < 2 {
		return
	}
	dest, srcs := ops[len(ops)-1], ops[:len(ops)-1]
	host, p, ok := remoteSpec(dest.text, false)
	if !ok || dest.dynamic || host == "" {
		return
	}
	for _, s := range srcs {
		if s.dynamic || strings.HasSuffix(s.text, "/") {
			continue
		}
		if _, _, remote := remoteSpec(s.text, false); remote {
			continue
		}
		local, known := g.execCandidates(s.text)
		if !known || len(local) == 0 {
			continue
		}
		at := p
		if p == "" || strings.HasSuffix(p, "/") || len(srcs) > 1 || g.remoteDirLike(p) {
			at = strings.TrimSuffix(p, "/") + "/" + filepath.Base(s.text)
			if p == "" {
				at = filepath.Base(s.text)
			}
		}
		if g.remoteCopies == nil {
			g.remoteCopies = map[string]string{}
		}
		g.remoteCopies[remoteCopyKey(host, at)] = local[0]
	}
}

// remoteDirLike reports a remote destination path that is a directory
// by convention (/tmp, ~, .).
func (g *guardRun) remoteDirLike(p string) bool {
	switch strings.TrimSuffix(p, "/") {
	case "/tmp", "/var/tmp", "~", ".", "/dev/shm":
		return true
	}
	return false
}

// remoteCopyKey normalises host:path for noteRemoteCopy: the host without
// a user, lower case; the path without ./ or ~/ (both are the login
// directory).
func remoteCopyKey(host, p string) string {
	if i := strings.LastIndexByte(host, '@'); i >= 0 {
		host = host[i+1:]
	}
	if p = strings.TrimPrefix(strings.TrimPrefix(p, "~/"), "./"); p != "" {
		p = path.Clean(p)
	}
	return strings.ToLower(host) + ":" + p
}

// remoteCopied evaluates, as a remote script for at, the local file the
// command line copied to the remote path p earlier (noteRemoteCopy); it
// reports whether there was one.
func (g *guardRun) remoteCopied(at *target, p string, env *evalEnv, depth int) bool {
	if len(g.remoteCopies) == 0 || at == nil || p == "" {
		return false
	}
	src, ok := g.remoteCopies[remoteCopyKey(at.label, p)]
	if !ok && at.known {
		src, ok = g.remoteCopies[remoteCopyKey(at.host.Name, p)]
	}
	if !ok {
		return false
	}
	r := g.readExec(src)
	if r.kind != readText {
		if g.critical(at) {
			g.add(finding{kind: findOpaque, host: at.label, pattern: PatternOpaque, cmd: p + " (script)", note: unresolvedNote(at)})
		}
		return true
	}
	g.scriptText(r.text, at, env, depth+1)
	return true
}

// shortFlag reports whether a short option cluster in args holds c.
func shortFlag(args []eword, c byte) bool {
	for _, a := range args {
		if a.text == "--" {
			return false
		}
		if len(a.text) > 1 && a.text[0] == '-' && a.text[1] != '-' && strings.IndexByte(a.text[1:], c) >= 0 {
			return true
		}
	}
	return false
}

// defineFunc records a function a followed local script defines (and in
// which script). After a call in that script the guard could not name, a
// function the script defines later is evaluated at once: the unnamed
// call (in a loop, or "$1" dispatch) may reach it.
func (g *guardRun) defineFunc(el shElem, env *evalEnv, depth int) {
	if g.funcs == nil {
		g.funcs = map[string]shElem{}
	}
	// A new function or a new body changes what any function may do, not
	// only the redefined one (outer(){ inner; } after inner is redefined,
	// a sourced site.sh overriding defaults.sh's cleanup): earlier calls'
	// memo entries do not cover it. The same body again (a definition in
	// a loop or a function called repeatedly) changes nothing.
	if old, ok := g.funcs[el.fn]; !ok || old.sub != el.sub || old.cmd != el.cmd || len(old.redirs) != len(el.redirs) {
		g.funcDefs++
	}
	g.funcs[el.fn] = el
	if n := len(g.scripts); n > 0 {
		f := g.scripts[n-1]
		f.funcs = append(f.funcs, el.fn)
		if f.unnamedCall {
			g.callFunc(el.fn, env, depth)
		}
	}
}

// unnamedProgram handles a local command whose program the guard cannot
// name ($x, "$1", "$(command -v ssh)"): it may be ssh, or any function the
// script defined. On the typed line the whole line gets the conservative
// text scan. Inside a followed script that scan would look at the wrong
// text (the typed line), so the script line of the command gets it
// instead (also when it names an inventory host but no remote tool:
// "$X" stor1 'zpool destroy tank'), and every function that script
// defines counts as called. Only that script's own functions: a sourced
// library's (bash_completion's hundreds) are evaluated when called.
func (g *guardRun) unnamedProgram(env *evalEnv, depth int) {
	n := len(g.scripts)
	if n == 0 {
		g.rawFallback()
		g.flowFallback(g.raw)
		return
	}
	f := g.scripts[n-1]
	if line := f.commandLine(); line != "" {
		if remoteToolRE.MatchString(line) || len(g.mentionedHosts(line)) > 0 {
			g.fallbackScan(line)
		}
		if g.flowMode && flowFallbackRE.MatchString(line) {
			g.add(finding{kind: findLocal, host: "", pattern: PatternLocal + "unreadable command with a destructive part", cmd: f.shown})
		}
	}
	if f.unnamedCall {
		return
	}
	f.unnamedCall = true
	// A copy: callFunc may define more functions meanwhile.
	for _, name := range append([]string(nil), f.funcs...) {
		if g.exhausted {
			break
		}
		g.callFunc(name, env, depth)
	}
}

// commandLine is the text of the frame's current line, with the lines a
// trailing backslash continues it onto (at most maxContinued).
func (f *scriptFrame) commandLine() string {
	const maxContinued = 20
	if f.line <= 0 {
		return ""
	}
	lines := strings.Split(f.text, "\n")
	if f.line > len(lines) {
		return ""
	}
	var b strings.Builder
	for i := f.line - 1; i < len(lines) && i < f.line-1+maxContinued; i++ {
		l := lines[i]
		cont := strings.HasSuffix(l, "\\")
		b.WriteString(strings.TrimSuffix(l, "\\"))
		b.WriteByte(' ')
		if !cont {
			break
		}
	}
	return b.String()
}

// callFunc evaluates the body of a function a followed script defined
// when the command calls it (once at a time: recursion stops there). It
// reports whether name was such a function.
func (g *guardRun) callFunc(name string, env *evalEnv, depth int) bool {
	el, ok := g.funcs[name]
	if !ok {
		return false
	}
	if g.inFunc[name] {
		return true
	}
	// A function called again with the same definition, variables and
	// working directory (a dispatch function called in a loop) does the
	// same: once is enough. A (re)definition of any function since (f(){ :; };
	// f; f(){ ssh ...; }; f, also of a function f calls) or a cd between the
	// calls (./w.sh in its body) is evaluated again.
	key := fmt.Sprintf("%s\x00%d\x00%s\x00%s\x00%v\x00%v\x00%s", name, g.funcDefs, g.cwd,
		strings.Join(g.execDirs, "\x01"), g.dirsUnknown, g.cdSeen, envPrint(env))
	if g.funcMemo[key] {
		return true
	}
	if g.funcMemo == nil {
		g.funcMemo = map[string]bool{}
	}
	g.funcMemo[key] = true
	if g.inFunc == nil {
		g.inFunc = map[string]bool{}
	}
	g.inFunc[name] = true
	defer delete(g.inFunc, name)
	switch {
	case el.sub != nil:
		g.script(el.sub, nil, env, depth+1)
		g.protectedRedirs(g.expandRedirs(el.redirs, env, nil, depth), name)
	case el.cmd != nil:
		g.command(el.cmd, nil, nil, env, depth+1)
	}
	return true
}

// envPrint is a fingerprint of the variables of env.
func envPrint(env *evalEnv) string {
	if env == nil {
		return ""
	}
	keys := make([]string, 0, len(env.vars))
	for k := range env.vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		v := env.vars[k]
		fmt.Fprintf(&b, "%s=%q/%v;", k, v.vals, v.dynamic)
	}
	return b.String()
}

// onStack reports whether the file real is already being evaluated.
func (g *guardRun) onStack(real string) bool {
	for _, f := range g.scripts {
		if f.abs == real {
			return true
		}
	}
	return false
}

func (g *guardRun) withFrame(f *scriptFrame, fn func()) {
	g.scripts = append(g.scripts, f)
	defer func() { g.scripts = g.scripts[:len(g.scripts)-1] }()
	fn()
}

// evalScript evaluates a shell script file like a typed command line: in
// a child environment unless it is sourced (a child's cd does not change
// the caller's directory either). When the step budget runs out inside
// it, the file also gets the text scan, so padding cannot hide a line.
func (g *guardRun) evalScript(f *scriptFrame, via execVia, env *evalEnv, depth int) {
	g.withFrame(f, func() {
		s, err := parseShellDepth(f.text, depth/2)
		if err != nil {
			g.unparsedScript(f, env, depth)
			return
		}
		f.root = s
		e, saved := env, g.saveDirs()
		if via != viaSource {
			e = env.child()
		}
		g.script(s, nil, e, depth+1)
		if via != viaSource {
			g.restoreDirs(saved)
		}
		if g.exhausted && !g.overBudget {
			// The step budget ran out inside this file: scan it as text so
			// padding cannot hide a line, and since what it would have run
			// next (another script) was never looked at, ask when there
			// are hosts to protect.
			g.textScan(f)
			if len(g.hosts) > 0 && (usesRemote(f.text) || cmdScriptRE.MatchString(f.text) ||
				runsMakeRE.MatchString(f.text) || interpScriptRE.MatchString(f.text)) {
				g.add(finding{kind: findOpaque, host: "?", pattern: PatternTooComplex, cmd: g.raw, loc: f.shown})
			}
		}
	})
}

// shownScript is how a reason names a script file: as typed when the
// command line contains it so, else relative to the hook's working
// directory when under it, else by its base name.
func (g *guardRun) shownScript(typed, abs string) string {
	if typed != "" && len(g.scripts) == 0 && strings.Contains(g.raw, typed) {
		return sanitizeText(typed)
	}
	if g.hookCwd != "" {
		if rel, err := filepath.Rel(g.hookCwd, abs); err == nil && !strings.HasPrefix(rel, "..") {
			return sanitizeText(rel)
		}
	}
	return sanitizeText(filepath.Base(abs))
}

// sshLibRE names ssh libraries of interpreter languages.
var sshLibRE = regexp.MustCompile(`(?i)\b(?:paramiko|fabric|asyncssh|netmiko|pxssh|Net::SSH|Net::OpenSSH|ssh2)\b`)

// sshCallRE finds a call that sends a command over an ssh library
// connection (netmiko's send_command, paramiko's exec_command, pexpect's
// sendline, expect's send): such lines count as using the remote tool.
var sshCallRE = regexp.MustCompile(`\b(?:send_command\w*|send_config\w*|send_multiline\w*|exec_command|sendline|invoke_shell)\s*\(|^\s*(?:exp_)?send\s`)

// heredocRE finds a here-document start on a line (its delimiter word).
var heredocRE = regexp.MustCompile(`<<-?\s*['"]?([A-Za-z_][A-Za-z0-9_]*)['"]?`)

// strLitRE is a quoted string literal of program text.
var strLitRE = regexp.MustCompile(`"((?:[^"\\\n]|\\.)*)"|'((?:[^'\\\n]|\\.)*)'`)

// lineLiterals returns the string literals of a line of program text,
// with \r, \n and \t escapes turned into spaces (send "reload\r").
func lineLiterals(l string) []string {
	var out []string
	for _, m := range strLitRE.FindAllStringSubmatch(l, 32) {
		v := m[1]
		if v == "" {
			v = m[2]
		}
		v = strings.TrimSpace(strings.NewReplacer(`\r`, " ", `\n`, " ", `\t`, " ", `\"`, `"`, `\'`, "'").Replace(v))
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

// textScan is the conservative scan of a local script the guard does not
// evaluate (an interpreter script, a shell script too large or nested too
// deep, or one whose step budget ran out). Nothing happens unless the file
// uses a remote tool or an ssh library. Then every line is matched
// against the dangerous patterns of each inventory host the file (or the
// arguments it was run with) names; when it names none, the lines that
// use a remote tool or send a command over an ssh library (and the
// here-documents they start) are matched against every vendor's patterns
// for an unresolved host. Each line is matched as it is, and each string
// literal on it, and its literals joined (an argument list), as a command
// of its own: send_command('reload') and ['ssh', 'h', 'zpool', 'destroy'].
// A critical host the file names asks in any case (PatternOpaque): the
// guard cannot tell what runs there.
func (g *guardRun) textScan(f *scriptFrame) {
	g.textScanNames(f, nil)
}

// textScanNames is textScan where the lines using one of names (bound to
// a local module that uses a remote tool) count as remote-tool lines.
func (g *guardRun) textScanNames(f *scriptFrame, names []string) {
	text := f.text
	if !g.spend(2 * len(text)) {
		return
	}
	var nameRE *regexp.Regexp
	if len(names) > 0 {
		nameRE = regexp.MustCompile(`\b(?:` + strings.Join(names, "|") + `)\b`)
	}
	if nameRE == nil && !remoteToolRE.MatchString(text) && !sshLibRE.MatchString(text) {
		return
	}
	g.sawRemote = true
	lines := strings.Split(text, "\n")
	near := make([]bool, len(lines)) // lines that use a remote tool, and their here-documents
	first := -1
	delim := ""
	for i, l := range lines {
		if delim != "" {
			near[i] = true
			if strings.TrimSpace(l) == delim {
				delim = ""
			}
			continue
		}
		if remoteToolRE.MatchString(l) || sshLibRE.MatchString(l) || sshCallRE.MatchString(l) || (nameRE != nil && nameRE.MatchString(l)) {
			near[i] = true
			if first < 0 {
				first = i
			}
			if m := heredocRE.FindStringSubmatch(l); m != nil {
				delim = m[1]
			}
		}
	}
	targets := g.mentionedHosts(text + "\n" + f.args)
	unresolved := len(targets) == 0
	if unresolved {
		targets = []*target{{label: "?", dynamic: true, kind: tkUnknown}}
	}
	saved := f.line
	defer func() { f.line = saved }()
	// Prose: "Write an HTML report of adhoc's inventory." Only Python has
	// docstrings: in a shell script """cmd""" runs cmd.
	doc := make([]bool, len(lines))
	if strings.HasSuffix(f.path, ".py") || strings.HasSuffix(f.shown, ".py") || strings.Contains(firstLine(text), "python") {
		doc = docstringLines(lines)
	}
	for _, t := range targets {
		for i, l := range lines {
			if (unresolved && !near[i]) || doc[i] {
				continue
			}
			l = strings.TrimSpace(l)
			if l == "" || strings.HasPrefix(l, "#") || strings.HasPrefix(l, "//") {
				continue
			}
			f.line = i + 1
			g.matchRules(t, collapse(l), false, "")
			if lits := lineLiterals(l); len(lits) > 0 {
				for _, v := range lits {
					g.matchRules(t, collapse(v), false, "")
				}
				if len(lits) > 1 {
					g.matchRules(t, collapse(strings.Join(lits, " ")), false, "")
				}
			}
			if g.overBudget {
				return
			}
		}
		if !unresolved && first >= 0 && g.critical(t) {
			f.line = first + 1
			g.add(finding{kind: findOpaque, host: t.label, pattern: PatternOpaque, cmd: f.shown + " (script)"})
		}
	}
}

// mentionedHosts returns targets for the inventory hosts text names (by
// name or address, as a whole host-name token).
func (g *guardRun) mentionedHosts(text string) []*target {
	if len(g.hosts) == 0 {
		return nil
	}
	toks := map[string]bool{}
	for _, tok := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return r > 0x7f || !hostByte(byte(r)) }) {
		if len(tok) > 1 {
			tok = strings.TrimSuffix(tok, ".")
		}
		toks[tok] = true
	}
	var out []*target
	for i, h := range g.hosts {
		name, addr := strings.ToLower(h.Name), strings.ToLower(h.Address)
		if (len(name) > 1 && toks[name]) || (len(addr) > 1 && toks[addr]) {
			out = append(out, g.knownTarget(i))
		}
	}
	return out
}

// interpCode describes, per interpreter family, the options whose value
// is program text (no script file follows: code, or codeChars inside a
// flag cluster like -uc) and the options that take a value (value as a
// separate word; valueChars inside a cluster, where the rest of the
// cluster is the value).
var interpCode = map[string]struct {
	code, value           []string
	codeChars, valueChars string
}{
	"python": {code: []string{"-c", "-m"}, value: []string{"-W", "-X", "-Q"}, codeChars: "cm", valueChars: "WXQ"},
	"perl":   {code: []string{"-e", "-E"}, value: []string{"-I", "-M", "-m"}, codeChars: "eE", valueChars: "iIMmlx0dDC"},
	"ruby":   {code: []string{"-e"}, value: []string{"-I", "-r", "-C", "-E"}, codeChars: "e", valueChars: "IrCEFxTKW0"},
	"node":   {code: []string{"-e", "-p", "--eval", "--print", "-pe"}, value: []string{"-r", "--require", "--import", "--loader", "--input-type", "-C", "--conditions"}},
	"php":    {code: []string{"-r"}, value: []string{"-c", "-d", "-z"}},
	"lua":    {value: []string{"-e", "-l"}},
	"tclsh":  {},
	"expect": {code: []string{"-c"}, value: []string{"-D"}},
}

// interpScriptArg returns the index of the script operand of an
// interpreter's arguments, or -1 when it runs program text (-c, -e) or
// reads stdin.
func interpScriptArg(name string, args []eword) int {
	fam := interpFamily(name)
	spec := interpCode[fam]
	for i := 0; i < len(args); i++ {
		a := args[i].text
		switch {
		case args[i].dynamic:
			return i
		case a == "--":
			if i+1 < len(args) {
				return i + 1
			}
			return -1
		case a == "-":
			return -1
		case !strings.HasPrefix(a, "-"):
			return i
		case (fam == "php" || fam == "expect") && a == "-f":
			if i+1 < len(args) {
				return i + 1
			}
			return -1
		case contains(spec.code, a):
			return -1
		case contains(spec.value, a):
			i++
		case len(a) > 2 && a[1] != '-':
			for j := 1; j < len(a); j++ {
				c := a[j]
				if strings.IndexByte(spec.codeChars, c) >= 0 {
					return -1
				}
				if strings.IndexByte(spec.valueChars, c) >= 0 {
					if j == len(a)-1 && contains(spec.value, "-"+string(c)) {
						i++ // -uW ignore: the value is the next word
					}
					break
				}
			}
		}
	}
	return -1
}

// dotDotLinkRisk reports whether a program may have made a part of a
// path a symlink by the time the command being evaluated opens it (a
// ".." after a directory madeAt assumes is made by mkdir): one evaluated
// before it, or one that runs alongside it, a & job or a pipe on the line
// or in a script being followed (fsRisk then counts the whole text). A
// link maker later on an && / || / ; line runs after the command has
// resolved its paths, and the command itself (cp, python3) resolves its
// own paths before it runs.
func (g *guardRun) dotDotLinkRisk() bool {
	if g.linkRiskPrior {
		return true
	}
	if !g.fsRisk() {
		return false
	}
	if !onlyAndOr(g.raw) {
		return true
	}
	for _, f := range g.scripts {
		if !onlyAndOr(f.text) {
			return true
		}
	}
	return false
}

// onlyAndOr reports whether every & and | in raw is part of &&, ||, >&,
// <& or &> (no job runs alongside another).
func onlyAndOr(raw string) bool {
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c != '&' && c != '|' {
			continue
		}
		if i+1 < len(raw) && raw[i+1] == c {
			i++
			continue
		}
		if c == '&' && (i > 0 && (raw[i-1] == '>' || raw[i-1] == '<') || i+1 < len(raw) && raw[i+1] == '>') {
			continue
		}
		return false
	}
	return true
}
