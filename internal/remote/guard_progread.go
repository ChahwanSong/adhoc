package remote

import (
	"regexp"
	"strings"
)

// Program text that names a guard input file (v0.10.1, F9): fail-closed.
// Round 2 asked only when it recognised a write (writtenMention), so
// writes it did not recognise (open(p, mode) with a variable mode,
// Path.open('w'), a copy function imported under another name, a helper
// in a local module, the path given as a script argument) were allowed.
// Now every statement that uses the path, directly or through what is
// derived from it (a variable assigned a path expression from it, a local
// function's parameter it is passed to or result it is returned as, the
// script's arguments when they name a guard input), must be known to be
// read-only: open(p) / open(p, 'r'|'rb') / Path.open() / read_text /
// json.load / tomllib.load / configparser's read / paramiko's
// SSHConfig.from_path ..., with nothing else called on it but path
// building, string and container helpers and printing. Anything else
// asks. A script that only reads hosts.toml or ~/.ssh/config stays
// allowed.

// progTaint is something program text derives from a protected path.
type progTaint struct {
	re    *regexp.Regexp
	shown string
}

var (
	// progDefRE is a function definition statement and its parameters
	// (def NAME(...):, function NAME(...)).
	progDefRE = regexp.MustCompile(`(?s)^(?:async\s+)?(?:def|function\s*\*?)\s+([A-Za-z_]\w*)\s*\((.*?)\)\s*(?:->[^:]*)?[:{]?\s*$`)
	// progClassRE is a class statement.
	progClassRE = regexp.MustCompile(`^class\s+([A-Za-z_]\w*)`)
	// progReturnRE is a return (yield) statement and its value.
	progReturnRE = regexp.MustCompile(`(?s)^(?:return|yield)\s+(.+)$`)
	// progForRE is a for loop and its targets and iterable.
	progForRE = regexp.MustCompile(`(?s)^(?:async\s+)?for\s+\(?\s*([\w., $@]+?)\s*\)?\s+in\s+(.+?):?\s*$`)
	// progCallRE is a call (the name before its opening parenthesis).
	progCallRE = regexp.MustCompile(`([A-Za-z_]\w*)\s*\(`)
	// progOpenRE is an open( call (a function or method).
	progOpenRE = regexp.MustCompile(`\bopen\s*\(`)
	// progReadModeRE is a read-only open mode literal (Python's 'r',
	// 'rb', 'rt'; Perl's '<').
	progReadModeRE = regexp.MustCompile(`^[rbuRBU]?['"](?:[rR][bBtTuU]?|[bBtTuU][rR]|<(?::[\w()-]+)?)?['"]$`)
	// progArgvRE is a script's arguments (python, node, perl, ruby,
	// argparse/optparse results).
	progArgvRE = regexp.MustCompile(`\bsys\.argv\b|\bprocess\.argv\b|\bARGV\b|\bargv\b|\b(?:args|opts|options)\.\w+|\bfileinput\b`)
)

// progKeywords are words before "(" that are no call.
var progKeywords = setOf("if", "elif", "else", "while", "for", "in", "not", "and", "or", "is", "return", "with",
	"as", "assert", "lambda", "yield", "await", "async", "def", "class", "except", "try", "finally", "raise",
	"del", "pass", "import", "from", "global", "nonlocal", "switch", "case", "catch", "typeof", "function",
	"my", "our", "local", "unless", "until", "foreach", "sub", "do", "elsif", "then", "match")

// progPathCalls build or spell a path without touching the file: a
// variable assigned from them holds the path.
var progPathCalls = setOf("Path", "PurePath", "PosixPath", "PurePosixPath", "WindowsPath", "Pathname", "home",
	"cwd", "expanduser", "expandvars", "expand_path", "join", "joinpath", "abspath", "realpath", "normpath",
	"relpath", "dirname", "basename", "resolve", "absolute", "with_name", "with_suffix", "with_stem", "as_posix",
	"fspath", "getenv", "get", "environ", "str", "homedir", "format", "strip", "rstrip", "lstrip", "replace", "lower")

// progReadCalls only read files, parse what was read, or work on strings,
// containers and output: a statement that calls nothing else on a
// protected path is read-only. open( is checked for its mode on its own.
var progReadCalls = setOf(
	// reading and parsing
	"open", "read", "read_text", "read_bytes", "readline", "readlines", "load", "loads", "safe_load", "full_load",
	"load_all", "safe_load_all", "parse", "from_path", "from_file", "from_text", "lookup", "get_hostnames",
	"exists", "isfile", "is_file", "isdir", "is_dir", "islink", "is_symlink", "stat", "lstat", "getmtime",
	"getsize", "getctime", "access", "readFileSync", "readFile", "existsSync", "statSync", "readlink", "iterdir",
	"glob", "rglob", "listdir", "scandir", "walk", "ConfigParser", "RawConfigParser", "SSHConfig", "close",
	"sections", "options", "has_section", "has_option", "read_file", "read_string", "getint", "getboolean", "getfloat", "items", "keys",
	"values", "dumps", "toString", "slurp", "readlines", "each_line", "foreach",
	// strings and containers
	"len", "str", "repr", "int", "float", "bool", "list", "dict", "set", "tuple", "sorted", "reversed",
	"enumerate", "zip", "range", "min", "max", "sum", "any", "all", "map", "filter", "isinstance", "hasattr",
	"getattr", "type", "iter", "next", "abs", "round", "frozenset", "bytes", "split", "rsplit", "splitlines",
	"upper", "casefold", "startswith", "endswith", "find", "rfind", "index", "count", "partition",
	"rpartition", "decode", "encode", "setdefault", "copy", "append", "extend", "add", "match", "search",
	"findall", "fullmatch", "group", "groups", "sub", "compile", "escape", "title", "isdigit", "isalpha",
	"isspace", "trim", "chomp", "chop", "lc", "uc", "length", "push", "scalar", "defined", "includes",
	"sha256", "sha1", "md5", "hexdigest", "digest", "b64encode", "b64decode", "ctime", "fromtimestamp",
	"strftime", "now",
	// output and errors (also SomethingError(...), see progHarmlessRE)
	"print", "printf", "sprintf", "say", "puts", "info", "debug", "warning", "warn", "error", "exception",
	"critical", "log", "die", "echo", "exit",
)

// progHarmlessRE is a call that builds an exception or warning
// (FileNotFoundError(path), SystemExit(msg)).
var progHarmlessRE = regexp.MustCompile(`^[A-Z]\w*(?:Error|Exception|Warning|Exit)$`)

// progOptionCalls declare a command-line option (argparse, optparse,
// click and typer): a protected path as its default ends up in args.NAME
// or, for a click/typer decorator, in the parameters of the function it
// decorates.
var progOptionCalls = setOf("add_argument", "add_option", "set_defaults", "option", "argument", "Option", "Argument")

// progModuleAliasRE is an import of os or shutil under another name
// (import shutil as sh): sh.copy(...), o.replace(...) are the module's.
var progModuleAliasRE = regexp.MustCompile(`\b(?:os|shutil)\s+as\s+([A-Za-z_]\w*)`)

// progCopyReplaceRE is a copy( or replace( call.
var progCopyReplaceRE = regexp.MustCompile(`\b(copy|replace)\s*\(`)

// progCopyReplaceWrite reports a copy( or replace( call of a statement
// that writes a file although the name is on the read-only lists for
// dict.copy() and str.replace(old, new): copy with two or more arguments
// (shutil.copy(src, dst), from shutil import copy; copy(src, dst); copy.copy
// and dict.copy take at most one), a bare replace( (from os import
// replace), replace on os, shutil or an alias of them, and a one-argument
// .replace(target) (pathlib's Path.replace, the atomic-write idiom). A
// copy whose destination (an argument after the first) does not use the
// path (uses) only reads it (shutil.copy(HOSTS, 'backup.toml')). A
// function the text defines itself (locals) is checked where it is used.
func progCopyReplaceWrite(s string, mods map[string]bool, locals map[string][]string, uses func(string) bool) bool {
	b := blankStrings(s)
	for _, m := range progCopyReplaceRE.FindAllStringSubmatchIndex(b, 16) {
		name := b[m[2]:m[3]]
		method, recv := m[0] > 0 && b[m[0]-1] == '.', ""
		if method {
			r := b[:m[0]-1]
			k := len(r)
			for k > 0 && (isNameByte(r[k-1], false) || r[k-1] >= '0' && r[k-1] <= '9') {
				k--
			}
			recv = r[k:]
		} else if _, ok := locals[name]; ok {
			continue
		}
		var args []string
		for _, a := range splitCallArgs(s[m[1]:], ')') {
			if a = strings.TrimSpace(a); a != "" {
				args = append(args, a)
			}
		}
		n := len(args)
		switch {
		case name == "copy" && n >= 2:
			for _, a := range args[1:] {
				if uses(a) {
					return true
				}
			}
		case name == "replace" && (!method || recv == "os" || recv == "shutil" || mods[recv] || n == 1):
			return true
		}
	}
	return false
}

// unsafeProgramUse returns the first statement of program text that uses
// a protected path (mention, or what is derived from it; with argv, also
// the script's arguments) in a way not known to be read-only, and what it
// names.
func unsafeProgramUse(text string, mention func(stmt string) (string, bool), argv string) (string, int, bool) {
	stmts := codeStatements(text)
	// The functions and classes the text defines: a protected path passed
	// to one is held by its parameters.
	locals := map[string][]string{}
	cls := ""
	for _, st := range stmts {
		if m := progClassRE.FindStringSubmatch(st.text); m != nil {
			cls = m[1]
			if _, ok := locals[cls]; !ok {
				locals[cls] = nil
			}
			continue
		}
		if m := progDefRE.FindStringSubmatch(st.text); m != nil {
			names, _ := progParams(m[2])
			locals[m[1]] = append(locals[m[1]], names...)
			if m[1] == "__init__" && cls != "" {
				locals[cls] = append(locals[cls], names...)
			}
		}
	}
	mods := map[string]bool{}
	for _, m := range progModuleAliasRE.FindAllStringSubmatch(text, 8) {
		mods[m[1]] = true
	}
	var taints []progTaint
	seen := map[string]bool{}
	taint := func(re, shown string) bool {
		if seen[re] || len(taints) >= 32 {
			return false
		}
		seen[re] = true
		taints = append(taints, progTaint{re: regexp.MustCompile(re), shown: shown})
		return true
	}
	if argv != "" {
		taints = append(taints, progTaint{re: progArgvRE, shown: argv})
	}
	uses := func(s string) (string, bool) {
		if shown, ok := mention(s); ok {
			return shown, true
		}
		for _, t := range taints {
			if t.re.MatchString(s) {
				return t.shown, true
			}
		}
		return "", false
	}
	// Taints only grow; a pass that adds none is the last.
	for pass := 0; pass < 4; pass++ {
		grew := false
		fn, decorated := "", ""
		for _, st := range stmts {
			s := st.text
			if m := progDefRE.FindStringSubmatch(s); m != nil {
				fn = m[1]
				// def load(path=HOSTS): the parameter holds it.
				names, defaults := progParams(m[2])
				for i, d := range defaults {
					if shown, ok := uses(d); ok && d != "" {
						grew = taint(`\b`+regexp.QuoteMeta(names[i])+`\b`, shown) || grew
					}
				}
				// @click.option('--hosts', default=HOSTS) above it: its
				// parameters (the guard does not map option names) hold it.
				if decorated != "" {
					for _, n := range names {
						grew = taint(`\b`+regexp.QuoteMeta(n)+`\b`, decorated) || grew
					}
				}
				decorated = ""
				continue
			}
			if !strings.HasPrefix(s, "@") {
				decorated = ""
			}
			shown, hit := uses(s)
			if !hit {
				continue
			}
			if stmtMayWrite(s) || progCopyReplaceWrite(s, mods, locals, func(a string) bool { _, ok := uses(a); return ok }) {
				return shown, st.line, true
			}
			if targets, rhs, ok := progAssign(s); ok && progPathExpr(rhs) {
				for _, t := range targets {
					grew = taint(`(?:^|[^\w.])`+regexp.QuoteMeta(t)+`\b`, shown) || grew
				}
				continue
			}
			if m := progReturnRE.FindStringSubmatch(s); m != nil && fn != "" && progPathExpr(m[1]) {
				// def hosts(): return ...: a call of hosts() is the path.
				grew = taint(`\b`+regexp.QuoteMeta(fn)+`\s*\(`, shown) || grew
				continue
			}
			option := false
			for _, c := range progCalls(s) {
				for _, p := range locals[c] {
					grew = taint(`\b`+regexp.QuoteMeta(p)+`\b`, shown) || grew
				}
				option = option || progOptionCalls[c]
			}
			if option {
				// parser.add_argument('--hosts', default=HOSTS): args.hosts
				// (any option: the guard does not map dest names) holds it.
				grew = taint(progArgvRE.String(), shown) || grew
				if strings.HasPrefix(s, "@") {
					decorated = shown
				}
				continue
			}
			if progReadOnly(s, locals) {
				continue
			}
			return shown, st.line, true
		}
		if !grew {
			break
		}
	}
	return "", 0, false
}

// argvMayWrite reports program text that uses its arguments (sys.argv,
// argparse results ...) in a way not known to be read-only: a guard input
// among them may be written.
func argvMayWrite(text string) bool {
	_, _, ok := unsafeProgramUse(text, func(string) (string, bool) { return "", false }, "argv")
	return ok
}

// progParams splits a parameter list into names and default values (""
// without one); self, cls and * markers are dropped.
func progParams(s string) (names, defaults []string) {
	for _, p := range splitCallArgs(s+")", ')') {
		p = strings.TrimSpace(p)
		p = strings.TrimLeft(p, "*&$@")
		name, def, _ := strings.Cut(p, "=")
		name = strings.TrimSpace(name)
		if i := strings.IndexByte(name, ':'); i >= 0 {
			name = strings.TrimSpace(name[:i])
		}
		if name == "" || name == "self" || name == "cls" || !shellVarRE.MatchString(name) {
			continue
		}
		names = append(names, name)
		defaults = append(defaults, strings.TrimSpace(def))
	}
	return names, defaults
}

// progAssign splits an assignment statement (also augmented, annotated,
// tuple and for-loop targets) into its targets and right-hand side.
func progAssign(s string) (targets []string, rhs string, ok bool) {
	if m := progForRE.FindStringSubmatch(s); m != nil {
		for _, t := range strings.Split(m[1], ",") {
			if t = strings.TrimLeft(strings.TrimSpace(t), "$@"); t != "" {
				targets = append(targets, t)
			}
		}
		return targets, m[2], len(targets) > 0
	}
	b := blankStrings(s)
	depth := 0
	for i := 0; i < len(b); i++ {
		switch c := b[i]; {
		case c == '(' || c == '[' || c == '{':
			depth++
		case c == ')' || c == ']' || c == '}':
			if depth > 0 {
				depth--
			}
		case c == '=' && depth == 0:
			if i+1 < len(b) && (b[i+1] == '=' || b[i+1] == '>' || b[i+1] == '~') {
				return nil, "", false // ==, =>, =~
			}
			if i > 0 && strings.IndexByte("=!<>", b[i-1]) >= 0 {
				return nil, "", false // ==, !=, <=, >=
			}
			lhs := strings.TrimRight(s[:i], "+-*/%|&^:.")
			for _, kw := range []string{"const ", "let ", "var ", "my ", "our ", "local ", "export "} {
				lhs = strings.TrimPrefix(strings.TrimSpace(lhs), kw)
			}
			lhs = strings.Trim(strings.TrimSpace(lhs), "()")
			for _, t := range strings.Split(lhs, ",") {
				t = strings.TrimSpace(t)
				if j := strings.IndexByte(t, ':'); j >= 0 {
					t = strings.TrimSpace(t[:j]) // X: Path = ...
				}
				t = strings.TrimLeft(t, "$@*")
				if t == "" || !progTargetRE.MatchString(t) {
					return nil, "", false
				}
				targets = append(targets, t)
			}
			return targets, s[i+1:], len(targets) > 0
		}
	}
	return nil, "", false
}

// progTargetRE is an assignment target (a name, an attribute).
var progTargetRE = regexp.MustCompile(`^[A-Za-z_][\w.]*$`)

// progPathExpr reports an expression that only builds a path (no call
// but path building): a variable assigned from it holds the path.
func progPathExpr(e string) bool {
	for _, c := range progCalls(e) {
		if !progPathCalls[c] {
			return false
		}
	}
	return true
}

// progReadOnly reports a statement that calls nothing but reading,
// parsing, string, container and output functions (and the text's own
// functions, whose parameters are checked where they are used), each
// open( in a read-only mode.
func progReadOnly(s string, locals map[string][]string) bool {
	for _, c := range progCalls(s) {
		if _, ok := locals[c]; !progReadCalls[c] && !progPathCalls[c] && !progHarmlessRE.MatchString(c) && !ok {
			return false
		}
	}
	return progOpenReadOnly(s)
}

// progCalls returns the names called in a statement (outside string
// literals; keywords dropped).
func progCalls(s string) []string {
	var out []string
	for _, m := range progCallRE.FindAllStringSubmatch(blankStrings(s), 64) {
		if !progKeywords[m[1]] {
			out = append(out, m[1])
		}
	}
	return out
}

// progOpenReadOnly reports whether every open( call of a statement opens
// for reading: open(p), open(p, 'r'/'rb'), open(my $fh, '<', $p) and
// Path.open() / Path.open('r'), with keyword arguments other than mode
// (mode='r' included). A mode the guard cannot read (a variable, flags)
// is not read-only.
func progOpenReadOnly(s string) bool {
	b := blankStrings(s)
	for _, loc := range progOpenRE.FindAllStringIndex(b, 16) {
		method := false
		if loc[0] > 0 && b[loc[0]-1] == '.' {
			// os.open(p, flags), io.open(p, mode): a function; any other
			// receiver (a pathlib.Path) takes the mode first.
			recv := b[:loc[0]-1]
			k := len(recv)
			for k > 0 && (isNameByte(recv[k-1], false) || recv[k-1] >= '0' && recv[k-1] <= '9') {
				k--
			}
			switch recv[k:] {
			case "os", "io", "codecs", "gzip", "bz2", "lzma", "builtins", "tarfile", "zipfile":
			default:
				method = true
			}
		}
		var pos []string
		mode := ""
		for _, a := range splitCallArgs(s[loc[1]:], ')') {
			a = strings.TrimSpace(a)
			if a == "" {
				continue
			}
			if m := kwargRE.FindString(a); m != "" {
				k, v, _ := strings.Cut(a, "=")
				if strings.TrimSpace(k) == "mode" {
					mode = strings.TrimSpace(v)
					if mode == "" {
						return false
					}
				}
				continue
			}
			pos = append(pos, a)
		}
		idx := 1
		if method {
			idx = 0
		}
		if mode == "" && len(pos) > idx {
			mode = pos[idx]
		}
		if mode != "" && !progReadModeRE.MatchString(mode) {
			return false
		}
	}
	return true
}

// blankStrings replaces the contents of the string literals of s with
// spaces (positions kept).
func blankStrings(s string) string {
	b := []byte(s)
	var quote byte
	for i := 0; i < len(b); i++ {
		c := b[i]
		switch {
		case quote != 0:
			if c == '\\' && i+1 < len(b) {
				b[i], b[i+1] = ' ', ' '
				i++
				continue
			}
			if c == quote {
				quote = 0
				continue
			}
			if c != '\n' {
				b[i] = ' '
			}
		case c == '"' || c == '\'' || c == '`':
			quote = c
		}
	}
	return string(b)
}
