package remote

import (
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"
)

// This file is a small POSIX/bash command-line parser for the guard. It
// is not a shell: it only builds enough structure (pipelines, simple
// commands, words with their quoting and expansions, redirections,
// here-documents) for the guard to see which programs a command line
// runs. Anything it does not understand is a parse error, and the guard
// then falls back to a conservative text scan.

var errShell = errors.New("guard: shell syntax not understood")

// maxShellDepth bounds nesting ($(...), subshells, backticks) so hostile
// input cannot exhaust the stack.
const maxShellDepth = 48

type partKind uint8

const (
	partLit       partKind = iota // literal text
	partParam                     // $name or ${name}
	partDynamic                   // an expansion the guard does not evaluate ($1, ${x:-y}, $((...)))
	partCmdSubst                  // $(...) or `...`
	partProcSubst                 // <(...) or >(...)
)

// wordPart is one piece of a shell word. text is the literal text
// (partLit), the variable name (partParam) or the raw source of the
// expansion (the other kinds).
type wordPart struct {
	kind   partKind
	text   string
	quoted bool // inside quotes or backslash-escaped
	sub    *shScript
}

type shWord struct{ parts []wordPart }

// plain returns the word's text when it is entirely unquoted literal
// text (the only form in which reserved words are recognised).
func (w shWord) plain() (string, bool) {
	var b strings.Builder
	for _, p := range w.parts {
		if p.kind != partLit || p.quoted {
			return "", false
		}
		b.WriteString(p.text)
	}
	return b.String(), true
}

// lit returns the word's text when it has no expansions (quoting allowed).
func (w shWord) lit() (string, bool) {
	var b strings.Builder
	for _, p := range w.parts {
		if p.kind != partLit {
			return "", false
		}
		b.WriteString(p.text)
	}
	return b.String(), true
}

func (w shWord) anyQuoted() bool {
	for _, p := range w.parts {
		if p.quoted {
			return true
		}
	}
	return false
}

// shRedir is one redirection. For here-documents body holds the text
// (read at the next newline); for here-strings target is the word.
type shRedir struct {
	op     string // "<", ">", ">>", ">|", "<>", "<<", "<<-", "<<<", "<&", ">&", "&>", "&>>"
	fd     string // explicit file descriptor digits, "" for the default
	target shWord
	delim  string // here-document delimiter
	// delimQuoted: any part of the delimiter was quoted, so the body is
	// literal; otherwise the shell expands $(...)/`...` in it.
	delimQuoted bool
	body        string
	hasBody     bool
}

type shCmd struct {
	words  []shWord
	redirs []*shRedir
}

// shElem is one element of a pipeline: a simple command or a compound
// (subshell, brace group, case) whose statements are in sub. fn names the
// function a definition (name() body, function name body) defines; the
// element is then its body.
type shElem struct {
	cmd    *shCmd
	sub    *shScript
	redirs []*shRedir // redirections on a compound
	fn     string
}

// shPipeline is a pipeline; off is the byte offset of its first word in
// the parsed source (for "<file>:<line>" locations of followed scripts).
type shPipeline struct {
	elems []shElem
	off   int
}

type shScript struct{ pipes []shPipeline }

type stopKind uint8

const (
	stopEOF   stopKind = iota
	stopParen          // ")" ends the list: subshell, $(...)
	stopBrace          // reserved word "}" ends the list
	stopCase           // ";;", ";&", ";;&" or "esac" ends the list
)

type shParser struct {
	src      string
	pos      int
	depth    int
	heredocs []*shRedir // here-documents whose bodies start after the next newline
	err      error
}

// parseShell parses a command line.
func parseShell(src string) (*shScript, error) {
	return parseShellDepth(src, 0)
}

func parseShellDepth(src string, depth int) (*shScript, error) {
	if depth > maxShellDepth {
		return nil, errShell
	}
	p := &shParser{src: src, depth: depth}
	s := p.script(stopEOF)
	if p.err == nil && p.pos < len(p.src) {
		p.err = errShell
	}
	if p.err != nil {
		return nil, p.err
	}
	p.readHeredocs() // a here-document ended by end of input
	if p.err != nil {
		return nil, p.err
	}
	return s, nil
}

// hasSubst reports whether raw shell text contains a command or process
// substitution the shell would run ($(...), `...`, <(...), >(...)). The
// parser keeps some constructs as opaque text (arithmetic, ${...} operands,
// array assignments, case words and patterns, unquoted here-document
// bodies); when such text holds a substitution, the parser gives up
// (errShell) so the conservative text fallback checks the whole line —
// otherwise a command hidden there would never be evaluated.
func hasSubst(raw string) bool {
	return strings.Contains(raw, "$(") || strings.ContainsRune(raw, '`') ||
		strings.Contains(raw, "<(") || strings.Contains(raw, ">(")
}

// wordHasSubst reports whether a parsed word contains a substitution, as a
// parsed part or inside opaque text.
func wordHasSubst(w shWord) bool {
	for _, part := range w.parts {
		switch part.kind {
		case partCmdSubst, partProcSubst:
			return true
		}
		if hasSubst(part.text) {
			return true
		}
	}
	return false
}

// addSubsts appends the commands of the substitutions in w to s; it
// reports false when w holds a substitution only as opaque text.
func addSubsts(s *shScript, w shWord) bool {
	for _, part := range w.parts {
		switch {
		case part.kind == partCmdSubst || part.kind == partProcSubst:
			if part.sub == nil {
				return false
			}
			s.pipes = append(s.pipes, part.sub.pipes...)
		case hasSubst(part.text):
			return false
		}
	}
	return true
}

func (p *shParser) fail() {
	p.pos = min(p.pos, len(p.src))
	if p.err == nil {
		p.err = errShell
	}
}

func (p *shParser) eof() bool { return p.pos >= len(p.src) }

func (p *shParser) peek() byte {
	if p.pos < len(p.src) {
		return p.src[p.pos]
	}
	return 0
}

func (p *shParser) peekAt(off int) byte {
	if p.pos+off < len(p.src) {
		return p.src[p.pos+off]
	}
	return 0
}

func (p *shParser) has(s string) bool { return strings.HasPrefix(p.src[p.pos:], s) }

// isMeta reports characters that end an unquoted word.
func isMeta(c byte) bool {
	switch c {
	case ' ', '\t', '\r', '\n', ';', '&', '|', '<', '>', '(', ')':
		return true
	}
	return false
}

// isDelim reports whether c (0 = end of input) may follow a reserved word.
func isDelim(c byte) bool { return c == 0 || isMeta(c) }

// skipBlanks skips spaces, tabs and backslash-newline continuations.
func (p *shParser) skipBlanks() {
	for !p.eof() {
		switch c := p.peek(); {
		case c == ' ' || c == '\t' || c == '\r':
			p.pos++
		case c == '\\' && p.peekAt(1) == '\n':
			p.pos += 2
		default:
			return
		}
	}
}

// skipSpace skips blanks and a comment up to (not including) the newline.
func (p *shParser) skipSpace() {
	p.skipBlanks()
	if p.peek() == '#' {
		for !p.eof() && p.peek() != '\n' {
			p.pos++
		}
	}
}

// skipNewlines skips blanks, comments and newlines, reading pending
// here-document bodies at each newline.
func (p *shParser) skipNewlines() {
	for {
		p.skipSpace()
		if p.peek() != '\n' {
			return
		}
		p.pos++
		p.readHeredocs()
	}
}

// reservedAhead reports whether the unquoted reserved word w starts at pos.
func (p *shParser) reservedAhead(w string) bool {
	return p.has(w) && isDelim(p.peekAt(len(w)))
}

// leadReserved are the reserved words that may come before a command on
// the same line (if cmd, then cmd, do cmd, ...).
var leadReserved = map[string]bool{
	"if": true, "then": true, "else": true, "elif": true, "do": true, "while": true, "until": true,
}

// reservedAheadAny reports whether one of the reserved words ws starts at pos.
func (p *shParser) reservedAheadAny(ws map[string]bool) bool {
	for w := range ws {
		if p.reservedAhead(w) {
			return true
		}
	}
	return false
}

func (p *shParser) atStop(stop stopKind) bool {
	switch stop {
	case stopParen:
		return p.peek() == ')'
	case stopBrace:
		return p.reservedAhead("}")
	case stopCase:
		return p.has(";;") || p.has(";&") || p.reservedAhead("esac")
	}
	return false
}

func (p *shParser) script(stop stopKind) *shScript {
	s := &shScript{}
	for p.err == nil {
		p.skipSpace()
		if p.eof() {
			if stop != stopEOF {
				p.fail()
			}
			break
		}
		if p.atStop(stop) {
			break
		}
		switch c := p.peek(); {
		case c == '\n':
			p.pos++
			p.readHeredocs()
			continue
		case c == ';' || (c == '&' && p.peekAt(1) != '>'):
			p.pos++
			continue
		case c == ')' || c == '|':
			p.fail()
			return s
		}
		start := p.pos
		pl := p.pipeline(stop)
		if p.err != nil {
			break
		}
		pl.off = start
		if len(pl.elems) > 0 {
			s.pipes = append(s.pipes, pl)
		}
		p.skipBlanks()
		if p.has("&&") || p.has("||") {
			p.pos += 2
			p.skipNewlines()
		}
	}
	return s
}

func (p *shParser) pipeline(stop stopKind) shPipeline {
	var pl shPipeline
	for p.err == nil {
		p.skipBlanks()
		if p.peek() == '!' && isDelim(p.peekAt(1)) { // negation
			p.pos++
			continue
		}
		el, ok := p.element(stop)
		if p.err != nil {
			break
		}
		if ok {
			pl.elems = append(pl.elems, el)
		}
		p.skipBlanks()
		if p.peek() == '|' && p.peekAt(1) != '|' {
			p.pos++
			if p.peek() == '&' {
				p.pos++
			}
			p.skipNewlines()
			continue
		}
		break
	}
	return pl
}

// element parses one pipeline element. ok is false for an element with
// nothing to run (an arithmetic command, a stop word).
func (p *shParser) element(stop stopKind) (shElem, bool) {
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > maxShellDepth {
		p.fail()
		return shElem{}, false
	}
	p.skipBlanks()
	switch {
	case p.has("(("):
		start := p.pos
		p.skipArith(2)
		if hasSubst(p.src[start:p.pos]) { // (( $(cmd) )) runs cmd
			p.fail()
			return shElem{}, false
		}
		p.redirsOnly()
		return shElem{}, false
	case p.peek() == '(':
		p.pos++
		sub := p.script(stopParen)
		if p.err != nil || p.peek() != ')' {
			p.fail()
			return shElem{}, false
		}
		p.pos++
		return shElem{sub: sub, redirs: p.redirsOnly()}, true
	case p.peek() == '{' && isDelim(p.peekAt(1)):
		p.pos++
		sub := p.script(stopBrace)
		if p.err != nil || !p.reservedAhead("}") {
			p.fail()
			return shElem{}, false
		}
		p.pos++
		return shElem{sub: sub, redirs: p.redirsOnly()}, true
	}
	return p.simple(stop)
}

// redirsOnly parses redirections after a compound command.
func (p *shParser) redirsOnly() []*shRedir {
	var out []*shRedir
	for p.err == nil {
		p.skipBlanks()
		r := p.redirect()
		if r == nil {
			break
		}
		out = append(out, r)
	}
	return out
}

func (p *shParser) simple(stop stopKind) (shElem, bool) {
	cmd := &shCmd{}
	for p.err == nil {
		p.skipBlanks()
		if p.eof() {
			break
		}
		c := p.peek()
		if c == '\n' || c == ';' || c == '|' || c == ')' || (c == '&' && p.peekAt(1) != '>') {
			break
		}
		if len(cmd.words) == 0 && len(cmd.redirs) == 0 && stop == stopBrace && p.reservedAhead("}") {
			break
		}
		if r := p.redirect(); r != nil {
			cmd.redirs = append(cmd.redirs, r)
			continue
		}
		if p.err != nil {
			break
		}
		if c == '(' {
			// name() body: a function definition. The body is analysed
			// as if it ran, which errs on the side of caution.
			if len(cmd.words) == 1 && p.peekAt(1) == ')' {
				p.pos += 2
				p.skipNewlines()
				name, _ := cmd.words[0].lit()
				el, ok := p.element(stop)
				return funcElem(name, el, ok)
			}
			p.fail()
			break
		}
		w := p.word()
		if p.err != nil {
			break
		}
		if len(w.parts) == 0 {
			p.fail()
			break
		}
		cmd.words = append(cmd.words, w)
		if len(cmd.words) != 1 {
			continue
		}
		first, _ := w.plain()
		if leadReserved[first] {
			// do/then/else/... are kept as words of the command after them
			// (run skips them), but a compound command that is only
			// recognised as a first word (case, [[, function), another
			// reserved word or a negation starts a command of its own:
			// `do case $a in ...) ;; esac; done`.
			p.skipBlanks()
			if p.reservedAhead("case") || p.reservedAhead("[[") || p.reservedAhead("function") ||
				p.reservedAhead("!") || p.peek() == '(' || p.reservedAheadAny(leadReserved) {
				return shElem{cmd: cmd}, true
			}
			continue
		}
		switch first {
		case "[[":
			cmd.words = append(cmd.words, p.condWords()...)
		case "case":
			return p.caseClause()
		case "function":
			p.skipBlanks()
			name, _ := p.word().lit()
			p.skipBlanks()
			if p.has("()") {
				p.pos += 2
			}
			p.skipNewlines()
			el, ok := p.element(stop)
			return funcElem(name, el, ok)
		}
	}
	if p.err != nil {
		return shElem{}, false
	}
	if len(cmd.words) == 0 && len(cmd.redirs) == 0 {
		return shElem{}, false
	}
	return shElem{cmd: cmd}, true
}

// funcElem marks el as the body of function name.
func funcElem(name string, el shElem, ok bool) (shElem, bool) {
	if ok {
		el.fn = name
	}
	return el, ok
}

// condWords reads the rest of a [[ ... ]] test, where operators are words.
func (p *shParser) condWords() []shWord {
	var out []shWord
	for p.err == nil {
		p.skipBlanks()
		for p.peek() == '\n' {
			p.pos++
			p.skipBlanks()
		}
		switch {
		case p.eof():
			p.fail()
		case p.reservedAhead("]]"):
			p.pos += 2
			return append(out, shWord{parts: []wordPart{{kind: partLit, text: "]]"}}})
		case strings.IndexByte("&|<>()!;", p.peek()) >= 0:
			start := p.pos
			p.pos++
			if (p.src[start] == '&' || p.src[start] == '|') && p.peek() == p.src[start] {
				p.pos++
			}
			out = append(out, shWord{parts: []wordPart{{kind: partLit, text: p.src[start:p.pos]}}})
		default:
			w := p.word()
			if len(w.parts) == 0 {
				p.fail()
			}
			out = append(out, w)
		}
	}
	return out
}

// caseClause parses "case WORD in (pattern) list ;; ... esac" after the
// "case" word; the lists become one compound element.
func (p *shParser) caseClause() (shElem, bool) {
	p.skipBlanks()
	all := &shScript{}
	// case $(cmd) in … runs cmd: its commands are evaluated as part of the
	// case (a substitution hidden in opaque text cannot be).
	if w := p.word(); len(w.parts) == 0 || !addSubsts(all, w) {
		p.fail()
		return shElem{}, false
	}
	p.skipNewlines()
	if !p.reservedAhead("in") {
		p.fail()
		return shElem{}, false
	}
	p.pos += 2
	for p.err == nil {
		p.skipNewlines()
		if p.eof() {
			p.fail()
			break
		}
		if p.reservedAhead("esac") {
			p.pos += 4
			return shElem{sub: all, redirs: p.redirsOnly()}, true
		}
		if p.peek() == '(' {
			p.pos++
		}
		for p.err == nil { // pattern [| pattern]... )
			p.skipBlanks()
			if p.peek() == ')' {
				p.pos++
				break
			}
			if p.peek() == '|' {
				p.pos++
				continue
			}
			if w := p.word(); len(w.parts) == 0 || !addSubsts(all, w) { // patterns are expanded too
				p.fail()
			}
		}
		body := p.script(stopCase)
		all.pipes = append(all.pipes, body.pipes...)
		switch {
		case p.has(";;&"):
			p.pos += 3
		case p.has(";;"), p.has(";&"):
			p.pos += 2
		}
	}
	return shElem{}, false
}

// skipArith skips an arithmetic expression whose opening parentheses
// (n of them) start at pos.
func (p *shParser) skipArith(n int) {
	p.pos += n
	depth := n
	for !p.eof() {
		switch p.peek() {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				p.pos++
				return
			}
		}
		p.pos++
	}
	p.fail()
}

// redirect parses a redirection at pos, or returns nil when there is none.
func (p *shParser) redirect() *shRedir {
	start := p.pos
	i := p.pos
	for i < len(p.src) && p.src[i] >= '0' && p.src[i] <= '9' {
		i++
	}
	fd := p.src[p.pos:i]
	if i >= len(p.src) || (p.src[i] != '<' && p.src[i] != '>' && !(fd == "" && p.src[i] == '&' && i+1 < len(p.src) && p.src[i+1] == '>')) {
		return nil
	}
	if i+1 < len(p.src) && p.src[i+1] == '(' { // process substitution, not a redirection
		return nil
	}
	p.pos = i
	var op string
	for _, cand := range []string{"<<<", "<<-", "&>>", "<<", "<&", "<>", "&>", ">>", ">&", ">|", "<", ">"} {
		if p.has(cand) {
			op = cand
			break
		}
	}
	p.pos += len(op)
	p.skipBlanks()
	if p.eof() || isMeta(p.peek()) {
		p.pos = start
		p.fail()
		return nil
	}
	r := &shRedir{op: op, fd: fd, target: p.word()}
	if op == "<<" || op == "<<-" {
		var b strings.Builder
		for _, part := range r.target.parts {
			b.WriteString(part.text)
			if part.quoted {
				r.delimQuoted = true
			}
		}
		r.delim = b.String()
		p.heredocs = append(p.heredocs, r)
	}
	return r
}

// readHeredocs reads the bodies of pending here-documents, starting at pos
// (just after a newline). A body runs to end of input when its delimiter
// never appears, as in bash.
func (p *shParser) readHeredocs() {
	pending := p.heredocs
	p.heredocs = nil
	for _, r := range pending {
		var b strings.Builder
		for !p.eof() {
			end := strings.IndexByte(p.src[p.pos:], '\n')
			line := p.src[p.pos:]
			if end >= 0 {
				line = p.src[p.pos : p.pos+end]
				p.pos += end + 1
			} else {
				p.pos = len(p.src)
			}
			check := line
			if r.op == "<<-" {
				check = strings.TrimLeft(check, "\t")
			}
			if check == r.delim {
				break
			}
			b.WriteString(line)
			b.WriteByte('\n')
		}
		r.body, r.hasBody = b.String(), true
		// An unquoted delimiter makes the shell expand the body like a
		// double-quoted string: $(cmd) and `cmd` in it run locally.
		if !r.delimQuoted && hasSubst(r.body) {
			p.fail()
		}
	}
}

// word reads one word at pos (possibly empty when pos is at a metachar).
func (p *shParser) word() shWord {
	var w shWord
	add := func(kind partKind, text string, quoted bool, sub *shScript) {
		if n := len(w.parts); kind == partLit && n > 0 && w.parts[n-1].kind == partLit && w.parts[n-1].quoted == quoted {
			w.parts[n-1].text += text
			return
		}
		w.parts = append(w.parts, wordPart{kind: kind, text: text, quoted: quoted, sub: sub})
	}
	for p.err == nil && !p.eof() {
		c := p.peek()
		switch {
		case (c == '<' || c == '>') && p.peekAt(1) == '(':
			start := p.pos
			p.pos += 2
			sub := p.subscript()
			add(partProcSubst, p.src[start:p.pos], false, sub)
		case c == '(' && len(w.parts) > 0 && p.wordEndsWith(w, "=", "?", "*", "+", "@", "!"):
			// array assignment a=(...) or extglob @(...): keep the raw text,
			// unless it holds a substitution the shell would run.
			start := p.pos
			p.skipArith(1)
			if hasSubst(p.src[start:p.pos]) {
				p.fail()
				return w
			}
			add(partLit, p.src[start:p.pos], false, nil)
		case isMeta(c):
			return w
		case c == '\'':
			end := strings.IndexByte(p.src[p.pos+1:], '\'')
			if end < 0 {
				p.fail()
				return w
			}
			add(partLit, p.src[p.pos+1:p.pos+1+end], true, nil)
			p.pos += end + 2
		case c == '"':
			p.pos++
			n := len(w.parts)
			p.dquote(add)
			if len(w.parts) == n && n == 0 {
				add(partLit, "", true, nil) // "": an empty word, not no word
			}
		case c == '\\':
			switch {
			case p.peekAt(1) == '\n':
				p.pos += 2
			case p.pos+1 >= len(p.src):
				add(partLit, `\`, true, nil)
				p.pos++
			default:
				_, size := utf8.DecodeRuneInString(p.src[p.pos+1:])
				add(partLit, p.src[p.pos+1:p.pos+1+size], true, nil)
				p.pos += 1 + size
			}
		case c == '$':
			p.dollar(add, false)
		case c == '`':
			p.backtick(add, false)
		default:
			start := p.pos
			for !p.eof() {
				c := p.peek()
				if isMeta(c) || c == '\'' || c == '"' || c == '\\' || c == '$' || c == '`' {
					break
				}
				if c == '(' {
					break
				}
				p.pos++
			}
			add(partLit, p.src[start:p.pos], false, nil)
		}
	}
	return w
}

func (p *shParser) wordEndsWith(w shWord, suffixes ...string) bool {
	last := w.parts[len(w.parts)-1]
	if last.kind != partLit || last.quoted {
		return false
	}
	for _, s := range suffixes {
		if strings.HasSuffix(last.text, s) {
			return true
		}
	}
	return false
}

// subscript parses a nested list up to and including the closing ")".
func (p *shParser) subscript() *shScript {
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > maxShellDepth {
		p.fail()
		return nil
	}
	sub := p.script(stopParen)
	if p.err != nil || p.peek() != ')' {
		p.fail()
		return nil
	}
	p.pos++
	return sub
}

type addFunc func(kind partKind, text string, quoted bool, sub *shScript)

// dquote reads a double-quoted string after its opening quote.
func (p *shParser) dquote(add addFunc) {
	for p.err == nil {
		if p.eof() {
			p.fail()
			return
		}
		switch c := p.peek(); c {
		case '"':
			p.pos++
			return
		case '\\':
			n := p.peekAt(1)
			switch n {
			case '\n':
				p.pos += 2
			case '$', '`', '"', '\\':
				add(partLit, string(n), true, nil)
				p.pos += 2
			default:
				add(partLit, `\`, true, nil)
				p.pos++
			}
		case '$':
			p.dollar(add, true)
		case '`':
			p.backtick(add, true)
		default:
			start := p.pos
			for !p.eof() {
				if c := p.peek(); c == '"' || c == '\\' || c == '$' || c == '`' {
					break
				}
				p.pos++
			}
			add(partLit, p.src[start:p.pos], true, nil)
		}
	}
}

func isNameByte(c byte, first bool) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (!first && c >= '0' && c <= '9')
}

func validVarName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isNameByte(s[i], i == 0) {
			return false
		}
	}
	return true
}

// dollar reads an expansion starting at "$".
func (p *shParser) dollar(add addFunc, quoted bool) {
	start := p.pos
	n := p.peekAt(1)
	switch {
	case n == '\'' && !quoted:
		p.pos += 2
		s, ok := p.ansiC()
		if !ok {
			p.fail()
			return
		}
		add(partLit, s, true, nil)
	case n == '"' && !quoted:
		p.pos += 2
		p.dquote(add)
	case p.has("$(("):
		p.pos++
		p.skipArith(2)
		if hasSubst(p.src[start+1 : p.pos]) { // $(( $(cmd) )) runs cmd
			p.fail()
			return
		}
		add(partDynamic, p.src[start:p.pos], quoted, nil)
	case n == '(':
		p.pos += 2
		sub := p.subscript()
		add(partCmdSubst, p.src[start:p.pos], quoted, sub)
	case n == '{':
		p.pos += 2
		depth := 1
		for depth > 0 {
			if p.eof() {
				p.fail()
				return
			}
			switch p.peek() {
			case '{':
				depth++
			case '}':
				depth--
			case '\\':
				if p.pos+1 < len(p.src) {
					p.pos++
				}
			case '\'':
				if !quoted {
					if end := strings.IndexByte(p.src[p.pos+1:], '\''); end >= 0 {
						p.pos += end + 1
					}
				}
			}
			p.pos++
		}
		inner := p.src[start+2 : p.pos-1]
		switch {
		case validVarName(inner):
			add(partParam, inner, quoted, nil)
		case hasSubst(inner): // ${x:-$(cmd)}, ${a[`cmd`]} run cmd
			p.fail()
			return
		default:
			add(partDynamic, p.src[start:p.pos], quoted, nil)
		}
	case isNameByte(n, true):
		p.pos++
		for !p.eof() && isNameByte(p.peek(), false) {
			p.pos++
		}
		add(partParam, p.src[start+1:p.pos], quoted, nil)
	case n != 0 && strings.IndexByte("0123456789@*#?$!-", n) >= 0:
		p.pos += 2
		add(partDynamic, p.src[start:p.pos], quoted, nil)
	default:
		p.pos++
		add(partLit, "$", quoted, nil)
	}
}

// backtick reads `...` command substitution.
func (p *shParser) backtick(add addFunc, quoted bool) {
	start := p.pos
	p.pos++
	var b strings.Builder
	for {
		if p.eof() {
			p.fail()
			return
		}
		c := p.peek()
		if c == '`' {
			p.pos++
			break
		}
		if c == '\\' && p.pos+1 < len(p.src) {
			n := p.src[p.pos+1]
			if n == '`' || n == '\\' || n == '$' || (quoted && n == '"') {
				b.WriteByte(n)
				p.pos += 2
				continue
			}
		}
		b.WriteByte(c)
		p.pos++
	}
	sub, err := parseShellDepth(b.String(), p.depth+1)
	if err != nil {
		p.fail()
		return
	}
	add(partCmdSubst, p.src[start:p.pos], quoted, sub)
}

// ansiC decodes a $'...' string after its opening "$'".
func (p *shParser) ansiC() (string, bool) {
	var b strings.Builder
	for !p.eof() {
		c := p.peek()
		if c == '\'' {
			p.pos++
			return b.String(), true
		}
		if c != '\\' || p.pos+1 >= len(p.src) {
			b.WriteByte(c)
			p.pos++
			continue
		}
		e := p.src[p.pos+1]
		p.pos += 2
		switch e {
		case 'a':
			b.WriteByte('\a')
		case 'b':
			b.WriteByte('\b')
		case 'e', 'E':
			b.WriteByte(0x1b)
		case 'f':
			b.WriteByte('\f')
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case 'v':
			b.WriteByte('\v')
		case 'c':
			if !p.eof() {
				b.WriteByte(p.peek() & 0x1f)
				p.pos++
			}
		case 'x', 'u', 'U':
			max := map[byte]int{'x': 2, 'u': 4, 'U': 8}[e]
			n := p.hexDigits(max)
			if n == "" {
				b.WriteByte('\\')
				b.WriteByte(e)
				continue
			}
			v, _ := strconv.ParseUint(n, 16, 32)
			if e == 'x' {
				b.WriteByte(byte(v))
			} else {
				b.WriteRune(rune(v))
			}
		case '0', '1', '2', '3', '4', '5', '6', '7':
			p.pos--
			j := p.pos
			for j < len(p.src) && j-p.pos < 3 && p.src[j] >= '0' && p.src[j] <= '7' {
				j++
			}
			v, _ := strconv.ParseUint(p.src[p.pos:j], 8, 16)
			b.WriteByte(byte(v))
			p.pos = j
		default: // \\ \' \" \? and unknown escapes
			if !strings.ContainsRune(`\'"?`, rune(e)) {
				b.WriteByte('\\')
			}
			b.WriteByte(e)
		}
	}
	return "", false
}

func (p *shParser) hexDigits(max int) string {
	j := p.pos
	for j < len(p.src) && j-p.pos < max && strings.IndexByte("0123456789abcdefABCDEF", p.src[j]) >= 0 {
		j++
	}
	s := p.src[p.pos:j]
	p.pos = j
	return s
}
