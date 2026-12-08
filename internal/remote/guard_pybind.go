package remote

import (
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Python literal bindings (v0.11.2). A followed Python script (or python
// -c text) whose remote commands come from fixed string literals — a
// constant, a literal list/tuple/dict it loops over, a helper's
// parameter every call site passes a literal — has those names resolved
// to the complete set of values they can hold, so callArgv checks the
// command it runs instead of an unknown ("$GUARD_ARG").
//
// Fail closed: any form not recognised below, any doubt, any cap or
// budget hit leaves the expression unresolved, exactly as in v0.11.1.
// Resolution never drops a possible value: a name's value set is the
// union over all of its binding sites, and a single site the resolver
// does not understand makes the name unresolved.
//
// Scopes follow indentation (module, def bodies, class bodies; a class
// body's names are not resolved and methods do not see them). Lambda
// parameters and comprehension targets count as binding sites of the
// enclosing scope. global/nonlocal/del of a name, an augmented
// assignment, a walrus, with/except/import ... as, unpacking from
// anything but a literal, and a list/dict that is changed, aliased or
// handed to an unknown function anywhere in the file make it
// unresolved. Strings: r/u/b prefixes, adjacent literals, f-strings
// whose fields resolve (no conversion, no format spec), + of strings
// or lists, [*L, ...], A if c else B, "sep".join(L), "...".format(...)
// and "..." % (...) with {} / %s only. Escapes other than \\ \' \" \n
// \t, triple-quoted strings and t-strings are unresolved.

const (
	maxPyVals     = 32      // values per name
	maxPyVariants = 64      // argv variants per call
	maxPyItems    = 256     // items of one list, tuple, set or dict
	maxPyNest     = 48      // recursion of one evaluation
	maxPyFNest    = 8       // nesting of f-strings
	maxPyWork     = 1 << 20 // tokens the resolver may look at per file
	maxPyBytes    = 1 << 16 // bytes of the strings one value may hold
	maxPyDepth    = 64      // bracket nesting (Python's parser stops at 200)
)

// pyGetattrRE: methods may be called by a name built at run time.
var pyGetattrRE = regexp.MustCompile(`\b(?:getattr|methodcaller|attrgetter|__getattribute__|__getattr__)\b`)

// pyStdlib are the modules a program run with python -I (pySafePath) may import
// without turning resolution off: none of them can reach the program's
// own names or builtins once guard_pyesc.go's checks pass (pyModOnly
// limits the ones whose API could). Any other module may (an installed
// package, a local file). Not multiprocessing (its connections and
// queues unpickle) nor optparse (Values.read_file execs a file). orjson
// and ujson are the JSON modules scripts try first (try: import orjson
// as json / except ImportError: import json).
var pyStdlib = map[string]bool{
	"subprocess": true, "os": true, "sys": true, "json": true, "shlex": true, "time": true, "datetime": true,
	"re": true, "pathlib": true, "concurrent": true, "threading": true, "socket": true, "argparse": true,
	"collections": true, "itertools": true, "functools": true, "typing": true, "csv": true, "math": true,
	"random": true, "string": true, "textwrap": true, "platform": true, "getpass": true, "glob": true,
	"shutil": true, "tempfile": true, "logging": true, "io": true, "signal": true, "select": true,
	"queue": true, "asyncio": true, "tomllib": true, "hashlib": true, "base64": true, "dataclasses": true,
	"enum": true, "statistics": true, "traceback": true, "uuid": true, "urllib": true, "http": true,
	"paramiko": true, "fabric": true, "netmiko": true, "asyncssh": true, "pexpect": true, "requests": true,
	"__future__": true, "contextlib": true, "pprint": true, "ipaddress": true, "copy": true, "operator": true,
	"fnmatch": true, "gzip": true, "configparser": true, "smtplib": true, "email": true, "zoneinfo": true,
	"heapq": true, "warnings": true, "errno": true, "stat": true, "bisect": true, "struct": true,
	"binascii": true, "zlib": true, "bz2": true, "lzma": true, "tarfile": true, "zipfile": true,
	"decimal": true, "fractions": true, "numbers": true, "abc": true, "html": true, "xml": true,
	"secrets": true, "hmac": true, "getopt": true, "locale": true, "calendar": true,
	"difflib": true, "unicodedata": true, "sqlite3": true, "ssl": true, "selectors": true, "sched": true,
	"atexit": true, "codecs": true, "mimetypes": true, "filecmp": true, "resource": true, "pwd": true,
	"grp": true, "termios": true, "tty": true, "pty": true, "fcntl": true,
	"socketserver": true, "graphlib": true, "array": true, "weakref": true, "types": true, "ast": true,
	"yaml": true, "orjson": true, "ujson": true,
}

// ---------------------------------------------------------------------
// Tokens

type ptKind uint8

const (
	ptName ptKind = iota + 1
	ptNum
	ptStr
	ptOp
)

type ptok struct {
	k   ptKind
	s   string // source text (a string literal: with prefix and quotes)
	off int    // byte offset in the source
	str *pyStr // ptStr
}

func (t ptok) op(s string) bool   { return t.k == ptOp && t.s == s }
func (t ptok) name(s string) bool { return t.k == ptName && t.s == s }

// isVar reports a name that is not a keyword.
func (t ptok) isVar() bool { return t.k == ptName && !pyKeywords[t.s] }

func tokAt(toks []ptok, i int) ptok {
	if i < 0 || i >= len(toks) {
		return ptok{}
	}
	return toks[i]
}

// pyStr is a decoded string literal.
type pyStr struct {
	fstr  bool
	bytes bool      // a b"..." literal
	ok    bool      // decodable under the accepted rules (an f-string: its literal parts)
	val   string    // the value (not an f-string)
	parts []pyFPart // an f-string
	codes [][]ptok  // the code of its replacement fields (and nested format-spec fields)
}

type pyFPart struct {
	lit   string
	field []ptok // nil: a literal part
	bad   bool   // a conversion, format spec or "=": not resolvable
}

func (s *pyStr) hasFields() bool {
	for _, p := range s.parts {
		if p.field != nil {
			return true
		}
	}
	return false
}

var pyKeywords = map[string]bool{
	"False": true, "None": true, "True": true, "and": true, "as": true, "assert": true, "async": true,
	"await": true, "break": true, "class": true, "continue": true, "def": true, "del": true, "elif": true,
	"else": true, "except": true, "finally": true, "for": true, "from": true, "global": true, "if": true,
	"import": true, "in": true, "is": true, "lambda": true, "nonlocal": true, "not": true, "or": true,
	"pass": true, "raise": true, "return": true, "try": true, "while": true, "with": true, "yield": true,
}

var pyEscapes = map[byte]byte{'\\': '\\', '\'': '\'', '"': '"', 'n': '\n', 't': '\t'}

var pyOps3 = []string{"**=", "//=", ">>=", "<<=", "..."}
var pyOps2 = []string{"**", "//", ">>", "<<", "<=", ">=", "==", "!=", "->", "+=", "-=", "*=", "/=", "%=", "&=", "|=", "^=", "@=", ":="}

const pyOps1 = "+-*/%@&|^~<>()[]{},:;.="

var pyAugOps = map[string]bool{"+=": true, "-=": true, "*=": true, "/=": true, "//=": true, "%=": true, "**=": true,
	">>=": true, "<<=": true, "&=": true, "^=": true, "|=": true, "@=": true}

func isIdentStart(c byte) bool { return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
func isIdentChar(c byte) bool  { return isIdentStart(c) || c >= '0' && c <= '9' }

func isStrPrefix(w string) bool {
	switch strings.ToLower(w) {
	case "r", "u", "b", "f", "t", "br", "rb", "fr", "rf", "tr", "rt":
		return true
	}
	return false
}

// pyLine is a logical line: its indentation and tokens.
type pyLine struct {
	indent int
	toks   []ptok
}

type pyLexer struct {
	src   string
	i     int
	fnest int
	bad   bool
}

// lines tokenizes a whole program into logical lines; ok is false when
// the lexer is not sure it reads the text as Python does (tabs in the
// indentation, a non-ASCII name, an unterminated literal, unbalanced
// brackets ...).
func (lx *pyLexer) lines() ([]pyLine, bool) {
	var out []pyLine
	var cur pyLine
	brackets := 0
	lineStart := true
	s := lx.src
	for lx.i < len(s) && !lx.bad {
		if lineStart {
			j := lx.i
			for j < len(s) && (s[j] == ' ' || s[j] == '\t' || s[j] == '\f') {
				j++
			}
			if j >= len(s) {
				lx.i = j
				break
			}
			if s[j] == '\n' || s[j] == '\r' || s[j] == '#' {
				k := strings.IndexByte(s[j:], '\n')
				if k < 0 {
					lx.i = len(s)
				} else {
					lx.i = j + k + 1
				}
				continue
			}
			if strings.ContainsAny(s[lx.i:j], "\t\f") {
				return nil, false
			}
			cur = pyLine{indent: j - lx.i}
			lx.i = j
			lineStart = false
		}
		c := s[lx.i]
		switch {
		case c == ' ' || c == '\t' || c == '\f':
			lx.i++
		case c == '\r':
			if !strings.HasPrefix(s[lx.i:], "\r\n") {
				return nil, false
			}
			lx.i++
		case c == '\n':
			lx.i++
			if brackets == 0 {
				if len(cur.toks) > 0 {
					out = append(out, cur)
				}
				cur = pyLine{}
				lineStart = true
			}
		case c == '\\':
			switch {
			case strings.HasPrefix(s[lx.i:], "\\\n"):
				lx.i += 2
			case strings.HasPrefix(s[lx.i:], "\\\r\n"):
				lx.i += 3
			default:
				return nil, false
			}
		case c == '#':
			k := strings.IndexByte(s[lx.i:], '\n')
			if k < 0 {
				lx.i = len(s)
			} else {
				lx.i += k
			}
		default:
			t, ok := lx.token()
			if !ok {
				return nil, false
			}
			if t.k == ptOp {
				switch t.s {
				case "(", "[", "{":
					if brackets++; brackets > maxPyDepth {
						return nil, false
					}
				case ")", "]", "}":
					brackets--
					if brackets < 0 {
						return nil, false
					}
				}
			}
			cur.toks = append(cur.toks, t)
		}
	}
	if lx.bad || brackets != 0 {
		return nil, false
	}
	if len(cur.toks) > 0 {
		out = append(out, cur)
	}
	return out, true
}

// token reads the name, number, string or operator at lx.i.
func (lx *pyLexer) token() (ptok, bool) {
	s, i := lx.src, lx.i
	c := s[i]
	switch {
	case isIdentStart(c):
		j := i + 1
		for j < len(s) && isIdentChar(s[j]) {
			j++
		}
		if j < len(s) && s[j] >= 0x80 {
			return ptok{}, false // a non-ASCII name
		}
		w := s[i:j]
		if j < len(s) && (s[j] == '"' || s[j] == '\'') && isStrPrefix(w) {
			lx.i = j
			return lx.str(i, strings.ToLower(w))
		}
		lx.i = j
		return ptok{k: ptName, s: w, off: i}, true
	case c == '"' || c == '\'':
		return lx.str(i, "")
	case c >= '0' && c <= '9' || c == '.' && i+1 < len(s) && s[i+1] >= '0' && s[i+1] <= '9':
		j := pyNumber(s, i)
		lx.i = j
		return ptok{k: ptNum, s: s[i:j], off: i}, true
	}
	for _, op := range pyOps3 {
		if strings.HasPrefix(s[i:], op) {
			lx.i += 3
			return ptok{k: ptOp, s: op, off: i}, true
		}
	}
	for _, op := range pyOps2 {
		if strings.HasPrefix(s[i:], op) {
			lx.i += 2
			return ptok{k: ptOp, s: op, off: i}, true
		}
	}
	if strings.IndexByte(pyOps1, c) >= 0 {
		lx.i++
		return ptok{k: ptOp, s: s[i : i+1], off: i}, true
	}
	return ptok{}, false
}

// pyNumber returns the end of the number literal at s[i] (a keyword
// right after it, as in 1if x else 2, is not part of it).
func pyNumber(s string, i int) int {
	digits := func(j int, set string) int {
		for j < len(s) && (s[j] == '_' || strings.IndexByte(set, s[j]) >= 0) {
			j++
		}
		return j
	}
	const dec = "0123456789"
	if i+1 < len(s) && s[i] == '0' && strings.IndexByte("xXoObB", s[i+1]) >= 0 {
		return digits(i+2, dec+"abcdefABCDEF")
	}
	j := digits(i, dec)
	if j < len(s) && s[j] == '.' {
		j = digits(j+1, dec)
	}
	if j < len(s) && (s[j] == 'e' || s[j] == 'E') {
		k := j + 1
		if k < len(s) && (s[k] == '+' || s[k] == '-') {
			k++
		}
		if k < len(s) && s[k] >= '0' && s[k] <= '9' {
			j = digits(k, dec)
		}
	}
	if j < len(s) && (s[j] == 'j' || s[j] == 'J' || s[j] == 'l' || s[j] == 'L') {
		j++
	}
	return j
}

// str reads a string literal whose quote is at lx.i (start: its prefix).
func (lx *pyLexer) str(start int, prefix string) (ptok, bool) {
	s := lx.src
	q := s[lx.i]
	closeQ := s[lx.i : lx.i+1]
	triple := strings.HasPrefix(s[lx.i:], strings.Repeat(closeQ, 3))
	if triple {
		closeQ = strings.Repeat(closeQ, 3)
	}
	raw := strings.Contains(prefix, "r")
	ps := &pyStr{fstr: strings.ContainsAny(prefix, "ft"), ok: !triple && !strings.Contains(prefix, "t"), bytes: strings.Contains(prefix, "b")}
	lx.i += len(closeQ)
	if ps.fstr {
		if lx.fnest >= maxPyFNest {
			return ptok{}, false
		}
		lx.fnest++
		ok := lx.fstring(ps, q, closeQ, raw)
		lx.fnest--
		if !ok {
			return ptok{}, false
		}
		return ptok{k: ptStr, s: s[start:lx.i], off: start, str: ps}, true
	}
	var b strings.Builder
	for {
		if lx.i >= len(s) {
			return ptok{}, false
		}
		if strings.HasPrefix(s[lx.i:], closeQ) {
			lx.i += len(closeQ)
			break
		}
		c := s[lx.i]
		if c == '\n' && !triple {
			return ptok{}, false
		}
		if c == '\\' {
			if lx.i+1 >= len(s) {
				return ptok{}, false
			}
			n := s[lx.i+1]
			if raw {
				// The backslash stays, and the next character does not
				// end the literal.
				b.WriteByte('\\')
				b.WriteByte(n)
				if n == '\n' {
					ps.ok = false
				}
				lx.i += 2
				continue
			}
			if d, ok := pyEscapes[n]; ok {
				b.WriteByte(d)
				lx.i += 2
				continue
			}
			ps.ok = false // \x, \u, \N, octal, \a, a continuation ...
			lx.i += 2
			continue
		}
		b.WriteByte(c)
		lx.i++
	}
	ps.val = b.String()
	return ptok{k: ptStr, s: s[start:lx.i], off: start, str: ps}, true
}

// fstring reads the rest of an f-string (PEP 701: replacement fields are
// code, and may hold string literals with any quotes).
func (lx *pyLexer) fstring(ps *pyStr, q byte, closeQ string, raw bool) bool {
	s := lx.src
	triple := len(closeQ) == 3
	var lit strings.Builder
	flush := func() {
		if lit.Len() > 0 {
			ps.parts = append(ps.parts, pyFPart{lit: lit.String()})
			lit.Reset()
		}
	}
	for {
		if lx.i >= len(s) {
			return false
		}
		if strings.HasPrefix(s[lx.i:], closeQ) {
			lx.i += len(closeQ)
			flush()
			return true
		}
		c := s[lx.i]
		switch {
		case c == '\n' && !triple:
			return false
		case c == '\\':
			if lx.i+1 >= len(s) {
				return false
			}
			n := s[lx.i+1]
			if raw {
				lit.WriteByte('\\')
				if n == q || n == '\\' {
					lit.WriteByte(n)
					lx.i += 2
				} else {
					lx.i++
				}
				continue
			}
			if d, ok := pyEscapes[n]; ok {
				lit.WriteByte(d)
				lx.i += 2
				continue
			}
			ps.ok = false
			switch {
			case n == '{' || n == '}':
				lit.WriteByte('\\')
				lx.i++
			case n == 'N' && lx.i+2 < len(s) && s[lx.i+2] == '{':
				k := strings.IndexByte(s[lx.i:], '}')
				if k < 0 {
					return false
				}
				lx.i += k + 1
			default:
				lx.i += 2
			}
		case c == '{':
			if strings.HasPrefix(s[lx.i:], "{{") {
				lit.WriteByte('{')
				lx.i += 2
				continue
			}
			flush()
			lx.i++
			part, ok := lx.field(ps, q)
			if !ok {
				return false
			}
			ps.parts = append(ps.parts, part)
		case c == '}':
			if strings.HasPrefix(s[lx.i:], "}}") {
				lit.WriteByte('}')
				lx.i += 2
				continue
			}
			return false
		default:
			lit.WriteByte(c)
			lx.i++
		}
	}
}

// field reads a replacement field after its "{" up to its "}".
func (lx *pyLexer) field(ps *pyStr, q byte) (pyFPart, bool) {
	s := lx.src
	toks, ok := lx.code(true)
	if !ok || len(toks) == 0 {
		return pyFPart{}, false
	}
	part := pyFPart{field: toks}
	ps.codes = append(ps.codes, toks)
	lx.skipSpace()
	if lx.i < len(s) && s[lx.i] == '=' {
		part.bad = true
		lx.i++
		lx.skipSpace()
	}
	if lx.i < len(s) && s[lx.i] == '!' {
		part.bad = true
		lx.i++
		for lx.i < len(s) && isIdentChar(s[lx.i]) {
			lx.i++
		}
	}
	if lx.i < len(s) && s[lx.i] == ':' {
		part.bad = true
		lx.i++
		for {
			if lx.i >= len(s) || s[lx.i] == q {
				return pyFPart{}, false
			}
			c := s[lx.i]
			if c == '}' {
				break
			}
			switch c {
			case '{':
				lx.i++
				if _, ok := lx.field(ps, q); !ok {
					return pyFPart{}, false
				}
			case '\\':
				lx.i += 2
			default:
				lx.i++
			}
		}
	}
	if lx.i >= len(s) || s[lx.i] != '}' {
		return pyFPart{}, false
	}
	lx.i++
	return part, true
}

func (lx *pyLexer) skipSpace() {
	for lx.i < len(lx.src) && strings.IndexByte(" \t\f\r\n", lx.src[lx.i]) >= 0 {
		lx.i++
	}
}

// code reads tokens as code: in a replacement field (field) up to its
// end at bracket depth 0 ("}", "!", ":" or "="), else to the end of the
// text. Newlines and comments are whitespace.
func (lx *pyLexer) code(field bool) ([]ptok, bool) {
	var toks []ptok
	depth := 0
	s := lx.src
	for lx.i < len(s) {
		c := s[lx.i]
		switch {
		case strings.IndexByte(" \t\f\r\n", c) >= 0:
			lx.i++
			continue
		case c == '\\' && strings.HasPrefix(s[lx.i:], "\\\n"):
			lx.i += 2
			continue
		case c == '#':
			k := strings.IndexByte(s[lx.i:], '\n')
			if k < 0 {
				if field {
					return nil, false
				}
				lx.i = len(s)
				continue
			}
			lx.i += k
			continue
		}
		if field && depth == 0 && (c == '}' || c == ':' || c == '!' && !strings.HasPrefix(s[lx.i:], "!=") || c == '=' && !strings.HasPrefix(s[lx.i:], "==")) {
			return toks, true
		}
		t, ok := lx.token()
		if !ok {
			return nil, false
		}
		if t.k == ptOp {
			switch t.s {
			case "(", "[", "{":
				if depth++; depth > maxPyDepth {
					return nil, false
				}
			case ")", "]", "}":
				depth--
				if depth < 0 {
					return nil, false
				}
			}
		}
		toks = append(toks, t)
	}
	if field || depth != 0 {
		return nil, false
	}
	return toks, true
}

// pyTokens tokenizes an expression (an argument of a call).
func pyTokens(s string) ([]ptok, bool) {
	lx := &pyLexer{src: s}
	return lx.code(false)
}

func tokensEqual(a, b []ptok) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].k != b[i].k || a[i].s != b[i].s {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------
// Token helpers

// matchClose returns the index of the bracket closing toks[i]
// (len(toks) when it is not closed).
func matchClose(toks []ptok, i int) int {
	d := 0
	for j := i; j < len(toks); j++ {
		if toks[j].k != ptOp {
			continue
		}
		switch toks[j].s {
		case "(", "[", "{":
			d++
		case ")", "]", "}":
			d--
			if d == 0 {
				return j
			}
		}
	}
	return len(toks)
}

// topIdx returns the indices of the tokens at bracket depth 0, outside
// a lambda's parameter list, for which pred holds.
func topIdx(toks []ptok, pred func(ptok) bool) []int {
	var out []int
	d, lam := 0, 0
	for j, t := range toks {
		if t.k == ptOp {
			switch t.s {
			case "(", "[", "{":
				d++
				continue
			case ")", "]", "}":
				d--
				continue
			}
		}
		if d != 0 {
			continue
		}
		if t.name("lambda") {
			lam++
			continue
		}
		if lam > 0 {
			if t.op(":") {
				lam--
			}
			continue
		}
		if pred(t) {
			out = append(out, j)
		}
	}
	return out
}

func hasTop(toks []ptok, pred func(ptok) bool) bool { return len(topIdx(toks, pred)) > 0 }

// splitTop splits toks at the top-level operator sep; a trailing empty
// part is dropped.
func splitTop(toks []ptok, sep string) [][]ptok {
	if len(toks) == 0 {
		return nil
	}
	var out [][]ptok
	start := 0
	for _, j := range topIdx(toks, func(t ptok) bool { return t.op(sep) }) {
		out = append(out, toks[start:j])
		start = j + 1
	}
	if start < len(toks) {
		out = append(out, toks[start:])
	}
	return out
}

// lambdaColon returns the index of the ":" ending the parameters of the
// lambda at toks[i].
func lambdaColon(toks []ptok, i int) int {
	d, nested := 0, 0
	for j := i + 1; j < len(toks); j++ {
		t := toks[j]
		if t.k == ptOp {
			switch t.s {
			case "(", "[", "{":
				d++
			case ")", "]", "}":
				d--
				if d < 0 {
					return j
				}
			case ":":
				if d == 0 {
					if nested == 0 {
						return j
					}
					nested--
				}
			}
			continue
		}
		if d == 0 && t.name("lambda") {
			nested++
		}
	}
	return len(toks)
}

// ---------------------------------------------------------------------
// Scopes and binding sites

type pyScopeKind uint8

const (
	scModule pyScopeKind = iota
	scFunc
	scClass
)

type pyScope struct {
	kind    pyScopeKind
	parent  *pyScope
	binds   map[string][]*pyBind
	classOK bool   // a class without base classes
	name    string // a class's name
	// The statements of its body: compound ones, simple ones, and the
	// first simple one (enterSelf).
	ncomp, nsimple int
	first          []ptok
	fn             *pyFunc // a function's body: the function
}

func newPyScope(kind pyScopeKind, parent *pyScope) *pyScope {
	return &pyScope{kind: kind, parent: parent, binds: map[string][]*pyBind{}}
}

type pyBindKind uint8

const (
	bdBad pyBindKind = iota
	bdAssign
	bdFor
	bdParam
)

type pyStep struct{ idx, arity int }

type pyBind struct {
	kind  pyBindKind
	toks  []ptok   // the value (assign) or the iterable (for)
	path  []pyStep // for: the target's position in each element
	sc    *pyScope // where toks are evaluated
	fn    *pyFunc  // param
	param int
}

type pyParam struct {
	name    string
	def     []ptok
	hasDef  bool
	kwOnly  bool
	posOnly bool
	star    int // 1: *args, 2: **kwargs
}

type pyFunc struct {
	name      string
	body      *pyScope
	outer     *pyScope
	params    []pyParam
	method    bool
	decorated bool
	classOK   bool
	cls       string // a method's class
}

type pyCallSite struct {
	sc     *pyScope
	args   [][]ptok
	bound  bool   // X.f(...)
	recv   string // X, when it is a plain name
	submit bool   // X.submit(f, ...) (recv: X)
}

type pyParen struct {
	sc   *pyScope
	args [][]ptok
}

type pyKey struct {
	sc   *pyScope
	fn   *pyFunc
	name string
	idx  int
	tmpl bool
}

type pyMemo struct {
	vals     []pyVal
	ok, busy bool
}

// pyEnv is the resolver of one Python program text.
type pyEnv struct {
	base     int // offset of the program in the text the guard scans
	spend    func(int) bool
	module   *pyScope
	bad      map[string]bool     // unresolved everywhere (global, nonlocal, del, a store into it)
	unsafe   map[string]bool     // read where a list or dict could be changed or aliased
	via      map[string][]string // functions a list or dict is passed to (safe unless the file defines one)
	plainImp map[string]int      // import M statements per name M
	nbind    map[string]int      // binding sites per name, in any scope
	defs     map[string][]*pyFunc
	calls    map[string][]pyCallSite
	badRef   map[string][]*pyScope // a bare name referenced other than by a call: where
	attrRef  map[string]bool       // x.NAME read other than by a call (a method may be taken)
	classes  map[string]bool
	// Where instances of a class could go (a method may be called by code
	// the resolver does not see once an instance is passed anywhere,
	// print(s, file=obj) calls obj.write(s)): loose, a name used other
	// than as the receiver of X.attr; escRes, a function or class whose
	// call result is used other than as a receiver or as the whole value
	// of NAME = C(...); inst, those NAMEs per class; instAt, the "(" of
	// such a value -> NAME (while it is scanned); clsDeco, decorated
	// classes.
	//
	// looseVia, where a name is handed to print, str, repr, format, len
	// or a logging call ("callee" or ".method@recv", isLoose); withAs,
	// classes bound by with C(...) as X; forOver, the targets of
	// for X in NAME (forOverBad: a target that is not one name); inst
	// entries "[]NAME" for NAME = [C(...) ...].
	loose      map[string]bool
	looseVia   map[string][]string
	escRes     map[string]bool
	inst       map[string][]string
	instAt     map[int]string
	clsDeco    map[string]bool
	withAs     map[string]bool
	forOver    map[string][]string
	forOverBad map[string]bool
	// loggers counts NAME = logging.getLogger(...) per NAME; execBind,
	// NAME = <executor>(...) or with <executor>(...) as NAME per NAME, and
	// execForms the constructor names used (executor).
	loggers   map[string]int
	execBind  map[string]int
	execForms map[string]bool
	parens    map[int]*pyParen // "(" offset -> its arguments and scope
	getattr   bool
	// imports are the file's import statements; blind: no name resolves
	// (an escape hatch, or modules the guard cannot check: pyResolver),
	// literals and their parts still do.
	imports []pyImport
	blind   bool
	stdOnly bool // pyResolver checked its imports (pyModulesOK; else it is blind)
	memo    map[pyKey]pyMemo
	work    int
	dead    bool
	nest    int
}

// newPyEnv analyses program text; nil when the resolver cannot read it
// as Python reads it or the work budget runs out. A text that uses an
// escape hatch (guard_pyesc.go) gets a blind resolver: every name stays
// unknown, string literals and their parts are still read.
func newPyEnv(src string, base int, spend func(int) bool) *pyEnv {
	lines, imps, ok := pyLex(src)
	if !ok {
		return nil
	}
	p := &pyEnv{
		imports: imps, blind: pyEscapeHatch(lines, imps),
		base: base, spend: spend, module: newPyScope(scModule, nil),
		bad: map[string]bool{}, unsafe: map[string]bool{}, via: map[string][]string{}, nbind: map[string]int{},
		defs: map[string][]*pyFunc{}, calls: map[string][]pyCallSite{}, badRef: map[string][]*pyScope{},
		attrRef: map[string]bool{}, classes: map[string]bool{}, parens: map[int]*pyParen{}, memo: map[pyKey]pyMemo{},
		loose: map[string]bool{}, looseVia: map[string][]string{}, escRes: map[string]bool{}, inst: map[string][]string{},
		instAt: map[int]string{}, clsDeco: map[string]bool{}, plainImp: map[string]int{}, withAs: map[string]bool{},
		forOver: map[string][]string{}, forOverBad: map[string]bool{}, loggers: map[string]int{},
		execBind: map[string]int{}, execForms: map[string]bool{},
		getattr: pyGetattrRE.MatchString(src),
	}
	if !p.charge(len(src) / 4) {
		return nil
	}
	if !p.build(lines) {
		return nil
	}
	return p
}

func (p *pyEnv) charge(n int) bool {
	if p.dead {
		return false
	}
	p.work += n + 1
	if p.work > maxPyWork || (p.spend != nil && !p.spend(n+1)) {
		p.dead = true
	}
	return !p.dead
}

func (p *pyEnv) build(lines []pyLine) bool {
	type block struct {
		indent int
		sc     *pyScope
	}
	stack := []block{{-1, p.module}}
	deco := false
	for _, ln := range lines {
		for len(stack) > 1 && ln.indent <= stack[len(stack)-1].indent {
			stack = stack[:len(stack)-1]
		}
		sc := stack[len(stack)-1].sc
		if ln.toks[0].op("@") {
			p.scanExpr(ln.toks[1:], sc)
			deco = true
			continue
		}
		if ns := p.stmt(ln.toks, sc, &deco); ns != nil {
			stack = append(stack, block{ln.indent, ns})
		}
		if p.dead {
			return false
		}
	}
	return !p.dead
}

func (p *pyEnv) bindBad(sc *pyScope, name string) {
	sc.binds[name] = append(sc.binds[name], &pyBind{kind: bdBad})
	p.nbind[name]++
}

func (p *pyEnv) bind(sc *pyScope, name string, b *pyBind) {
	sc.binds[name] = append(sc.binds[name], b)
	p.nbind[name]++
}

// stmt processes one logical line; it returns the scope of a def or
// class whose body follows on the next lines.
func (p *pyEnv) stmt(toks []ptok, sc *pyScope, deco *bool) *pyScope {
	if len(toks) == 0 || !p.charge(len(toks)) {
		return nil
	}
	if toks[0].name("async") && len(toks) > 1 {
		return p.stmt(toks[1:], sc, deco)
	}
	decorated := *deco
	*deco = false
	if t0 := toks[0]; t0.k == ptName {
		switch t0.s {
		case "def":
			sc.ncomp++
			return p.defStmt(toks, sc, decorated)
		case "class":
			sc.ncomp++
			return p.classStmt(toks, sc, decorated)
		case "if", "elif", "while", "for", "with", "except", "else", "try", "finally", "match", "case":
			if t1 := tokAt(toks, 1); (t0.s == "match" || t0.s == "case") && (t1.k == ptOp && t1.s != "(" && t1.s != "[" && t1.s != "{" && t1.s != "-" && t1.s != "*" || t1.k == 0) {
				break // the soft keyword used as a name: match: int = 1, case = x
			}
			if cs := topIdx(toks, func(t ptok) bool { return t.op(":") }); len(cs) > 0 {
				c := cs[0]
				sc.ncomp++
				p.header(toks[:c], sc)
				p.body(toks[c+1:], sc)
				return nil
			}
		}
	}
	p.body(toks, sc)
	return nil
}

// body processes simple statements separated by ";".
func (p *pyEnv) body(toks []ptok, sc *pyScope) {
	for _, s := range splitTop(toks, ";") {
		if len(s) > 0 {
			p.simple(s, sc)
		}
	}
}

// header processes the header of a compound statement (up to its ":").
func (p *pyEnv) header(toks []ptok, sc *pyScope) {
	switch toks[0].s {
	case "for":
		in := topIdx(toks, func(t ptok) bool { return t.name("in") })
		if len(in) == 0 {
			p.badTarget(toks[1:], sc)
			return
		}
		p.bindFor(sc, toks[1:in[0]], toks[in[0]+1:])
		p.scanExpr(toks[in[0]:], sc)
	case "case":
		for i, t := range toks[1:] {
			if t.isVar() && !tokAt(toks, i).op(".") {
				p.bindBad(sc, t.s)
			}
		}
		p.scanExpr(toks[1:], sc)
	default: // if, elif, while, with, except, match, else, try, finally
		p.scanExpr(toks[1:], sc)
	}
}

// defStmt processes def NAME(PARAMS) [-> ANN]: [BODY].
func (p *pyEnv) defStmt(toks []ptok, sc *pyScope, decorated bool) *pyScope {
	if len(toks) < 2 || !toks[1].isVar() {
		return nil
	}
	name := toks[1].s
	p.bindBad(sc, name)
	fs := newPyScope(scFunc, sc)
	fn := &pyFunc{name: name, body: fs, outer: sc, decorated: decorated, method: sc.kind == scClass, classOK: sc.classOK, cls: sc.name}
	fs.fn = fn
	p.defs[name] = append(p.defs[name], fn)
	i := 2
	if tokAt(toks, i).op("[") { // type parameters
		c := matchClose(toks, i)
		for _, t := range toks[i:min(c, len(toks))] {
			if t.isVar() {
				p.bindBad(fs, t.s)
			}
		}
		i = c + 1
	}
	if !tokAt(toks, i).op("(") {
		return nil
	}
	c := matchClose(toks, i)
	if c >= len(toks) {
		return nil
	}
	p.params(fn, toks[i+1:c], sc, false)
	rest := toks[c+1:]
	colon := topIdx(rest, func(t ptok) bool { return t.op(":") })
	if len(colon) == 0 {
		return nil
	}
	p.scanExpr(rest[:colon[0]], sc) // -> annotation
	if body := rest[colon[0]+1:]; len(body) > 0 {
		p.body(body, fs)
		return nil
	}
	return fs
}

// params records the parameters of a def (or, lambda, of a lambda: they
// are binding sites the resolver does not resolve, in sc).
func (p *pyEnv) params(fn *pyFunc, toks []ptok, sc *pyScope, lambda bool) {
	kwOnly := false
	for _, seg := range splitTop(toks, ",") {
		if len(seg) == 0 {
			continue
		}
		if seg[0].op("/") && len(seg) == 1 {
			if fn != nil {
				for k := range fn.params {
					fn.params[k].posOnly = true
				}
			}
			continue
		}
		star := 0
		switch {
		case seg[0].op("**"):
			star, seg = 2, seg[1:]
		case seg[0].op("*"):
			star, seg = 1, seg[1:]
			kwOnly = true
		}
		if len(seg) == 0 {
			continue // a bare *
		}
		var def []ptok
		hasDef := false
		if eq := topIdx(seg, func(t ptok) bool { return t.op("=") }); len(eq) > 0 {
			def, hasDef = seg[eq[0]+1:], true
			p.scanExpr(def, sc)
			seg = seg[:eq[0]]
		}
		if col := topIdx(seg, func(t ptok) bool { return t.op(":") }); len(col) > 0 {
			p.scanExpr(seg[col[0]+1:], sc)
			seg = seg[:col[0]]
		}
		if len(seg) != 1 || !seg[0].isVar() {
			for _, t := range seg {
				if t.isVar() {
					p.bindBad(sc, t.s)
				}
			}
			continue
		}
		name := seg[0].s
		if lambda || fn == nil {
			p.bindBad(sc, name)
			continue
		}
		fn.params = append(fn.params, pyParam{name: name, def: def, hasDef: hasDef, kwOnly: kwOnly && star == 0, star: star})
		if star != 0 {
			p.bindBad(fn.body, name)
			continue
		}
		p.bind(fn.body, name, &pyBind{kind: bdParam, fn: fn, param: len(fn.params) - 1})
	}
}

// classStmt processes class NAME[(BASES)]: [BODY].
func (p *pyEnv) classStmt(toks []ptok, sc *pyScope, decorated bool) *pyScope {
	if len(toks) < 2 || !toks[1].isVar() {
		return nil
	}
	p.bindBad(sc, toks[1].s)
	p.classes[toks[1].s] = true
	if decorated {
		p.clsDeco[toks[1].s] = true
	}
	cs := newPyScope(scClass, sc)
	cs.classOK = true
	cs.name = toks[1].s
	i := 2
	if tokAt(toks, i).op("[") {
		i = matchClose(toks, i) + 1
	}
	if tokAt(toks, i).op("(") {
		c := matchClose(toks, i)
		if c >= len(toks) {
			return nil
		}
		bases := toks[i+1 : c]
		p.scanExpr(bases, sc)
		cs.classOK = len(bases) == 0 || len(bases) == 1 && bases[0].name("object")
		i = c + 1
	}
	if !tokAt(toks, i).op(":") {
		return nil
	}
	if body := toks[i+1:]; len(body) > 0 {
		p.body(body, cs)
		return nil
	}
	return cs
}

// simple processes a simple statement.
func (p *pyEnv) simple(toks []ptok, sc *pyScope) {
	if sc.nsimple++; sc.nsimple == 1 {
		sc.first = toks
	}
	if f := sc.fn; f != nil && f.method && f.name == "__enter__" && len(f.params) > 0 && len(toks) == 2 &&
		toks[0].name("return") && toks[1].name(f.params[0].name) {
		return // with C(...) as X: X is the instance (confined, enterSelf)
	}
	if t0 := toks[0]; t0.k == ptName {
		switch t0.s {
		case "pass", "break", "continue":
			return
		case "global", "nonlocal", "del":
			for i, t := range toks[1:] {
				if t.isVar() && !tokAt(toks, i).op(".") {
					p.bad[t.s] = true
				}
			}
			p.scanExpr(toks[1:], sc)
			return
		case "import", "from":
			for _, t := range toks[1:] {
				if t.isVar() {
					p.bindBad(sc, t.s)
				}
				if t.op("*") {
					p.blind = true // from M import *: names the resolver cannot list
				}
			}
			if t0.s == "import" {
				// import M, N.X: the names bound to the module itself
				// (pyAttrSafe's receivers).
				for _, seg := range splitTop(toks[1:], ",") {
					if len(seg) > 0 && seg[0].isVar() && (len(seg) == 1 || seg[1].op(".")) && !hasTop(seg, func(t ptok) bool { return t.name("as") }) {
						p.plainImp[seg[0].s]++
					}
				}
			}
			return
		}
	}
	if aug := topIdx(toks, func(t ptok) bool { return t.k == ptOp && pyAugOps[t.s] }); len(aug) > 0 {
		p.target(toks[:aug[0]], sc, nil)
		p.scanExpr(toks[aug[0]+1:], sc)
		return
	}
	if eqs := topIdx(toks, func(t ptok) bool { return t.op("=") }); len(eqs) > 0 {
		value := toks[eqs[len(eqs)-1]+1:]
		start := 0
		for _, e := range eqs {
			p.target(toks[start:e], sc, value)
			start = e + 1
		}
		if len(eqs) == 1 && eqs[0] == 1 && toks[0].isVar() {
			p.valueKind(toks[0].s, value)
		}
		p.scanExpr(value, sc)
		return
	}
	if col := topIdx(toks, func(t ptok) bool { return t.op(":") }); len(col) > 0 {
		if col[0] == 1 && toks[0].isVar() && sc.kind != scFunc {
			// X: T without a value in a module or class body (a dataclass
			// field) binds nothing.
			p.scanExpr(toks[col[0]+1:], sc)
			return
		}
		// X: T without a value: a local without a value.
		p.target(toks[:col[0]], sc, nil)
		p.scanExpr(toks[col[0]+1:], sc)
		return
	}
	p.scanExpr(toks, sc)
}

// pyDotted returns the dotted name toks spell (a.b.c), "" for anything
// else.
func pyDotted(toks []ptok) string {
	if len(toks)%2 == 0 {
		return ""
	}
	var b strings.Builder
	for j, t := range toks {
		if j%2 == 0 && !t.isVar() || j%2 == 1 && !t.op(".") {
			return ""
		}
		b.WriteString(t.s)
	}
	return b.String()
}

// pyCtorCall returns the dotted callee of toks when they are exactly
// CALLEE(...), and the index of its "(".
func pyCtorCall(toks []ptok) (string, int) {
	for k := 1; k < len(toks); k += 2 {
		if toks[k].op("(") {
			if matchClose(toks, k) != len(toks)-1 {
				return "", 0
			}
			return pyDotted(toks[:k]), k
		}
		if !toks[k].op(".") {
			return "", 0
		}
	}
	return "", 0
}

// pyExecutorCtor reports the constructor of a concurrent.futures executor
// (executor checks where the name comes from).
func pyExecutorCtor(callee string) bool {
	last := callee[strings.LastIndexByte(callee, '.')+1:]
	return last == "ThreadPoolExecutor" || last == "ProcessPoolExecutor"
}

// valueKind records what the value of NAME = value is when that matters
// beyond its value: an instance (NAME = C(...)), a list of instances
// (NAME = [C(...) for ...] or [C(...), ...]), a logger, an executor.
func (p *pyEnv) valueKind(name string, value []ptok) {
	if callee, k := pyCtorCall(value); callee != "" {
		switch {
		case callee == "logging.getLogger":
			p.loggers[name]++
		case pyExecutorCtor(callee):
			p.execBind[name]++
			p.execForms[callee] = true
		case !strings.Contains(callee, "."):
			p.instAt[value[k].off] = name // NAME = C(...)
		}
		return
	}
	if len(value) < 2 || !value[0].op("[") || matchClose(value, 0) != len(value)-1 {
		return
	}
	inner := value[1 : len(value)-1]
	var elems [][]ptok
	if f := topIdx(inner, func(t ptok) bool { return t.name("for") || t.name("async") }); len(f) > 0 {
		elems = [][]ptok{inner[:f[0]]}
	} else {
		elems = splitTop(inner, ",")
	}
	cls := ""
	var offs []int
	for _, e := range elems {
		callee, k := pyCtorCall(e)
		if callee == "" || strings.Contains(callee, ".") || cls != "" && callee != cls {
			return
		}
		cls = callee
		offs = append(offs, e[k].off)
	}
	for _, off := range offs {
		p.instAt[off] = "[]" + name
	}
}

// target records the target of an assignment (value nil: a binding the
// resolver does not resolve).
func (p *pyEnv) target(seg []ptok, sc *pyScope, value []ptok) {
	if len(seg) >= 2 && seg[0].isVar() && seg[1].op(":") { // X: T = v
		p.scanExpr(seg[2:], sc)
		seg = seg[:1]
	}
	if len(seg) == 1 && seg[0].isVar() {
		if value == nil {
			p.bindBad(sc, seg[0].s)
		} else {
			p.bind(sc, seg[0].s, &pyBind{kind: bdAssign, toks: value, sc: sc})
		}
		return
	}
	p.badTarget(seg, sc)
}

// badTarget records a target the resolver does not resolve: unpacking
// rebinds its names, a subscript or attribute store changes the object.
// A name inside the brackets of a subscript or call (out[c.name] = v)
// is only read (scanExpr; a walrus there binds).
func (p *pyEnv) badTarget(seg []ptok, sc *pyScope) {
	var trailer []bool // per open bracket: a subscript or call
	inTrailer := func() bool { return slices.Contains(trailer, true) }
	for i, t := range seg {
		switch {
		case t.op("[") || t.op("(") || t.op("{"):
			pr := tokAt(seg, i-1)
			trailer = append(trailer, i > 0 && (pr.isVar() || pr.k == ptStr || pr.op(")") || pr.op("]")))
			continue
		case t.op("]") || t.op(")") || t.op("}"):
			if len(trailer) > 0 {
				trailer = trailer[:len(trailer)-1]
			}
			continue
		}
		if !t.isVar() || tokAt(seg, i-1).op(".") || inTrailer() {
			continue
		}
		if n := tokAt(seg, i+1); n.op("[") || n.op(".") {
			p.bad[t.s] = true
		} else {
			p.bindBad(sc, t.s)
		}
	}
	p.scanExpr(seg, sc)
}

// bindFor records the target of a for loop (statement or comprehension).
func (p *pyEnv) bindFor(sc *pyScope, target, iter []ptok) {
	var names []string
	var paths [][]pyStep
	var walk func(toks []ptok, path []pyStep) bool
	walk = func(toks []ptok, path []pyStep) bool {
		parts := splitTop(toks, ",")
		tuple := len(topIdx(toks, func(t ptok) bool { return t.op(",") })) > 0
		if !tuple {
			if len(toks) == 1 && toks[0].isVar() {
				names = append(names, toks[0].s)
				paths = append(paths, append([]pyStep(nil), path...))
				return true
			}
			if len(toks) >= 2 && (toks[0].op("(") || toks[0].op("[")) && matchClose(toks, 0) == len(toks)-1 {
				inner := toks[1 : len(toks)-1]
				if !hasTop(inner, func(t ptok) bool { return t.op(",") }) {
					return walk(inner, path)
				}
				parts = splitTop(inner, ",")
			} else {
				return false
			}
		}
		for k, part := range parts {
			if !walk(part, append(path, pyStep{idx: k, arity: len(parts)})) {
				return false
			}
		}
		return true
	}
	if len(iter) == 1 && iter[0].isVar() {
		if len(target) == 1 && target[0].isVar() {
			p.forOver[iter[0].s] = append(p.forOver[iter[0].s], target[0].s)
		} else {
			p.forOverBad[iter[0].s] = true
		}
	}
	if len(target) == 0 || !walk(target, nil) {
		p.badTarget(target, sc)
		return
	}
	for k, n := range names {
		p.bind(sc, n, &pyBind{kind: bdFor, toks: iter, path: paths[k], sc: sc})
	}
}

// pyReadMethods do not change a list or dict.
var pyReadMethods = map[string]bool{"get": true, "keys": true, "values": true, "items": true, "copy": true, "count": true, "index": true}

// pySafeCallees take a list or dict argument without changing it or
// keeping a reference to it.
// The builtins only while the file does not bind their names; the
// methods only of the receivers pyAttrSafe names. Not min or max: given
// two or more arguments they return one of them (max(L, []) is L).
var pySafeCallees = map[string]bool{
	"len": true, "sorted": true, "list": true, "tuple": true, "set": true, "frozenset": true, "reversed": true,
	"enumerate": true, "zip": true, "str": true, "repr": true, "print": true, "any": true, "all": true,
	"dict": true, "iter": true, "map": true, "filter": true,
}

// pyAttrSafe reports a method call recv.callee(...) that takes a list or
// dict argument without changing it or keeping it: recv is "'" for a
// string literal, else the dotted name before the method (a module, which
// unchanged checks the file binds only by import).
func pyAttrSafe(callee, recv string) bool {
	switch callee {
	case ".join":
		return recv == "'" || recv == "os.path" || recv == "shlex"
	case ".format":
		return recv == "'"
	case ".dumps":
		return recv == "json" // cls= blinds the file (guard_pyesc.go)
	}
	// Not subprocess.run/call/check_call/check_output/Popen: the result
	// keeps the very list it was given (CompletedProcess.args, Popen.args,
	// CalledProcessError.cmd and .args), and too many ways read an object's
	// state (r.args, vars, getattr, match patterns, copy.deepcopy's memo)
	// to spot them all, so such a list is never trusted.
	return false
}

// pyRecv is the receiver of the method whose "(" is toks[i]: "'" for a
// string literal, NAME or NAME.NAME, else "".
func pyRecv(toks []ptok, i int) string {
	t := tokAt(toks, i-3)
	if t.k == ptStr {
		return "'"
	}
	if !t.isVar() {
		return ""
	}
	if !tokAt(toks, i-4).op(".") {
		return t.s
	}
	if r := tokAt(toks, i-5); r.isVar() && !tokAt(toks, i-6).op(".") {
		return r.s + "." + t.s
	}
	return ""
}

type pyBr struct {
	open   string
	callee string
	idx    int
}

// calleeName names the function a "(" at toks[i] calls: "f" for f(,
// ".m" for x.m(, "" for anything else.
func calleeName(toks []ptok, i int) string {
	t := tokAt(toks, i-1)
	if !t.isVar() {
		return ""
	}
	if tokAt(toks, i-2).op(".") {
		return "." + t.s
	}
	return t.s
}

// scanExpr records what an expression does with names: reads (and
// whether they could change or alias a list/dict), calls, walrus and
// lambda bindings, comprehension targets.
func (p *pyEnv) scanExpr(toks []ptok, sc *pyScope) {
	if len(toks) == 0 || !p.charge(len(toks)) {
		return
	}
	var stack []pyBr
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		switch t.k {
		case ptStr:
			for _, c := range t.str.codes {
				if len(c) == 1 && c[0].isVar() {
					// {NAME}, {NAME!r}, {NAME:spec}: formatting neither changes
					// nor keeps the object.
					p.badRef[c[0].s] = append(p.badRef[c[0].s], sc)
					continue
				}
				p.scanExpr(c, sc)
			}
			continue
		case ptOp:
			switch t.s {
			case "(", "[", "{":
				b := pyBr{open: t.s, idx: i}
				if t.s == "(" {
					b.callee = calleeName(toks, i)
					p.paren(toks, i, sc)
				}
				stack = append(stack, b)
			case ")", "]", "}":
				if len(stack) > 0 {
					stack = stack[:len(stack)-1]
				}
			}
			continue
		case ptName:
		default:
			continue
		}
		next := tokAt(toks, i+1)
		prev := tokAt(toks, i-1)
		if prev.op(".") {
			if !next.op("(") {
				p.attrRef[t.s] = true
			}
			continue
		}
		if pyKeywords[t.s] {
			switch t.s {
			case "lambda":
				c := lambdaColon(toks, i)
				p.params(nil, toks[i+1:min(c, len(toks))], sc, true)
				i = c
			case "for":
				if len(stack) > 0 {
					i = p.compFor(toks, i, sc)
				}
			case "as":
				i = p.asTarget(toks, i, sc)
			}
			continue
		}
		var enc *pyBr
		if len(stack) > 0 {
			enc = &stack[len(stack)-1]
		}
		if next.op("=") && enc != nil && enc.open == "(" {
			continue // a keyword argument's name
		}
		if next.op(":=") {
			p.bindBad(sc, t.s)
			continue
		}
		switch {
		case next.op("."):
			// the receiver of X.attr
		case next.op("("):
			end := matchClose(toks, i+1)
			after := tokAt(toks, end+1)
			if tgt, ok := p.instAt[next.off]; ok {
				p.inst[t.s] = append(p.inst[t.s], tgt)
			} else if x, n := tokAt(toks, end+2), tokAt(toks, end+3); after.name("as") && withCtor(toks, end+1) == t.s &&
				x.isVar() && (n.k == 0 || n.op(":") || n.op(",") || n.op(")")) {
				p.withAs[t.s] = true // with C(...) as x
				p.inst[t.s] = append(p.inst[t.s], x.s)
			} else if !after.op(".") {
				p.escRes[t.s] = true
			}
		case prev.name("in") && (next.k == 0 || next.op(":") || next.op(")") || next.op("]") || next.op("}") ||
			next.op(",") || next.name("if") || next.name("for") || next.name("async") || next.name("and") || next.name("or")):
			// iterated, or a membership test (dunder methods only)
		case enc != nil && enc.open == "(" && (prev.op("(") || prev.op(",")) && (next.op(")") || next.op(",")) &&
			(pyLooseOK[enc.callee] || strings.HasPrefix(enc.callee, ".") && pyLogMethods[enc.callee[1:]] && pyRecv(toks, enc.idx) != ""):
			via := enc.callee
			if strings.HasPrefix(via, ".") {
				via += "@" + pyRecv(toks, enc.idx)
			}
			p.looseVia[t.s] = append(p.looseVia[t.s], via)
		default:
			p.loose[t.s] = true
		}
		if safe, via := safeRead(toks, i, enc); !safe {
			p.unsafe[t.s] = true
		} else if via != "" {
			// Safe unless the file defines a function of that name.
			p.via[t.s] = append(p.via[t.s], via)
		}
		if !next.op("(") && !(enc != nil && enc.callee == ".submit" && enc.idx == i-1 && (next.op(",") || next.op(")"))) {
			p.badRef[t.s] = append(p.badRef[t.s], sc)
		}
	}
}

// safeRead reports a read of toks[i] that cannot change or alias the
// list or dict the name holds; via is the function it is passed to when
// that is what makes it safe.
func safeRead(toks []ptok, i int, enc *pyBr) (safe bool, via string) {
	prev, next := tokAt(toks, i-1), tokAt(toks, i+1)
	switch {
	case next.op("["):
		return true, "" // a subscript load (stores are assignment targets)
	case next.op(".") && pyReadMethods[tokAt(toks, i+2).s] && tokAt(toks, i+2).k == ptName && tokAt(toks, i+3).op("("):
		return true, ""
	case prev.name("in"):
		return next.k == 0 || next.op(")") || next.op("]") || next.op("}") || next.op(",") || next.op(":") ||
			next.name("if") || next.name("for") || next.name("and") || next.name("or") || next.name("else") || next.name("async"), ""
	case next.op("+") || prev.op("+") && tokAt(toks, i-2).k != 0 && !tokAt(toks, i-2).op("(") && !tokAt(toks, i-2).op(","):
		return true, "" // concatenation makes a new object
	case prev.op("*") || prev.op("**"):
		b := tokAt(toks, i-2)
		return b.op("(") || b.op("[") || b.op("{") || b.op(","), ""
	case enc != nil && enc.open == "(" && (prev.op("(") || prev.op(",")) && (next.op(")") || next.op(",")):
		if pySafeCallees[enc.callee] {
			return true, enc.callee
		}
		if strings.HasPrefix(enc.callee, ".") {
			if r := pyRecv(toks, enc.idx); r != "" && pyAttrSafe(enc.callee, r) {
				return true, enc.callee + "@" + r
			}
		}
	}
	return false, ""
}

// paren records the arguments of the "(" at toks[i], and the call site
// of a function it calls.
func (p *pyEnv) paren(toks []ptok, i int, sc *pyScope) {
	c := matchClose(toks, i)
	args := splitTop(toks[i+1:min(c, len(toks))], ",")
	p.parens[toks[i].off] = &pyParen{sc: sc, args: args}
	t := tokAt(toks, i-1)
	if !t.isVar() {
		return
	}
	if !tokAt(toks, i-2).op(".") {
		p.calls[t.s] = append(p.calls[t.s], pyCallSite{sc: sc, args: args})
		return
	}
	recv := ""
	if r := tokAt(toks, i-3); r.isVar() && !tokAt(toks, i-4).op(".") {
		recv = r.s
	}
	p.calls[t.s] = append(p.calls[t.s], pyCallSite{sc: sc, args: args, bound: true, recv: recv})
	if t.s == "submit" && len(args) > 0 && len(args[0]) == 1 && args[0][0].isVar() {
		f := args[0][0].s
		p.calls[f] = append(p.calls[f], pyCallSite{sc: sc, args: args[1:], submit: true, recv: recv})
	}
}

// compFor records a comprehension's "for TARGET in ITER" at toks[i]; it
// returns the index before its "in", where scanning goes on.
func (p *pyEnv) compFor(toks []ptok, i int, sc *pyScope) int {
	in, d := -1, 0
	for j := i + 1; j < len(toks) && in < 0 && d >= 0; j++ {
		t := toks[j]
		switch {
		case t.op("(") || t.op("[") || t.op("{"):
			d++
		case t.op(")") || t.op("]") || t.op("}"):
			d--
		case d == 0 && t.name("in"):
			in = j
		}
	}
	if in < 0 {
		p.badTarget(toks[i+1:], sc)
		return len(toks)
	}
	end := len(toks)
	d = 0
	for j := in + 1; j < len(toks) && end == len(toks); j++ {
		t := toks[j]
		switch {
		case t.op("(") || t.op("[") || t.op("{"):
			d++
		case t.op(")") || t.op("]") || t.op("}"):
			if d == 0 {
				end = j
			}
			d--
		case d == 0 && (t.name("for") || t.name("if") || t.name("async")):
			end = j
		}
	}
	p.bindFor(sc, toks[i+1:in], toks[in+1:end])
	return in - 1
}

// pyMatchOpen returns the index of the bracket opening toks[j] (-1 when
// there is none).
func pyMatchOpen(toks []ptok, j int) int {
	d := 0
	for k := j; k >= 0; k-- {
		if toks[k].k != ptOp {
			continue
		}
		switch toks[k].s {
		case ")", "]", "}":
			d++
		case "(", "[", "{":
			if d--; d == 0 {
				return k
			}
		}
	}
	return -1
}

// withCtor returns the callee of the with item CALLEE(...) ending right
// before the "as" at toks[i] ("" for anything else).
func withCtor(toks []ptok, i int) string {
	if !tokAt(toks, i-1).op(")") {
		return ""
	}
	o := pyMatchOpen(toks, i-1)
	if o < 1 {
		return ""
	}
	s := o - 1
	for s >= 2 && toks[s-1].op(".") && toks[s-2].isVar() {
		s -= 2
	}
	if b := tokAt(toks, s-1); s > 0 && !b.op(",") && !b.op("(") && !b.name("with") {
		return ""
	}
	return pyDotted(toks[s:o])
}

// asTarget records the target after "as" at toks[i] (with, except,
// match): not resolved. It returns the index of its last token.
func (p *pyEnv) asTarget(toks []ptok, i int, sc *pyScope) int {
	if callee := withCtor(toks, i); callee != "" && pyExecutorCtor(callee) {
		if x := tokAt(toks, i+1); x.isVar() && !tokAt(toks, i+2).op(".") && !tokAt(toks, i+2).op("[") {
			p.execBind[x.s]++
			p.execForms[callee] = true
		}
	}
	d := 0
	j := i + 1
	for ; j < len(toks); j++ {
		t := toks[j]
		if t.op("(") || t.op("[") || t.op("{") {
			d++
			continue
		}
		if t.op(")") || t.op("]") || t.op("}") {
			if d == 0 {
				break
			}
			d--
			continue
		}
		if d == 0 && (t.op(",") || t.op(":")) {
			break
		}
		if t.isVar() && !tokAt(toks, j-1).op(".") {
			if n := tokAt(toks, j+1); n.op("[") || n.op(".") {
				p.bad[t.s] = true
			} else {
				p.bindBad(sc, t.s)
			}
		}
	}
	return j - 1
}

// ---------------------------------------------------------------------
// Values

type pyVK uint8

const (
	vStr pyVK = iota
	vTuple
	vList
	vSet
	vDict
	vUnk // not known (an item of a container; a part of a template)
	vInt // a decimal int literal (s: its digits)
)

// pyVal is a value. In a template (an argument at a call site) a string
// may hold unknown parts, each marked by a NUL byte (Python source and
// the accepted escapes cannot produce one). A bytes value is a vStr with
// b set: it is a different dict key than the str of the same text, and
// formatting it into a str gives its repr (b'...'), which the resolver
// does not model.
type pyVal struct {
	k     pyVK
	s     string
	b     bool    // vStr: bytes
	items []pyVal // tuple, list, set; dict: the values
	keys  []pyVal // dict (str or bytes)
}

const pyMark = "\x00"

func (v pyVal) key() string {
	switch v.k {
	case vStr:
		if v.b {
			return "b" + strconv.Quote(v.s)
		}
		return "s" + strconv.Quote(v.s)
	case vUnk:
		return "?"
	case vInt:
		return "i" + v.s
	}
	var b strings.Builder
	b.WriteString([]string{"s", "t", "l", "e", "d", "?", "i"}[v.k] + "[")
	for i, it := range v.items {
		if v.k == vDict {
			b.WriteString(v.keys[i].key() + ":")
		}
		b.WriteString(it.key() + ",")
	}
	b.WriteString("]")
	return b.String()
}

func (v pyVal) mutable() bool { return v.k == vList || v.k == vSet || v.k == vDict }

// text is what formatting v into a str gives (an f-string field without
// conversion or spec, %s, {}): known for a str and an int literal.
func (v pyVal) text() (string, bool) {
	switch {
	case v.k == vStr && !v.b, v.k == vInt:
		return v.s, true
	}
	return "", false
}

// pyDecimal reports a decimal int literal (no sign, underscore, prefix,
// fraction or exponent; at most 18 digits).
func pyDecimal(s string) bool {
	if s == "" || len(s) > 18 || len(s) > 1 && s[0] == '0' {
		return false
	}
	return strings.Trim(s, "0123456789") == ""
}

var pyUnk = pyVal{k: vUnk}

// pyUnion adds vs to out, without duplicates.
func pyUnion(out []pyVal, vs ...pyVal) []pyVal {
	seen := make(map[string]bool, len(out))
	for _, v := range out {
		seen[v.key()] = true
	}
	for _, v := range vs {
		if k := v.key(); !seen[k] {
			seen[k] = true
			out = append(out, v)
		}
	}
	return out
}

// pyProduct calls fn for each combination of one value of each set; it
// is false when there are more than limit combinations or fn is.
func pyProduct(sets [][]pyVal, limit int, fn func([]pyVal) bool) bool {
	n := 1
	for _, s := range sets {
		if len(s) == 0 {
			return false
		}
		n *= len(s)
		if n > limit {
			return false
		}
	}
	idx := make([]int, len(sets))
	cur := make([]pyVal, len(sets))
	for {
		for k := range sets {
			cur[k] = sets[k][idx[k]]
		}
		if !fn(cur) {
			return false
		}
		k := len(sets) - 1
		for ; k >= 0; k-- {
			idx[k]++
			if idx[k] < len(sets[k]) {
				break
			}
			idx[k] = 0
		}
		if k < 0 {
			return true
		}
	}
}

// ---------------------------------------------------------------------
// Evaluation

func (p *pyEnv) lookup(name string, sc *pyScope) *pyScope {
	if sc.kind == scClass {
		return nil // class-level names are not resolved
	}
	for s := sc; s != nil; s = s.parent {
		if s.kind != scClass && len(s.binds[name]) > 0 {
			return s
		}
	}
	return nil
}

// nameVals is the set of values name may hold where scope sc uses it. In
// a template (tmpl: the value is read by callArgv, a shell command line or
// exec_command, whose unknown parts the guard checks as such) a binding
// may hold unknown parts; dict keys, subscripts and the like never read
// one (they evaluate strictly).
func (p *pyEnv) nameVals(name string, sc *pyScope, tmpl bool) ([]pyVal, bool) {
	if p.bad[name] || p.dead || p.blind {
		return nil, false
	}
	b := p.lookup(name, sc)
	if b == nil {
		return nil, false
	}
	key := pyKey{sc: b, name: name, tmpl: tmpl}
	if m, ok := p.memo[key]; ok {
		return m.vals, m.ok && !m.busy
	}
	p.memo[key] = pyMemo{busy: true}
	vals, ok := p.bindVals(b.binds[name], tmpl)
	for _, v := range vals {
		if v.k == vUnk && !tmpl || v.mutable() && !p.unchanged(name) {
			ok = false
		}
	}
	if !ok {
		vals = nil
	}
	p.memo[key] = pyMemo{vals: vals, ok: ok}
	return vals, ok
}

// unchanged reports a list or dict name no read of which can change or
// alias the object.
func (p *pyEnv) unchanged(name string) bool {
	if p.unsafe[name] {
		return false
	}
	for _, f := range p.via[name] {
		if _, recv, ok := strings.Cut(f, "@"); ok {
			root, _, _ := strings.Cut(recv, ".")
			if recv != "'" && (p.plainImp[root] == 0 || p.plainImp[root] != p.nbind[root] || p.bad[root]) {
				return false // a module name the file also binds otherwise
			}
			continue
		}
		if p.nbind[f] > 0 {
			return false // the file's own function of that name
		}
	}
	return true
}

func (p *pyEnv) bindVals(binds []*pyBind, tmpl bool) ([]pyVal, bool) {
	var out []pyVal
	for _, bd := range binds {
		var vs []pyVal
		ok := false
		switch bd.kind {
		case bdAssign:
			vs, ok = p.eval(bd.toks, bd.sc, tmpl)
		case bdFor:
			vs, ok = p.forVals(bd)
		case bdParam:
			vs, ok = p.paramVals(bd.fn, bd.param, tmpl)
		}
		if !ok {
			return nil, false
		}
		out = pyUnion(out, vs...)
		if len(out) > maxPyVals {
			return nil, false
		}
	}
	return out, len(out) > 0
}

// forVals is the set of values a for-loop target takes.
func (p *pyEnv) forVals(bd *pyBind) ([]pyVal, bool) {
	elems, ok := p.iterElems(bd.toks, bd.sc)
	if !ok {
		return nil, false
	}
	var out []pyVal
	for _, e := range elems {
		for _, st := range bd.path {
			if e.k == vUnk {
				break
			}
			if e.k != vTuple || len(e.items) != st.arity {
				return nil, false
			}
			e = e.items[st.idx]
		}
		out = pyUnion(out, e)
		if len(out) > maxPyVals {
			return nil, false
		}
	}
	return out, len(out) > 0
}

// builtin reports a call of the builtin name (not rebound in the file)
// spanning toks, and its arguments.
func (p *pyEnv) builtin(toks []ptok, names ...string) (string, [][]ptok, bool) {
	if len(toks) < 3 || toks[0].k != ptName || !toks[1].op("(") || matchClose(toks, 1) != len(toks)-1 {
		return "", nil, false
	}
	for _, n := range names {
		if toks[0].s == n && p.nbind[n] == 0 {
			return n, splitTop(toks[2:len(toks)-1], ","), true
		}
	}
	return "", nil, false
}

// positional returns the positional arguments of a call; ok is false
// when it uses * or ** (and, unless kw, when it passes keywords).
func positional(args [][]ptok, kw bool) ([][]ptok, bool) {
	var out [][]ptok
	for _, a := range args {
		switch {
		case len(a) == 0:
		case a[0].op("*") || a[0].op("**"):
			return nil, false
		case len(a) >= 2 && a[0].k == ptName && a[1].op("="):
			if !kw {
				return nil, false
			}
		default:
			out = append(out, a)
		}
	}
	return out, true
}

// iterElems is the set of elements an iterable expression yields.
func (p *pyEnv) iterElems(toks []ptok, sc *pyScope) ([]pyVal, bool) {
	if !p.charge(len(toks)) {
		return nil, false
	}
	if name, args, ok := p.builtin(toks, "sorted", "list", "tuple", "set", "frozenset", "reversed", "enumerate", "zip"); ok {
		pos, ok := positional(args, name == "sorted" || name == "enumerate")
		if !ok {
			return nil, false
		}
		switch name {
		case "enumerate":
			if len(pos) != 1 && len(pos) != 2 { // enumerate(L, 1): the index is not resolved anyway
				return nil, false
			}
			es, ok := p.iterElems(pos[0], sc)
			if !ok {
				return nil, false
			}
			out := make([]pyVal, 0, len(es))
			for _, e := range es {
				out = pyUnion(out, pyVal{k: vTuple, items: []pyVal{pyUnk, e}})
			}
			return out, true
		case "zip":
			if len(pos) == 0 {
				return nil, false
			}
			var seqs [][]pyVal
			n := maxPyItems
			for _, a := range pos {
				vs, ok := p.eval(a, sc, false)
				if !ok || len(vs) != 1 || vs[0].k != vList && vs[0].k != vTuple {
					return nil, false
				}
				seqs = append(seqs, vs[0].items)
				n = min(n, len(vs[0].items))
			}
			var out []pyVal
			for k := 0; k < n; k++ {
				t := pyVal{k: vTuple}
				for _, sq := range seqs {
					t.items = append(t.items, sq[k])
				}
				out = pyUnion(out, t)
			}
			return out, true
		}
		if len(pos) != 1 {
			return nil, false
		}
		return p.iterElems(pos[0], sc)
	}
	if n := len(toks); n >= 5 && toks[n-1].op(")") && toks[n-2].op("(") && toks[n-3].k == ptName && toks[n-4].op(".") {
		if m := toks[n-3].s; m == "keys" || m == "values" || m == "items" {
			vs, ok := p.eval(toks[:n-4], sc, false)
			if !ok {
				return nil, false
			}
			var out []pyVal
			for _, v := range vs {
				if v.k != vDict {
					return nil, false
				}
				for k, key := range v.keys {
					switch m {
					case "keys":
						out = pyUnion(out, key)
					case "values":
						out = pyUnion(out, v.items[k])
					default:
						out = pyUnion(out, pyVal{k: vTuple, items: []pyVal{key, v.items[k]}})
					}
				}
			}
			return out, len(out) <= maxPyItems
		}
	}
	vs, ok := p.eval(toks, sc, false)
	if !ok {
		return nil, false
	}
	var out []pyVal
	for _, v := range vs {
		switch v.k {
		case vList, vTuple, vSet:
			out = pyUnion(out, v.items...)
		case vDict:
			out = pyUnion(out, v.keys...)
		default:
			return nil, false
		}
		if len(out) > maxPyItems {
			return nil, false
		}
	}
	return out, true
}

// paramVals is the set of values parameter idx of fn takes: the union
// over its call sites, when every reference to fn is a call the
// resolver can map.
func (p *pyEnv) paramVals(fn *pyFunc, idx int, tmpl bool) ([]pyVal, bool) {
	key := pyKey{fn: fn, idx: idx, tmpl: tmpl}
	if m, ok := p.memo[key]; ok {
		return m.vals, m.ok && !m.busy
	}
	p.memo[key] = pyMemo{busy: true}
	vals, ok := p.paramVals1(fn, idx, tmpl)
	if !ok {
		vals = nil
	}
	p.memo[key] = pyMemo{vals: vals, ok: ok}
	return vals, ok
}

// confined reports a method no instance of whose class can reach code
// that may call it by name: the class (defined once, undecorated) is
// only called, each instance is kept in a name (NAME = C(...), with C(...)
// as NAME when C.__enter__ returns self, or NAME = [C(...) ...] iterated
// by for X in NAME) or used at once as a receiver, and those names and
// the methods' self are only ever receivers (X.attr), iterated, or
// handed to what only calls their dunder methods (print, str, repr,
// format, len, a logging call, an f-string field); never passed
// elsewhere, returned, stored or aliased.
func (p *pyEnv) confined(fn *pyFunc) bool {
	c := fn.cls
	if c == "" || len(fn.params) == 0 || p.nbind[c] != 1 || p.clsDeco[c] || p.isLoose(c) || p.escRes[c] || p.bad[c] {
		return false
	}
	if (p.withAs[c] || p.hasEnter(c)) && !p.enterSelf(c) {
		return false
	}
	for _, f := range p.defs {
		for _, m := range f {
			if m.method && m.cls == c && len(m.params) > 0 && p.isLoose(m.params[0].name) {
				return false
			}
		}
	}
	for _, x := range p.inst[c] {
		if l, ok := strings.CutPrefix(x, "[]"); ok {
			if p.isLoose(l) || p.bad[l] || p.forOverBad[l] {
				return false
			}
			for _, y := range p.forOver[l] {
				if p.isLoose(y) || p.bad[y] {
					return false
				}
			}
			continue
		}
		if p.isLoose(x) || p.bad[x] {
			return false
		}
	}
	return true
}

// pyLooseOK are the builtins an instance (or the table a name holds) may
// be handed to: they only call its dunder methods and keep nothing.
var pyLooseOK = map[string]bool{"print": true, "str": true, "repr": true, "format": true, "len": true}

// pyLogMethods are the logging calls that format their arguments.
var pyLogMethods = map[string]bool{"debug": true, "info": true, "warning": true, "warn": true, "error": true,
	"exception": true, "critical": true, "fatal": true, "log": true}

// isLoose reports a name used other than as a receiver, a call, an
// iterable, or an argument to what pyLooseOK and pyLogMethods name.
func (p *pyEnv) isLoose(name string) bool {
	if p.loose[name] {
		return true
	}
	for _, via := range p.looseVia[name] {
		callee, recv, bound := strings.Cut(via, "@")
		switch {
		case !bound:
			if p.nbind[callee] > 0 {
				return true // the file's own print
			}
		case recv == "logging":
			if p.plainImp["logging"] == 0 || p.plainImp["logging"] != p.nbind["logging"] || p.bad["logging"] {
				return true
			}
		default:
			if p.loggers[recv] == 0 || p.loggers[recv] != p.nbind[recv] || p.bad[recv] {
				return true // not a logger the file got from logging.getLogger
			}
		}
	}
	return false
}

// hasEnter reports a class that defines __enter__.
func (p *pyEnv) hasEnter(c string) bool {
	for _, m := range p.defs["__enter__"] {
		if m.cls == c {
			return true
		}
	}
	return false
}

// enterSelf reports a class whose __enter__ is undecorated and only
// returns self (with C(...) as X binds the instance), and that only a
// with statement calls (no .__enter__ in the file).
func (p *pyEnv) enterSelf(c string) bool {
	if len(p.calls["__enter__"]) > 0 || p.attrRef["__enter__"] || len(p.badRef["__enter__"]) > 0 {
		return false
	}
	n := 0
	ok := false
	for _, m := range p.defs["__enter__"] {
		if m.cls != c {
			continue
		}
		n++
		b := m.body
		ok = !m.decorated && len(m.params) == 1 && m.params[0].star == 0 && b.ncomp == 0 && b.nsimple == 1 &&
			len(b.first) == 2 && b.first[0].name("return") && b.first[1].name(m.params[0].name)
	}
	return n == 1 && ok
}

// referenced reports a function referenced other than by a call it can
// map (a bare name in a scope where it is fn; any bare name in a class
// body, and any for a method).
func (p *pyEnv) referenced(fn *pyFunc) bool {
	for _, sc := range p.badRef[fn.name] {
		if fn.method || sc.kind == scClass || p.lookup(fn.name, sc) == fn.outer {
			return true
		}
	}
	return false
}

// sees reports a call in scope sc whose bare name may be fn.
func (p *pyEnv) sees(fn *pyFunc, sc *pyScope) bool {
	return sc.kind == scClass || p.lookup(fn.name, sc) == fn.outer
}

// executor reports X of X.submit(f, ...) bound only to a
// concurrent.futures executor (ThreadPoolExecutor(...) or
// ProcessPoolExecutor(...), by NAME = or with ... as NAME): its submit
// calls f with the arguments given. Any other submit (the file's own, a
// module's, an installed package's) may call f with anything.
func (p *pyEnv) executor(recv string) bool {
	if recv == "" || p.nbind["submit"] > 0 || p.execBind[recv] == 0 || p.execBind[recv] != p.nbind[recv] || p.bad[recv] {
		return false
	}
	for form := range p.execForms {
		parts := strings.Split(form, ".")
		cls := parts[len(parts)-1]
		ok := false
		for _, im := range p.imports {
			switch {
			case len(parts) == 1 && im.from && im.mod == "concurrent.futures":
				ok = ok || slices.Contains(im.names, cls) && slices.Contains(im.binds, cls) && p.nbind[cls] == 1
			case len(parts) == 2 && parts[0] == "futures" && im.from && im.mod == "concurrent":
				ok = ok || slices.Contains(im.binds, "futures") && p.nbind["futures"] == 1
			case len(parts) == 3 && parts[0] == "concurrent" && parts[1] == "futures" && !im.from && !im.alias && im.mod == "concurrent.futures":
				ok = ok || p.plainImp["concurrent"] > 0 && p.plainImp["concurrent"] == p.nbind["concurrent"]
			}
		}
		if !ok || p.bad[parts[0]] {
			return false
		}
	}
	return true
}

func (p *pyEnv) paramVals1(fn *pyFunc, idx int, tmpl bool) ([]pyVal, bool) {
	prm := fn.params[idx]
	if prm.star != 0 || fn.decorated || p.bad[fn.name] || len(fn.outer.binds[fn.name]) != 1 ||
		len(fn.body.binds[prm.name]) != 1 || p.referenced(fn) {
		return nil, false
	}
	if fn.method && (!fn.classOK || p.getattr || strings.HasPrefix(fn.name, "__") || idx == 0 ||
		len(p.defs[fn.name]) != 1 || p.attrRef[fn.name] || !p.confined(fn)) {
		return nil, false
	}
	var out []pyVal
	n := 0
	for _, cs := range p.calls[fn.name] {
		switch {
		case fn.method && cs.bound && p.pureModule(cs.recv):
			continue // subprocess.run(...): the module's function, not this method
		case fn.method && (!cs.bound || p.classes[cs.recv]):
			return nil, false
		case !fn.method && cs.bound:
			continue // another object's method of that name
		case !fn.method && !p.sees(fn, cs.sc):
			continue // a call of another binding of that name
		case cs.submit && !p.executor(cs.recv):
			return nil, false // a submit that may call it with anything
		}
		n++
		vs, ok := p.argFor(fn, idx, cs, tmpl)
		if !ok {
			return nil, false
		}
		out = pyUnion(out, vs...)
		if len(out) > maxPyVals {
			return nil, false
		}
	}
	return out, n > 0 && len(out) > 0
}

// argFor is the set of values call site cs passes parameter idx of fn.
func (p *pyEnv) argFor(fn *pyFunc, idx int, cs pyCallSite, tmpl bool) ([]pyVal, bool) {
	prm := fn.params[idx]
	off := 0
	if fn.method {
		off = 1 // self
	}
	var pos [][]ptok
	kw := map[string][]ptok{}
	for _, a := range cs.args {
		switch {
		case len(a) == 0:
		case a[0].op("*") || a[0].op("**"):
			return nil, false
		case len(a) >= 2 && a[0].k == ptName && a[1].op("="):
			if _, dup := kw[a[0].s]; dup {
				return nil, false
			}
			kw[a[0].s] = a[2:]
		default:
			if len(kw) > 0 {
				return nil, false
			}
			pos = append(pos, a)
		}
	}
	npos, vararg := 0, false
	for _, q := range fn.params {
		switch {
		case q.star == 1:
			vararg = true
		case q.star == 0 && !q.kwOnly:
			npos++
		}
	}
	if len(pos)+off > npos && !vararg {
		return nil, false
	}
	if pi := idx - off; !prm.kwOnly && pi >= 0 && pi < len(pos) {
		if _, also := kw[prm.name]; also {
			return nil, false
		}
		return p.eval(pos[pi], cs.sc, tmpl)
	}
	if v, ok := kw[prm.name]; ok && !prm.posOnly {
		return p.eval(v, cs.sc, tmpl)
	}
	if prm.hasDef {
		return p.eval(prm.def, fn.outer, tmpl)
	}
	return nil, false
}

var pyNoTop = map[string]bool{
	"not": true, "and": true, "or": true, "in": true, "is": true, "await": true, "for": true, "async": true, "from": true,
	"<": true, ">": true, "==": true, ">=": true, "<=": true, "!=": true, "|": true, "&": true, "^": true, "<<": true,
	">>": true, ":=": true, ":": true, "=": true, "~": true, "->": true, "...": true, ";": true, "if": true, "else": true,
}

// eval is the set of values an expression may have. In a template
// (tmpl) what is not known becomes an unknown part instead of failing.
func (p *pyEnv) eval(toks []ptok, sc *pyScope, tmpl bool) ([]pyVal, bool) {
	vs, ok := p.eval1(toks, sc, tmpl)
	if ok {
		n := 0
		for _, v := range vs {
			n += pySize(v)
		}
		// Long values (A = B + B, doubling) cost what they hold.
		if n > maxPyBytes || !p.charge(n/64) {
			if tmpl && !p.dead {
				return []pyVal{pyUnk}, true
			}
			return nil, false
		}
	}
	return vs, ok
}

// pySize is the bytes of the strings v holds.
func pySize(v pyVal) int {
	n := len(v.s)
	for i, it := range v.items {
		n += pySize(it)
		if i < len(v.keys) {
			n += len(v.keys[i].s)
		}
		if n > maxPyBytes {
			break
		}
	}
	return n
}

func (p *pyEnv) eval1(toks []ptok, sc *pyScope, tmpl bool) ([]pyVal, bool) {
	fail := func() ([]pyVal, bool) {
		if tmpl {
			return []pyVal{pyUnk}, true
		}
		return nil, false
	}
	if len(toks) == 0 || p.nest >= maxPyNest || !p.charge(len(toks)) {
		return fail()
	}
	p.nest++
	defer func() { p.nest-- }()
	if hasTop(toks, func(t ptok) bool { return t.name("lambda") || t.name("yield") || t.op(",") }) {
		return fail()
	}
	if ifs := topIdx(toks, func(t ptok) bool { return t.name("if") }); len(ifs) > 0 {
		i := ifs[0]
		els := topIdx(toks[i:], func(t ptok) bool { return t.name("else") })
		if i == 0 || len(els) == 0 {
			return fail()
		}
		a, aok := p.eval(toks[:i], sc, tmpl)
		b, bok := p.eval(toks[i+els[0]+1:], sc, tmpl)
		if !aok || !bok {
			return fail()
		}
		out := pyUnion(a, b...)
		if len(out) > maxPyVals {
			return fail()
		}
		return out, true
	}
	if ors := topIdx(toks, func(t ptok) bool { return t.name("or") }); len(ors) > 0 {
		// A or B is one of them.
		var out []pyVal
		start := 0
		for _, j := range append(ors, len(toks)) {
			vs, ok := p.eval(toks[start:j], sc, tmpl)
			if !ok {
				return fail()
			}
			out = pyUnion(out, vs...)
			start = j + 1
		}
		if len(out) > maxPyVals {
			return fail()
		}
		return out, true
	}
	if hasTop(toks, func(t ptok) bool { return pyNoTop[t.s] && t.k != ptStr }) {
		return fail()
	}
	// a + b (binary + and - follow an operand)
	var parts [][]ptok
	start := 0
	for _, j := range topIdx(toks, func(t ptok) bool { return t.op("+") || t.op("-") }) {
		if j == 0 {
			continue
		}
		if pr := toks[j-1]; !(pr.k == ptName && !pyKeywords[pr.s] || pr.k == ptNum || pr.k == ptStr || pr.op(")") || pr.op("]") || pr.op("}")) {
			continue
		}
		if toks[j].op("-") {
			return fail()
		}
		parts = append(parts, toks[start:j])
		start = j + 1
	}
	if start == 0 {
		return p.term(toks, sc, tmpl)
	}
	parts = append(parts, toks[start:])
	var sets [][]pyVal
	for _, part := range parts {
		vs, ok := p.term(part, sc, tmpl)
		if !ok {
			return fail()
		}
		sets = append(sets, vs)
	}
	var out []pyVal
	if !pyProduct(sets, maxPyVals, func(c []pyVal) bool {
		acc := c[0]
		for _, v := range c[1:] {
			var ok bool
			if acc, ok = pyAdd(acc, v, tmpl); !ok {
				return false
			}
		}
		out = pyUnion(out, acc)
		return true
	}) {
		return fail()
	}
	return out, true
}

// pyAdd is a + b.
func pyAdd(a, b pyVal, tmpl bool) (pyVal, bool) {
	switch {
	case a.k == vStr && b.k == vStr && a.b == b.b:
		if len(a.s)+len(b.s) > maxPyBytes {
			return pyVal{}, false
		}
		return pyVal{k: vStr, s: a.s + b.s, b: a.b}, true
	case a.k == vList && b.k == vList || a.k == vTuple && b.k == vTuple:
		if len(a.items)+len(b.items) > maxPyItems {
			return pyVal{}, false
		}
		return pyVal{k: a.k, items: append(append([]pyVal(nil), a.items...), b.items...)}, true
	case !tmpl:
		return pyVal{}, false
	case a.k == vUnk && b.k == vUnk:
		return pyUnk, true
	case a.k == vStr && b.k == vUnk:
		return pyVal{k: vStr, s: a.s + pyMark, b: a.b}, true
	case a.k == vUnk && b.k == vStr:
		return pyVal{k: vStr, s: pyMark + b.s, b: b.b}, true
	case a.k == vList && b.k == vUnk:
		return pyVal{k: vList, items: append(append([]pyVal(nil), a.items...), pyUnk)}, true
	case a.k == vUnk && b.k == vList:
		return pyVal{k: vList, items: append([]pyVal{pyUnk}, b.items...)}, true
	}
	return pyUnk, true
}

// term evaluates a % b, or a postfix expression.
func (p *pyEnv) term(toks []ptok, sc *pyScope, tmpl bool) ([]pyVal, bool) {
	fail := func() ([]pyVal, bool) {
		if tmpl {
			return []pyVal{pyUnk}, true
		}
		return nil, false
	}
	ops := topIdx(toks, func(t ptok) bool {
		return t.op("%") || t.op("*") || t.op("/") || t.op("//") || t.op("@") || t.op("**")
	})
	if len(ops) == 0 {
		return p.postfix(toks, sc, tmpl)
	}
	if len(ops) != 1 || !toks[ops[0]].op("%") || ops[0] == 0 {
		return fail()
	}
	left, lok := p.postfix(toks[:ops[0]], sc, false)
	right, rok := p.postfix(toks[ops[0]+1:], sc, tmpl)
	if !lok || !rok {
		return fail()
	}
	var out []pyVal
	if !pyProduct([][]pyVal{left, right}, maxPyVals, func(c []pyVal) bool {
		if c[0].k != vStr || c[0].b {
			return false
		}
		var args []pyVal
		switch c[1].k {
		case vTuple:
			args = c[1].items
		case vStr, vUnk, vInt:
			args = []pyVal{c[1]}
		default:
			return false
		}
		s, ok := pyPercent(c[0].s, args, tmpl)
		if !ok {
			return false
		}
		out = pyUnion(out, pyVal{k: vStr, s: s})
		return true
	}) {
		return fail()
	}
	return out, true
}

// pyPercent is t % args with %s, %d, %i and %% only (%d of a decimal
// int literal; no flags, width or precision).
func pyPercent(t string, args []pyVal, tmpl bool) (string, bool) {
	var b strings.Builder
	ai := 0
	for i := 0; i < len(t); i++ {
		c := t[i]
		if c != '%' {
			b.WriteByte(c)
			continue
		}
		if i+1 >= len(t) {
			return "", false
		}
		i++
		switch t[i] {
		case '%':
			b.WriteByte('%')
		case 's', 'd', 'i':
			if ai >= len(args) {
				return "", false
			}
			a := args[ai]
			ai++
			txt, ok := a.text()
			if t[i] != 's' && a.k != vInt {
				ok = false // %d of a str is an error; of an unknown, a number
			}
			switch {
			case ok:
				b.WriteString(txt)
			case tmpl && (a.k == vUnk || t[i] != 's' && a.k != vStr): // not bytes (its repr)
				b.WriteString(pyMark)
			default:
				return "", false
			}
		default:
			return "", false
		}
	}
	return b.String(), ai == len(args)
}

// pyFormat is t.format(*pos, **kw) with {}, {N} and {name} fields only.
func pyFormat(t string, pos []pyVal, kw map[string]pyVal, tmpl bool) (string, bool) {
	var b strings.Builder
	auto, manual, next := false, false, 0
	for i := 0; i < len(t); i++ {
		c := t[i]
		switch c {
		case '{':
			if strings.HasPrefix(t[i:], "{{") {
				b.WriteByte('{')
				i++
				continue
			}
			j := strings.IndexByte(t[i:], '}')
			if j < 0 {
				return "", false
			}
			f := t[i+1 : i+j]
			var v pyVal
			switch {
			case f == "":
				if manual || next >= len(pos) {
					return "", false
				}
				auto = true
				v = pos[next]
				next++
			case strings.Trim(f, "0123456789") == "":
				n, err := strconv.Atoi(f)
				if auto || err != nil || n >= len(pos) {
					return "", false
				}
				manual = true
				v = pos[n]
			case isIdentStart(f[0]) && strings.TrimFunc(f, func(r rune) bool { return r < 0x80 && isIdentChar(byte(r)) }) == "":
				var ok bool
				if v, ok = kw[f]; !ok {
					return "", false
				}
			default:
				return "", false
			}
			txt, ok := v.text()
			switch {
			case ok:
				b.WriteString(txt)
			case tmpl && v.k == vUnk: // not bytes (its repr)
				b.WriteString(pyMark)
			default:
				return "", false
			}
			i += j
		case '}':
			if strings.HasPrefix(t[i:], "}}") {
				b.WriteByte('}')
				i++
				continue
			}
			return "", false
		default:
			b.WriteByte(c)
		}
	}
	return b.String(), true
}

// postfix evaluates an atom and its trailers ([key], .get, .join,
// .format).
func (p *pyEnv) postfix(toks []ptok, sc *pyScope, tmpl bool) ([]pyVal, bool) {
	fail := func() ([]pyVal, bool) {
		if tmpl {
			return []pyVal{pyUnk}, true
		}
		return nil, false
	}
	if len(toks) == 0 || !p.charge(len(toks)) {
		return fail()
	}
	var cur []pyVal
	ok := false
	i := 0
	t0 := toks[0]
	switch {
	case t0.k == ptStr:
		for i < len(toks) && toks[i].k == ptStr {
			i++
		}
		cur, ok = p.strs(toks[:i], sc, tmpl)
	case p.which(toks) != "":
		cur, ok = []pyVal{{k: vStr, s: p.which(toks)}}, true
		i = len(toks)
	case p.stdCall(toks, "shlex", "quote"):
		cur, ok = p.shlexQuote(toks[4:len(toks)-1], sc)
		i = len(toks)
	case t0.isVar():
		cur, ok = p.nameVals(t0.s, sc, tmpl)
		i = 1
	case t0.k == ptNum && pyDecimal(t0.s):
		cur, ok = []pyVal{{k: vInt, s: t0.s}}, true
		i = 1
	case t0.op("("), t0.op("["), t0.op("{"):
		c := matchClose(toks, 0)
		if c >= len(toks) {
			return fail()
		}
		cur, ok = p.display(t0.s, toks[1:c], sc, tmpl)
		i = c + 1
	}
	if !ok {
		return fail()
	}
	for i < len(toks) && ok {
		switch {
		case toks[i].op("["):
			c := matchClose(toks, i)
			if c >= len(toks) {
				return fail()
			}
			cur, ok = p.subscript(cur, toks[i+1:c], sc)
			i = c + 1
		case toks[i].op(".") && tokAt(toks, i+1).k == ptName && tokAt(toks, i+2).op("("):
			c := matchClose(toks, i+2)
			if c >= len(toks) {
				return fail()
			}
			cur, ok = p.method(cur, toks[i+1].s, splitTop(toks[i+3:c], ","), sc, tmpl)
			i = c + 1
		default:
			ok = false
		}
	}
	if !ok || len(cur) == 0 || len(cur) > maxPyVals {
		return fail()
	}
	return cur, true
}

// pureModule reports a name bound only by import statements (import M),
// that nothing stores into: M.f(...) is the module's f. Under the
// resolver's -I rule every import is a standard module.
func (p *pyEnv) pureModule(name string) bool {
	return name != "" && p.plainImp[name] > 0 && p.plainImp[name] == p.nbind[name] && !p.bad[name]
}

// stdCall reports toks that are exactly MOD.FN(...) of the standard
// module MOD (import MOD, nothing stores into it, no local module that
// could).
func (p *pyEnv) stdCall(toks []ptok, mod, fn string) bool {
	if len(toks) < 5 || !toks[0].name(mod) || !toks[1].op(".") || !toks[2].name(fn) || !toks[3].op("(") ||
		matchClose(toks, 3) != len(toks)-1 || !p.stdOnly || p.blind || p.dead {
		return false
	}
	return p.plainImp[mod] > 0 && p.plainImp[mod] == p.nbind[mod] && !p.bad[mod]
}

// shlexQuote evaluates shlex.quote(arg) of known strings (as CPython's).
func (p *pyEnv) shlexQuote(arg []ptok, sc *pyScope) ([]pyVal, bool) {
	if len(arg) == 0 || hasTop(arg, func(t ptok) bool { return t.op(",") }) {
		return nil, false
	}
	vs, ok := p.eval(arg, sc, false)
	if !ok {
		return nil, false
	}
	out := make([]pyVal, 0, len(vs))
	for _, v := range vs {
		if v.k != vStr || v.b || strings.Contains(v.s, pyMark) {
			return nil, false
		}
		out = append(out, pyVal{k: vStr, s: pyShlexQuote(v.s)})
	}
	return out, true
}

// pyShlexQuote is Python's shlex.quote.
func pyShlexQuote(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for _, c := range []byte(s) {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("_@%+=:,./-", c) >= 0) {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

// which returns "ssh" when toks are shutil.which("ssh") and shutil is
// the standard module (import shutil, nothing stores into it, no local
// module that could): the guard names a program by its base name (or
// it is None: shutil.which("ssh") or "ssh").
func (p *pyEnv) which(toks []ptok) string {
	if len(toks) != 6 || !toks[0].name("shutil") || !toks[1].op(".") || !toks[2].name("which") || !toks[3].op("(") ||
		toks[4].k != ptStr || !toks[5].op(")") || !p.stdOnly || p.blind || p.dead {
		return ""
	}
	if p.plainImp["shutil"] == 0 || p.plainImp["shutil"] != p.nbind["shutil"] || p.bad["shutil"] {
		return ""
	}
	ps := toks[4].str
	if !ps.ok || ps.fstr || ps.bytes || !pyProgName(ps.val) {
		return ""
	}
	return ps.val
}

// pyProgName reports a plain program name (no path, space or shell
// character).
func pyProgName(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, c := range []byte(s) {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

// strs evaluates adjacent string literals.
func (p *pyEnv) strs(toks []ptok, sc *pyScope, tmpl bool) ([]pyVal, bool) {
	var sets [][]pyVal
	lit := func(s string) { sets = append(sets, []pyVal{{k: vStr, s: s}}) }
	isBytes := toks[0].str.bytes
	for _, t := range toks {
		ps := t.str
		if ps.bytes != isBytes {
			return nil, false // b"a" "b" is a syntax error
		}
		if !ps.ok {
			if !tmpl {
				return nil, false
			}
			lit(pyMark)
			continue
		}
		if !ps.fstr {
			lit(ps.val)
			continue
		}
		for _, part := range ps.parts {
			if part.field == nil {
				lit(part.lit)
				continue
			}
			var vs []pyVal
			ok := !part.bad
			if ok {
				vs, ok = p.eval(part.field, sc, tmpl)
			}
			var txts []pyVal
			for _, v := range vs {
				if v.k == vStr && v.b {
					return nil, false // a bytes value formats as its repr: not even a template
				}
				txt, tok := v.text()
				if !tok {
					ok = false
					break
				}
				txts = append(txts, pyVal{k: vStr, s: txt})
			}
			if !ok {
				if !tmpl {
					return nil, false
				}
				lit(pyMark)
				continue
			}
			sets = append(sets, txts)
		}
	}
	var out []pyVal
	if !pyProduct(sets, maxPyVals, func(c []pyVal) bool {
		var b strings.Builder
		for _, v := range c {
			b.WriteString(v.s)
		}
		out = pyUnion(out, pyVal{k: vStr, s: b.String(), b: isBytes})
		return true
	}) {
		return nil, false
	}
	return out, true
}

// display evaluates a parenthesized expression, a tuple, list, set or
// dict display (inner: what is between the brackets).
func (p *pyEnv) display(open string, inner []ptok, sc *pyScope, tmpl bool) ([]pyVal, bool) {
	tuple := open == "(" && hasTop(inner, func(t ptok) bool { return t.op(",") })
	if open == "(" && !tuple {
		if len(inner) == 0 {
			return []pyVal{{k: vTuple}}, true
		}
		return p.eval(inner, sc, tmpl)
	}
	if hasTop(inner, func(t ptok) bool { return t.name("for") || t.name("async") }) {
		return nil, false // a comprehension
	}
	elems := splitTop(inner, ",")
	if len(elems) > maxPyItems {
		return nil, false
	}
	isDict := open == "{" && (len(elems) == 0 || hasTop(elems[0], func(t ptok) bool { return t.op(":") }) || elems[0][0].op("**"))
	kind := map[string]pyVK{"(": vTuple, "[": vList, "{": vSet}[open]
	// Each element is a set of item sequences (a splat gives several items).
	var sets [][]pyVal // per element: candidates, each a tuple standing for the items it adds
	var keys []pyVal
	for _, e := range elems {
		if len(e) == 0 {
			continue
		}
		if isDict {
			if e[0].op("**") {
				return nil, false
			}
			col := topIdx(e, func(t ptok) bool { return t.op(":") })
			if len(col) == 0 {
				return nil, false
			}
			kv, ok := p.eval(e[:col[0]], sc, false)
			if !ok || len(kv) != 1 || kv[0].k != vStr {
				return nil, false
			}
			keys = append(keys, kv[0])
			sets = append(sets, p.items(e[col[0]+1:], sc, tmpl))
			continue
		}
		if e[0].op("*") {
			vs, ok := p.eval(e[1:], sc, tmpl)
			if !ok {
				return nil, false
			}
			var cands []pyVal
			for _, v := range vs {
				switch v.k {
				case vList, vTuple:
					cands = pyUnion(cands, pyVal{k: vTuple, items: pyItems(v.items)})
				case vUnk:
					cands = pyUnion(cands, pyVal{k: vTuple, items: []pyVal{pyUnk}})
				default:
					return nil, false // a set's order, a string's characters
				}
			}
			sets = append(sets, cands)
			continue
		}
		sets = append(sets, p.items(e, sc, tmpl))
	}
	var out []pyVal
	if !pyProduct(sets, maxPyVals, func(c []pyVal) bool {
		v := pyVal{k: kind}
		if isDict {
			v.k = vDict
			seen := map[string]int{}
			for k, it := range c {
				if j, dup := seen[keys[k].key()]; dup {
					v.items[j] = it.items[0]
					continue
				}
				seen[keys[k].key()] = len(v.keys)
				v.keys = append(v.keys, keys[k])
				v.items = append(v.items, it.items[0])
			}
		} else {
			for _, it := range c {
				v.items = append(v.items, it.items...)
			}
			if len(v.items) > maxPyItems {
				return false
			}
		}
		out = pyUnion(out, v)
		return true
	}) {
		return nil, false
	}
	return out, true
}

// items evaluates one item of a display: its candidates, each wrapped
// in a one-item tuple. An item the resolver cannot evaluate, or a
// mutable container inside another, is an unknown item.
func (p *pyEnv) items(toks []ptok, sc *pyScope, tmpl bool) []pyVal {
	vs, ok := p.eval(toks, sc, tmpl)
	if !ok {
		return []pyVal{{k: vTuple, items: []pyVal{pyUnk}}}
	}
	var out []pyVal
	for _, v := range vs {
		out = pyUnion(out, pyVal{k: vTuple, items: pyItems([]pyVal{v})})
	}
	return out
}

// pyItems replaces mutable containers among items by unknown items.
func pyItems(items []pyVal) []pyVal {
	out := make([]pyVal, len(items))
	for i, it := range items {
		if it.mutable() {
			it = pyUnk
		}
		out[i] = it
	}
	return out
}

// subscript evaluates D[key] of dicts. A key the resolver does not
// know gives any of the values (another key raises KeyError).
func (p *pyEnv) subscript(recv []pyVal, keyToks []ptok, sc *pyScope) ([]pyVal, bool) {
	keys, ok := p.eval(keyToks, sc, false)
	if !ok {
		return pyDictValues(recv, keyToks)
	}
	var out []pyVal
	for _, r := range recv {
		if r.k != vDict {
			return nil, false
		}
		for _, k := range keys {
			if k.k != vStr {
				return nil, false
			}
			v, found := pyDictGet(r, k)
			if !found {
				return nil, false
			}
			out = pyUnion(out, v)
		}
	}
	return out, true
}

// pyDictValues is every value of the dicts recv, for a key the resolver
// does not know (keyToks: not a slice).
func pyDictValues(recv []pyVal, keyToks []ptok) ([]pyVal, bool) {
	if len(keyToks) == 0 || hasTop(keyToks, func(t ptok) bool { return t.op(":") || t.op(",") }) {
		return nil, false
	}
	var out []pyVal
	for _, r := range recv {
		if r.k != vDict {
			return nil, false
		}
		out = pyUnion(out, r.items...)
	}
	return out, len(out) > 0 && len(out) <= maxPyVals
}

func pyDictGet(d pyVal, key pyVal) (pyVal, bool) {
	for i, k := range d.keys {
		if k.s == key.s && k.b == key.b {
			return d.items[i], true
		}
	}
	return pyVal{}, false
}

// method evaluates recv.get(...), sep.join(...), template.format(...).
func (p *pyEnv) method(recv []pyVal, meth string, args [][]ptok, sc *pyScope, tmpl bool) ([]pyVal, bool) {
	var out []pyVal
	switch meth {
	case "get":
		pos, ok := positional(args, false)
		if !ok || len(pos) < 1 || len(pos) > 2 {
			return nil, false
		}
		keys, ok := p.eval(pos[0], sc, false)
		if !ok {
			// D.get(k, d) of a key the resolver does not know: any value, or d.
			if len(pos) < 2 {
				return nil, false
			}
			vals, ok := pyDictValues(recv, pos[0])
			def, dok := p.eval(pos[1], sc, false)
			if !ok || !dok {
				return nil, false
			}
			return pyUnion(vals, def...), true
		}
		for _, r := range recv {
			if r.k != vDict {
				return nil, false
			}
			for _, k := range keys {
				if k.k != vStr {
					return nil, false
				}
				if v, found := pyDictGet(r, k); found {
					out = pyUnion(out, v)
					continue
				}
				if len(pos) < 2 {
					return nil, false // None
				}
				def, ok := p.eval(pos[1], sc, false)
				if !ok {
					return nil, false
				}
				out = pyUnion(out, def...)
			}
		}
	case "join":
		pos, ok := positional(args, false)
		if !ok || len(pos) != 1 {
			return nil, false
		}
		seqs, ok := p.eval(pos[0], sc, tmpl)
		if !ok {
			return nil, false
		}
		for _, r := range recv {
			if r.k != vStr || r.b || strings.Contains(r.s, pyMark) {
				return nil, false
			}
			for _, sq := range seqs {
				if sq.k != vList && sq.k != vTuple {
					return nil, false
				}
				parts := make([]string, len(sq.items))
				n := len(r.s) * len(sq.items)
				for k, it := range sq.items {
					switch {
					case it.k == vStr && !it.b:
						parts[k] = it.s
					case it.k == vUnk && tmpl:
						parts[k] = pyMark
					default:
						return nil, false
					}
					n += len(parts[k])
				}
				if n > maxPyBytes {
					return nil, false
				}
				out = pyUnion(out, pyVal{k: vStr, s: strings.Join(parts, r.s)})
			}
		}
	case "format":
		var sets [][]pyVal
		var names []string // "" for a positional argument
		for _, a := range args {
			if len(a) == 0 {
				continue
			}
			if a[0].op("*") || a[0].op("**") {
				return nil, false
			}
			name := ""
			if len(a) >= 2 && a[0].k == ptName && a[1].op("=") {
				name, a = a[0].s, a[2:]
			}
			vs, ok := p.eval(a, sc, tmpl)
			if !ok {
				return nil, false
			}
			names = append(names, name)
			sets = append(sets, vs)
		}
		for _, r := range recv {
			if r.k != vStr || r.b || strings.Contains(r.s, pyMark) {
				return nil, false
			}
			if !pyProduct(sets, maxPyVals, func(c []pyVal) bool {
				var pos []pyVal
				kw := map[string]pyVal{}
				for k, v := range c {
					if names[k] == "" {
						pos = append(pos, v)
					} else {
						kw[names[k]] = v
					}
				}
				s, ok := pyFormat(r.s, pos, kw, tmpl)
				if ok {
					out = pyUnion(out, pyVal{k: vStr, s: s})
				}
				return ok
			}) {
				return nil, false
			}
		}
	default:
		return nil, false
	}
	return out, len(out) > 0 && len(out) <= maxPyVals
}

// ---------------------------------------------------------------------
// The guard's view

// pyCall is one call in Python program text: its arguments and the
// scope it is in.
type pyCall struct {
	p     *pyEnv
	sc    *pyScope
	args  [][]ptok
	start int // offset of its first argument in the scanned text
}

// callAt returns the call whose "(" ends at offset off of the scanned
// text (nil when there is none: the text there is a string or a
// comment, or p is nil).
func (p *pyEnv) callAt(off int) *pyCall {
	if p == nil {
		return nil
	}
	pa := p.parens[off-1-p.base]
	if pa == nil {
		return nil
	}
	return &pyCall{p: p, sc: pa.sc, args: pa.args}
}

// align maps the elements splitCallArgs found to the call's argument
// tokens; ok is false when the two do not agree (a literal splitCallArgs
// reads differently from Python): nothing is resolved then.
func alignArgs(elems []string, args [][]ptok) ([][]ptok, bool) {
	out := make([][]ptok, len(elems))
	j := 0
	for i, e := range elems {
		et, ok := pyTokens(e)
		if !ok {
			return nil, false
		}
		if len(et) == 0 {
			continue
		}
		for j < len(args) && len(args[j]) == 0 {
			j++
		}
		if j >= len(args) || !tokensEqual(et, args[j]) {
			return nil, false
		}
		out[i] = args[j]
		j++
	}
	for ; j < len(args); j++ {
		if len(args[j]) > 0 {
			return nil, false
		}
	}
	return out, true
}

// argWords evaluates one element of an argument list to the word lists
// it may stand for, each word shell-quoted; nil when it stays
// "$GUARD_ARG".
func (pc *pyCall) argWords(toks []ptok) [][]string {
	p := pc.p
	splat := false
	if len(toks) > 1 && toks[0].op("*") {
		splat, toks = true, toks[1:]
	}
	vs, ok := p.eval(toks, pc.sc, true)
	if !ok {
		return nil
	}
	var out [][]string
	seen := map[string]bool{}
	known := false
	for _, v := range vs {
		var ws []string
		switch {
		case v.k == vUnk, v.k == vInt: // an int argument is an error: nothing runs
			ws = []string{`"$GUARD_ARG"`}
		case v.k == vStr && !splat:
			ws = []string{pyWord(v.s)}
			known = true
		case v.k == vList || v.k == vTuple:
			for _, it := range v.items {
				switch it.k {
				case vStr:
					ws = append(ws, pyWord(it.s))
				case vUnk, vInt:
					ws = append(ws, `"$GUARD_ARG"`)
				default:
					return nil
				}
			}
			known = true
		default:
			return nil
		}
		if k := strings.Join(ws, "\x00"); !seen[k] {
			seen[k] = true
			out = append(out, ws)
		}
	}
	if !known {
		return nil
	}
	return out
}

// pyWord quotes a value as one shell word: single quotes when it is
// known, "$GUARD_ARG" when it is not, double quotes with ${GUARD_ARG}
// for its unknown parts otherwise.
func pyWord(s string) string {
	if !strings.Contains(s, pyMark) {
		return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	}
	if s == pyMark {
		return `"$GUARD_ARG"`
	}
	var b strings.Builder
	b.WriteByte('"')
	for _, c := range []byte(s) {
		switch c {
		case 0:
			b.WriteString("${GUARD_ARG}")
		case '\\', '"', '$', '`':
			b.WriteByte('\\')
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// shellTexts evaluates the first argument of a call that runs a shell
// command line (os.system, subprocess.run(..., shell=True)) to the
// command lines it may be, unknown parts as ${GUARD_ARG}. ok is false
// when it is an argument list or nothing of it is known; whole is true
// when every string literal in it was decoded and every alternative it
// may be is one of texts (the literal the old scan reads is accounted
// for): an alternative nothing of which is known ("..." % n of a %d)
// leaves the old scan of the literal on.
func (pc *pyCall) shellTexts(toks []ptok) (texts []string, whole, ok bool) {
	vs, ok := pc.p.eval(toks, pc.sc, true)
	whole = ok
	for _, t := range toks {
		if t.k == ptStr && !t.str.ok {
			whole = false
		}
	}
	seen := map[string]bool{}
	for _, v := range vs {
		switch v.k {
		case vList, vTuple, vSet, vDict:
			return nil, false, false
		case vStr:
			if strings.Trim(v.s, pyMark+" \t\n") == "" {
				whole = false
				continue
			}
			for i := 1; i < len(v.s); i++ {
				if v.s[i] == 0 && (v.s[i-1] == '\\' || v.s[i-1] == '$') {
					whole = false // \${GUARD_ARG} is no expansion: keep the old scan too
				}
			}
			s := strings.ReplaceAll(v.s, pyMark, "${GUARD_ARG}")
			if !seen[s] {
				seen[s] = true
				texts = append(texts, s)
			}
		default:
			whole = false
		}
	}
	return texts, whole, len(texts) > 0
}

// strictStrings evaluates an argument to the strings it may be (a list
// of strings counts each); ok is false when any part is not known.
func (pc *pyCall) strictStrings(toks []ptok) ([]string, bool) {
	vs, ok := pc.p.eval(toks, pc.sc, false)
	if !ok {
		return nil, false
	}
	var out []string
	for _, v := range vs {
		switch v.k {
		case vStr:
			out = append(out, v.s)
		case vList, vTuple:
			for _, it := range v.items {
				if it.k != vStr {
					return nil, false
				}
				out = append(out, it.s)
			}
		default:
			return nil, false
		}
	}
	return out, len(out) > 0
}

// pyShellCalls evaluates the shell command lines Python program text
// builds for os.system(), subprocess.run(..., shell=True) and the like
// (f-strings, +, .format, %, names): known parts as they are, unknown
// parts as ${GUARD_ARG}. A plain literal is left to the scan of
// interpShellRE (shell: its matches), as in v0.11.1; so is a call
// nothing of whose command line is known. It returns the calls it
// evaluated whole (the old scan of their first literal is not needed).
func (g *guardRun) pyShellCalls(text string, shell [][]int, pe *pyEnv, at func(int), env *evalEnv, depth int) map[int]bool {
	handled := map[int]bool{}
	if pe == nil {
		return handled
	}
	litEnd := map[int]int{}
	for _, m := range shell {
		litEnd[m[0]] = m[1]
	}
	for _, m := range pyShellCallRE.FindAllStringIndex(text, -1) {
		if g.exhausted {
			break
		}
		pc := pe.callAt(m[1])
		if pc == nil || len(pc.args) == 0 {
			continue
		}
		first := pc.args[0]
		if len(first) == 0 || first[0].op("[") || len(first) >= 2 && first[0].k == ptName && first[1].op("=") {
			continue // an argument list, or keywords only
		}
		if e, ok := litEnd[m[0]]; ok && len(first) == 1 && first[0].k == ptStr && !first[0].str.hasFields() &&
			e == pe.base+first[0].off+len(first[0].s) {
			continue // a plain literal: the old scan
		}
		texts, whole, ok := pc.shellTexts(first)
		if !ok {
			continue
		}
		if whole {
			handled[m[0]] = true
		}
		at(m[0])
		for _, s := range texts {
			if g.exhausted {
				break
			}
			g.scriptText(s, nil, env, depth+1)
		}
	}
	return handled
}

// pySends checks the commands Python program text that uses an ssh
// library sends with exec_command, send_command* or send_config* when
// the argument is not a plain literal (the text scan matches those):
// each value it resolves to is matched like a literal of the text scan
// for an unresolved host. A command line of exec_command or
// send_command* with unknown parts (f"nvidia-smi -i {i}") is checked as
// callArgv checks one, ssh "$GUARD_ARG" '<it>': its known program and
// words as they are, an unknown program as a dynamic command. An
// argument nothing of which is known, or any unknown part of what
// send_config* sends (configuration lines), is a dynamic command.
func (g *guardRun) pySends(text string, pe *pyEnv, at func(int), env *evalEnv, depth int) {
	if pe == nil || !sshLibRE.MatchString(text) {
		return
	}
	g.inSend++
	defer func() { g.inSend-- }()
	for _, m := range pySendRE.FindAllStringIndex(text, -1) {
		if g.exhausted || !g.spend(64) {
			return
		}
		pc := pe.callAt(m[1])
		if pc == nil || len(pc.args) == 0 {
			continue
		}
		first := pc.args[0]
		if len(first) >= 2 && first[0].k == ptName && first[1].op("=") {
			first = first[2:] // command=...
		}
		if len(first) == 0 || len(first) == 1 && first[0].k == ptStr && !first[0].str.hasFields() {
			continue
		}
		at(m[0])
		t := &target{label: "?", dynamic: true, kind: tkUnknown}
		if vals, ok := pc.strictStrings(first); ok {
			for _, v := range vals {
				g.matchRules(t, collapse(v), false, "")
			}
			continue
		}
		var tmpls []string
		ok := !strings.HasPrefix(text[m[0]:m[1]], "send_config")
		if ok {
			tmpls, ok = pc.templates(first)
		}
		if !ok {
			last := first[len(first)-1]
			end := min(len(text), pe.base+last.off+len(last.s))
			g.add(finding{kind: findObfuscated, host: t.label, pattern: PatternDynamic, cmd: text[m[0]:end] + ")"})
			continue
		}
		for _, v := range tmpls {
			if g.exhausted {
				return
			}
			if !strings.Contains(v, pyMark) {
				g.matchRules(t, collapse(v), false, "")
				continue
			}
			g.scriptText(`ssh "$GUARD_ARG" `+pyWord(v), nil, env, depth+1)
		}
	}
}

// templates evaluates the command argument of exec_command or
// send_command* to the command lines it may be, unknown parts marked;
// ok is false when one of them is not a string or nothing of it is
// known.
func (pc *pyCall) templates(toks []ptok) ([]string, bool) {
	vs, ok := pc.p.eval(toks, pc.sc, true)
	if !ok {
		return nil, false
	}
	var out []string
	for _, v := range vs {
		if v.k != vStr || strings.Trim(v.s, pyMark+" \t\n") == "" {
			return nil, false
		}
		out = append(out, v.s)
	}
	return out, len(out) > 0
}

// pySrc is Python program text inside the text the guard scans (base:
// its offset there).
type pySrc struct {
	text string
	base int
}

// pyEnvRE are environment variables that change where Python finds
// modules or make it run code from stdin.
var pyEnvRE = regexp.MustCompile(`\bPYTHON(?:PATH|HOME|USERBASE|STARTUP|INSPECT|EXECUTABLE)\b`)

// pyResolver builds the resolver for Python program text: nil (v0.11.1
// behaviour) when src is nil, too large, or not read as CPython reads
// it; blind (no name resolves, literal parts still do) when it uses an
// escape hatch or imports what the guard cannot check (pyModulesOK).
// path is the script file ("": python -c or stdin text); safePath, that
// Python runs it with -I (pySafePath).
func (g *guardRun) pyResolver(src *pySrc, path string, safePath bool) *pyEnv {
	if src == nil || len(src.text) > maxLocalScript || !g.spend(len(src.text)) {
		return nil
	}
	pe := newPyEnv(src.text, src.base, g.spend)
	if pe != nil && !pe.blind && !g.pyModulesOK(pe.imports, path, safePath) {
		pe.blind = true
	}
	if pe != nil {
		pe.stdOnly = true // its imports were checked
	}
	return pe
}

// pyModulesOK reports a program whose imports cannot change its names,
// its builtins or call its functions: Python runs it with -I (pySafePath), so
// neither the script's directory nor the cwd is on sys.path, and each
// import is a module of pyStdlib. Without -I any import may load a
// local file instead, one already there (json.py, or bz2.py that shutil
// imports) or one the program writes before a module is first imported
// (import textwrap after open('textwrap.py', 'w'), or argparse's help
// importing it): a local module the guard read proves nothing. Not when
// the command line sets where Python finds modules, or a script it runs
// may make it read stdin.
func (g *guardRun) pyModulesOK(imps []pyImport, path string, safePath bool) bool {
	if !safePath || pyEnvRE.MatchString(g.raw) {
		return false
	}
	for _, f := range g.scripts {
		if strings.Contains(f.text, "PYTHONINSPECT") {
			return false // a script that runs it may make it read stdin when done
		}
	}
	self := ""
	if path != "" {
		self = strings.TrimSuffix(filepath.Base(path), ".py")
	}
	for _, im := range imps {
		if top := im.top(); top == "" || top == self || !pyStdlib[top] {
			return false // relative, the script itself, a local or installed module
		}
	}
	return true
}

// pySafePath reports python options (up to the script, -c or -m) that
// leave only the installation's directories on sys.path: -I, or -P
// (neither the script's directory nor the cwd) with -E (no PYTHONPATH
// from an environment the guard does not see) and -s (no user site
// directory, which the program could write to). Not PYTHONSAFEPATH: the
// guard cannot tell it is set to a non-empty value.
func pySafePath(args []eword) bool {
	var isolated, safe, noEnv, noUser bool
	for i := 0; i < len(args); i++ {
		w := args[i].text
		if args[i].dynamic || w == "--" || !strings.HasPrefix(w, "-") || strings.HasPrefix(w, "--") {
			break
		}
		end := false
		for j := 1; j < len(w) && !end; j++ {
			switch w[j] {
			case 'I':
				isolated = true
			case 'P':
				safe = true
			case 'E':
				noEnv = true
			case 's':
				noUser = true
			case 'c', 'm':
				return isolated || safe && noEnv && noUser
			case 'W', 'X':
				if j == len(w)-1 {
					i++
				}
				end = true
			}
		}
	}
	return isolated || safe && noEnv && noUser
}

// pyShebangSafe reports a python shebang line whose options pySafePath
// accepts (#!/usr/bin/python3 -I, #!/usr/bin/env -S python3 -I).
func pyShebangSafe(text string) bool {
	if !strings.HasPrefix(text, "#!") {
		return false
	}
	fs := strings.Fields(firstLine(text)[2:])
	k := 0
	if k < len(fs) && filepath.Base(fs[k]) == "env" {
		k++
		if k < len(fs) && fs[k] == "-S" {
			k++
		}
	}
	if k >= len(fs) || interpFamily(filepath.Base(fs[k])) != "python" {
		return false
	}
	var args []eword
	for _, f := range fs[k+1:] {
		args = append(args, eword{text: f})
	}
	return pySafePath(args)
}

// pyInteractive reports python options (args, up to the script or -c)
// that read more code from stdin after the program ran: -i. raw is the
// command line, which may set PYTHONINSPECT.
func pyInteractive(args []eword, raw string) bool {
	if strings.Contains(raw, "PYTHONINSPECT") {
		return true
	}
	for i := 0; i < len(args); i++ {
		w := args[i].text
		if w == "--" || !strings.HasPrefix(w, "-") || strings.HasPrefix(w, "--") {
			break
		}
		for j := 1; j < len(w); j++ {
			c := w[j]
			if c == 'i' {
				return true
			}
			if c == 'c' || c == 'm' || c == 'W' || c == 'X' {
				if j == len(w)-1 && (c == 'W' || c == 'X') {
					i++ // -W VALUE
				}
				if c == 'c' || c == 'm' {
					return false
				}
				break
			}
		}
	}
	return false
}

// pyShebangInteractive reports a python shebang line with -i.
func pyShebangInteractive(text string) bool {
	if !strings.HasPrefix(text, "#!") {
		return false
	}
	fs := strings.Fields(firstLine(text)[2:])
	var args []eword
	for k, f := range fs {
		if k > 0 && strings.HasPrefix(f, "-") {
			args = append(args, eword{text: f})
		}
	}
	return pyInteractive(args, "")
}

// pyInline returns the program text of python -c (or of a script read
// from stdin), as part of text (joinText of the arguments, stdin text
// appended after a newline).
func pyInline(name string, args []eword, text, stdin string) *pySrc {
	if interpFamily(name) != "python" || pyInteractive(args, "") {
		return nil
	}
	off := 0
	for i := 0; i < len(args); i++ {
		w := args[i].text
		if args[i].dynamic {
			return nil
		}
		if w == "-c" || strings.HasPrefix(w, "-") && !strings.HasPrefix(w, "--") && strings.HasSuffix(w, "c") && strings.Trim(w[1:], "bBdEhiIOPqRsSuvx") == "c" {
			if i+1 >= len(args) || args[i+1].dynamic {
				return nil
			}
			off += len(w) + 1
			if src := args[i+1].text; off+len(src) <= len(text) && text[off:off+len(src)] == src {
				return &pySrc{text: src, base: off}
			}
			return nil // offsets the interpFollow matches would not agree with
		}
		if !strings.HasPrefix(w, "-") || w == "-" || w == "--" {
			break
		}
		off += len(w) + 1
		if (w == "-W" || w == "-X") && i+1 < len(args) {
			i++
			off += len(args[i].text) + 1
		}
	}
	if stdin != "" && strings.HasSuffix(text, "\n"+stdin) && interpScriptArg(name, args) < 0 {
		return &pySrc{text: stdin, base: len(text) - len(stdin)}
	}
	return nil
}
