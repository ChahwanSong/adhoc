package remote

import (
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Interpreter programs that run shell commands or local shell scripts
// (v0.10 re-review of D1): a followed python/perl/ruby/node script, or
// inline program text (python3 -c, perl -e, awk), whose
// os.system("bash fix.sh") or subprocess.run(['bash', 'fix.sh']) runs a
// local script, has that command evaluated and that script followed as
// if typed. A followed interpreter script that names a guard input file
// asks like inline program text does (D2), and in a flow worker its
// Claude-config paths count as for inline text (D3).

var (
	// A string passed to a function that runs a shell command line:
	// system("..."), os.system, os.popen, subprocess.run/call/Popen/
	// check_output(..., shell=True), child_process.exec/execSync, PHP's
	// shell_exec/passthru, Ruby's %x/spawn, awk's system().
	interpShellRE = regexp.MustCompile(`\b(?:system|popen|getoutput|getstatusoutput|run|call|check_call|check_output|Popen|exec|execSync|spawn|spawnSync|shell_exec|passthru|proc_open)\s*\(\s*[rbfu]?(?:"((?:[^"\\\n]|\\.)*)"|'((?:[^'\\\n]|\\.)*)')`)
	// A quoted local shell script name ('fix.sh', "./deploy", "/opt/x.sh"):
	// an argument list element (['bash', 'fix.sh']) or a command string.
	interpScriptRE = regexp.MustCompile(`['"]((?:\.{1,2}/|/|~/)?[\w./~+-]*\.(?:sh|bash)|\.{1,2}/[\w./+-]+)['"]`)
)

var (
	// cmdScriptRE finds a local script started at a command position of
	// shell or recipe text the guard does not parse (./x, ../x, ~/x,
	// x.sh, /abs/x.sh after a line start, ; & | ( { `, then/do/else, or a
	// launcher such as bash, source, sudo).
	cmdScriptRE = regexp.MustCompile("(?m)(?:^|[;&|(){}`]|\\b(?:then|do|else|exec|bash|sh|source|sudo|env|nohup|time)[ \\t]|(?:^|\\s)\\.[ \\t])[ \\t]*[@+-]*[ \\t]*" +
		`((?:\.{1,2}/|~/)[\w./~+-]+|/[\w./~+-]+\.(?:sh|bash)|\w[\w./~+-]*\.(?:sh|bash))`)
	// runsMakeRE finds a make or just run in shell or recipe text.
	runsMakeRE = regexp.MustCompile(`(?m)\$[({]MAKE[)}]|(?:^|[;&|])[ \t]*[@+-]*[ \t]*(?:make|gmake|just)\b`)
)

// unparsedScript checks a shell script the parser does not understand:
// the conservative text scan, the local scripts its text starts at a
// command position or names in quotes (followed as if typed), and, when
// it uses a remote tool while the inventory has a critical host, an ask:
// the host it reaches may be one it is given when it runs.
func (g *guardRun) unparsedScript(f *scriptFrame, env *evalEnv, depth int) {
	g.textScan(f)
	if g.anyCritical && remoteToolRE.MatchString(f.text) {
		g.add(finding{kind: findOpaque, host: "?", pattern: PatternOpaque, cmd: f.shown + " (script)", note: "unresolved"})
	}
	g.followScriptNames(f.text, f, env, depth)
}

// followScriptNames follows the local scripts text starts at a command
// position (cmdScriptRE) or names in quotes (interpScriptRE).
func (g *guardRun) followScriptNames(text string, frame *scriptFrame, env *evalEnv, depth int) {
	if depth > maxEvalDepth || g.exhausted || !g.spend(2*len(text)) {
		return
	}
	saved := frame.line
	defer func() { frame.line = saved }()
	seen := map[string]bool{}
	for _, re := range []*regexp.Regexp{cmdScriptRE, interpScriptRE} {
		for _, m := range re.FindAllStringSubmatchIndex(text, 32) {
			name := text[m[2]:m[3]]
			if g.exhausted || seen[name] {
				continue
			}
			seen[name] = true
			frame.line = 1 + strings.Count(text[:m[0]], "\n")
			via := viaShell
			if !strings.HasSuffix(name, ".sh") && !strings.HasSuffix(name, ".bash") {
				via = viaPath
			}
			g.execFile(eword{text: name}, via, env, depth)
		}
	}
}

// deepFinding asks, when there are hosts to protect, about a file nested
// deeper than maxScriptDepth (it only gets the text scan) that runs
// further local scripts or make: what those run is never looked at.
func (g *guardRun) deepFinding(text string) {
	if len(g.hosts) == 0 || len(g.scripts) <= maxScriptDepth {
		return
	}
	if cmdScriptRE.MatchString(text) || runsMakeRE.MatchString(text) || interpScriptRE.MatchString(text) {
		g.add(finding{kind: findOpaque, host: "?", pattern: PatternTooComplex, cmd: g.raw})
	}
}

// interpArgvRE finds a call that runs a program from an argument list
// (subprocess.run(['ssh', h, 'cmd']), spawnSync('ssh', [...]), Ruby's and
// Perl's system('ssh', h, 'cmd'), os.execvp): callArgv reads its
// arguments.
var interpArgvRE = regexp.MustCompile(`\b(run|call|check_call|check_output|Popen|spawn|spawnSync|execFile|execFileSync|exec[lv]p?e?|system|create_subprocess_exec|capture2e?|capture3|popen3|popen2e?)\s*\(`)

// argLitRE is one quoted literal argument (with a Python string prefix).
var argLitRE = regexp.MustCompile(`^[rbuRBU]?(?:"((?:[^"\\]|\\.)*)"|'((?:[^'\\]|\\.)*)')$`)

// callArgv turns the arguments of a call (s starts after its "(") into a
// shell command line: string literals (one level of [...] lists
// flattened) become quoted words, sys.executable and process.execPath
// the interpreter's name, any other expression ("$GUARD_ARG") an
// expansion the guard cannot resolve; keyword arguments and option
// objects are dropped. dropFirst drops the program path of os.exec*
// (whose list repeats argv[0]). ok is false unless the program is a
// literal and there is more than one word (a single string is a shell
// command line, see interpShellRE). tail is the path the string literals
// of a program expression spell (HERE / 'scripts' / 'wipe.sh':
// scripts/wipe.sh), for the caller to look up like "$D/scripts/wipe.sh".
func callArgv(s string, dropFirst bool) (argv string, ok bool, tail string) {
	elems := splitCallArgs(s, ')')
	var words, exprs []string
	lit := []bool{}
	add := func(e string) {
		e = strings.TrimSpace(e)
		switch {
		case e == "" || strings.HasPrefix(e, "{") || strings.HasPrefix(e, "**") || kwargRE.MatchString(e):
			return
		case e == "sys.executable":
			e = "'python3'"
		case e == "process.execPath":
			e = "'node'"
		}
		exprs = append(exprs, e)
		if m := argLitRE.FindStringSubmatch(e); m != nil {
			v := m[1]
			if v == "" {
				v = m[2]
			}
			words = append(words, "'"+strings.ReplaceAll(v, "'", `'\''`)+"'")
			lit = append(lit, true)
			return
		}
		words = append(words, `"$GUARD_ARG"`)
		lit = append(lit, false)
	}
	for _, e := range elems {
		e = strings.TrimSpace(e)
		if strings.HasPrefix(e, "[") && strings.HasSuffix(e, "]") {
			for _, x := range splitCallArgs(e[1:], ']') {
				add(x)
			}
			continue
		}
		add(e)
	}
	if dropFirst && len(words) > 0 {
		words, lit, exprs = words[1:], lit[1:], exprs[1:]
	}
	if len(words) > 0 && !lit[0] {
		if lits := lineLiterals(exprs[0]); len(lits) > 0 && progTailRE.MatchString(lits[len(lits)-1]) {
			tail = path.Clean(strings.Join(lits, "/"))
		}
	}
	if len(words) < 2 || !lit[0] || strings.ContainsAny(words[0], " \t") {
		return "", false, tail
	}
	return strings.Join(words, " "), true, tail
}

// progTailRE is the last literal of a program expression that names a
// script (wipe.sh, deploy.py).
var progTailRE = regexp.MustCompile(`^[\w./~+-]*\.(?:sh|bash|py|pl|rb|js|mjs)$`)

// kwargRE is a keyword argument (check=True, shell=True, cwd=d).
var kwargRE = regexp.MustCompile(`^\w+\s*=[^=]`)

// splitCallArgs splits the arguments of a call or list (s starts after the
// opening bracket) at its top-level commas, up to the closing bracket
// end; quotes and nested brackets are respected, a call may span lines
// (black's style) and a # comment runs to the end of its line. The text
// is bounded (4096 bytes).
func splitCallArgs(s string, end byte) []string {
	var out []string
	depth, start := 0, 0
	var quote byte
	for i := 0; i < len(s) && i < 4096; i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == '\\' {
				i++
			} else if c == quote || c == '\n' {
				quote = 0 // a quote does not span lines
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '#' && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t' || s[i-1] == '\n' || s[i-1] == ','):
			j := strings.IndexByte(s[i:], '\n')
			if j < 0 {
				return append(out, s[start:i])
			}
			// drop the comment from the element
			s = s[:i] + s[i+j:]
			i--
		case c == '(' || c == '[' || c == '{':
			depth++
		case c == ')' || c == ']' || c == '}':
			if depth == 0 {
				if c == end {
					return append(out, s[start:i])
				}
				return out
			}
			depth--
		case c == ',' && depth == 0:
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return out
}

// programText is the part of a code runner's arguments that is program
// text: for awk, the program (and -e/--source, -v values) without the
// input files it reads; for the others, all of it.
func programText(name string, args []eword, full string) string {
	switch interpFamily(name) {
	case "awk", "gawk", "mawk", "nawk":
		return awkProgram(args)
	}
	return full
}

// awkProgram returns the program text of an awk command line.
func awkProgram(args []eword) string {
	var b []string
	inFile := false // the program is in a -f file
	for i := 0; i < len(args); i++ {
		a := args[i].text
		next := func() {
			if i+1 < len(args) {
				b = append(b, args[i+1].text)
			}
			i++
		}
		switch {
		case a == "--":
			if !inFile && i+1 < len(args) {
				b = append(b, args[i+1].text)
			}
			return strings.Join(b, "\n")
		case a == "-f" || a == "--file":
			inFile = true
			i++
		case a == "-i" || a == "--include" || a == "-l" || a == "--load" || a == "-F" || a == "--field-separator":
			i++
		case a == "-e" || a == "--source" || a == "-v" || a == "--assign":
			if a == "-e" || a == "--source" {
				inFile = true // the program is given here
			}
			next()
		case strings.HasPrefix(a, "-") && len(a) > 1:
			switch {
			case strings.HasPrefix(a, "-f"):
				inFile = true
			case strings.HasPrefix(a, "-e"), strings.HasPrefix(a, "-v"):
				b = append(b, a[2:])
			}
		default:
			if !inFile {
				b = append(b, a)
			}
			return strings.Join(b, "\n") // the rest are input files
		}
	}
	return strings.Join(b, "\n")
}

// awkInPlace reports gawk -i inplace (the input files are rewritten).
func awkInPlace(args []eword) bool {
	for i, a := range args {
		if (a.text == "-i" || a.text == "--include") && i+1 < len(args) && strings.TrimSuffix(args[i+1].text, ".awk") == "inplace" {
			return true
		}
		if a.text == "-iinplace" || a.text == "--include=inplace" {
			return true
		}
	}
	return false
}

// awkInputs returns the input files of an awk command line.
func awkInputs(args []eword) []eword {
	inFile := false
	for i := 0; i < len(args); i++ {
		a := args[i].text
		switch {
		case a == "--":
			if inFile {
				return args[i+1:]
			}
			return args[min(i+2, len(args)):]
		case a == "-f" || a == "--file":
			inFile = true
			i++
		case a == "-e" || a == "--source":
			inFile = true
			i++
		case a == "-i" || a == "--include" || a == "-l" || a == "--load" || a == "-F" || a == "--field-separator" || a == "-v" || a == "--assign":
			i++
		case strings.HasPrefix(a, "-") && len(a) > 1:
			if strings.HasPrefix(a, "-f") || strings.HasPrefix(a, "-e") {
				inFile = true
			}
		default:
			if inFile {
				return args[i:]
			}
			return args[i+1:]
		}
	}
	return nil
}

// interpScript checks a followed interpreter script: the local Python
// modules it imports (pyImports), the conservative text scan
// (lines using a name imported from a module that uses a remote tool
// count as remote-tool lines), the shell commands and local scripts it
// runs (interpFollow), and the guard input files and (flow) Claude config
// it names. It reports whether the script uses a remote tool, itself or
// through a module.
func (g *guardRun) interpScript(f *scriptFrame, env *evalEnv, depth int) bool {
	return g.interpCheck(f, env, depth, false)
}

// interpCheck is interpScript; for an imported module (module) the
// commands its functions run are not evaluated on their own: they run
// with the importer's arguments (ssh host cmd of run(host, cmd)), which
// the importer's text scan checks on the lines that call them.
func (g *guardRun) interpCheck(f *scriptFrame, env *evalEnv, depth int, module bool) bool {
	names := g.pyImports(f, env, depth)
	g.textScanNames(f, names)
	g.programProtected(f.text, f.shown+" (script)", f)
	if g.flowMode {
		g.flowConfigText(f.shown, f.text)
	}
	if !module {
		g.interpFollow(f.text, f, env, depth)
	}
	return len(names) > 0 || usesRemote(f.text)
}

// usesRemote reports program text that names a remote tool or an ssh
// library, or sends a command over one.
func usesRemote(text string) bool {
	return remoteToolRE.MatchString(text) || sshLibRE.MatchString(text) || sshCallRE.MatchString(text)
}

// pyImportRE is a Python import statement: from MOD import NAMES, or
// import MODS.
var pyImportRE = regexp.MustCompile(`(?m)^[ \t]*(?:from[ \t]+(\.*[\w.]*)[ \t]+import[ \t]+\(?([\w, \t]+)|import[ \t]+([\w., \t]+))`)

// maxPyImports bounds the local modules followed per script.
const maxPyImports = 8

// pyImports follows the local modules a Python script imports (MOD.py or
// MOD/__init__.py, and P/X.py for from P import X, relative to the
// script's directory as Python's sys.path has it: their text scan, guard
// input and import checks, interpCheck) and returns the names
// the script binds to modules (or their members) that use a remote tool:
// from remote import run makes run('stor1', 'zpool destroy tank') a
// remote-tool line.
func (g *guardRun) pyImports(f *scriptFrame, env *evalEnv, depth int) []string {
	if f.path == "" || !(strings.HasSuffix(f.path, ".py") || strings.HasPrefix(f.text, "#!") && strings.Contains(firstLine(f.text), "python")) {
		return nil
	}
	dir := filepath.Dir(f.path)
	var names []string
	followed := 0
	follow := func(mod string) bool { // mod: a dotted module (leading dots: relative)
		base := dir
		for strings.HasPrefix(mod, ".") {
			mod = mod[1:]
			if strings.HasPrefix(mod, ".") {
				base = filepath.Dir(base)
			}
		}
		rel := strings.ReplaceAll(mod, ".", "/")
		for _, c := range []string{rel + ".py", filepath.Join(rel, "__init__.py")} {
			if rel == "" || followed >= maxPyImports || g.exhausted {
				return false
			}
			abs := filepath.Join(base, c)
			r := g.readExec(abs)
			if r.kind != readText {
				continue
			}
			followed++
			real := r.real
			if real == "" {
				real = abs
			}
			if g.onStack(real) || len(g.scripts) >= maxScriptDepth {
				return usesRemote(r.text)
			}
			g.followed++
			mf := &scriptFrame{abs: real, path: abs, shown: g.shownScript("", abs), text: r.text, line: 1}
			remote := false
			g.withFrame(mf, func() { remote = g.interpCheck(mf, env, depth+1, true) })
			return remote
		}
		return false
	}
	for _, m := range pyImportRE.FindAllStringSubmatch(f.text, 32) {
		if m[3] != "" { // import a.b [as c], d
			for _, part := range strings.Split(m[3], ",") {
				fs := strings.Fields(part)
				if len(fs) == 0 {
					continue
				}
				name := strings.Split(fs[0], ".")[0]
				if len(fs) == 3 && fs[1] == "as" {
					name = fs[2]
				}
				if follow(fs[0]) {
					names = append(names, name)
				}
			}
			continue
		}
		mod := m[1]
		modRemote := follow(mod)
		for _, part := range strings.Split(m[2], ",") {
			fs := strings.Fields(part)
			if len(fs) == 0 || fs[0] == "*" {
				continue
			}
			name := fs[0]
			if len(fs) == 3 && fs[1] == "as" {
				name = fs[2]
			}
			sub := mod + "." + fs[0]
			if strings.HasSuffix(mod, ".") {
				sub = mod + fs[0]
			}
			if follow(sub) || modRemote {
				names = append(names, name)
			}
		}
	}
	return names
}

// firstLine is the first line of text.
func firstLine(text string) string {
	l, _, _ := strings.Cut(text, "\n")
	return l
}

// interpFollow evaluates the shell command strings interpreter program
// text passes to system()-like functions and follows the local shell
// scripts it names in quotes (frame: the script file the text is from,
// for locations; nil for inline text).
func (g *guardRun) interpFollow(text string, frame *scriptFrame, env *evalEnv, depth int) {
	if depth > maxEvalDepth || g.exhausted || !g.spend(2*len(text)) {
		return
	}
	saved := 0
	if frame != nil {
		saved = frame.line
		defer func() { frame.line = saved }()
	}
	at := func(off int) {
		if frame != nil {
			frame.line = 1 + strings.Count(text[:off], "\n")
		}
	}
	for _, m := range interpShellRE.FindAllStringSubmatchIndex(text, 32) {
		if g.exhausted {
			return
		}
		s := ""
		if m[2] >= 0 {
			s = text[m[2]:m[3]]
		} else {
			s = text[m[4]:m[5]]
		}
		if u, err := strconv.Unquote(`"` + strings.ReplaceAll(s, `"`, `\"`) + `"`); err == nil {
			s = u
		}
		if strings.TrimSpace(s) == "" {
			continue
		}
		at(m[0])
		g.scriptText(s, nil, env, depth+1)
	}
	for _, m := range interpArgvRE.FindAllStringSubmatchIndex(text, 32) {
		if g.exhausted {
			return
		}
		argv, ok, tail := callArgv(text[m[1]:], strings.HasPrefix(text[m[2]:m[3]], "exec") && !strings.HasPrefix(text[m[2]:m[3]], "execFile"))
		if tail != "" {
			// [HERE / 'scripts' / 'wipe.sh']: a file with that tail in a
			// candidate directory (or the script's own) may be it.
			at(m[0])
			g.execFile(eword{text: "$GUARD_ARG/" + tail, dynamic: true}, viaPath, env, depth)
		}
		if !ok {
			continue
		}
		at(m[0])
		g.scriptText(argv, nil, env, depth+1)
	}
	for _, m := range interpScriptRE.FindAllStringSubmatchIndex(text, 32) {
		if g.exhausted {
			return
		}
		name := text[m[2]:m[3]]
		at(m[0])
		via := viaShell
		if !strings.HasSuffix(name, ".sh") && !strings.HasSuffix(name, ".bash") {
			via = viaPath // ./deploy: the kernel picks the interpreter
		}
		g.execFile(eword{text: name}, via, env, depth)
	}
}
