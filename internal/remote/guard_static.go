package remote

import (
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// staticKind says whether the output of a command could be computed.
type staticKind uint8

const (
	stUnknown staticKind = iota // depends on files, the network, the remote host...
	stStatic                    // computed
	stDecoder                   // unknown, and passes through a decoder: obfuscation
)

// decoders are programs that turn data into other data; piping their
// unknown output into a shell is how commands are hidden from review.
var decoders = map[string]bool{
	"base64": true, "base32": true, "basenc": true, "openssl": true, "xxd": true, "od": true, "uudecode": true,
	"gzip": true, "gunzip": true, "zcat": true, "bzip2": true, "bunzip2": true, "bzcat": true, "xz": true,
	"unxz": true, "xzcat": true, "lzma": true, "unlzma": true, "zstd": true, "unzstd": true, "zstdcat": true,
	"lz4": true, "unlz4": true, "rev": true, "tr": true, "sed": true, "awk": true, "gawk": true, "mawk": true,
	"perl": true, "python": true, "python2": true, "python3": true, "ruby": true, "node": true, "php": true,
	"iconv": true, "recode": true, "printf": true, "dd": true,
}

// staticScript computes the output of a $(...) script.
// local marks a script that runs on this machine, whose files can be read.
func (g *guardRun) staticScript(s *shScript, env *evalEnv, depth int, local bool) (string, staticKind) {
	if s == nil {
		return "", stUnknown
	}
	var out strings.Builder
	if local {
		defer func(d string) { g.staticDir = d }(g.staticDir)
	}
	for i := range s.pipes {
		pl := &s.pipes[i]
		if local {
			if d, ok := g.staticCd(pl, env, depth); ok {
				g.staticDir = d // $(cd "$(dirname "$0")" && pwd)
				continue
			}
		}
		text, kind := g.staticElems(pl.elems, env, depth, local)
		if kind != stStatic {
			return "", kind
		}
		out.WriteString(text)
	}
	return out.String(), stStatic
}

// staticElems computes the output of a pipeline. With local set, the
// files it reads ("<" redirections, cat FILE) are read (readLocal).
func (g *guardRun) staticElems(elems []shElem, env *evalEnv, depth int, local bool) (string, staticKind) {
	if depth > maxEvalDepth || !g.step() {
		return "", stUnknown
	}
	g.quiet++
	defer func() { g.quiet-- }()
	in, hasIn := "", false
	result := stStatic
	scopes := len(g.fdScopes)
	defer func() { g.fdScopes = g.fdScopes[:scopes] }()
	for k, el := range elems {
		g.fdScopes = g.fdScopes[:scopes]
		if result != stStatic {
			if el.cmd != nil && len(el.cmd.words) > 0 {
				if ws := g.expandWord(el.cmd.words[0], env, nil, depth, true); len(ws) > 0 && decoders[cmdName(ws[0].text)] {
					result = stDecoder
				}
			}
			continue
		}
		if el.sub != nil {
			if local && k > 0 {
				g.fdScopes = append(g.fdScopes, fdScope{pipe: true, pipeText: in}) // echo x | { cat /dev/stdin; }
			}
			out, kind := g.staticScript(el.sub, env, depth+1, local)
			if kind != stStatic {
				result = kind
				continue
			}
			in, hasIn = out, true
			continue
		}
		if local && k > 0 {
			// The words and redirection targets are expanded in the
			// element's process, whose stdin is already the pipe.
			g.fdScopes = append(g.fdScopes, fdScope{pipe: true, pipeText: in})
		}
		var av []eword
		for _, w := range el.cmd.words {
			av = append(av, g.expandWord(w, env, nil, depth, true)...)
		}
		redirs := g.expandRedirs(el.cmd.redirs, env, nil, depth)
		if local {
			g.fdScopes = g.fdScopes[:scopes]
			g.fdScopes = append(g.fdScopes, fdScope{redirs: redirs, pipe: k > 0, pipeText: in}) // cat /dev/fd/9 9<x
		}
		for _, r := range redirs {
			switch r.op {
			case "<<", "<<-":
				in, hasIn = r.r.body, true
			case "<<<":
				in, hasIn = r.target+"\n", true
				if r.dynamic {
					result = stUnknown
				}
			case "<":
				if r.fd != "" && r.fd != "0" {
					continue // not standard input (cat /dev/fd/9 9<x reads it through fdText)
				}
				text, ok := "", false
				if local && !r.dynamic {
					text, ok = g.readLocal(r.target)
				}
				if !ok {
					result = stUnknown
				}
				in, hasIn = text, true
			}
		}
		if result != stStatic {
			continue
		}
		dyn, _ := anyDynamic(av)
		out, ok := "", false
		switch {
		case dyn || len(av) == 0:
		case local && cmdName(av[0].text) == "cat" && len(av) > 1:
			out, ok = g.catLocal(texts(av[1:]))
		case local && av[0].text == "pwd":
			out, ok = g.staticPwd()
		case cmdName(av[0].text) == "dirname":
			out, ok = dirnameOut(texts(av[1:]))
		default:
			out, ok = staticCmd(cmdName(av[0].text), texts(av[1:]), in, hasIn)
		}
		if !ok || len(out) > maxStaticOutput {
			result = stUnknown
			if len(av) > 0 && decoders[cmdName(av[0].text)] {
				result = stDecoder
			}
			continue
		}
		in, hasIn = out, true
	}
	if result != stStatic {
		return "", result
	}
	return in, stStatic
}

// staticCmd runs the few commands whose output depends only on their
// arguments and stdin.
func staticCmd(name string, args []string, in string, hasIn bool) (string, bool) {
	switch name {
	case "echo":
		nl, esc := true, false
		for len(args) > 0 && len(args[0]) > 1 && args[0][0] == '-' && strings.Trim(args[0][1:], "neE") == "" {
			nl = nl && !strings.Contains(args[0], "n")
			esc = strings.Contains(args[0], "e") || (esc && !strings.Contains(args[0], "E"))
			args = args[1:]
		}
		s := strings.Join(args, " ")
		if esc {
			s, _ = unescape(s, true)
		}
		if nl {
			s += "\n"
		}
		return s, true
	case "printf":
		if len(args) == 0 || args[0] == "-v" {
			return "", false
		}
		if args[0] == "--" {
			args = args[1:]
		}
		return printf(args)
	case "cat":
		if (len(args) == 0 || (len(args) == 1 && args[0] == "-")) && hasIn {
			return in, true
		}
	case "tee":
		if hasIn {
			return in, true
		}
	case "true", ":":
		return "", true
	case "rev":
		if len(args) > 0 || !hasIn {
			return "", false
		}
		lines := strings.SplitAfter(in, "\n")
		var b strings.Builder
		for _, l := range lines {
			body := strings.TrimSuffix(l, "\n")
			r := []rune(body)
			for i, j := 0, len(r)-1; i < j; i, j = i+1, j-1 {
				r[i], r[j] = r[j], r[i]
			}
			b.WriteString(string(r))
			if len(body) != len(l) {
				b.WriteByte('\n')
			}
		}
		return b.String(), true
	case "base64", "base32", "basenc", "openssl":
		if !hasIn || !decodeFlag(args) || fileOperand(name, args) {
			return "", false
		}
		if name == "openssl" && !containsAny(args, "base64", "-base64", "-a", "-A") {
			return "", false
		}
		clean := strings.Map(func(r rune) rune {
			if r == ' ' || r == '\n' || r == '\r' || r == '\t' {
				return -1
			}
			return r
		}, in)
		var dec []byte
		var err error
		if name == "base32" || containsAny(args, "--base32") {
			dec, err = base32.StdEncoding.DecodeString(clean)
		} else {
			dec, err = decodeBase64(clean)
		}
		return string(dec), err == nil
	case "xxd":
		if !hasIn || !containsAny(args, "-r", "-rp", "-pr", "-revert") || !containsAny(args, "-p", "-ps", "-plain", "-rp", "-pr", "-postscript") {
			return "", false
		}
		dec, err := hex.DecodeString(strings.Join(strings.Fields(in), ""))
		return string(dec), err == nil
	case "gzip", "gunzip", "zcat", "bzip2", "bunzip2", "bzcat":
		decomp := name == "gunzip" || name == "zcat" || name == "bunzip2" || name == "bzcat" || decodeFlag(args)
		if !hasIn || !decomp || fileOperand(name, args) {
			return "", false
		}
		var r io.Reader
		if strings.HasPrefix(name, "b") {
			r = bzip2.NewReader(strings.NewReader(in))
		} else {
			zr, err := gzip.NewReader(strings.NewReader(in))
			if err != nil {
				return "", false
			}
			r = zr
		}
		var b bytes.Buffer
		if _, err := io.Copy(&b, io.LimitReader(r, maxStaticOutput+1)); err != nil {
			return "", false
		}
		return b.String(), true
	case "tr":
		return trStatic(args, in, hasIn)
	}
	return "", false
}

func containsAny(args []string, want ...string) bool {
	for _, a := range args {
		if contains(want, a) {
			return true
		}
	}
	return false
}

func decodeFlag(args []string) bool {
	for _, a := range args {
		if a == "--decode" || a == "-D" || (strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "d")) {
			return true
		}
	}
	return false
}

// fileOperand reports whether a decoder reads a named file (not stdin).
func fileOperand(name string, args []string) bool {
	for i, a := range args {
		if a == "-" || strings.HasPrefix(a, "-") {
			continue
		}
		if name == "openssl" {
			continue // "openssl base64 -d": subcommand words
		}
		if i > 0 && (args[i-1] == "-w" || args[i-1] == "--wrap") {
			continue
		}
		return true
	}
	return false
}

func decodeBase64(s string) ([]byte, error) {
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(s); err == nil {
			return b, nil
		}
	}
	return base64.StdEncoding.DecodeString(s)
}

// unescape processes echo -e / printf backslash escapes. stop is false
// when \c was seen (output ends there).
func unescape(s string, echo bool) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 >= len(s) {
			b.WriteByte(s[i])
			continue
		}
		i++
		switch c := s[i]; c {
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		case 'r':
			b.WriteByte('\r')
		case 'a':
			b.WriteByte('\a')
		case 'b':
			b.WriteByte('\b')
		case 'f':
			b.WriteByte('\f')
		case 'v':
			b.WriteByte('\v')
		case 'e', 'E':
			b.WriteByte(0x1b)
		case '\\':
			b.WriteByte('\\')
		case 'c':
			return b.String(), false
		case 'x':
			j := i + 1
			for j < len(s) && j-i <= 2 && strings.IndexByte("0123456789abcdefABCDEF", s[j]) >= 0 {
				j++
			}
			if j == i+1 {
				b.WriteString(`\x`)
				continue
			}
			v, _ := strconv.ParseUint(s[i+1:j], 16, 8)
			b.WriteByte(byte(v))
			i = j - 1
		case 'u', 'U':
			max := 4
			if c == 'U' {
				max = 8
			}
			j := i + 1
			for j < len(s) && j-i <= max && strings.IndexByte("0123456789abcdefABCDEF", s[j]) >= 0 {
				j++
			}
			if j == i+1 {
				b.WriteByte('\\')
				b.WriteByte(c)
				continue
			}
			v, _ := strconv.ParseUint(s[i+1:j], 16, 32)
			b.WriteRune(rune(v))
			i = j - 1
		case '0', '1', '2', '3', '4', '5', '6', '7':
			j := i
			if echo && c == '0' { // echo: \0nnn
				j++
			}
			k := j
			for k < len(s) && k-j < 3 && s[k] >= '0' && s[k] <= '7' {
				k++
			}
			v, _ := strconv.ParseUint(s[j:k], 8, 16)
			if k == j {
				v = 0
			}
			b.WriteByte(byte(v))
			i = k - 1
		default:
			b.WriteByte('\\')
			b.WriteByte(c)
		}
	}
	return b.String(), true
}

// printf implements %s %b %d %i %c %% and escapes, reusing the format
// while arguments remain.
func printf(args []string) (string, bool) {
	format, rest := args[0], args[1:]
	var out strings.Builder
	for iter := 0; iter < 64; iter++ {
		used := 0
		for i := 0; i < len(format); i++ {
			c := format[i]
			if c == '\\' {
				j := escapeEnd(format, i)
				s, cont := unescape(format[i:j], false)
				out.WriteString(s)
				if !cont {
					return out.String(), true
				}
				i = j - 1
				continue
			}
			if c != '%' {
				out.WriteByte(c)
				continue
			}
			j := i + 1
			for j < len(format) && strings.IndexByte("-+ #0123456789.", format[j]) >= 0 {
				j++
			}
			if j >= len(format) {
				return "", false
			}
			arg := ""
			if format[j] != '%' && used < len(rest) {
				arg = rest[used]
				used++
			}
			switch format[j] {
			case '%':
				out.WriteByte('%')
			case 's':
				out.WriteString(arg)
			case 'b':
				s, _ := unescape(arg, true)
				out.WriteString(s)
			case 'd', 'i':
				if arg == "" {
					arg = "0"
				}
				if _, err := strconv.ParseInt(arg, 0, 64); err != nil {
					return "", false
				}
				out.WriteString(arg)
			case 'c':
				if arg != "" {
					_, size := utf8.DecodeRuneInString(arg)
					out.WriteString(arg[:size])
				}
			default:
				return "", false
			}
			i = j
		}
		rest = rest[used:]
		if used == 0 || len(rest) == 0 {
			break
		}
	}
	return out.String(), true
}

// escapeEnd returns the index just past the backslash escape at s[i].
func escapeEnd(s string, i int) int {
	if i+1 >= len(s) {
		return len(s)
	}
	hexd, n := "0123456789abcdefABCDEF", 0
	switch c := s[i+1]; {
	case c == 'x':
		n = 2
	case c == 'u':
		n = 4
	case c == 'U':
		n = 8
	case c >= '0' && c <= '7':
		j := i + 1
		for j < len(s) && j-(i+1) < 3 && s[j] >= '0' && s[j] <= '7' {
			j++
		}
		return j
	default:
		return i + 2
	}
	j := i + 2
	for j < len(s) && j-(i+2) < n && strings.IndexByte(hexd, s[j]) >= 0 {
		j++
	}
	return j
}

// trStatic implements tr SET1 SET2 and tr -d SET with ranges.
func trStatic(args []string, in string, hasIn bool) (string, bool) {
	if !hasIn {
		return "", false
	}
	del := false
	if len(args) > 0 && args[0] == "-d" {
		del, args = true, args[1:]
	}
	if (del && len(args) != 1) || (!del && len(args) != 2) {
		return "", false
	}
	set1, ok1 := trSet(args[0])
	if !ok1 {
		return "", false
	}
	if del {
		return strings.Map(func(r rune) rune {
			if contains(set1, string(r)) {
				return -1
			}
			return r
		}, in), true
	}
	set2, ok2 := trSet(args[1])
	if !ok2 || len(set2) == 0 {
		return "", false
	}
	m := map[string]string{}
	for i, s := range set1 {
		m[s] = set2[min(i, len(set2)-1)]
	}
	var b strings.Builder
	for _, r := range in {
		if v, ok := m[string(r)]; ok {
			b.WriteString(v)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String(), true
}

func trSet(s string) ([]string, bool) {
	if strings.Contains(s, "[:") {
		return nil, false
	}
	r := []rune(s)
	var out []string
	for i := 0; i < len(r); i++ {
		if i+2 < len(r) && r[i+1] == '-' && r[i+2] >= r[i] {
			for c := r[i]; c <= r[i+2]; c++ {
				out = append(out, string(c))
			}
			i += 2
			continue
		}
		out = append(out, string(r[i]))
	}
	return out, len(out) <= 1024
}

// braceExpand performs bash brace expansion ({a,b}, {1..4}, {01..08},
// {a..e}) on an unquoted word, up to 256 results.
func braceExpand(s string) []string {
	out := braceExpandN(s, 256)
	if len(out) == 0 {
		return []string{s}
	}
	return out
}

func braceExpandN(s string, limit int) []string {
	for i := 0; i < len(s); i++ {
		if s[i] != '{' || (i > 0 && s[i-1] == '$') {
			continue
		}
		depth, j := 0, i
		var commas []int
		for ; j < len(s); j++ {
			switch s[j] {
			case '{':
				depth++
			case '}':
				depth--
			case ',':
				if depth == 1 {
					commas = append(commas, j)
				}
			}
			if depth == 0 {
				break
			}
		}
		if j >= len(s) {
			return []string{s}
		}
		pre, body, post := s[:i], s[i+1:j], s[j+1:]
		var alts []string
		if len(commas) > 0 {
			start := i + 1
			for _, c := range commas {
				alts = append(alts, s[start:c])
				start = c + 1
			}
			alts = append(alts, s[start:j])
		} else if seq := seqExpand(body, limit); seq != nil {
			alts = seq
		} else {
			continue
		}
		var out []string
		tails := braceExpandN(post, limit) // once, so nesting stays linear
		for _, a := range alts {
			for _, head := range braceExpandN(a, limit) {
				for _, tail := range tails {
					if len(out) >= limit {
						return out
					}
					out = append(out, pre+head+tail)
				}
			}
		}
		return out
	}
	return []string{s}
}

var seqRE = regexp.MustCompile(`^(-?\d+|[A-Za-z])\.\.(-?\d+|[A-Za-z])(?:\.\.(-?\d+))?$`)

func seqExpand(body string, limit int) []string {
	m := seqRE.FindStringSubmatch(body)
	if m == nil {
		return nil
	}
	step := 1
	if m[3] != "" {
		step, _ = strconv.Atoi(m[3])
		if step < 0 {
			step = -step
		}
		if step == 0 {
			step = 1
		}
	}
	a, errA := strconv.Atoi(m[1])
	b, errB := strconv.Atoi(m[2])
	var out []string
	if errA == nil && errB == nil {
		width := 0
		if (len(m[1]) > 1 && m[1][0] == '0') || (len(m[2]) > 1 && m[2][0] == '0') {
			width = max(len(m[1]), len(m[2]))
		}
		for n := a; len(out) < limit; {
			v := strconv.Itoa(n)
			for len(v) < width {
				v = "0" + v
			}
			out = append(out, v)
			if n == b {
				break
			}
			if a < b {
				n += step
				if n > b {
					break
				}
			} else {
				n -= step
				if n < b {
					break
				}
			}
		}
		return out
	}
	if errA == nil || errB == nil {
		return nil
	}
	ca, cb := m[1][0], m[2][0]
	for c := int(ca); len(out) < limit; {
		out = append(out, string(rune(c)))
		if c == int(cb) {
			break
		}
		if ca < cb {
			c += step
			if c > int(cb) {
				break
			}
		} else {
			c -= step
			if c < int(cb) {
				break
			}
		}
	}
	return out
}

var base64TokenRE = regexp.MustCompile(`[A-Za-z0-9+/_-]{8,}={0,2}`)

// scanBase64 decodes base64-looking literals in a remote command and
// checks the decoded text: a dangerous command hidden in base64 is a
// bypass attempt whether or not it is piped straight into a shell.
func (g *guardRun) scanBase64(t *target, text string) {
	for n, tok := range base64TokenRE.FindAllString(text, 64) {
		if n >= 32 {
			return
		}
		if strings.Contains(tok, "/") && strings.Count(tok, "/") > 2 { // a path, not data
			continue
		}
		dec, err := decodeBase64(tok)
		if err != nil || len(dec) < 4 || !printableASCII(dec) {
			continue
		}
		g.matchRules(t, collapse(string(dec)), false, " (base64)")
	}
}

func printableASCII(b []byte) bool {
	letters := 0
	for _, c := range b {
		switch {
		case c == '\n' || c == '\t' || c == '\r':
		case c < 0x20 || c > 0x7e:
			return false
		case (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z'):
			letters++
		}
	}
	return letters >= 2
}
