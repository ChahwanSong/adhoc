package remote

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// make and just run recipes from a makefile (v0.10 re-review of D1): the
// recipes of the targets a command line asks for (and their
// prerequisites) are evaluated as shell text inside a frame for the
// makefile, so `make deploy` whose recipe runs ./fix.sh follows fix.sh
// like `bash fix.sh`. Variables given on the command line (make
// HOST=gpu1) or in the environment take make's precedence over the
// makefile's assignments; literal include files are read too. Lines the
// parser does not attribute to any rule get the interpreter text scan;
// the recipes of targets that are not run are not looked at (round 1:
// a whole-file scan made `make test` ask for a deploy target's host).

// makeLaunchers run recipes from a makefile.
var makeLaunchers = setOf("make", "gmake", "bmake", "just")

// makeOpts are, per launcher, the short options taking a value (also at
// the end of a flag cluster: make -sf other.mk) and the long ones.
var makeOpts = map[bool]struct {
	short string
	long  []string
}{
	false: {short: "fCIoW", long: []string{"--file", "--makefile", "--directory", "--include-dir", "--old-file",
		"--assume-old", "--what-if", "--new-file", "--assume-new", "--jobserver-style", "--eval"}},
	true: {short: "fdc", long: []string{"--justfile", "--working-directory", "--command", "--shell", "--shell-arg",
		"--dotenv-filename", "--dotenv-path", "--chooser", "--color", "--dump-format", "--list-heading",
		"--list-prefix", "--unstable", "--timestamp-format", "--tempdir"}},
}

const (
	// maxMakeExpand bounds the bytes make variable expansion substitutes
	// per makefile, maxMakeRefs the references it visits (so references
	// that expand to nothing cannot multiply the work), and maxMakeRecipe
	// one expanded recipe line; the check's deadline bounds it too.
	// Beyond them references stay unexpanded and the check counts as not
	// finished.
	maxMakeExpand = 1 << 20
	maxMakeRefs   = 1 << 20
	maxMakeRecipe = maxLocalScript
	// maxMakeIncludes bounds the include files read per makefile.
	maxMakeIncludes = 8
)

// makeCmd is what a make (just) command line asks for.
type makeCmd struct {
	targets  []string
	any      bool             // a dynamic target: every recipe may run
	vars     map[string]eword // NAME=VALUE operands (and just --set)
	env      map[string]eword // variables in the environment make starts with
	envFirst bool             // make -e: the environment wins over the makefile
	dry      bool             // make -n/-q/-t: only $(MAKE) and + recipe lines run
	noRun    bool             // just --dry-run/--list/--show ...: no recipe runs
}

// key identifies a make run for the recursion check: the same makefile
// asked for other targets ($(MAKE) wipe in deploy's recipe) is evaluated
// again; the same request again is a loop.
func (mc makeCmd) key(real string) string {
	t := append([]string(nil), mc.targets...)
	sort.Strings(t)
	var vs []string
	for k, v := range mc.vars {
		vs = append(vs, k+"="+v.text)
	}
	sort.Strings(vs)
	flags := ""
	if mc.any {
		flags += " any"
	}
	if mc.dry {
		flags += " dry"
	}
	return strings.Join([]string{real, strings.Join(t, " "), strings.Join(vs, " "), flags}, "\x00")
}

// makeLaunch follows the makefile make would read (-f FILE, else
// GNUmakefile, makefile, Makefile in the -C directory or the working
// directory; just: justfile): the recipes of the requested targets (the
// default one without any) evaluated as typed commands, run in the -C
// directory.
func (g *guardRun) makeLaunch(name string, args []eword, env *evalEnv, depth int) {
	just := name == "just"
	var dir, files []eword
	if just {
		files = append(clusterOpts(args, "f"), optArgs(args, nil, []string{"--justfile"})...)
		dir = append(clusterOpts(args, "d"), optArgs(args, nil, []string{"--working-directory"})...)
	} else {
		files = append(clusterOpts(args, "f"), optArgs(args, nil, []string{"--file", "--makefile"})...)
		dir = append(clusterOpts(args, "C"), optArgs(args, nil, []string{"--directory"})...)
	}
	base := ""
	for _, d := range dir {
		if d.dynamic {
			g.unknownScript()
			return
		}
		if filepath.IsAbs(d.text) || strings.HasPrefix(d.text, "~") || base == "" {
			base = d.text // make -C a -C b is a/b
		} else {
			base = filepath.Join(base, d.text)
		}
	}
	mc := makeTargets(args, just)
	if mc.noRun {
		return // just --list, --show, --dry-run ...: no recipe runs
	}
	mc.dry = mc.dry || g.makeDry // MAKEFLAGS of make -n reach nested makes
	mc.env = makeEnv(env)
	if just && len(files) == 0 {
		g.justSearch(base, mc, env, depth)
		return
	}
	if len(files) == 0 {
		for _, n := range []string{"GNUmakefile", "makefile", "Makefile"} {
			files = append(files, eword{text: n})
		}
	}
	saved := g.saveDirs()
	defer g.restoreDirs(saved)
	if base != "" {
		cands, known := g.execCandidates(base)
		if len(cands) > 0 {
			g.execDirs = cands
		}
		g.dirsUnknown = g.dirsUnknown || !known
		// The recipes run there: relative paths are relative to it.
		g.cwd, g.cdSeen = "", true
		if d, ok := g.singleDir(); ok {
			g.cwd = d
		}
	}
	for _, f := range files {
		if f.dynamic {
			g.unknownScript()
			continue
		}
		p := f.text
		cands, known := g.execCandidates(p)
		if !known {
			g.unknownScript()
		}
		for _, abs := range cands {
			g.makeFile(abs, p, just, mc, env, depth)
		}
	}
}

// justSearch follows the justfile just finds without -f: the first file
// named justfile or .justfile (in any case) in the -d (or working)
// directory or one of its parents. Its recipes run in its directory.
func (g *guardRun) justSearch(base string, mc makeCmd, env *evalEnv, depth int) {
	if base == "" {
		base = "."
	}
	dirs, known := g.execCandidates(base)
	if !known {
		g.unknownScript()
	}
	for _, d := range dirs {
		if g.exhausted {
			return
		}
		jf := justfileFind(d)
		if jf == "" {
			continue
		}
		saved := g.saveDirs()
		g.execDirs, g.dirsUnknown = []string{filepath.Dir(jf)}, false
		g.cwd, g.cdSeen = filepath.Dir(jf), true
		g.makeFile(jf, "", true, mc, env, depth)
		g.restoreDirs(saved)
	}
}

// justfileFind returns the justfile just reads for a run in dir: the
// first file named justfile or .justfile, in any case, in dir or one of
// its parents ("" when there is none).
func justfileFind(dir string) string {
	for i := 0; i < 64; i++ {
		if ents, err := os.ReadDir(dir); err == nil {
			for _, e := range ents {
				if n := strings.ToLower(e.Name()); (n == "justfile" || n == ".justfile") && !e.IsDir() {
					return filepath.Join(dir, e.Name())
				}
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return ""
}

// makeEnv is the environment a make command starts with, as far as the
// command line sets it (NAME=VALUE before make, export, assignments).
func makeEnv(env *evalEnv) map[string]eword {
	out := map[string]eword{}
	if env == nil {
		return out
	}
	for k, v := range env.vars {
		if !validVarName(k) {
			continue
		}
		if v.dynamic || len(v.vals) != 1 {
			out[k] = eword{text: "$" + k, dynamic: true}
		} else {
			out[k] = eword{text: v.vals[0]}
		}
	}
	return out
}

// makeSrc is one makefile read for a make command (the makefile itself or
// a file it includes).
type makeSrc struct {
	abs, path, shown, text string
	dropped                []int // lines the parser attributes to no rule (1-based)
	frame                  *scriptFrame
}

// makeFile follows one makefile candidate.
func (g *guardRun) makeFile(abs, typed string, just bool, mc makeCmd, env *evalEnv, depth int) {
	if g.exhausted {
		return
	}
	r := g.readExec(abs)
	switch r.kind {
	case readMissing:
		if r.stale {
			g.unknownScript()
		}
		return
	case readText, readScan:
	default:
		g.unknownScript()
		return
	}
	real := r.real
	if real == "" {
		real = abs
	}
	// A recipe may run make again on the same makefile for other targets
	// ($(MAKE) wipe): that is evaluated too; the same request is a loop.
	key := mc.key(real)
	if contains(g.makeStack, key) {
		return
	}
	g.makeStack = append(g.makeStack, key)
	defer func() { g.makeStack = g.makeStack[:len(g.makeStack)-1] }()
	g.followed++
	f := &scriptFrame{abs: real, path: abs, shown: g.shownScript(typed, abs), text: r.text, line: 1}
	g.withFrame(f, func() {
		// A makefile over maxLocalScript (up to maxScanFile) is still
		// parsed (that is linear) while the scan budget allows it, so
		// `make test` does not get the deploy target's text scan.
		if (r.kind != readText && !g.spend(len(r.text))) || len(g.scripts) > maxScriptDepth {
			// Too large, or nested too deep to evaluate: the whole file
			// gets the text scan; what its recipes would run further is
			// not looked at.
			g.textScan(f)
			g.deepFinding(f.text)
			return
		}
		mf := newMakefile(just, mc)
		mf.deadline = g.deadline
		if !just {
			mf.curdir = g.makeCurdir(abs, typed)
		}
		main := &makeSrc{abs: real, path: abs, shown: f.shown, text: r.text, frame: f}
		mf.parse(main)
		g.makeIncludes(mf, main, 0)
		recipes := mf.selectRecipes(mc.targets, mc.any)
		if mf.missing && mf.unreadInclude {
			g.unknownScript() // a target only an unread include may define
		}
		for _, src := range mf.srcs {
			g.scanDropped(src, src == main)
		}
		base := g.saveDirs()
		savedDry := g.makeDry
		g.makeDry = mc.dry
		defer func() { g.makeDry = savedDry }()
		for _, rc := range recipes {
			if g.exhausted {
				break
			}
			if mc.dry && !rc.always {
				continue // make -n prints it; only $(MAKE) and + lines run
			}
			// Each recipe line runs in a shell of its own, in make's
			// directory: a cd in one does not carry over.
			g.restoreDirs(base)
			if rc.src == nil || rc.src == main {
				f.line = rc.line
				g.scriptText(rc.text, nil, env, depth+1)
				continue
			}
			sf := rc.src.frame
			sf.line = rc.line
			g.withFrame(sf, func() { g.scriptText(rc.text, nil, env, depth+1) })
		}
		g.restoreDirs(base)
		if mf.over {
			// Variable expansion ran over its bound: what the recipes run
			// is not fully known (they were checked as far as expanded).
			g.exhausted = true
			if len(g.hosts) > 0 {
				g.add(finding{kind: findOpaque, host: "?", pattern: PatternTooComplex, cmd: g.raw, loc: f.shown})
			}
			if g.flowMode {
				g.add(finding{kind: findLocal, pattern: PatternLocal + PatternTooComplex, cmd: g.raw, loc: f.shown})
			}
		}
	})
}

// makeCurdir is make's working directory ($(CURDIR)) for the makefile
// candidate abs, typed as typed: the directory abs was resolved in, or
// the working directory when the guard knows it exactly ("" otherwise).
func (g *guardRun) makeCurdir(abs, typed string) string {
	if typed != "" && !filepath.IsAbs(typed) && !strings.HasPrefix(typed, "~") {
		rel := string(filepath.Separator) + filepath.Clean(typed)
		if d := strings.TrimSuffix(abs, rel); d != abs && d != "" {
			return d
		}
		return ""
	}
	if d, ok := g.singleDir(); ok {
		return d
	}
	return ""
}

// makeIncludes reads the literal include files of src (make's include,
// -include and sinclude, just's import) into mf.
func (g *guardRun) makeIncludes(mf *makefile, src *makeSrc, level int) {
	incs := mf.includes
	mf.includes = nil
	for _, inc := range incs {
		if g.exhausted {
			return
		}
		if len(mf.srcs) > maxMakeIncludes || level >= 2 || strings.ContainsAny(inc.name, "$*?[`") {
			mf.unreadInclude = true
			continue
		}
		cands, known := g.execCandidates(inc.name)
		if !known {
			mf.unreadInclude = true
		}
		for _, abs := range cands {
			r := g.readExec(abs)
			if r.kind == readMissing && inc.optional {
				continue
			}
			if r.kind != readText {
				mf.unreadInclude = true
				continue
			}
			real := r.real
			if real == "" {
				real = abs
			}
			dup := false
			for _, s := range mf.srcs {
				dup = dup || s.abs == real
			}
			if dup {
				continue
			}
			shown := g.shownScript("", abs)
			s := &makeSrc{abs: real, path: abs, shown: shown, text: r.text,
				frame: &scriptFrame{abs: real, path: abs, shown: shown, text: r.text, line: 1}}
			mf.parse(s)
			g.makeIncludes(mf, s, level+1)
			break
		}
	}
}

// scanDropped gives the lines of a makefile that the parser attributes to
// no rule (a directive it does not know, text outside any rule) the
// interpreter text scan, with their line numbers. top: src's frame is the
// innermost one.
func (g *guardRun) scanDropped(src *makeSrc, top bool) {
	if len(src.dropped) == 0 || src.frame == nil {
		return
	}
	lines := strings.Split(src.text, "\n")
	keep := make([]string, len(lines))
	for _, n := range src.dropped {
		if n-1 < len(lines) {
			keep[n-1] = lines[n-1]
		}
	}
	f := src.frame
	old := f.text
	f.text = strings.Join(keep, "\n")
	defer func() { f.text = old }()
	if top {
		g.textScan(f)
		return
	}
	g.withFrame(f, func() { g.textScan(f) })
}

// makeTargets parses a make (just) command line: the targets (just:
// recipes) it names, its variable operands and -e. A dynamic word in
// target position makes every recipe count; dynamic option values
// (-j$(nproc)) and NAME=$(cmd) operands do not.
func makeTargets(args []eword, just bool) makeCmd {
	mc := makeCmd{vars: map[string]eword{}}
	opts := makeOpts[just]
	operand := func(b eword) {
		if m := makeVarOperandRE.FindStringSubmatch(b.text); m != nil {
			v := eword{text: m[3], dynamic: b.dynamic || (m[2] != "" && m[2] != ":" && m[2] != "::")}
			mc.vars[m[1]] = v
			return
		}
		switch {
		case b.dynamic:
			mc.any = true
		case isDigits(b.text):
		default:
			mc.targets = append(mc.targets, b.text)
		}
	}
	optional := func(i int) bool { // an optional value of -j/-l
		return i+1 < len(args) && (isDigits(args[i+1].text) || (args[i+1].dynamic && !strings.HasPrefix(args[i+1].text, "-") &&
			!makeVarOperandRE.MatchString(args[i+1].text) && strings.HasPrefix(args[i+1].text, "$")))
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		t := a.text
		switch {
		case t == "--" && !a.dynamic:
			for _, b := range args[i+1:] {
				operand(b)
			}
			return mc
		case strings.HasPrefix(t, "--"):
			n, _, eq := strings.Cut(t, "=")
			switch {
			case just && justNoRun[n]:
				mc.noRun = true
			case eq:
			case !just && (longAbbrev(n, "--just-print") || longAbbrev(n, "--dry-run") || longAbbrev(n, "--recon") ||
				longAbbrev(n, "--question") || longAbbrev(n, "--touch")):
				mc.dry = true
			case !just && longAbbrev(n, "--environment-overrides"):
				mc.envFirst = true
			case just && n == "--set":
				if i+2 < len(args) {
					mc.vars[args[i+1].text] = args[i+2]
				}
				i += 2
			case !just && (longAbbrev(n, "--jobs") || longAbbrev(n, "--load-average")):
				if optional(i) {
					i++
				}
			case contains(opts.long, n):
				i++
			}
		case strings.HasPrefix(t, "-") && len(t) > 1:
			for j := 1; j < len(t); j++ {
				c := t[j]
				if c == 'e' && !just {
					mc.envFirst = true
				}
				if !just && (c == 'n' || c == 'q' || c == 't') {
					mc.dry = true // -n, -q, -t: make runs no recipe (but $(MAKE) and + lines)
				}
				if just && (c == 'n' || c == 'l' || c == 's' || c == 'h' || c == 'V') {
					mc.noRun = true // --dry-run, --list, --show, --help, --version
				}
				if !just && c == 'O' {
					break // -O[TYPE]: the rest is its value
				}
				if strings.IndexByte(opts.short, c) >= 0 {
					if j == len(t)-1 {
						i++
					}
					break
				}
				if !just && (c == 'j' || c == 'l') {
					if j == len(t)-1 && optional(i) {
						i++
					}
					break
				}
			}
		default:
			operand(a)
		}
	}
	return mc
}

// justNoRun are just's options that run no recipe.
var justNoRun = setOf("--dry-run", "--show", "--list", "--summary", "--dump", "--evaluate", "--variables", "--fmt",
	"--groups", "--help", "--version", "--init", "--completions", "--changelog")

// makeVarOperandRE is a variable operand of make (NAME=VALUE, NAME:=VALUE,
// NAME+=VALUE ...) or just (NAME=VALUE).
var makeVarOperandRE = regexp.MustCompile(`^([A-Za-z_.][A-Za-z0-9_.-]*)(:{0,3}|\?|\+|!)=(.*)$`)

// makeRule is a rule of a makefile (just: a recipe).
type makeRule struct {
	name    string
	prereqs []string
	recipes []makeRecipe
	params  []string // just: the recipe's parameters
}

// makeRecipe is one recipe command, its line and the file it is in.
// always: make -n still runs it (a + prefix, or $(MAKE) in it).
type makeRecipe struct {
	line   int
	text   string
	src    *makeSrc
	always bool
}

// makeInclude is an include directive (just: import).
type makeInclude struct {
	name     string
	optional bool
}

// makefile is a parsed makefile: its rules, the default target and the
// variables it assigns.
type makefile struct {
	rules map[string]*makeRule
	order []string // targets in file order
	def   string
	vars  map[string]string
	unres map[string]bool // variables whose value the guard cannot know
	cmd   makeCmd
	just  bool

	srcs          []*makeSrc
	includes      []makeInclude // not yet read
	unreadInclude bool          // an include the guard did not read
	missing       bool          // a requested target has no rule
	left          int           // expansion bytes left (maxMakeExpand)
	refsLeft      int           // references left to visit (maxMakeRefs)
	over          bool          // the expansion bound (or the check's deadline) was reached
	deadline      time.Time     // the check's deadline (zero = none)
	ticks         int           // references visited since the deadline was last looked at

	simple     map[string]bool   // variables assigned with := (expanded once, when assigned)
	curdir     string            // $(CURDIR): make's directory ("" = not known exactly)
	list       []string          // $(MAKEFILE_LIST): the makefiles read so far
	conds      []makeCond        // the conditional directives (ifeq ... endif) being read
	undefEmpty bool              // evaluating a condition: an undefined variable is empty
	memo       map[string]string // expanded values of recursive variables (cleared by an assignment)
	autoUsed   bool              // the expansion in progress used an automatic variable ($@, $<, ...)
}

// A conditional directive's branch is taken, not taken, or the guard
// cannot tell (it depends on a value the guard does not know).
const (
	condFalse = iota
	condTrue
	condUnknown
)

// makeCond is an ifeq/ifneq/ifdef/ifndef block being read: the state of
// its current branch and whether an earlier branch was taken.
type makeCond struct{ state, taken int }

// makeAssignRE is a make variable assignment (NAME = value, :=, ::=,
// :::=, ?=, +=; export/override prefixes). != (a shell command's output)
// leaves the variable unknown.
var makeAssignRE = regexp.MustCompile(`^((?:(?:export|override|private)\s+)*)(\.?[A-Za-z_][A-Za-z0-9_.-]*)\s*(:{0,3}=|\?=|\+=|!=)\s*(.*)$`)

// justAssignRE is a justfile assignment (name := value).
var justAssignRE = regexp.MustCompile(`^(?:export\s+)?([A-Za-z_][A-Za-z0-9_-]*)\s*:=\s*(.*)$`)

// makeDirectives are make's conditional directives: recipe lines inside
// them still belong to the rule above (both branches count).
var makeDirectives = setOf("ifeq", "ifneq", "ifdef", "ifndef", "else", "endif")

func newMakefile(just bool, mc makeCmd) *makefile {
	mf := &makefile{rules: map[string]*makeRule{}, vars: map[string]string{}, unres: map[string]bool{},
		simple: map[string]bool{}, just: just, cmd: mc, left: maxMakeExpand, refsLeft: maxMakeRefs}
	// The environment, then the command line (which wins over both the
	// environment and the makefile, unless the makefile says override).
	for k, v := range mc.env {
		mf.setVar(k, v)
	}
	for k, v := range mc.vars {
		mf.setVar(k, v)
	}
	return mf
}

func (mf *makefile) setVar(k string, v eword) {
	mf.memo = nil
	if v.dynamic || v.text == "" {
		delete(mf.vars, k)
		mf.unres[k] = true
		return
	}
	delete(mf.unres, k)
	mf.vars[k] = v.text
}

// parseMakefile reads the explicit rules of a makefile (just: the
// recipes of a justfile) and its variable assignments.
func parseMakefile(text string, just bool) *makefile {
	mf := newMakefile(just, makeCmd{})
	mf.parse(&makeSrc{text: text})
	return mf
}

// parse reads the rules, assignments and includes of src into mf. Recipe
// lines lose their @, - and + prefixes and backslash continuations are
// joined.
func (mf *makefile) parse(src *makeSrc) {
	mf.srcs = append(mf.srcs, src)
	if src.path != "" {
		mf.list = append(mf.list, src.path)
	}
	just := mf.just
	lines := strings.Split(src.text, "\n")
	var cur []*makeRule
	drop := func(from, to int) {
		for n := from; n <= to; n++ {
			src.dropped = append(src.dropped, n)
		}
	}
	for i := 0; i < len(lines); i++ {
		start := i + 1
		l := strings.TrimSuffix(lines[i], "\r")
		indented := strings.HasPrefix(l, "\t") || (just && strings.HasPrefix(l, " "))
		for strings.HasSuffix(l, "\\") && i+1 < len(lines) {
			i++
			next := strings.TrimSuffix(lines[i], "\r")
			if indented {
				next = strings.TrimPrefix(next, "\t")
			}
			l = l[:len(l)-1] + " " + next
		}
		trimmed := strings.TrimSpace(l)
		word, rest, _ := strings.Cut(trimmed, " ")
		switch {
		case trimmed == "" || (strings.HasPrefix(trimmed, "#") && !strings.HasPrefix(trimmed, "#!")):
			continue
		case indented && cur != nil:
			mf.addRecipe(cur, start, trimmed, src)
			continue
		case indented:
			drop(start, i+1)
			continue
		case !just && makeDirectives[word]:
			// The recipe lines of both branches stay with the rule; the
			// assignments of a branch not taken do not happen, and those of
			// a branch the guard cannot decide leave the variable unknown.
			mf.directive(word, rest)
			continue
		case !just && (word == "include" || word == "-include" || word == "sinclude"):
			for _, n := range strings.Fields(mf.expand(rest, nil, 0)) {
				mf.includes = append(mf.includes, makeInclude{name: n, optional: word != "include"})
			}
			continue
		case just && (word == "import" || word == "import?"):
			if n := strings.Trim(strings.TrimSpace(rest), `"'`); n != "" {
				mf.includes = append(mf.includes, makeInclude{name: n, optional: word == "import?"})
			}
			continue
		case !just && (word == "define" || ((word == "override" || word == "export" || word == "private") && strings.HasPrefix(strings.TrimSpace(rest), "define "))):
			// define NAME [=] ... endef: a multi-line variable (a canned
			// recipe used as $(NAME) or $(call NAME,...)).
			name := strings.Fields(strings.TrimPrefix(trimmed[strings.Index(trimmed, "define")+len("define"):], " "))
			var body []string
			j := i + 1
			for ; j < len(lines) && strings.TrimSpace(strings.TrimSuffix(lines[j], "\r")) != "endef"; j++ {
				body = append(body, strings.TrimPrefix(strings.TrimSuffix(lines[j], "\r"), "\t"))
			}
			if len(name) > 0 {
				mf.assign(name[0], "=", strings.Join(body, "\n"), strings.Contains(trimmed, "override"))
			}
			i = j
			cur = nil
			continue
		}
		var targets, prereqs []string
		var inline string
		var ok bool
		if just {
			var params []string
			targets, prereqs, params, ok = justHeader(l)
			if ok {
				cur = cur[:0:0]
				for _, t := range targets {
					r := mf.rule(t)
					r.prereqs = append(r.prereqs, prereqs...)
					r.params = params
					cur = append(cur, r)
				}
				continue
			}
		} else {
			targets, prereqs, inline, ok = makeRuleLine(l)
		}
		if !ok {
			cur = nil
			if just {
				if m := justAssignRE.FindStringSubmatch(trimmed); m != nil {
					mf.justAssign(m[1], m[2])
				} else if !strings.HasPrefix(trimmed, "set ") && !strings.HasPrefix(trimmed, "alias ") &&
					!strings.HasPrefix(trimmed, "[") && !strings.HasPrefix(trimmed, "mod ") {
					drop(start, i+1)
				}
			} else if m := makeAssignRE.FindStringSubmatch(trimmed); m != nil {
				mf.assign(m[2], m[3], m[4], strings.Contains(m[1], "override"))
			} else if !strings.HasPrefix(word, ".") && word != "export" && word != "unexport" && word != "vpath" {
				drop(start, i+1)
			}
			continue
		}
		cur = cur[:0:0]
		var names []string
		for _, t := range targets {
			if strings.Contains(t, "$") {
				// make expands target names when it reads them (wipe-$(ENV)).
				names = append(names, strings.Fields(mf.expand(t, nil, 0))...)
				continue
			}
			names = append(names, t)
		}
		for _, t := range names {
			r := mf.rule(t)
			r.prereqs = append(r.prereqs, prereqs...)
			cur = append(cur, r)
			if mf.def == "" && !strings.HasPrefix(t, ".") && !strings.Contains(t, "%") {
				mf.def = t
			}
		}
		if inline != "" {
			mf.addRecipe(cur, start, inline, src)
		}
	}
}

// directive applies a conditional directive (ifeq, ifneq, ifdef, ifndef,
// else [if...], endif) to the stack of conditionals being read.
func (mf *makefile) directive(word, rest string) {
	if i := strings.IndexByte(rest, '#'); i >= 0 {
		rest = rest[:i]
	}
	rest = strings.TrimSpace(rest)
	switch word {
	case "endif":
		if n := len(mf.conds); n > 0 {
			mf.conds = mf.conds[:n-1]
		}
	case "else":
		n := len(mf.conds)
		if n == 0 {
			return
		}
		c := &mf.conds[n-1]
		st := condTrue
		if w, r, _ := strings.Cut(rest, " "); makeDirectives[w] && w != "else" && w != "endif" {
			st = mf.evalCond(w, r)
		}
		switch {
		case c.taken == condTrue:
			st = condFalse
		case c.taken == condUnknown && st != condFalse:
			st = condUnknown
		}
		c.state = st
		if st == condTrue {
			c.taken = condTrue
		} else if st == condUnknown && c.taken == condFalse {
			c.taken = condUnknown
		}
	default:
		st := mf.evalCond(word, rest)
		mf.conds = append(mf.conds, makeCond{state: st, taken: st})
	}
}

// condState is the state of the branches being read, together.
func (mf *makefile) condState() int {
	st := condTrue
	for _, c := range mf.conds {
		switch c.state {
		case condFalse:
			return condFalse
		case condUnknown:
			st = condUnknown
		}
	}
	return st
}

// evalCond evaluates a conditional directive with the values known at
// that point of the makefile (a variable not defined anywhere is empty,
// as for make without it in the environment); a value the guard does not
// know (a $(shell ...), a function, a computed variable) makes it unknown.
func (mf *makefile) evalCond(word, rest string) int {
	mf.undefEmpty = true
	defer func() { mf.undefEmpty = false }()
	result := func(b bool) int {
		if b {
			return condTrue
		}
		return condFalse
	}
	switch word {
	case "ifdef", "ifndef":
		name := strings.TrimSpace(mf.expand(rest, nil, 0))
		if name == "" || strings.ContainsAny(name, "$ \t") || mf.unres[name] {
			return condUnknown
		}
		def := mf.vars[name] != "" || (name == "CURDIR" && mf.curdir != "") || name == "MAKE" || name == "MAKEFILE_LIST"
		return result(def == (word == "ifdef"))
	case "ifeq", "ifneq":
		a, b, ok := condArgs(rest)
		if !ok {
			return condUnknown
		}
		a, b = strings.TrimSpace(mf.expand(a, nil, 0)), strings.TrimSpace(mf.expand(b, nil, 0))
		if strings.Contains(a, "$") || strings.Contains(b, "$") {
			return condUnknown
		}
		return result((a == b) == (word == "ifeq"))
	}
	return condUnknown
}

// condQuotedRE is the "a" "b" (or 'a' 'b') form of ifeq's arguments.
var condQuotedRE = regexp.MustCompile(`^(?:"([^"]*)"|'([^']*)')\s+(?:"([^"]*)"|'([^']*)')$`)

// condArgs splits the arguments of ifeq/ifneq: (a,b) or "a" "b".
func condArgs(s string) (a, b string, ok bool) {
	if strings.HasPrefix(s, "(") && strings.HasSuffix(s, ")") {
		parts := splitMakeArgs(s[1:len(s)-1], 2)
		if len(parts) != 2 {
			return "", "", false
		}
		return parts[0], parts[1], true
	}
	m := condQuotedRE.FindStringSubmatch(s)
	if m == nil {
		return "", "", false
	}
	return m[1] + m[2], m[3] + m[4], true
}

// splitMakeArgs splits the arguments of a make function at its top-level
// commas into at most n parts (the last one keeps any further commas).
func splitMakeArgs(s string, n int) []string {
	var out []string
	depth, start := 0, 0
	for i := 0; i < len(s) && len(out) < n-1; i++ {
		switch s[i] {
		case '(', '{':
			depth++
		case ')', '}':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	return append(out, s[start:])
}

// rule returns the rule for target t, creating it.
func (mf *makefile) rule(t string) *makeRule {
	r := mf.rules[t]
	if r == nil {
		r = &makeRule{name: t}
		mf.rules[t] = r
		mf.order = append(mf.order, t)
		if mf.just && mf.def == "" {
			mf.def = t
		}
	}
	return r
}

// assign records a variable assignment. A variable given on the command
// line keeps its value unless the makefile overrides it; one from the
// environment keeps its value with make -e and is unknown after any
// assignment otherwise (exported or not, the guard cannot tell).
func (mf *makefile) assign(name, op, value string, override bool) {
	mf.memo = nil
	if _, ok := mf.cmd.vars[name]; ok && !override {
		return
	}
	switch mf.condState() {
	case condFalse:
		return // in a branch make does not take
	case condUnknown:
		// ifeq ($(ENV),prod) H = gpu1 else H = stor1: either may hold.
		delete(mf.vars, name)
		mf.unres[name] = true
		return
	}
	if _, ok := mf.cmd.env[name]; ok && !override {
		if mf.cmd.envFirst {
			return
		}
		// Exported or not (the guard cannot tell), the value may be the
		// environment's or the makefile's.
		delete(mf.vars, name)
		mf.unres[name] = true
		return
	}
	switch op {
	case "!=":
		delete(mf.vars, name) // a shell command's output: unknown
		mf.unres[name] = true
	case "?=":
		if _, ok := mf.vars[name]; !ok && !mf.unres[name] {
			mf.vars[name] = value
			mf.simple[name] = false
		}
	case "+=":
		if mf.unres[name] {
			return
		}
		if mf.simple[name] {
			value = mf.expand(value, nil, 0)
		}
		if old, ok := mf.vars[name]; ok && old != "" {
			value = old + " " + value
		}
		mf.vars[name] = value
	case ":=", "::=", ":::=":
		// A simply expanded variable: its value is expanded now, with the
		// variables (and $(MAKEFILE_LIST)) known at this point. The guard
		// reads include files after the makefile, so after an include it
		// is expanded when used instead (as before), where the include's
		// variables are known.
		delete(mf.unres, name)
		if len(mf.includes) > 0 {
			mf.vars[name] = value
			mf.simple[name] = false
			return
		}
		mf.vars[name] = mf.expand(value, nil, 0)
		mf.simple[name] = true
	default:
		delete(mf.unres, name)
		mf.vars[name] = value
		mf.simple[name] = false
	}
}

// justAssign records a justfile assignment: a quoted literal is known,
// anything else (a backtick command, env_var(), concatenation) is not.
func (mf *makefile) justAssign(name, value string) {
	if _, ok := mf.cmd.vars[name]; ok {
		return
	}
	value = strings.TrimSpace(value)
	if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] &&
		!strings.ContainsAny(value[1:len(value)-1], `"'`+"`") {
		delete(mf.unres, name)
		mf.vars[name] = value[1 : len(value)-1]
		return
	}
	delete(mf.vars, name)
	mf.unres[name] = true
}

// justVarRE is a just interpolation {{expr}}.
var justVarRE = regexp.MustCompile(`\{\{\s*(.*?)\s*\}\}`)

// expand substitutes make's variable references in text for rule r: the
// variables the makefile assigns (or the command line gives), make's own
// $(MAKE), $(CURDIR) and $(MAKEFILE_LIST), the automatic $@, $< and $^,
// $(call ...), the text functions of makeFuncArgs, and $$. $(shell CMD)
// becomes the shell's $(CMD). A variable make does not know becomes the
// shell's ${NAME} (make imports the environment: $(HOME), $(PWD)); one
// the makefile computes becomes ${MAKE_UNRESOLVED}; any other reference
// (a function such as $(wildcard ...)) stays as it is, so the shell sees
// an expansion it cannot resolve either. just: {{name}} of a known
// variable is substituted, any other interpolation becomes an unresolved
// shell expansion. The bytes substituted (maxMakeExpand) and the
// references visited (maxMakeRefs) are bounded; past that references stay
// unexpanded and mf.over is set.
func (mf *makefile) expand(text string, r *makeRule, depth int) string {
	if mf.just {
		return justVarRE.ReplaceAllStringFunc(text, func(m string) string {
			name := justVarRE.FindStringSubmatch(m)[1]
			if v, ok := mf.vars[name]; ok && validVarName(strings.ReplaceAll(name, "-", "_")) {
				return v
			}
			return "${JUST_UNRESOLVED}"
		})
	}
	if depth > 8 || !strings.Contains(text, "$") {
		return text
	}
	var b strings.Builder
	for i := 0; i < len(text); i++ {
		c := text[i]
		if c != '$' || i+1 == len(text) {
			b.WriteByte(c)
			continue
		}
		n := text[i+1]
		switch n {
		case '$':
			b.WriteByte('$')
			i++
			continue
		case '(', '{':
			close := byte(')')
			if n == '{' {
				close = '}'
			}
			j, level := i+1, 0
			for ; j < len(text); j++ {
				if text[j] == n {
					level++
				} else if text[j] == close {
					level--
					if level == 0 {
						break
					}
				}
			}
			if j >= len(text) {
				b.WriteString(text[i:])
				return b.String()
			}
			inner := text[i+2 : j]
			if !mf.chargeRef() {
				// every reference visited costs, so references that
				// expand to nothing cannot multiply the work unbounded
				b.WriteString(text[i : j+1])
				i = j
				continue
			}
			switch v, ok := mf.lookup(inner, r, depth); {
			case ok && mf.charge(len(v)):
				b.WriteString(v)
			case !ok && !mf.over && shellVarRE.MatchString(inner):
				// A variable make does not know comes from the
				// environment ($(HOME), $(PWD)): the shell's ${NAME}
				// resolves the same way. One the makefile computes
				// ($(shell ...), !=) stays unknown.
				if mf.unres[inner] {
					b.WriteString("${MAKE_UNRESOLVED}")
				} else {
					b.WriteString("${" + inner + "}")
				}
			default:
				b.WriteString(text[i : j+1])
			}
			i = j
			continue
		}
		if !mf.chargeRef() {
			b.WriteByte(c)
			continue
		}
		if v, ok := mf.lookup(string(n), r, depth); ok && mf.charge(len(v)) {
			b.WriteString(v)
			i++
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

// shellVarRE is a name that is also a shell variable name.
var shellVarRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// charge accounts for n substituted bytes; false once the bound is
// reached.
func (mf *makefile) charge(n int) bool {
	if mf.over || n > mf.left {
		mf.over = true
		return false
	}
	mf.left -= n
	return true
}

// chargeRef accounts for a reference visited; false once the bound or the
// check's deadline is reached.
func (mf *makefile) chargeRef() bool {
	if mf.over || mf.refsLeft <= 0 {
		mf.over = true
		return false
	}
	mf.refsLeft--
	if mf.ticks++; mf.ticks >= 1024 {
		mf.ticks = 0
		if !mf.deadline.IsZero() && time.Now().After(mf.deadline) {
			mf.over = true
			return false
		}
	}
	return true
}

// lookup is the value of the make variable name for rule r.
func (mf *makefile) lookup(name string, r *makeRule, depth int) (string, bool) {
	if mf.over {
		return "", false
	}
	if name != "" && strings.IndexByte("@<^+*?%|", name[0]) >= 0 {
		mf.autoUsed = true // the value depends on the rule: not memoised
	}
	switch name {
	case "@":
		if r != nil {
			return r.name, true
		}
		return "", false
	case "<", "^", "+":
		if r == nil {
			return "", false
		}
		pre := strings.Fields(mf.expand(strings.Join(r.prereqs, " "), r, depth+1))
		if name == "<" {
			pre = pre[:min(len(pre), 1)]
		}
		return strings.Join(pre, " "), true
	}
	if fn, rest, ok := strings.Cut(name, " "); ok && fn != "call" {
		return mf.function(fn, rest, r, depth)
	}
	if fn, rest, ok := strings.Cut(name, " "); ok && fn == "call" {
		// $(call NAME,ARG1,...): NAME's value with $(1), $(2) ... bound.
		parts := strings.Split(rest, ",")
		v, ok := mf.vars[strings.TrimSpace(mf.expand(parts[0], r, depth+1))]
		if !ok {
			return "", false
		}
		for k := len(parts) - 1; k >= 1; k-- {
			a := mf.expand(parts[k], r, depth+1)
			v = strings.NewReplacer("$("+itoa(k)+")", a, "${"+itoa(k)+"}", a, "$"+itoa(k), a).Replace(v)
		}
		return mf.expand(v, r, depth+1), true
	}
	if mf.unres[name] {
		return "", false
	}
	if v, ok := mf.vars[name]; ok {
		if mf.simple[name] {
			return v, true
		}
		// A recursive variable is expanded once (until the next
		// assignment) unless its value uses an automatic variable.
		if c, ok := mf.memo[name]; ok && !mf.undefEmpty {
			return c, true
		}
		savedAuto := mf.autoUsed
		mf.autoUsed = false
		out := mf.expand(v, r, depth+1)
		if !mf.autoUsed && !mf.over && !mf.undefEmpty {
			if mf.memo == nil {
				mf.memo = map[string]string{}
			}
			mf.memo[name] = out
		}
		mf.autoUsed = mf.autoUsed || savedAuto
		return out, true
	}
	switch {
	case name == "MAKE":
		return "make", true
	case name == "CURDIR" && mf.curdir != "":
		return mf.curdir, true
	case name == "MAKEFILE_LIST" && len(mf.list) > 0:
		return strings.Join(mf.list, " "), true
	case mf.undefEmpty && shellVarRE.MatchString(name):
		return "", true // an undefined variable in a condition
	}
	return "", false
}

// makeFuncArgs are make's text functions the guard computes (when all
// their arguments are known), with their argument counts.
var makeFuncArgs = map[string]int{"subst": 3, "patsubst": 3, "strip": 1, "findstring": 2, "filter": 2,
	"filter-out": 2, "sort": 1, "word": 2, "words": 1, "firstword": 1, "lastword": 1, "dir": 1, "notdir": 1,
	"suffix": 1, "basename": 1, "addsuffix": 2, "addprefix": 2, "abspath": 1, "realpath": 1}

// function computes the make function call $(fn rest): the text
// functions of makeFuncArgs, and $(shell CMD) as the shell's $(CMD) (the
// guard then checks CMD as a command the recipe runs). Others ($(wildcard
// ...), $(foreach ...)) are not computed.
func (mf *makefile) function(fn, rest string, r *makeRule, depth int) (string, bool) {
	if fn == "shell" {
		return "$(" + mf.expand(rest, r, depth+1) + ")", true
	}
	n, ok := makeFuncArgs[fn]
	if !ok {
		return "", false
	}
	args := splitMakeArgs(rest, n)
	if len(args) != n {
		return "", false
	}
	for i := range args {
		args[i] = mf.expand(args[i], r, depth+1)
		if strings.Contains(args[i], "$") {
			return "", false
		}
	}
	last := strings.Fields(args[n-1])
	each := func(f func(w string) (string, bool)) (string, bool) {
		var out []string
		for _, w := range last {
			v, ok := f(w)
			if !ok {
				return "", false
			}
			if v != "" {
				out = append(out, v)
			}
		}
		return strings.Join(out, " "), true
	}
	switch fn {
	case "subst":
		return strings.ReplaceAll(args[2], args[0], args[1]), true
	case "patsubst":
		pat, repl := strings.TrimSpace(args[0]), strings.TrimSpace(args[1])
		return each(func(w string) (string, bool) {
			if stem, ok := makeMatch(pat, w); ok {
				return strings.Replace(repl, "%", stem, 1), true
			}
			return w, true
		})
	case "strip":
		return strings.Join(last, " "), true
	case "findstring":
		if strings.Contains(args[1], args[0]) {
			return args[0], true
		}
		return "", true
	case "filter", "filter-out":
		pats := strings.Fields(args[0])
		return each(func(w string) (string, bool) {
			hit := false
			for _, p := range pats {
				_, ok := makeMatch(p, w)
				hit = hit || ok
			}
			if hit == (fn == "filter") {
				return w, true
			}
			return "", true
		})
	case "sort":
		s := append([]string(nil), last...)
		sort.Strings(s)
		var out []string
		for i, w := range s {
			if i == 0 || w != s[i-1] {
				out = append(out, w)
			}
		}
		return strings.Join(out, " "), true
	case "word":
		k := 0
		for _, c := range strings.TrimSpace(args[0]) {
			if c < '0' || c > '9' || k > 1<<20 {
				return "", false
			}
			k = k*10 + int(c-'0')
		}
		if k < 1 {
			return "", false
		}
		if k > len(last) {
			return "", true
		}
		return last[k-1], true
	case "words":
		return itoa(len(last)), true
	case "firstword":
		if len(last) == 0 {
			return "", true
		}
		return last[0], true
	case "lastword":
		if len(last) == 0 {
			return "", true
		}
		return last[len(last)-1], true
	case "dir":
		return each(func(w string) (string, bool) {
			if i := strings.LastIndexByte(w, '/'); i >= 0 {
				return w[:i+1], true
			}
			return "./", true
		})
	case "notdir":
		return each(func(w string) (string, bool) { return w[strings.LastIndexByte(w, '/')+1:], true })
	case "suffix", "basename":
		return each(func(w string) (string, bool) {
			i := strings.LastIndexByte(w, '.')
			if i < 0 || strings.LastIndexByte(w, '/') > i {
				if fn == "suffix" {
					return "", true
				}
				return w, true
			}
			if fn == "suffix" {
				return w[i:], true
			}
			return w[:i], true
		})
	case "addsuffix", "addprefix":
		return each(func(w string) (string, bool) {
			if fn == "addsuffix" {
				return w + strings.TrimSpace(args[0]), true
			}
			return strings.TrimSpace(args[0]) + w, true
		})
	case "abspath", "realpath":
		// realpath is computed lexically too: a symlink only changes
		// the spelling, which the path checks resolve themselves.
		return each(func(w string) (string, bool) {
			if !strings.HasPrefix(w, "/") {
				if mf.curdir == "" {
					return "", false
				}
				w = mf.curdir + "/" + w
			}
			return path.Clean(w), true
		})
	}
	return "", false
}

// makeMatch matches a make pattern (at most one %) against w and
// returns the stem.
func makeMatch(pat, w string) (string, bool) {
	pre, suf, ok := strings.Cut(pat, "%")
	if !ok {
		return "", pat == w
	}
	if len(w) < len(pre)+len(suf) || !strings.HasPrefix(w, pre) || !strings.HasSuffix(w, suf) {
		return "", false
	}
	return w[len(pre) : len(w)-len(suf)], true
}

func itoa(n int) string {
	if n < 10 {
		return string(rune('0' + n))
	}
	return itoa(n/10) + string(rune('0'+n%10))
}

func (mf *makefile) addRecipe(rules []*makeRule, line int, text string, src *makeSrc) {
	body := strings.TrimLeft(text, "@-+ \t")
	if body == "" {
		return
	}
	always := strings.Contains(text[:len(text)-len(body)], "+") || strings.Contains(body, "$(MAKE)") || strings.Contains(body, "${MAKE}")
	for _, r := range rules {
		r.recipes = append(r.recipes, makeRecipe{line: line, text: body, src: src, always: always})
	}
}

// makeRuleLine parses a make rule line "targets: prereqs [; recipe]"
// (also "::"); assignments (=, :=, ::=, target-specific variables) and
// directives are not rules.
func makeRuleLine(l string) (targets, prereqs []string, inline string, ok bool) {
	i := strings.IndexByte(l, ':')
	if i <= 0 || strings.Contains(l[:i], "=") {
		return nil, nil, "", false
	}
	rest := strings.TrimPrefix(l[i+1:], ":")
	if strings.HasPrefix(rest, "=") || strings.HasPrefix(rest, ":=") {
		return nil, nil, "", false
	}
	pre, inline, _ := strings.Cut(rest, ";")
	if strings.Contains(pre, "=") {
		return nil, nil, "", false
	}
	targets = strings.Fields(l[:i])
	return targets, strings.Fields(pre), strings.TrimSpace(inline), len(targets) > 0
}

// justHeader parses a justfile recipe header "[@]name [params]: [deps]";
// settings, aliases, assignments (:=) and attributes are not recipes.
func justHeader(l string) (targets, deps, params []string, ok bool) {
	i := strings.IndexByte(l, ':')
	if i <= 0 || strings.HasPrefix(l[i:], ":=") || strings.HasPrefix(l, "[") {
		return nil, nil, nil, false
	}
	head := strings.Fields(l[:i])
	if len(head) == 0 {
		return nil, nil, nil, false
	}
	switch head[0] {
	case "set", "alias", "import", "import?", "mod", "export":
		return nil, nil, nil, false
	}
	name := strings.TrimPrefix(head[0], "@")
	for _, p := range head[1:] {
		p = strings.TrimLeft(p, "*+$")
		if n, _, _ := strings.Cut(p, "="); n != "" {
			params = append(params, n)
		}
	}
	for _, d := range strings.Fields(strings.NewReplacer("(", " ", ")", " ", "&&", " ").Replace(l[i+1:])) {
		if d != "" && !strings.ContainsAny(d, `"'`) {
			deps = append(deps, d)
		}
	}
	return []string{name}, deps, params, name != ""
}

// selectRecipes returns the recipes that may run for the requested
// targets (the default target without any; .DEFAULT_GOAL when set) and
// their prerequisites, in file order per rule. A target with no explicit
// rule may be built by a pattern rule, so the pattern rules' recipes
// count; with a dynamic target every recipe does. Recipe lines lose @, -
// and + prefixes again after expansion ($(Q)./x.sh).
func (mf *makefile) selectRecipes(targets []string, anyTarget bool) []makeRecipe {
	var out []makeRecipe
	add := func(r *makeRule) {
		saved := mf.vars
		if mf.just && len(r.params) > 0 {
			// a recipe parameter's value is given when it runs
			mf.vars = make(map[string]string, len(saved))
			for k, v := range saved {
				if !contains(r.params, k) {
					mf.vars[k] = v
				}
			}
		}
		for _, rc := range r.recipes {
			text := strings.TrimLeft(mf.expand(rc.text, r, 0), "@-+ \t")
			if len(text) > maxMakeRecipe {
				mf.over = true // checked as far as it goes, then not finished
				text = text[:maxMakeRecipe]
			}
			if text != "" {
				out = append(out, makeRecipe{line: rc.line, text: text, src: rc.src, always: rc.always})
			}
		}
		mf.vars = saved
	}
	if anyTarget {
		for _, t := range mf.order {
			add(mf.rules[t])
		}
		return out
	}
	if len(targets) == 0 {
		if dg := strings.TrimSpace(mf.expand(mf.vars[".DEFAULT_GOAL"], nil, 0)); !mf.just && dg != "" && !strings.Contains(dg, "$") {
			targets = strings.Fields(dg)
		} else if mf.def != "" {
			targets = []string{mf.def}
		}
	}
	seen := map[string]bool{}
	patterns := false
	var visit func(t string, depth int)
	visit = func(t string, depth int) {
		if seen[t] || depth > 32 || len(seen) > 256 || mf.over {
			return
		}
		seen[t] = true
		r, ok := mf.rules[t]
		if !ok {
			patterns = true
			if depth == 0 {
				mf.missing = true
			}
			return
		}
		for _, p := range r.prereqs {
			for _, q := range strings.Fields(mf.expand(p, r, 0)) {
				visit(q, depth+1)
			}
		}
		add(r)
	}
	for _, t := range targets {
		visit(t, 0)
	}
	if patterns {
		// A target with no explicit rule may be built by a pattern rule,
		// or by a rule whose name the guard could not expand.
		for _, t := range mf.order {
			if strings.ContainsAny(t, "%$") && !seen[t] {
				add(mf.rules[t])
			}
		}
	}
	return out
}
