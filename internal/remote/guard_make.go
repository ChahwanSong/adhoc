package remote

import (
	"path/filepath"
	"regexp"
	"strings"
)

// make and just run recipes from a makefile (v0.10 re-review of D1): the
// recipes of the targets a command line asks for (and their
// prerequisites) are evaluated as shell text inside a frame for the
// makefile, so `make deploy` whose recipe runs ./fix.sh follows fix.sh
// like `bash fix.sh`. The whole file also gets the interpreter text scan
// (a recipe of another target that names a remote tool still counts).

// makeLaunchers run recipes from a makefile.
var makeLaunchers = setOf("make", "gmake", "bmake", "just")

// makeOpts are, per launcher, the short options taking a value (also at
// the end of a flag cluster: make -sf other.mk) and the long ones.
var makeOpts = map[bool]struct {
	short string
	long  []string
}{
	false: {short: "fCIoWl", long: []string{"--file", "--makefile", "--directory", "--include-dir", "--old-file",
		"--assume-old", "--what-if", "--new-file", "--assume-new", "--load-average", "--jobserver-style", "--eval"}},
	true: {short: "fdc", long: []string{"--justfile", "--working-directory", "--command", "--shell", "--shell-arg",
		"--dotenv-filename", "--dotenv-path", "--chooser", "--color", "--dump-format", "--list-heading",
		"--list-prefix", "--set", "--unstable", "--timestamp-format", "--tempdir"}},
}

// makeLaunch follows the makefile make would read (-f FILE, else
// GNUmakefile, makefile, Makefile in the -C directory or the working
// directory; just: justfile): the text scan of the whole file, and the
// recipes of the requested targets (the default one without any)
// evaluated as typed commands, run in the -C directory.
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
	if len(files) == 0 {
		names := []string{"GNUmakefile", "makefile", "Makefile"}
		if just {
			names = []string{"justfile", "Justfile", ".justfile"}
		}
		for _, n := range names {
			files = append(files, eword{text: n})
		}
	}
	targets, anyTarget := makeTargets(args, just)
	dirs, dirsUnknown := g.execDirs, g.dirsUnknown
	if base != "" {
		cands, known := g.execCandidates(base)
		if len(cands) > 0 {
			g.execDirs = cands
		}
		g.dirsUnknown = g.dirsUnknown || !known
	}
	defer func() { g.execDirs, g.dirsUnknown = dirs, dirsUnknown }()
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
			g.makeFile(abs, p, just, targets, anyTarget, env, depth)
		}
	}
}

// makeFile follows one makefile candidate.
func (g *guardRun) makeFile(abs, typed string, just bool, targets []string, anyTarget bool, env *evalEnv, depth int) {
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
	if g.onStack(real) {
		return
	}
	g.followed++
	f := &scriptFrame{abs: real, path: abs, shown: g.shownScript(typed, abs), text: r.text, line: 1}
	g.withFrame(f, func() {
		g.textScan(f)
		if r.kind != readText || len(g.scripts) > maxScriptDepth {
			return
		}
		for _, rc := range parseMakefile(r.text, just).selectRecipes(targets, anyTarget) {
			if g.exhausted {
				return
			}
			f.line = rc.line
			g.scriptText(rc.text, nil, env, depth+1)
		}
	})
}

// makeTargets returns the targets (just: recipes) a command line names;
// any is true when one of them is dynamic (so every recipe may run).
func makeTargets(args []eword, just bool) (targets []string, any bool) {
	opts := makeOpts[just]
	for i := 0; i < len(args); i++ {
		a := args[i]
		t := a.text
		switch {
		case t == "--":
			for _, b := range args[i+1:] {
				if b.dynamic {
					any = true
				} else if !strings.Contains(b.text, "=") {
					targets = append(targets, b.text)
				}
			}
			return targets, any
		case a.dynamic:
			any = true
		case strings.HasPrefix(t, "--"):
			if !strings.Contains(t, "=") && contains(opts.long, t) {
				i++
				if t == "--set" {
					i++ // just --set NAME VALUE
				}
			}
		case strings.HasPrefix(t, "-") && len(t) > 1:
			for j := 1; j < len(t); j++ {
				if strings.IndexByte(opts.short, t[j]) >= 0 {
					if j == len(t)-1 {
						i++
					}
					break
				}
			}
		case strings.Contains(t, "=") || isDigits(t):
			// VAR=value, or the count of -j N / -l N
		default:
			targets = append(targets, t)
		}
	}
	return targets, any
}

// makeRule is a rule of a makefile (just: a recipe).
type makeRule struct {
	name    string
	prereqs []string
	recipes []makeRecipe
}

// makeRecipe is one recipe command and its line in the file.
type makeRecipe struct {
	line int
	text string
}

// makefile is a parsed makefile: its rules, the default target and the
// variables it assigns.
type makefile struct {
	rules map[string]*makeRule
	order []string // targets in file order
	def   string
	vars  map[string]string
	just  bool
}

// makeAssignRE is a make variable assignment (NAME = value, :=, ::=,
// :::=, ?=, +=; export/override prefixes). != (a shell command's output)
// leaves the variable unknown.
var makeAssignRE = regexp.MustCompile(`^(?:(?:export|override)\s+)*([A-Za-z_][A-Za-z0-9_.-]*)\s*(:{0,3}=|\?=|\+=|!=)\s*(.*)$`)

// parseMakefile reads the explicit rules of a makefile (just: the
// recipes of a justfile) and its variable assignments. Recipe lines lose
// their @, - and + prefixes and backslash continuations are joined.
func parseMakefile(text string, just bool) makefile {
	mf := makefile{rules: map[string]*makeRule{}, vars: map[string]string{}, just: just}
	lines := strings.Split(text, "\n")
	var cur []*makeRule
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
		switch {
		case trimmed == "" || (strings.HasPrefix(trimmed, "#") && !strings.HasPrefix(trimmed, "#!")):
			continue
		case indented && cur != nil:
			mf.addRecipe(cur, start, trimmed, just)
			continue
		case indented:
			continue
		}
		var targets, prereqs []string
		var inline string
		var ok bool
		if just {
			targets, prereqs, ok = justHeader(l)
		} else {
			targets, prereqs, inline, ok = makeRuleLine(l)
		}
		if !ok {
			cur = nil
			if m := makeAssignRE.FindStringSubmatch(trimmed); m != nil && !just {
				mf.assign(m[1], m[2], m[3])
			}
			continue
		}
		cur = cur[:0:0]
		for _, t := range targets {
			r := mf.rules[t]
			if r == nil {
				r = &makeRule{name: t}
				mf.rules[t] = r
				mf.order = append(mf.order, t)
			}
			r.prereqs = append(r.prereqs, prereqs...)
			cur = append(cur, r)
			if mf.def == "" && !strings.HasPrefix(t, ".") && !strings.Contains(t, "%") {
				mf.def = t
			}
		}
		if inline != "" {
			mf.addRecipe(cur, start, inline, just)
		}
	}
	return mf
}

// assign records a variable assignment.
func (mf makefile) assign(name, op, value string) {
	switch op {
	case "!=":
		delete(mf.vars, name) // a shell command's output: unknown
	case "?=":
		if _, ok := mf.vars[name]; !ok {
			mf.vars[name] = value
		}
	case "+=":
		if old, ok := mf.vars[name]; ok && old != "" {
			value = old + " " + value
		}
		mf.vars[name] = value
	default:
		mf.vars[name] = value
	}
}

// expand substitutes make's variable references in text for rule r: the
// variables the makefile assigns, $(MAKE), the automatic $@, $< and $^,
// and $$. A reference the guard cannot compute (an unknown variable, a
// function such as $(shell ...)) stays as it is, so the shell sees an
// expansion it cannot resolve either.
func (mf makefile) expand(text string, r *makeRule, depth int) string {
	if mf.just || depth > 8 || !strings.Contains(text, "$") {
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
			if v, ok := mf.lookup(text[i+2:j], r, depth); ok {
				b.WriteString(v)
			} else {
				b.WriteString(text[i : j+1])
			}
			i = j
			continue
		}
		if v, ok := mf.lookup(string(n), r, depth); ok {
			b.WriteString(v)
			i++
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

// lookup is the value of the make variable name for rule r.
func (mf makefile) lookup(name string, r *makeRule, depth int) (string, bool) {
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
	if v, ok := mf.vars[name]; ok {
		return mf.expand(v, r, depth+1), true
	}
	if name == "MAKE" {
		return "make", true
	}
	return "", false
}

func (mf makefile) addRecipe(rules []*makeRule, line int, text string, just bool) {
	text = strings.TrimLeft(text, "@-+ \t")
	if text == "" {
		return
	}
	for _, r := range rules {
		r.recipes = append(r.recipes, makeRecipe{line: line, text: text})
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
func justHeader(l string) (targets, deps []string, ok bool) {
	i := strings.IndexByte(l, ':')
	if i <= 0 || strings.HasPrefix(l[i:], ":=") || strings.HasPrefix(l, "[") {
		return nil, nil, false
	}
	head := strings.Fields(l[:i])
	if len(head) == 0 {
		return nil, nil, false
	}
	switch head[0] {
	case "set", "alias", "import", "mod", "export":
		return nil, nil, false
	}
	name := strings.TrimPrefix(head[0], "@")
	for _, d := range strings.Fields(strings.NewReplacer("(", " ", ")", " ", "&&", " ").Replace(l[i+1:])) {
		if d != "" && !strings.ContainsAny(d, `"'`) {
			deps = append(deps, d)
		}
	}
	return []string{name}, deps, name != ""
}

// selectRecipes returns the recipes that may run for the requested
// targets (the default target without any) and their prerequisites, in
// file order per rule. A target with no explicit rule may be built by a
// pattern rule, so the pattern rules' recipes count; with a dynamic
// target every recipe does.
func (mf makefile) selectRecipes(targets []string, anyTarget bool) []makeRecipe {
	var out []makeRecipe
	add := func(r *makeRule) {
		for _, rc := range r.recipes {
			out = append(out, makeRecipe{line: rc.line, text: mf.expand(rc.text, r, 0)})
		}
	}
	if anyTarget {
		for _, t := range mf.order {
			add(mf.rules[t])
		}
		return out
	}
	if len(targets) == 0 && mf.def != "" {
		targets = []string{mf.def}
	}
	seen := map[string]bool{}
	patterns := false
	var visit func(t string, depth int)
	visit = func(t string, depth int) {
		if seen[t] || depth > 32 || len(seen) > 256 {
			return
		}
		seen[t] = true
		r, ok := mf.rules[t]
		if !ok {
			patterns = true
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
		for _, t := range mf.order {
			if strings.Contains(t, "%") && !seen[t] {
				add(mf.rules[t])
			}
		}
	}
	return out
}
