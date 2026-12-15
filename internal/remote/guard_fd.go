package remote

import (
	"fmt"
	"strings"
)

// fdScope is a list of redirections in effect while a local command runs:
// the command's own, or an enclosing compound's ({ ...; } 9<x). ci is the
// command they belong to (nil for a compound).
type fdScope struct {
	redirs []eredir
	ci     *cmdInfo
	// pipe: a pipeline element after the first (staticElems): its
	// standard input is the earlier elements' output, pipeText.
	pipe     bool
	pipeText string
}

// maxFDHops bounds fdText's nesting: a descriptor duplicated from another
// (3<&0), or redirected to a /dev/fd path itself.
const maxFDHops = 8

// whyFDUnknown says why the content of a descriptor is not known.
const whyFDUnknown = "a file descriptor the guard cannot follow"

// whyFDPipe: the descriptor is a pipe from a program whose output the
// guard cannot compute (curl ... | python3 /dev/stdin): like stdin.
const whyFDPipe = "the output of a program the guard cannot compute"

// fdText is what a local command reads from its own descriptor n
// (/dev/fd/N, /proc/self/fd/N, through any spelling: ownFD): the file,
// here-document or here-string the line redirects it to, in the command
// itself, an enclosing compound or an earlier exec (all of whose
// redirections of n may be in effect), or, for 0, the pipeline's output.
// key tells different sources of the same descriptor apart.
func (g *guardRun) fdText(n string) (text string, ok bool, why, key string) {
	return g.fdFind(n, len(g.fdScopes)-1, -1, len(g.execRedirs))
}

// fdFind looks n up in the scopes from scope si (before its redirection
// ri, or all of it when ri < 0) outwards, then in the exec redirections
// before ei.
func (g *guardRun) fdFind(n string, si, ri, ei int) (string, bool, string, string) {
	if n == "" || g.fdDepth >= maxFDHops {
		return "", false, whyFDUnknown, ""
	}
	g.fdDepth++
	defer func() { g.fdDepth-- }()
	innermost := len(g.fdScopes) - 1
	for ; si >= 0; si, ri = si-1, -1 {
		sc := g.fdScopes[si]
		rs := sc.redirs
		if ri < 0 || ri > len(rs) {
			ri = len(rs)
		}
		for i := ri - 1; i >= 0; i-- {
			if setsFD(rs[i], n) {
				// An output redirection is empty only for the command
				// that opens it; in an enclosing compound the line may
				// write to it first (>&9).
				own := si == innermost && sc.ci != nil
				return g.fdSourceOwn(rs[i], own, func(m string) (string, bool, string, string) {
					return g.fdFind(m, si, i, ei)
				})
			}
		}
		if n == "0" && sc.pipe {
			return sc.pipeText, true, "", fmt.Sprintf("pipe %d", si)
		}
		if n == "0" && sc.ci != nil && len(sc.ci.upstream) > 0 {
			in := sc.ci.pipeIn()
			if in.has && in.kind == stStatic {
				return in.text, true, "", fmt.Sprintf("stdin %p", sc.ci)
			}
			return "", false, whyFDPipe, ""
		}
	}
	// exec 9<a ... exec 9<b: any of them may be what is open (one may
	// not have run), so each is read.
	var b strings.Builder
	var keys []string
	found := false
	for i := min(ei, len(g.execRedirs)) - 1; i >= 0; i-- {
		r := g.execRedirs[i]
		if !setsFD(r, n) {
			continue
		}
		text, ok, why, key := g.fdSourceOwn(r, false, func(m string) (string, bool, string, string) {
			return g.fdFind(m, -1, -1, i)
		})
		if !ok && why == whyMissing {
			continue // closed or not opened: an earlier exec's may still be open
		}
		if !ok {
			return "", false, why, ""
		}
		if found && b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
			b.WriteByte('\n')
		}
		b.WriteString(text)
		keys = append(keys, key)
		found = true
	}
	if found {
		return b.String(), true, "", strings.Join(keys, "\x00")
	}
	// Not set by anything the guard follows: the Bash tool's stdin, or a
	// redirection the scopes do not model (done < x, f < x).
	return "", false, whyFDUnknown, ""
}

// fdSource is what a descriptor redirected by r reads; dup looks up the
// descriptor r duplicates (3<&0) as it was before r.
func (g *guardRun) fdSource(r eredir, dup func(string) (string, bool, string, string)) (string, bool, string, string) {
	return g.fdSourceOwn(r, true, dup)
}

func (g *guardRun) fdSourceOwn(r eredir, own bool, dup func(string) (string, bool, string, string)) (string, bool, string, string) {
	key := fmt.Sprintf("%p", r.r)
	switch r.op {
	case "<<", "<<-":
		return r.r.body, true, "", key
	case "<<<":
		if r.dynamic {
			return "", false, "its text is not known before it runs", ""
		}
		return r.target + "\n", true, "", key
	}
	if r.dynamic {
		return "", false, "its name is not known before it runs", ""
	}
	switch r.op {
	case "<&", ">&":
		switch {
		case r.target == "-":
			return "", false, whyMissing, "" // closed
		case r.target != "" && strings.Trim(r.target, "0123456789") == "":
			return dup(r.target)
		case len(r.target) > 1 && strings.Trim(strings.TrimSuffix(r.target, "-"), "0123456789") == "":
			return dup(strings.TrimSuffix(r.target, "-")) // 9<&8-: 8 moved to 9
		}
		if r.op == "<&" {
			return "", false, whyFDUnknown, ""
		}
		if !own {
			return "", false, whyFDUnknown, ""
		}
		return "", true, "", key // >&file: like &>file, emptied
	case ">", ">|", "&>":
		if !own {
			return "", false, whyFDUnknown, "" // written since it was opened, maybe
		}
		return "", true, "", key // emptied when it is opened
	}
	// <, <>, >>, &>>: the file as it is (written earlier on the line, or
	// in the directories a cd may lead to: readLocalWhy).
	text, ok, why := g.readLocalWhy(r.target)
	if !ok {
		return "", false, why, ""
	}
	return text, true, "", key
}

// setsFD reports whether the redirection r opens descriptor n.
func setsFD(r eredir, n string) bool {
	if r.fd != "" {
		f := strings.TrimLeft(r.fd, "0")
		if f == "" {
			f = "0"
		}
		return f == n
	}
	switch r.op {
	case "<", "<<", "<<-", "<<<", "<>", "<&":
		return n == "0"
	case "&>", "&>>":
		return n == "1" || n == "2"
	case ">&":
		if r.target != "" && strings.Trim(r.target, "0123456789-") == "" {
			return n == "1"
		}
		return n == "1" || n == "2"
	}
	return n == "1" // >, >>, >|
}
