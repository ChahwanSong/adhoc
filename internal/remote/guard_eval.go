package remote

import (
	"path"
	"regexp"
	"strings"
)

// varVal is what the guard knows about a shell variable: its possible
// values (several for a for-loop variable) or that it is unknown.
type varVal struct {
	vals    []string
	dynamic bool
}

// evalEnv holds the variables assigned earlier in the command line.
// Variables never assigned (environment, positional) are unknown.
type evalEnv struct{ vars map[string]varVal }

func newEnv() *evalEnv { return &evalEnv{vars: map[string]varVal{}} }

func (e *evalEnv) child() *evalEnv {
	c := &evalEnv{vars: make(map[string]varVal, len(e.vars))}
	for k, v := range e.vars {
		c.vars[k] = v
	}
	return c
}

// eword is an expanded word.
type eword struct {
	text    string
	dynamic bool // contains an expansion the guard could not resolve
	obfusc  bool // ... produced by a decoder (base64 -d, xxd -r, ...)
	quoted  bool
	// placeholder: find -exec's {} or xargs -I's replacement string, a
	// file chosen when the command runs.
	placeholder bool
}

func texts(ws []eword) []string {
	out := make([]string, len(ws))
	for i, w := range ws {
		out[i] = w.text
	}
	return out
}

func joinText(ws []eword) string { return strings.Join(texts(ws), " ") }

func anyDynamic(ws []eword) (dyn, obf bool) {
	for _, w := range ws {
		dyn = dyn || w.dynamic
		obf = obf || w.obfusc
	}
	return dyn, obf
}

// collapse joins whitespace runs into single spaces.
func collapse(s string) string { return strings.Join(strings.Fields(s), " ") }

// cmdName is the program name as matched: base name, ".exe" removed.
func cmdName(s string) string {
	if strings.Contains(s, "/") && !strings.HasSuffix(s, "/") {
		s = path.Base(s)
	}
	if strings.HasSuffix(strings.ToLower(s), ".exe") {
		s = s[:len(s)-4]
	}
	return s
}

func (g *guardRun) step() bool {
	g.steps++
	limit := maxGuardSteps
	if g.followed > 0 {
		limit = maxScriptSteps // local scripts: up to 64 KiB of commands
	}
	if g.steps > limit {
		g.exhausted = true
	}
	return !g.exhausted
}

// script evaluates every command of s, running on at (nil = locally).
func (g *guardRun) script(s *shScript, at *target, env *evalEnv, depth int) {
	if s == nil {
		return
	}
	if depth > maxEvalDepth {
		g.exhausted = true
		return
	}
	if at == nil {
		g.prefetchScript(s) // only local scripts name local paths
	}
	g.curScripts = append(g.curScripts, s)
	defer func() { g.curScripts = g.curScripts[:len(g.curScripts)-1] }()
	frame := g.frameFor(s)
	for _, pl := range s.pipes {
		if frame != nil {
			frame.setOff(pl.off)
		}
		for i, el := range pl.elems {
			if g.exhausted {
				return
			}
			if el.fn != "" && at == nil && len(g.scripts) > 0 {
				// Inside a followed local script (a sourced ~/.bashrc, a
				// library), a function runs only when called: its body is
				// evaluated then (run). On the typed command line it is
				// analysed as if it ran, as before.
				g.defineFunc(el, env, depth)
				continue
			}
			last := i == len(pl.elems)-1
			if el.sub != nil {
				var rs []eredir
				pipeScope := false
				if at == nil && i > 0 {
					// cat x | { bash /dev/fd/0; }: the body's stdin is the pipe.
					pin := &cmdInfo{g: g, upstream: pl.elems[:i], env: env, depth: depth, local: true, scopeBase: len(g.fdScopes), startGen: g.fsGen}
					g.fdScopes = append(g.fdScopes, fdScope{ci: pin})
					pipeScope = true
				}
				if at == nil && len(el.redirs) > 0 {
					// { bash /dev/fd/9; } 9<x: the body reads the compound's
					// descriptors (fdText).
					rs = g.expandRedirs(el.redirs, env, at, depth)
					g.fdScopes = append(g.fdScopes, fdScope{redirs: rs})
				}
				g.script(el.sub, at, env, depth+1)
				if rs != nil {
					g.fdScopes = g.fdScopes[:len(g.fdScopes)-1]
				}
				if pipeScope {
					g.fdScopes = g.fdScopes[:len(g.fdScopes)-1]
				}
				if at != nil && g.critical(at) && writeRedirect(g.expandRedirs(el.redirs, env, at, depth)) {
					g.add(finding{kind: findWrite, host: at.label, pattern: PatternCriticalWrite,
						cmd: "( ... ) > file", note: unresolvedNote(at)})
				}
				if at == nil {
					g.linkRiskPrior = g.linkRisk // checked after the body: conservative
					g.protectedRedirs(rs, "( ... )")
					g.localEffects(nil, el.redirs, last)
				}
				continue
			}
			g.command(el.cmd, pl.elems[:i], at, env, depth)
			if at == nil {
				g.localEffects(el.cmd.words, el.cmd.redirs, last)
			}
		}
		if at == nil {
			g.recordWrites(pl, env, depth)
		}
	}
}

var assignRE = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)(?:\[[^\]]*\])?\+?=`)

// assignment splits NAME=value words; ok is false for other words.
func assignment(w shWord) (name string, value shWord, ok bool) {
	if len(w.parts) == 0 || w.parts[0].kind != partLit || w.parts[0].quoted {
		return "", shWord{}, false
	}
	m := assignRE.FindStringSubmatch(w.parts[0].text)
	if m == nil {
		return "", shWord{}, false
	}
	rest := w.parts[0].text[len(m[0]):]
	value.parts = append(value.parts, w.parts[1:]...)
	if rest != "" {
		value.parts = append([]wordPart{{kind: partLit, text: rest}}, value.parts...)
	}
	return m[1], value, true
}

// multiVars lists the variables used in cmd that have several values.
func multiVars(cmd *shCmd, env *evalEnv) []string {
	var names []string
	for _, w := range cmd.words {
		for _, p := range w.parts {
			if p.kind != partParam {
				continue
			}
			if v, ok := env.vars[p.text]; ok && !v.dynamic && len(v.vals) > 1 {
				dup := false
				for _, n := range names {
					dup = dup || n == p.text
				}
				if !dup {
					names = append(names, p.text)
				}
			}
		}
	}
	return names
}

const maxCombos = 16

// command evaluates one simple command, once per combination of values of
// the multi-valued (for-loop) variables it uses.
func (g *guardRun) command(cmd *shCmd, upstream []shElem, at *target, env *evalEnv, depth int) {
	if !g.step() {
		return
	}
	if at != nil && g.quiet == 0 {
		// A remote command that raises no finding rides along with the
		// ones that do (guardwin.Ref Bundled).
		before := g.addCalls
		defer func() {
			if g.addCalls == before {
				g.remoteExtra++
			}
		}()
	}
	names := multiVars(cmd, env)
	if len(names) == 0 {
		g.command1(cmd, upstream, at, env, env, depth)
		return
	}
	combos := [][]string{{}}
	truncated := false
	for _, n := range names {
		var next [][]string
		for _, c := range combos {
			for _, v := range env.vars[n].vals {
				if len(next) >= maxCombos {
					truncated = true
					break
				}
				next = append(next, append(append([]string{}, c...), v))
			}
		}
		combos = next
	}
	assigned := map[string][]string{}
	for _, c := range combos {
		e := env.child()
		for i, n := range names {
			e.vars[n] = varVal{vals: []string{c[i]}}
		}
		g.command1(cmd, upstream, at, e, env, depth)
		for k, v := range e.vars {
			if old, ok := env.vars[k]; !ok || !sameVals(old, v) {
				assigned[k] = append(assigned[k], v.vals...)
			}
		}
	}
	if truncated {
		e := env.child()
		for _, n := range names {
			e.vars[n] = varVal{dynamic: true}
		}
		g.command1(cmd, upstream, at, e, env, depth)
	}
	for k, vals := range assigned { // an assignment inside the loop keeps every value
		if _, isLoopVar := env.vars[k]; isLoopVar && contains(names, k) {
			continue
		}
		env.vars[k] = varVal{vals: dedupe(vals), dynamic: truncated}
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func sameVals(a, b varVal) bool {
	if a.dynamic != b.dynamic || len(a.vals) != len(b.vals) {
		return false
	}
	for i := range a.vals {
		if a.vals[i] != b.vals[i] {
			return false
		}
	}
	return true
}

func dedupe(in []string) []string {
	var out []string
	for _, s := range in {
		if !contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// command1 evaluates cmd with env; assignments are stored in store.
func (g *guardRun) command1(cmd *shCmd, upstream []shElem, at *target, env, store *evalEnv, depth int) {
	words := cmd.words
	// Leading reserved words (do, then, else, {, !, ...) come before the
	// command's own NAME=value prefix: `do X=1 ssh h reboot` runs ssh
	// with X set, so the assignments after them are prefixes too (run
	// strips the reserved words themselves).
	k := 0
	for k < len(words) {
		if l, ok := words[k].plain(); ok && shKeywords[l] {
			k++
			continue
		}
		break
	}
	i := k
	for i < len(words) {
		if _, _, ok := assignment(words[i]); !ok {
			break
		}
		i++
	}
	if i == len(words) && (i > k || k == 0) { // NAME=value statements (or only redirections) set shell variables
		for _, w := range words[k:] {
			name, value, _ := assignment(w)
			ew := g.expandWord(value, env, at, depth, false)
			v := varVal{}
			for _, f := range ew {
				v.vals = append(v.vals, f.text)
				v.dynamic = v.dynamic || f.dynamic
			}
			if len(v.vals) == 0 {
				v.vals = []string{""}
			}
			v.vals = []string{strings.Join(v.vals, " ")}
			env.vars[name] = v
			if store != env {
				store.vars[name] = v
			}
		}
		rs := g.expandRedirs(cmd.redirs, env, at, depth)
		if at == nil {
			g.linkRiskPrior = g.linkRisk // after its own $(...)
			g.protectedRedirs(rs, "")
		}
		return
	}
	// The words (and redirection targets) are expanded in the pipeline
	// element's process, whose standard input is already the pipe, but
	// before its own redirections: $(cat /dev/stdin) reads the pipe.
	base := len(g.fdScopes)
	if at == nil && len(upstream) > 0 {
		pin := &cmdInfo{g: g, upstream: upstream, env: env, depth: depth, local: true, scopeBase: base, startGen: g.fsGen}
		g.fdScopes = append(g.fdScopes, fdScope{ci: pin})
		defer func() { g.fdScopes = g.fdScopes[:base] }()
	}
	adhocEnv := false
	var prefix map[string]eword
	for _, w := range words[k:i] { // prefix assignments: still evaluate $(...)
		name, value, _ := assignment(w)
		vals := g.expandWord(value, env, at, depth, false)
		adhocEnv = adhocEnv || adhocEnvVars[name]
		v := eword{}
		if len(vals) > 0 {
			v = vals[0]
			g.commandVar(name, vals[0], at, env, depth)
		}
		if prefix == nil {
			prefix = map[string]eword{}
		}
		prefix[name] = v
	}
	var av []eword
	for _, w := range words[:k] {
		av = append(av, g.expandWord(w, env, at, depth, true)...)
	}
	for _, w := range words[i:] {
		av = append(av, g.expandWord(w, env, at, depth, true)...)
	}
	ci := &cmdInfo{g: g, redirs: g.expandRedirs(cmd.redirs, env, at, depth), src: cmd, upstream: upstream, env: env, startGen: g.fsGen,
		depth: depth, local: at == nil, adhocEnv: adhocEnv, prefix: prefix}
	if len(upstream) == 0 {
		ci.inherit = g.inherit
	}
	if at == nil {
		g.linkRiskPrior = g.linkRisk // after its own $(...), before it runs
		g.protectedRedirs(ci.redirs, joinText(av))
		// The command and what it runs (a followed script inherits them)
		// read its descriptors as redirected here (fdText).
		ci.scopeBase = base // below the pipe scope: pipeIn's elements run outside both
		oldBase := g.cmdScopeBase
		g.cmdScopeBase = len(g.fdScopes) // keeps the pipe scope: <(...) is expanded after the pipe, before the redirections
		defer func() { g.cmdScopeBase = oldBase }()
		g.fdScopes = append(g.fdScopes, fdScope{redirs: ci.redirs, ci: ci})
		defer func(n int) { g.fdScopes = g.fdScopes[:n] }(len(g.fdScopes) - 1)
	}
	g.run(av, ci, at, env, depth)
}

// expandWord expands one word into fields: known variables and static
// command substitutions are substituted (and split when unquoted), other
// expansions are kept as raw text and mark the field dynamic. Command
// substitutions are also evaluated for findings.
func (g *guardRun) expandWord(w shWord, env *evalEnv, at *target, depth int, split bool) []eword {
	type fb struct {
		b                     strings.Builder
		dyn, obf, quoted, any bool
	}
	fields := []*fb{{}}
	cur := fields[0]
	splice := func(val string, quoted bool) {
		if quoted || !split {
			cur.b.WriteString(val)
			cur.any = cur.any || quoted
			return
		}
		for i, piece := range strings.Fields(val) {
			if i > 0 {
				cur = &fb{}
				fields = append(fields, cur)
			}
			cur.b.WriteString(piece)
		}
	}
	for _, p := range w.parts {
		switch p.kind {
		case partLit:
			cur.b.WriteString(p.text)
			if p.quoted {
				cur.quoted, cur.any = true, true
			}
		case partParam:
			v, ok := env.vars[p.text]
			if !ok && at == nil {
				if val, known := g.localVar(p.text); known {
					splice(val, p.quoted)
					continue
				}
			}
			if !ok || v.dynamic || len(v.vals) != 1 {
				cur.b.WriteString("$" + p.text)
				cur.dyn = true
				continue
			}
			splice(v.vals[0], p.quoted)
		case partCmdSubst:
			g.script(p.sub, at, env.child(), depth+1)
			out, kind := g.staticScript(p.sub, env, depth+1, at == nil)
			if kind == stStatic {
				splice(strings.TrimRight(out, "\n"), p.quoted)
				continue
			}
			cur.b.WriteString(p.text)
			cur.dyn = true
			cur.obf = cur.obf || kind == stDecoder
		case partProcSubst:
			g.script(p.sub, at, env.child(), depth+1)
			cur.b.WriteString(p.text)
			cur.dyn = true
		default:
			if at == nil {
				if val, known := g.localSpecial(p.text); known {
					splice(val, p.quoted)
					continue
				}
			}
			cur.b.WriteString(p.text)
			cur.dyn = true
		}
	}
	var out []eword
	plain, isPlain := w.plain()
	for _, f := range fields {
		text := f.b.String()
		if text == "" && !f.any && !f.dyn {
			continue
		}
		if split && isPlain && len(fields) == 1 && strings.Contains(plain, "{") {
			for _, s := range braceExpand(text) {
				out = append(out, eword{text: s})
			}
			continue
		}
		out = append(out, eword{text: text, dynamic: f.dyn, obfusc: f.obf, quoted: f.quoted})
	}
	return out
}

// eredir is an expanded redirection.
type eredir struct {
	op, fd, target string
	dynamic        bool
	r              *shRedir
}

func (g *guardRun) expandRedirs(rs []*shRedir, env *evalEnv, at *target, depth int) []eredir {
	var out []eredir
	for _, r := range rs {
		e := eredir{op: r.op, fd: r.fd, r: r}
		if r.op != "<<" && r.op != "<<-" {
			ws := g.expandWord(r.target, env, at, depth, false)
			for _, w := range ws {
				e.target += w.text
				e.dynamic = e.dynamic || w.dynamic
			}
		}
		out = append(out, e)
	}
	return out
}

var harmlessTargets = map[string]bool{
	"/dev/null": true, "/dev/stdout": true, "/dev/stderr": true, "/dev/tty": true, "-": true,
}

// writeRedirect reports whether rs write to a file.
func writeRedirect(rs []eredir) bool {
	for _, r := range rs {
		switch r.op {
		case ">", ">>", ">|", "<>", "&>", "&>>", ">&":
			t := r.target
			if harmlessTargets[t] || strings.HasPrefix(t, "/dev/fd/") || (r.op == ">&" && isDigits(t)) {
				continue
			}
			return true
		}
	}
	return false
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

var diskDevRE = regexp.MustCompile(`^/dev/(?:sd[a-z]|nvme\d|hd[a-z]|vd[a-z]|xvd[a-z]|md\d|md/|dm-\d|mapper/|disk/|mmcblk\d|rbd\d|zd\d|nbd\d|sg\d)`)

// cmdInfo carries a command's redirections and stdin.
type cmdInfo struct {
	g        *guardRun
	redirs   []eredir
	src      *shCmd
	upstream []shElem
	env      *evalEnv
	depth    int
	local    bool             // runs on this machine: "<" files can be read
	inherit  *stdinInfo       // the stdin the enclosing remote script was given
	adhocEnv bool             // the command sets one of adhocEnvVars
	prefix   map[string]eword // NAME=value words before the command

	in *stdinInfo
	// startGen: g.fsGen when the command (its pipeline) started: the
	// earlier elements' output is computed as of then (pipeIn).
	startGen int
	// pipeMemo: pipeIn's result, and the partial reads computing it made
	// (fdFind asks it for every command reading a pin's stdin).
	pipeMemo  *stdinInfo
	pipeParts []dirText
	// scopeBase: len(g.fdScopes) before the command's own scope: what is
	// in effect outside its redirections (its pipeline's other elements).
	scopeBase int
}

type stdinInfo struct {
	has  bool
	text string
	kind staticKind
	file bool
	// partial: the text of the files it may be read from that the guard
	// could read, when it does not know which one (readLocalWhy).
	partial string
	parts   []dirText // partial, file by file, with the directory each was found in
	byDir   []dirText // text (all read), file by file, with the directory each was found in
	local   bool      // comes from this machine (a local file or program)
	path    string    // the "<" file as written ("" for a pipeline)
	why     string    // why its content is unknown (readLocalWhy)
	// inherited: not the command's own redirection or pipe, but the stdin
	// of an enclosing compound, shell or exec.
	inherited bool
}

// stdin returns what the command reads on standard input: its own
// here-document, here-string or "<" redirection, else the output of the
// earlier pipeline elements.
func (c *cmdInfo) stdin() stdinInfo {
	if c == nil {
		return stdinInfo{}
	}
	if c.in != nil {
		return *c.in
	}
	mark := len(c.g.partialReads)
	in := stdinInfo{}
	for _, r := range c.redirs {
		if r.fd != "" && r.fd != "0" {
			continue
		}
		switch r.op {
		case "<<", "<<-":
			in = stdinInfo{has: true, text: r.r.body, kind: stStatic}
		case "<<<":
			in = stdinInfo{has: true, text: r.target + "\n", kind: stStatic}
			if r.dynamic {
				in.kind = stUnknown
			}
		case "<":
			in = stdinInfo{has: true, kind: stUnknown, file: true, local: c.local, path: r.target}
			if r.dynamic {
				in.why = "its name is not known before it runs"
			} else if c.local {
				c.g.lastByDir = nil
				text, ok, why := c.g.readLocalWhy(r.target)
				if ok {
					in.text, in.kind, in.byDir = text, stStatic, c.g.lastByDir
				}
				c.g.lastByDir = nil
				in.why = why
			}
		}
	}
	if !in.has {
		in = c.pipeIn()
	}
	if !in.has && c.local && len(c.upstream) == 0 {
		// No redirection or pipe of its own: the stdin it inherits from
		// an enclosing compound, shell or exec.
		text, ok, why, _ := c.g.fdFind("0", c.scopeBase-1, -1, len(c.g.execRedirs))
		switch {
		case ok:
			in = stdinInfo{has: true, text: text, kind: stStatic, local: true, inherited: true}
		case why != whyFDUnknown:
			in = stdinInfo{has: true, kind: stUnknown, local: true, why: why, inherited: true}
		}
	}
	in.parts = append([]dirText(nil), c.g.partialReads[mark:]...)
	in.partial = joinTexts(in.parts)
	c.g.partialReads = c.g.partialReads[:mark]
	c.in = &in
	return in
}

// pipeIn is the standard input the command gets from outside its own
// redirections: the earlier pipeline elements' output, or the stdin of
// the enclosing remote script.
func (c *cmdInfo) pipeIn() stdinInfo {
	if len(c.upstream) > 0 {
		if c.pipeMemo != nil {
			c.g.partialReads = append(c.g.partialReads, c.pipeParts...)
			return *c.pipeMemo
		}
		// The earlier elements run outside this command's redirections,
		// when the pipeline starts: files changed later on the line (in a
		// script this command runs) do not change what they wrote.
		saved, mark, gen := c.g.fdScopes, len(c.g.partialReads), c.g.fsGen
		if c.scopeBase <= len(saved) {
			c.g.fdScopes = saved[:c.scopeBase:c.scopeBase]
		}
		c.g.fsGen = min(c.startGen, gen)
		c.g.lastByDir = nil
		text, kind := c.g.staticElems(c.upstream, c.env, c.depth+1, c.local)
		byDir := c.g.lastByDir
		c.g.lastByDir = nil
		c.g.fsGen = gen + (c.g.fsGen - min(c.startGen, gen))
		c.g.fdScopes = saved
		in := stdinInfo{has: true, text: text, kind: kind, local: c.local}
		if kind == stStatic && len(byDir) > 1 && catOneFile(c.upstream) {
			in.byDir = byDir // cat x.sh | bash after cd: as bash < x.sh
		}
		if !c.g.exhausted {
			c.pipeMemo = &in
			c.pipeParts = append([]dirText(nil), c.g.partialReads[mark:]...)
		}
		return in
	}
	if c.inherit != nil {
		// The first command of a remote script reads what ssh was given
		// on stdin (ssh host sudo -i < script).
		return *c.inherit
	}
	return stdinInfo{}
}

// catOneFile reports a pipeline of one plain cat of one file (cat x.sh),
// whose output is that file as found in one of the directories it may be
// in (readLocalWhy's lastByDir).
func catOneFile(elems []shElem) bool {
	if len(elems) != 1 || elems[0].cmd == nil || elems[0].sub != nil {
		return false
	}
	c := elems[0].cmd
	if len(c.redirs) != 0 || len(c.words) != 2 {
		return false
	}
	w0, ok0 := c.words[0].lit()
	w1, ok1 := c.words[1].lit()
	return ok0 && ok1 && w0 == "cat" && w1 != "" && !strings.HasPrefix(w1, "-")
}

var shells = map[string]bool{
	"sh": true, "bash": true, "dash": true, "zsh": true, "ksh": true, "mksh": true, "ash": true,
	"yash": true, "posh": true, "rbash": true, "fish": true, "lksh": true, "pdksh": true,
}

var interpreters = map[string]bool{
	"python": true, "python2": true, "python3": true, "perl": true, "ruby": true, "node": true,
	"nodejs": true, "php": true, "lua": true, "tclsh": true, "expect": true,
}

// interpFamily is the interpreter family of a program name: python3.11,
// pypy3 and ipython are python, nodejs is node, perl5.36 is perl.
func interpFamily(name string) string {
	fam := strings.TrimRight(name, "0123456789.")
	switch fam {
	case "pypy", "ipython":
		return "python"
	case "nodejs":
		return "node"
	}
	return fam
}

// isInterpreter reports whether name runs a script file given as its
// operand (python3 fix.py), versioned names included.
func isInterpreter(name string) bool {
	return interpreters[name] || (name != "" && interpreters[interpFamily(name)])
}

// isCodeRunner reports whether name runs program text from its command
// line or stdin (codeRunners), versioned names included.
func isCodeRunner(name string) bool {
	return codeRunners[name] || (name != "" && codeRunners[interpFamily(name)])
}

// run evaluates an expanded command: it strips wrappers, follows nested
// scripts and remote tools, and checks what is left when it runs remotely.
func (g *guardRun) run(av []eword, ci *cmdInfo, at *target, env *evalEnv, depth int) {
	stdinArgs := false // xargs/parallel: more arguments arrive on stdin
	env = prefixEnv(ci, at, env)
	for len(av) > 0 && !g.exhausted {
		w0 := av[0]
		if w0.dynamic {
			if at != nil {
				pat := PatternDynamic
				if w0.obfusc {
					pat = PatternObfuscated
				}
				g.add(finding{kind: findObfuscated, host: at.label, pattern: pat, cmd: joinText(av)})
			} else {
				// A local program the guard cannot name ($x, "$(command
				// -v ssh)") may be ssh: scan the whole line, or inside a
				// followed script the whole script and every function it
				// defined. "$SHELL" fix.sh runs a script: it is followed too.
				// It may also make a link (fsRisk).
				g.linkRisk = true
				g.unnamedProgram(env, depth)
				if a := av[1:]; len(a) > 0 && !a[0].dynamic && (strings.HasSuffix(a[0].text, ".sh") || strings.HasSuffix(a[0].text, ".bash")) {
					g.execFile(a[0], viaShell, env, depth)
				}
			}
			return
		}
		name := cmdName(w0.text)
		args := av[1:]
		if at == nil && (name == "cd" || name == "pushd" || name == "popd") {
			// Relative local paths are no longer known (a subshell's cd
			// would not even last): they count as unreadable from now on.
			// Local script names are looked up in every directory the cd
			// may lead to (execDirs).
			g.cwd, g.cdSeen = "", true
			g.noteCd(name, args)
			if d, ok := g.singleDir(); ok {
				g.cwd = d // a cd the guard resolves exactly
			}
			g.prefetchAfterCd()
		}
		if at == nil && g.flowMode {
			// Every stage of an unwrap (sudo, env, timeout, xargs ...)
			// comes through here.
			g.flowLocal(name, args, ci, stdinArgs)
		}
		if at == nil {
			g.protectedWrite(name, args, env)
			g.selfMention(name, args, ci)
			g.noteCopy(name, args)
			g.noteLinkRisk(name)
		}
		if !w0.quoted {
			switch name {
			case "if", "then", "else", "elif", "do", "while", "until", "!", "{", "}", "fi", "done", "esac", "coproc":
				av = args
				continue
			case "for", "select":
				g.forLoop(args, env)
				return
			}
		}
		switch name {
		case "export", "local", "declare", "typeset", "readonly":
			for _, a := range args {
				if n, v, ok := strings.Cut(a.text, "="); ok && validVarName(strings.TrimSuffix(n, "+")) {
					env.vars[strings.TrimSuffix(n, "+")] = varVal{vals: []string{v}, dynamic: a.dynamic}
					g.commandVar(n, eword{text: v, dynamic: a.dynamic}, at, env, depth)
				}
			}
			return
		case "read", "mapfile", "readarray":
			for _, a := range args {
				if validVarName(a.text) {
					env.vars[a.text] = varVal{dynamic: true}
				}
			}
			return
		case "unset":
			for _, a := range args {
				if a.text == "TMUX" {
					// tmux then reaches the default server, not the
					// inherited one (tmuxServer).
					env.vars[a.text] = varVal{vals: []string{""}}
					continue
				}
				delete(env.vars, a.text)
			}
			return
		case "eval":
			g.nestedScript(args, at, env, depth)
			return
		case "trap":
			if len(args) > 0 && !strings.HasPrefix(args[0].text, "-") {
				g.nestedScript(args[:1], at, env, depth)
			}
			return
		case "source", ".":
			if len(args) > 0 && stdinPaths[args[0].text] {
				g.shellStdin(av, ci, at, env, depth)
				return
			}
			if at == nil && len(args) > 0 {
				g.execFile(args[0], viaSource, env, depth)
				return
			}
		}
		if at != nil && strings.Contains(w0.text, "/") && !strings.HasSuffix(w0.text, "/") {
			g.remoteCopied(at, w0.text, env, depth) // ssh h /tmp/w.sh after scp w.sh h:/tmp/
		}
		if at == nil && strings.Contains(w0.text, "/") && !strings.HasSuffix(w0.text, "/") {
			// A local script (./fix.sh, dir/x, /abs/x) is followed; the
			// rules for its name still apply (a /usr/local/bin/ssh wrapper
			// script is ssh too).
			g.scriptArgs = joinText(args)
			g.execFile(w0, viaPath, env, depth)
			g.scriptArgs = ""
		} else if at == nil {
			g.pathLookup(w0, ci, env, depth)
		}
		if at == nil && g.callFunc(w0.text, env, depth) {
			return
		}
		// Quoting a command name ('make', \make, an argument list's
		// program) only suppresses aliases and reserved words: the
		// program still runs.
		if at == nil && g.localLauncher(name, av, ci, env, depth) {
			return
		}
		if rest, ok := g.unwrap(name, args, ci, at, env, depth, &stdinArgs); ok {
			if name == "env" {
				env = prefixEnv(ci, at, env) // env NAME=VALUE ...
			}
			av = rest
			continue
		}
		if shells[name] {
			g.shell(name, args, ci, at, env, depth)
			return
		}
		if isInterpreter(name) && at != nil && interpreterReadsStdin(args) {
			in := ci.stdin()
			switch {
			case in.kind == stStatic && in.has:
				g.matchRules(at, collapse(in.text), false, "")
			case in.kind == stDecoder:
				g.add(finding{kind: findObfuscated, host: at.label, pattern: PatternObfuscated, cmd: joinText(av)})
			}
			g.leaf(av, ci, at)
			return
		}
		if g.remoteTool(name, av, ci, at, env, depth, stdinArgs) {
			return
		}
		switch name {
		case "at", "batch":
			if at != nil && !hasAnyFlag(args, "-f", "-l", "-r", "-d", "-c") {
				g.shellStdin(av, ci, at, env, depth)
			}
			g.leaf(av, ci, at)
			return
		case "find":
			g.leaf(g.findExec(args, at, env, depth, av[0]), ci, at)
			return
		}
		g.leaf(av, ci, at)
		return
	}
}

// prefixEnv is env with the variables a local command sets for itself
// (NAME=VALUE before it, env NAME=VALUE) exported, so a script it runs
// sees them ($HOME of `HOME=. bash run.sh`). PWD is not taken: a shell
// resets a PWD that does not name its working directory.
func prefixEnv(ci *cmdInfo, at *target, env *evalEnv) *evalEnv {
	if at != nil || ci == nil || len(ci.prefix) == 0 {
		return env
	}
	var c *evalEnv
	for k, v := range ci.prefix {
		if k == "PWD" {
			continue
		}
		if c == nil {
			c = env.child()
		}
		c.vars[k] = varVal{vals: []string{v.text}, dynamic: v.dynamic}
	}
	if c == nil {
		return env
	}
	return c
}

func hasAnyFlag(args []eword, flags ...string) bool {
	for _, a := range args {
		if contains(flags, a.text) {
			return true
		}
	}
	return false
}

func interpreterReadsStdin(args []eword) bool {
	for _, a := range args {
		switch {
		case a.text == "-":
			return true
		case a.text == "-c" || a.text == "-e" || a.text == "-E" || a.text == "-r" || a.text == "-m":
			return false
		case !strings.HasPrefix(a.text, "-"):
			return false
		}
	}
	return true
}

// forLoop records "for NAME in WORDS" as a multi-valued variable.
func (g *guardRun) forLoop(args []eword, env *evalEnv) {
	if len(args) == 0 || !validVarName(args[0].text) {
		return
	}
	v := varVal{}
	if len(args) < 2 || args[1].text != "in" {
		v.dynamic = true // "for x; do" iterates over the positional parameters
	} else {
		for _, a := range args[2:] {
			if a.dynamic {
				v.dynamic = true
				continue
			}
			v.vals = append(v.vals, a.text)
		}
	}
	if len(v.vals) == 0 {
		v.dynamic = true
	}
	env.vars[args[0].text] = v
}

// nestedScript evaluates words joined as a script (eval, trap, bash -c).
func (g *guardRun) nestedScript(ws []eword, at *target, env *evalEnv, depth int) {
	if len(ws) == 0 {
		return
	}
	if dyn, obf := anyDynamic(ws); dyn && at != nil && dynamicHead(ws) {
		pat := PatternDynamic
		if obf {
			pat = PatternObfuscated
		}
		g.add(finding{kind: findObfuscated, host: at.label, pattern: pat, cmd: joinText(ws)})
	}
	g.scriptText(joinText(ws), at, env, depth)
}

// dynamicHead reports whether a script built from ws starts with an
// unresolved expansion (so what runs is unknown).
func dynamicHead(ws []eword) bool {
	return len(ws) > 0 && ws[0].dynamic && (strings.HasPrefix(ws[0].text, "$") || strings.HasPrefix(ws[0].text, "`"))
}

// scriptText parses and evaluates text as a shell script on at.
func (g *guardRun) scriptText(text string, at *target, env *evalEnv, depth int) {
	if depth > maxEvalDepth {
		g.exhausted = true
		return
	}
	s, err := parseShellDepth(text, depth/2)
	if err != nil {
		if at == nil {
			g.fallback(text)
		} else {
			g.remoteFallback(at, text)
		}
		return
	}
	g.script(s, at, env.child(), depth+1)
}

// remoteFallback checks a remote script the parser cannot read.
func (g *guardRun) remoteFallback(at *target, text string) {
	g.matchRules(at, collapse(text), false, "")
	g.scanBase64(at, text)
	if g.critical(at) {
		g.add(finding{kind: findOpaque, host: at.label, pattern: PatternOpaque, cmd: text, note: unresolvedNote(at)})
	}
}

// shell handles sh/bash/...: -c scripts, script files and stdin scripts.
func (g *guardRun) shell(name string, args []eword, ci *cmdInfo, at *target, env *evalEnv, depth int) {
	self := []eword{{text: name}}
	cmode, smode := false, false
	var startup []eword // --rcfile/--init-file FILE
	i := 0
	for i < len(args) {
		a := args[i].text
		if a == "-" { // the script is stdin; the words are its arguments
			smode = true
			i++
			break
		}
		if a == "--" {
			i++
			break
		}
		if a == "-o" || a == "+o" || a == "-O" || a == "+O" || a == "--rcfile" || a == "--init-file" {
			if (a == "--rcfile" || a == "--init-file") && i+1 < len(args) {
				startup = append(startup, args[i+1])
			}
			i += 2
			continue
		}
		if strings.HasPrefix(a, "--") {
			i++
			continue
		}
		if (strings.HasPrefix(a, "-") || strings.HasPrefix(a, "+")) && len(a) > 1 && !args[i].dynamic {
			if strings.Contains(a[1:], "c") {
				cmode = true
			}
			if a[0] == '-' && strings.Contains(a[1:], "s") {
				smode = true
			}
			// Each o/O in a cluster takes the next word as its value
			// (bash -euo pipefail FILE).
			i += 1 + strings.Count(a[1:], "o") + strings.Count(a[1:], "O")
			continue
		}
		break
	}
	if at == nil {
		// Startup files the shell reads first: --rcfile/--init-file, and
		// $BASH_ENV / $ENV (followed whenever the line sets them).
		for _, v := range []string{"BASH_ENV", "ENV"} {
			if w, set := setVar(v, ci, env); set {
				startup = append(startup, w)
			}
		}
		for _, f := range startup {
			if f.text != "" || f.dynamic {
				g.execFile(f, viaShell, env, depth)
			}
		}
	}
	switch {
	case cmode && i < len(args):
		g.nestedScript(args[i:i+1], at, env, depth)
	case cmode:
	case smode: // bash -s arg...: the script is stdin, the words are its arguments
		g.shellStdin(append(self, args...), ci, at, env, depth)
	case i < len(args) && stdinPaths[args[i].text]: // bash /dev/stdin
		g.shellStdin(append(self, args...), ci, at, env, depth)
	case i < len(args) && at == nil: // a local script file: followed
		g.execFile(args[i], viaShell, env, depth)
	case i < len(args) && !args[i].dynamic && g.remoteCopied(at, args[i].text, env, depth):
		// a file the line copied there (scp w.sh h:/tmp/ && ssh h bash /tmp/w.sh)
	case i < len(args): // a remote script file: its content is unknown
		g.leaf(append([]eword{{text: "sh"}}, args...), ci, at)
	default:
		g.shellStdin(append(self, args...), ci, at, env, depth)
	}
}

// shellStdin evaluates the script a shell reads on stdin.
func (g *guardRun) shellStdin(av []eword, ci *cmdInfo, at *target, env *evalEnv, depth int) {
	in := ci.stdin()
	if !in.has {
		// An interactive shell runs whatever is typed into it: nothing to
		// check, which on a critical host means "cannot read".
		if at != nil && g.critical(at) {
			g.add(finding{kind: findOpaque, host: at.label, pattern: PatternOpaque, cmd: joinText(av) + " (interactive shell)", note: unresolvedNote(at)})
		}
		return
	}
	// A script a local shell reads on stdin has no file: $0 is the
	// shell's name as typed, BASH_SOURCE is empty.
	argv0 := ""
	if at == nil && len(av) > 0 && !av[0].dynamic {
		argv0 = av[0].text
	}
	// One of these files is what the shell reads (after a cd the guard
	// cannot pin down), or the file as it is now (after a command that may
	// change it): each is checked, in the directory it was found in when
	// that is known.
	eachDir := func(parts []dirText) {
		for _, p := range parts {
			if p.dir == "" {
				g.withArgv0(argv0, func() { g.scriptText(p.text, at, env, depth+1) })
				continue
			}
			saved := g.saveDirs()
			g.cwd, g.execDirs, g.dirsUnknown = p.dir, []string{p.dir}, false
			g.withArgv0(argv0, func() { g.scriptText(p.text, at, env, depth+1) })
			g.restoreDirs(saved)
		}
	}
	if in.kind == stStatic && at == nil && len(in.byDir) > 1 {
		eachDir(in.byDir)
		return
	}
	if in.kind == stStatic {
		g.withArgv0(argv0, func() { g.scriptText(in.text, at, env, depth+1) })
		return
	}
	if at == nil {
		eachDir(in.parts)
		g.unknownScript() // the raw text, and a flow worker's rules
		return
	}
	g.unreadableScript(at, in, joinText(av))
}

// unreadableScript records a remote shell reading a script the guard
// could not compute. A decoder's output asks everywhere; so does a local
// script (a file it cannot read, a local program's output), like a
// dynamic command. A script that comes from the remote side itself (bash
// < /tmp/x.sh there) is like running a remote script file: only critical
// hosts ask.
func (g *guardRun) unreadableScript(at *target, in stdinInfo, cmd string) {
	switch {
	case in.kind == stDecoder:
		g.add(finding{kind: findObfuscated, host: at.label, pattern: PatternObfuscated, cmd: cmd})
	case in.local:
		src := " < (local command output)"
		if in.path != "" {
			src = " < " + in.path
		}
		g.add(finding{kind: findObfuscated, host: at.label, pattern: PatternUnreadableScript, cmd: cmd + src,
			path: in.path, why: in.why})
	case g.critical(at):
		g.add(finding{kind: findOpaque, host: at.label, pattern: PatternOpaque, cmd: cmd + " < (script)", note: unresolvedNote(at)})
	}
}

// findExec evaluates find's -exec/-ok commands and returns find's own
// argv without them.
func (g *guardRun) findExec(args []eword, at *target, env *evalEnv, depth int, self eword) []eword {
	out := []eword{self}
	for i := 0; i < len(args); i++ {
		switch args[i].text {
		case "-exec", "-execdir", "-ok", "-okdir":
			j := i + 1
			for j < len(args) && args[j].text != ";" && args[j].text != "+" {
				j++
			}
			sub := append([]eword{}, args[i+1:min(j, len(args))]...)
			for k := range sub {
				if strings.Contains(sub[k].text, "{}") {
					sub[k].placeholder = true
					if sub[k].text == "{}" {
						sub[k].dynamic = false
					}
				}
			}
			g.run(sub, &cmdInfo{g: g, env: env, depth: depth}, at, env, depth+1)
			i = j
		default:
			out = append(out, args[i])
		}
	}
	return out
}

// leaf checks a command that runs on at (nothing to do locally).
func (g *guardRun) leaf(av []eword, ci *cmdInfo, at *target) {
	if at == nil || len(av) == 0 {
		return
	}
	words := texts(av)
	words[0] = cmdName(words[0])
	text := collapse(strings.Join(words, " "))
	if g.allowed(text) {
		return
	}
	g.matchRules(at, text, isInert(words), "")
	var redirs []eredir
	if ci != nil {
		redirs = ci.redirs
	}
	if !g.disabled[PatternDiskRedirect] {
		for _, r := range redirs {
			if (r.op == ">" || r.op == ">>" || r.op == ">|" || r.op == "&>" || r.op == "<>") && diskDevRE.MatchString(r.target) {
				g.addAt(at, finding{kind: findDanger, host: at.label, pattern: PatternDiskRedirect, cmd: text + " " + r.op + " " + r.target})
			}
		}
	}
	if !g.disabled[PatternSysrq] {
		for _, r := range redirs {
			if (r.op == ">" || r.op == ">>" || r.op == ">|" || r.op == "&>" || r.op == "<>") && r.target == "/proc/sysrq-trigger" {
				g.addAt(at, finding{kind: findDanger, host: at.label, pattern: PatternSysrq, cmd: text + " " + r.op + " " + r.target})
			}
		}
	}
	g.scanBase64(at, text)
	if g.critical(at) && !g.readOnly(at, words, redirs) {
		g.add(finding{kind: findWrite, host: at.label, pattern: PatternCriticalWrite, cmd: text, note: unresolvedNote(at)})
	}
}

// unwrap strips one wrapper command (sudo, env, timeout, xargs, ...) and
// returns the wrapped argv. Wrappers that run a script string (su -c,
// watch, flock -c, script -c) evaluate it and return an empty argv.
func (g *guardRun) unwrap(name string, args []eword, ci *cmdInfo, at *target, env *evalEnv, depth int, stdinArgs *bool) ([]eword, bool) {
	switch name {
	case "sudo":
		rest, mode := skipOpts(args, "ughpCDrtUTR", []string{"--user", "--group", "--host", "--prompt", "--close-from", "--chdir", "--role", "--type", "--other-user", "--command-timeout"})
		if at == nil && (strings.Contains(mode, "D") || hasFlagPrefix(texts(args[:len(args)-len(rest)]), "--chdir")) {
			g.cwd, g.cdSeen = "", true // sudo -D: relative paths are no longer known
			if dirs := optArgs(args[:len(args)-len(rest)], []string{"-D"}, []string{"--chdir"}); len(dirs) > 0 {
				g.chdir(dirs[len(dirs)-1], true) // scripts are looked up there too
			} else {
				g.dirsUnknown = true
			}
		}
		rest = skipAssignments(rest)
		switch {
		case len(rest) > 0:
			return rest, true
		case strings.ContainsAny(mode, "si"):
			g.shellStdin(append([]eword{{text: "sudo"}}, args...), ci, at, env, depth)
			return nil, true
		case strings.Contains(mode, "e"):
			g.leaf(append([]eword{{text: "sudoedit"}}, args...), ci, at)
			return nil, true
		}
		return nil, true
	case "doas":
		rest, mode := skipOpts(args, "uC", nil)
		if len(rest) == 0 && strings.Contains(mode, "s") {
			g.shellStdin(append([]eword{{text: "doas"}}, args...), ci, at, env, depth)
		}
		return rest, true
	case "env":
		var pre []eword
		i := 0
		for i < len(args) {
			a := args[i].text
			if at == nil && (a == "-C" || strings.HasPrefix(a, "--chdir") || (strings.HasPrefix(a, "-C") && !strings.HasPrefix(a, "--"))) {
				g.cwd, g.cdSeen = "", true // env -C: relative paths are no longer known
				switch {
				case (a == "-C" || a == "--chdir") && i+1 < len(args):
					g.chdir(args[i+1], true) // scripts are looked up there too
				case strings.HasPrefix(a, "--chdir="):
					g.chdir(eword{text: strings.TrimPrefix(a, "--chdir="), dynamic: args[i].dynamic}, true)
				case strings.HasPrefix(a, "-C") && len(a) > 2:
					g.chdir(eword{text: a[2:], dynamic: args[i].dynamic}, true)
				default:
					g.dirsUnknown = true
				}
			}
			switch {
			case a == "--":
				i++
			case a == "-S" || a == "--split-string":
				if i+1 < len(args) {
					pre = append(pre, splitWords(args[i+1])...)
				}
				i += 2
				continue
			case strings.HasPrefix(a, "--split-string="):
				pre = append(pre, splitWords(eword{text: strings.TrimPrefix(a, "--split-string="), dynamic: args[i].dynamic})...)
				i++
				continue
			case strings.HasPrefix(a, "-S"):
				pre = append(pre, splitWords(eword{text: a[2:], dynamic: args[i].dynamic})...)
				i++
				continue
			case a == "-i" || a == "--ignore-environment" || (a == "-" && i == 0):
				// Nothing is inherited: tmux reaches the default server,
				// adhoc the default instance (tmuxServer, adhocSelf).
				for _, n := range []string{"TMUX", "TMUX_TMPDIR", "ADHOC_HOME", "XDG_RUNTIME_DIR"} {
					unsetFor(ci, n)
				}
				i++
				continue
			case (a == "-u" || a == "--unset") && i+1 < len(args):
				unsetFor(ci, args[i+1].text)
				i += 2
				continue
			case strings.HasPrefix(a, "--unset="):
				unsetFor(ci, strings.TrimPrefix(a, "--unset="))
				i++
				continue
			case strings.HasPrefix(a, "-u") && len(a) > 2 && !strings.HasPrefix(a, "--"):
				unsetFor(ci, a[2:])
				i++
				continue
			case a == "-u" || a == "-C" || a == "--unset" || a == "--chdir":
				i += 2
				continue
			case strings.HasPrefix(a, "-") && len(a) > 1:
				i++
				continue
			}
			break
		}
		rest := args[min(i, len(args)):]
		for len(rest) > 0 && assignRE.MatchString(rest[0].text) {
			n, v, _ := strings.Cut(rest[0].text, "=")
			n = strings.TrimSuffix(n, "+")
			val := eword{text: v, dynamic: rest[0].dynamic}
			if ci != nil {
				ci.adhocEnv = ci.adhocEnv || adhocEnvVars[n]
				if ci.prefix == nil {
					ci.prefix = map[string]eword{}
				}
				ci.prefix[n] = val
			}
			g.commandVar(n, val, at, env, depth)
			rest = rest[1:]
		}
		return append(pre, rest...), true
	case "nice":
		rest := args
		for len(rest) > 0 {
			a := rest[0].text
			if a == "-n" || a == "--adjustment" {
				rest = rest[min(2, len(rest)):]
				continue
			}
			if strings.HasPrefix(a, "-") && len(a) > 1 {
				rest = rest[1:]
				continue
			}
			break
		}
		return rest, true
	case "nohup", "setsid", "chronic", "unbuffer", "busybox", "toybox", "catchsegv", "torsocks", "tsocks", "builtin", "caffeinate":
		rest, _ := skipOpts(args, "", nil)
		return rest, true
	case "proxychains", "proxychains4":
		rest, _ := skipOpts(args, "f", nil)
		return rest, true
	case "stdbuf":
		rest, _ := skipOpts(args, "ioe", []string{"--input", "--output", "--error"})
		return rest, true
	case "ionice":
		rest, _ := skipOpts(args, "cnp", []string{"--class", "--classdata", "--pid", "--pgid", "--uid"})
		return rest, true
	case "chrt":
		rest, _ := skipOpts(args, "T", []string{"--sched-runtime", "--sched-period", "--sched-deadline"})
		if len(rest) > 0 && isDigits(rest[0].text) {
			rest = rest[1:]
		}
		return rest, true
	case "taskset":
		rest, mode := skipOpts(args, "", []string{"--cpu-list"})
		if len(rest) > 0 && (strings.Contains(mode, "c") || !strings.Contains(mode, "p")) {
			rest = rest[1:] // the mask or CPU list
		}
		return rest, true
	case "numactl":
		rest, _ := skipOpts(args, "NmCipPw", []string{"--cpunodebind", "--membind", "--physcpubind", "--interleave", "--preferred", "--preferred-many", "--weighted-interleave"})
		return rest, true
	case "time":
		rest, _ := skipOpts(args, "fo", []string{"--format", "--output"})
		return rest, true
	case "timeout":
		rest, _ := skipOpts(args, "sk", []string{"--signal", "--kill-after"})
		if len(rest) > 0 {
			rest = rest[1:] // the duration
		}
		return rest, true
	case "command":
		rest, mode := skipOpts(args, "", nil)
		if strings.ContainsAny(mode, "vV") {
			return nil, true
		}
		return rest, true
	case "exec":
		rest, _ := skipOpts(args, "a", nil)
		if len(rest) == 0 && at == nil && ci != nil {
			// exec 9<file: the descriptors stay open for the rest of the
			// line (fdText).
			g.execRedirs = append(g.execRedirs, ci.redirs...)
		}
		return rest, true
	case "sshpass":
		rest, _ := skipOpts(args, "pfdPe", nil)
		return rest, true
	case "strace", "ltrace":
		rest, _ := skipOpts(args, "oepsuEPIaSXbAn", nil)
		return rest, true
	case "nsenter":
		rest, _ := skipOpts(args, "tSGW", []string{"--target", "--setuid", "--setgid", "--wdns"})
		if len(rest) == 0 {
			g.shellStdin([]eword{{text: "nsenter"}}, ci, at, env, depth)
		}
		return rest, true
	case "chroot":
		rest, _ := skipOpts(args, "", []string{"--userspec", "--groups"})
		if len(rest) > 0 {
			rest = rest[1:] // the new root
		}
		if len(rest) == 0 {
			g.shellStdin([]eword{{text: "chroot"}}, ci, at, env, depth)
		}
		return rest, true
	case "systemd-run":
		rest, _ := skipOpts(args, "upEMHD", []string{"--unit", "--property", "--setenv", "--machine", "--host",
			"--description", "--slice", "--uid", "--gid", "--nice", "--working-directory", "--on-active", "--on-boot",
			"--on-startup", "--on-unit-active", "--on-unit-inactive", "--on-calendar", "--timer-property",
			"--path-property", "--socket-property", "--service-type"})
		return rest, true
	case "ip":
		if len(args) >= 3 && args[0].text == "netns" && args[1].text == "exec" {
			return args[3:], true
		}
		if len(args) >= 4 && args[0].text == "-all" && args[1].text == "netns" && args[2].text == "exec" {
			return args[3:], true
		}
	case "flock":
		for i := 0; i < len(args); i++ {
			if (args[i].text == "-c" || args[i].text == "--command") && i+1 < len(args) {
				g.nestedScript(args[i+1:i+2], at, env, depth)
				return nil, true
			}
		}
		rest, _ := skipOpts(args, "wE", []string{"--timeout", "--wait", "--conflict-exit-code"})
		if len(rest) > 0 {
			rest = rest[1:] // the lock file
		}
		return rest, true
	case "watch":
		rest, mode := skipOpts(args, "nq", []string{"--interval", "--equexit"})
		if strings.Contains(mode, "x") {
			return rest, true
		}
		defer g.withVia("run by watch")()
		g.nestedScript(rest, at, env, depth)
		return nil, true
	case "script":
		for i := 0; i < len(args); i++ {
			a := args[i].text
			isC := a == "--command" || (len(a) > 1 && a[0] == '-' && a[1] != '-' && strings.HasSuffix(a, "c"))
			if isC && i+1 < len(args) {
				g.nestedScript(args[i+1:i+2], at, env, depth)
				i++
			} else if v, ok := strings.CutPrefix(a, "--command="); ok {
				g.nestedScript([]eword{{text: v, dynamic: args[i].dynamic}}, at, env, depth)
			}
		}
		return nil, true
	case "pkexec":
		rest, _ := skipOpts(args, "", []string{"--user"})
		return rest, true
	case "firejail", "fakeroot":
		rest, _ := skipOpts(args, "lsi", nil)
		return rest, true
	case "unshare":
		rest, _ := skipOpts(args, "SGRw", []string{"--setuid", "--setgid", "--root", "--wd", "--map-user", "--map-group"})
		return rest, true
	case "faketime":
		rest, _ := skipOpts(args, "", nil)
		if len(rest) > 0 {
			rest = rest[1:] // the time spec
		}
		return rest, true
	case "su", "runuser", "sg":
		return g.unwrapSu(name, args, ci, at, env, depth), true
	case "xargs":
		rest := skipOptsXargs(args)
		out, resolved := g.feedArgs(rest.argv, rest.repl, ci)
		*stdinArgs = !resolved
		return out, true
	case "parallel":
		rest, _ := skipOpts(args, "jSadInNLX", []string{"--jobs", "--sshlogin", "--arg-file", "--delimiter", "--max-args",
			"--max-lines", "--colsep", "--joblog", "--results", "--tmpdir", "--timeout", "--delay", "--retries"})
		var vals []eword // the ::: arguments, each run with the command
		static := true
		for i, a := range rest {
			if a.text == ":::" || a.text == "::::" {
				vals, static = parallelValues(rest[i:])
				rest = rest[:i]
				break
			}
		}
		if static && len(vals) > 0 && len(vals) <= maxParallelValues && len(rest) > 0 {
			for _, v := range vals {
				g.run(parallelArgv(rest, v), &cmdInfo{g: g, env: env, depth: depth, local: at == nil, in: &stdinInfo{}}, at, env, depth+1)
			}
			return nil, true
		}
		*stdinArgs = true
		ci.in = &stdinInfo{}
		for i := range rest {
			if strings.Contains(rest[i].text, "{") && strings.Contains(rest[i].text, "}") {
				rest[i].dynamic = true
			}
		}
		if len(rest) == 0 {
			return nil, true
		}
		return rest, true
	}
	if spec, ok := envRunners[name]; ok && len(args) > 0 && !args[0].dynamic && args[0].text == "run" {
		// uv run, poetry run, conda run -n X ...: the rest is a command
		// run in a Python environment (uv run w.py runs python w.py).
		rest, _ := skipOpts(args[1:], spec.short, spec.long)
		if len(rest) > 0 && !rest[0].dynamic && (strings.HasSuffix(rest[0].text, ".py") || strings.HasSuffix(rest[0].text, ".pyw")) {
			rest = append([]eword{{text: "python"}}, rest...)
		}
		return rest, true
	}
	return nil, false
}

// envRunners run a command in a Python environment ("NAME run [opts]
// CMD..."): the options taking a value, short and long.
var envRunners = map[string]struct {
	short string
	long  []string
}{
	"uv": {short: "pw", long: []string{"--with", "--with-editable", "--with-requirements", "--python", "--project",
		"--directory", "--package", "--extra", "--group", "--only-group", "--no-group", "--env-file", "--index",
		"--default-index", "--index-url", "--extra-index-url", "--find-links", "--cache-dir", "--config-file", "--script"}},
	"poetry":     {short: "C", long: []string{"--directory", "--project"}},
	"pipenv":     {},
	"pdm":        {short: "p", long: []string{"--project", "--venv"}},
	"hatch":      {short: "e", long: []string{"--env"}},
	"rye":        {short: "", long: []string{"--pyproject"}},
	"conda":      {short: "np", long: []string{"--name", "--prefix", "--cwd"}},
	"mamba":      {short: "np", long: []string{"--name", "--prefix", "--cwd"}},
	"micromamba": {short: "np", long: []string{"--name", "--prefix", "--cwd"}},
	"pixi":       {short: "e", long: []string{"--environment", "--manifest-path"}},
}

// maxParallelValues bounds the parallel ::: arguments evaluated one by
// one; more are left to the stdin-argument rules.
const maxParallelValues = 16

// parallelValues returns the arguments of parallel's ::: groups (from the
// first ::: or ::::); static is false when a :::: file or an unresolved
// word supplies some.
func parallelValues(args []eword) (vals []eword, static bool) {
	static = true
	files := false
	for _, a := range args {
		switch {
		case a.text == ":::":
			files = false
		case a.text == "::::" || a.text == ":::+" || a.text == "::::+":
			files = a.text != ":::+"
			if files {
				static = false
			}
		case files:
		case a.dynamic:
			static = false
		default:
			vals = append(vals, a)
		}
	}
	return vals, static
}

// parallelArgv is the command parallel runs for the argument v: v in
// place of {} (other replacement strings stay unresolved), or appended
// when the command has none.
func parallelArgv(cmd []eword, v eword) []eword {
	out := make([]eword, 0, len(cmd)+1)
	replaced := false
	for _, w := range cmd {
		if strings.Contains(w.text, "{") && strings.Contains(w.text, "}") {
			replaced = true
			if t := strings.ReplaceAll(w.text, "{}", v.text); !strings.Contains(t, "{") {
				w.text = t
			} else {
				w.dynamic = true
			}
		}
		out = append(out, w)
	}
	if !replaced {
		out = append(out, v)
	}
	return out
}

// feedArgs completes an xargs command line from a static stdin, or marks
// the words that will be replaced as unresolved.
// resolved reports whether the arguments were completed statically.
func (g *guardRun) feedArgs(argv []eword, repl string, ci *cmdInfo) (out []eword, resolved bool) {
	if len(argv) == 0 {
		argv = []eword{{text: "echo"}}
	}
	in := ci.stdin()
	ci.in = &stdinInfo{} // the wrapped command does not read the same stdin
	out = append([]eword{}, argv...)
	static := in.has && in.kind == stStatic
	if repl != "" {
		lines := strings.Split(strings.TrimRight(in.text, "\n"), "\n")
		if static && len(lines) == 1 {
			for i := range out {
				out[i].text = strings.ReplaceAll(out[i].text, repl, lines[0])
			}
			return out, true
		}
		for i := range out {
			if strings.Contains(out[i].text, repl) {
				out[i].dynamic, out[i].placeholder = true, true
			}
		}
		return out, false
	}
	if static {
		for _, f := range strings.Fields(in.text) {
			out = append(out, eword{text: f})
		}
	}
	return out, static
}

type xargsRest struct {
	argv []eword
	repl string
}

func skipOptsXargs(args []eword) xargsRest {
	var r xargsRest
	i := 0
	for i < len(args) {
		a := args[i].text
		switch {
		case a == "--":
			i++
		case a == "-I" || a == "--replace":
			if i+1 < len(args) {
				r.repl = args[i+1].text
			}
			i += 2
			continue
		case strings.HasPrefix(a, "--replace="):
			r.repl = strings.TrimPrefix(a, "--replace=")
			i++
			continue
		case strings.HasPrefix(a, "-I"):
			r.repl = a[2:]
			i++
			continue
		case a == "-i":
			r.repl = "{}"
			i++
			continue
		case strings.HasPrefix(a, "-i"):
			r.repl = a[2:]
			i++
			continue
		case a == "-a" || a == "-d" || a == "-E" || a == "-L" || a == "-n" || a == "-P" || a == "-s" ||
			a == "--arg-file" || a == "--delimiter" || a == "--max-lines" || a == "--max-args" ||
			a == "--max-procs" || a == "--max-chars" || a == "--process-slot-var":
			i += 2
			continue
		case strings.HasPrefix(a, "-") && len(a) > 1:
			i++
			continue
		}
		break
	}
	r.argv = args[min(i, len(args)):]
	return r
}

// unwrapSu handles su/runuser/sg: -c scripts, "-u user -- cmd", or an
// interactive shell reading stdin.
func (g *guardRun) unwrapSu(name string, args []eword, ci *cmdInfo, at *target, env *evalEnv, depth int) []eword {
	positional := 0
	for i := 0; i < len(args); i++ {
		a := args[i].text
		switch {
		case a == "-c" || a == "--command" || a == "--session-command":
			if i+1 < len(args) {
				g.nestedScript(args[i+1:i+2], at, env, depth)
			}
			return nil
		case strings.HasPrefix(a, "--command="):
			g.nestedScript([]eword{{text: strings.TrimPrefix(a, "--command="), dynamic: args[i].dynamic}}, at, env, depth)
			return nil
		case a == "--":
			if name == "runuser" || name == "su" {
				return args[i+1:]
			}
		case a == "-u" || a == "-s" || a == "-g" || a == "-G" || a == "-w" || a == "--user" || a == "--shell" || a == "--group":
			i++
		case strings.HasPrefix(a, "-"):
		default:
			positional++
			if name == "sg" && positional == 2 {
				return args[i:]
			}
		}
	}
	g.shellStdin([]eword{{text: name}}, ci, at, env, depth)
	return nil
}

// selfEnvVars are the variables env -u / env -i bookkeeping tracks for
// the self-protection rules (which tmux server, which adhoc instance).
var selfEnvVars = map[string]bool{"TMUX": true, "TMUX_TMPDIR": true, "ADHOC_HOME": true, "XDG_RUNTIME_DIR": true}

// unsetFor records that the command ci runs has name removed from its
// environment (env -u NAME): an empty value, as tmux and adhoc read it.
func unsetFor(ci *cmdInfo, name string) {
	if ci == nil || !selfEnvVars[name] {
		return
	}
	if ci.prefix == nil {
		ci.prefix = map[string]eword{}
	}
	ci.prefix[name] = eword{}
}

// splitWords splits an env -S string into words.
func splitWords(w eword) []eword {
	var out []eword
	for _, f := range strings.Fields(w.text) {
		out = append(out, eword{text: f, dynamic: w.dynamic})
	}
	return out
}

func skipAssignments(ws []eword) []eword {
	for len(ws) > 0 && !ws[0].dynamic && assignRE.MatchString(ws[0].text) {
		ws = ws[1:]
	}
	return ws
}

// skipOpts skips leading options. argShort lists short options that take
// a value (attached or as the next word); argLong lists long options that
// take a value when not written --opt=value. It returns the remaining
// words and the short flags seen.
func skipOpts(args []eword, argShort string, argLong []string) ([]eword, string) {
	var flags strings.Builder
	i := 0
	for i < len(args) {
		a := args[i].text
		if args[i].dynamic {
			break
		}
		if a == "--" {
			i++
			break
		}
		if strings.HasPrefix(a, "--") {
			if !strings.Contains(a, "=") && contains(argLong, a) {
				i += 2
			} else {
				i++
			}
			continue
		}
		if !strings.HasPrefix(a, "-") || len(a) == 1 {
			break
		}
		i++
		for j := 1; j < len(a); j++ {
			c := a[j]
			if c >= '0' && c <= '9' && j == 1 { // nice -10
				break
			}
			flags.WriteByte(c)
			if strings.IndexByte(argShort, c) >= 0 {
				if j == len(a)-1 {
					i++
				}
				break
			}
		}
	}
	return args[min(i, len(args)):], flags.String()
}
