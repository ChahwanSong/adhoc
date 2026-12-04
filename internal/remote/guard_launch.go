package remote

import (
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Launchers that run shell text the guard can extract (plan v0.10 Task 1,
// D1): vim's -c/+/--cmd commands, the vim script files it sources (-S,
// -u, :source) and the Ex commands it reads on stdin (ex -s, vim -es),
// and tmux, whose send-keys and paste-buffer type text into a pane
// (possibly an SSH window) and whose new-window, split-window, run-shell,
// ... run a shell command.

// vimLaunchers are the vi-family editors whose startup commands may run a
// shell.
var vimLaunchers = setOf("vi", "vim", "nvim", "view", "ex", "rvim", "rview", "gvim", "vimdiff")

// vimCommands returns the editor commands given on a vi-family command
// line: -c CMD, --cmd CMD and +CMD (not a bare + or +N line number).
func vimCommands(args []eword) []eword {
	var out []eword
	for i := 0; i < len(args); i++ {
		a := args[i].text
		switch {
		case (a == "-c" || a == "--cmd") && i+1 < len(args):
			i++
			out = append(out, args[i])
		case a == "--":
			return out
		case strings.HasPrefix(a, "+") && len(a) > 1 && !isDigits(a[1:]):
			out = append(out, eword{text: a[1:], dynamic: args[i].dynamic, obfusc: args[i].obfusc})
		}
	}
	return out
}

// vimScriptFiles returns the vim script files a vi-family command line
// sources: -S FILE (Session.vim without one) and -u FILE (not NONE, NORC
// or DEFAULTS).
func vimScriptFiles(args []eword) []eword {
	var out []eword
	for i := 0; i < len(args); i++ {
		a := args[i].text
		switch {
		case a == "--":
			return out
		case a == "-S":
			if i+1 < len(args) && !strings.HasPrefix(args[i+1].text, "-") {
				i++
				out = append(out, args[i])
			} else {
				out = append(out, eword{text: "Session.vim"})
			}
		case a == "-u" && i+1 < len(args):
			i++
			if v := args[i].text; v != "NONE" && v != "NORC" && v != "DEFAULTS" {
				out = append(out, args[i])
			}
		case a == "-c" || a == "--cmd":
			i++
		}
	}
	return out
}

// vimExMode reports whether a vi-family command line reads Ex commands on
// stdin when it is not a terminal (ex, vim -e/-E/-es/-Es).
func vimExMode(name string, args []eword) bool {
	if name == "ex" {
		return true
	}
	for _, a := range args {
		switch a.text {
		case "--":
			return false
		case "-e", "-E", "-es", "-Es":
			return true
		}
	}
	return false
}

var (
	// :!cmd, :r !cmd, :w !cmd, :%!cmd, :silent !cmd (the rest of the line
	// is the shell's, | included).
	vimBangRE = regexp.MustCompile(`^\s*:*\s*(?:sil(?:ent)?!?\s*)?(?:[%.$,0-9'<>]*\s*)?(?:(?:r(?:ead)?|w(?:rite)?)\s*)?!(.*)$`)
	// system("cmd"), systemlist(...), jobstart(...), termopen(...), and
	// the shell commands of Lua/Python interfaces: os.execute("cmd"),
	// io.popen("cmd"), os.system("cmd").
	vimSystemRE = regexp.MustCompile(`\b(?:system|systemlist|jobstart|termopen|os\.execute|io\.popen|os\.system|os\.popen)\s*\(\s*(['"])(.*?)['"]`)
	// system(["ssh", "host", "cmd"]): an argument list.
	vimSystemListRE = regexp.MustCompile(`\b(?:system|systemlist|jobstart|termopen)\s*\(\s*\[([^\]]*)\]`)
	// :terminal [++opts] cmd
	vimTermRE = regexp.MustCompile(`^\s*:*\s*ter(?:minal)?!?\s+(?:\+\+\S+\s+)*(.+)$`)
	// :execute EXPR runs the string EXPR evaluates to as a command.
	vimExecRE = regexp.MustCompile(`^\s*:*\s*exe(?:cute)?\s+(.+?)\s*$`)
	// :source FILE, :so! FILE
	vimSourceRE = regexp.MustCompile(`^\s*:*\s*so(?:u|ur|urc|urce)?!?\s+(\S+)\s*$`)
	// a quoted vim string: '...' ('' is a quote) or "..." (backslash escapes)
	vimStringRE = regexp.MustCompile(`^\s*(?:'((?:[^']|'')*)'|"((?:[^"\\]|\\.)*)")`)
)

// vimRun is what editor commands do that the guard checks: the shell
// command lines they run, the files they write (:w FILE, :saveas FILE),
// and whether they run something the guard cannot extract (:execute of
// an expression, system() of a variable, keys it cannot follow).
type vimRun struct {
	shell  []string
	writes []string
	opaque bool
}

// vimShellText returns the shell command lines an editor command runs
// ("" entries are possible: :w! writes, it starts no command).
func vimShellText(cmd string) []string {
	var r vimRun
	vimAnalyze(cmd, 0, &r)
	return r.shell
}

var (
	// :w[rite][!] [>>] FILE, :sav[eas][!] FILE, :up[date][!] FILE,
	// :wq[!] FILE, :x[it][!] FILE, :exi[t][!] FILE (after a range).
	vimWriteRE = regexp.MustCompile(`^\s*:*\s*[%.$,0-9'<>]*\s*(?:w(?:r(?:i(?:te?)?)?)?|sav(?:e(?:as?)?)?|up(?:d(?:a(?:te?)?)?)?|wq|x(?:it?)?|exi(?:t)?)!?(?:\s*>>\s*|\s+)([^!|\s][^|\s]*)`)
	// :e[dit][!] FILE, :sp[lit], :vs[plit], :new, :vne[w], :tabe[dit],
	// :tabnew, :bad[d] FILE: a file opened for editing.
	vimEditRE = regexp.MustCompile(`^\s*:*\s*(?:e(?:d(?:it?)?)?|sp(?:l(?:it?)?)?|vs(?:p(?:l(?:it?)?)?)?|new|vne(?:w)?|tabe(?:d(?:it?)?)?|tabnew|bad(?:d)?)!?\s+(?:\+\S*\s+)?([^!|\s][^|\s]*)`)
	// :norm[al][!] {keys}: the rest of the line is keys.
	vimNormalRE = regexp.MustCompile(`^\s*:*\s*[%.$,0-9'<>]*\s*norm(?:al?)?!?\s+(.*)$`)
	// feedkeys("keys")
	vimFeedkeysRE = regexp.MustCompile(`\bfeedkeys\s*\(`)
	// Functions that run something: when nothing could be extracted from
	// such a line, the guard cannot tell what runs.
	vimRunRE = regexp.MustCompile(`\b(?:system|systemlist|jobstart|termopen|feedkeys|os\.execute|io\.popen|os\.system|os\.popen)\s*\(`)
)

// vimModifiers are Ex command modifiers (full name, shortest
// abbreviation) that may precede a command: `:silent! keepalt !cmd`.
var vimModifiers = []struct {
	full string
	min  int
}{
	{"silent", 3}, {"noautocmd", 3}, {"keepalt", 5}, {"keepjumps", 5}, {"keepmarks", 3}, {"keeppatterns", 5},
	{"lockmarks", 3}, {"unsilent", 3}, {"verbose", 4}, {"vertical", 4}, {"horizontal", 3}, {"botright", 2},
	{"topleft", 2}, {"aboveleft", 3}, {"belowright", 3}, {"leftabove", 5}, {"rightbelow", 6}, {"tab", 3},
	{"confirm", 4}, {"hide", 3}, {"noswapfile", 3}, {"sandbox", 3}, {"legacy", 3}, {"vim9cmd", 4},
	{"browse", 3}, {"filter", 4},
}

// stripVimModifiers removes the Ex command modifiers (and their counts,
// bangs and :filter's pattern) at the start of cmd.
func stripVimModifiers(cmd string) string {
	for n := 0; n < 16; n++ {
		s := strings.TrimLeft(cmd, " \t:")
		s = strings.TrimLeft(s, "0123456789") // :3verbose, :2tab
		end := 0
		for end < len(s) && (s[end] >= 'a' && s[end] <= 'z' || s[end] >= '0' && s[end] <= '9') {
			end++
		}
		word, rest := s[:end], s[end:]
		mod := ""
		for _, m := range vimModifiers {
			if len(word) >= m.min && strings.HasPrefix(m.full, word) {
				mod = m.full
				break
			}
		}
		if mod == "" {
			return cmd
		}
		if strings.HasPrefix(rest, "!") && (len(rest) == 1 || rest[1] == ' ' || rest[1] == '\t') {
			rest = rest[1:] // :silent! cmd (not :silent !cmd, a shell command)
		}
		if rest != "" && rest[0] != ' ' && rest[0] != '\t' && rest[0] != '!' {
			return cmd // a longer word: not this modifier
		}
		if mod == "filter" {
			rest = strings.TrimLeft(strings.TrimPrefix(rest, "!"), " \t")
			if rest != "" && !isNameByte(rest[0], false) {
				if j := strings.IndexByte(rest[1:], rest[0]); j >= 0 {
					rest = rest[j+2:]
				} else {
					rest = ""
				}
			} else if j := strings.IndexAny(rest, " \t"); j >= 0 {
				rest = rest[j:]
			} else {
				rest = ""
			}
		}
		cmd = rest
	}
	return cmd
}

// vimKeyNames are key notations in :normal and feedkeys() strings.
var vimKeyNames = strings.NewReplacer(`\<CR>`, "\r", `\<cr>`, "\r", `<CR>`, "\r", `<cr>`, "\r", `\<Enter>`, "\r",
	`<Enter>`, "\r", `\<NL>`, "\n", `<NL>`, "\n", `\<Return>`, "\r", `<Return>`, "\r", `\<Esc>`, "\x1b",
	`<Esc>`, "\x1b", `\<esc>`, "\x1b", `<esc>`, "\x1b")

// vimKeysEx returns the Ex command lines normal-mode keys enter: each ":"
// up to the next Enter (or Escape, or the end), and a "!!" filter
// (":.!cmd"). Text typed in insert mode may yield extra lines; they only
// add checks.
func vimKeysEx(keys string) []string {
	keys = vimKeyNames.Replace(keys)
	var out []string
	for i := 0; i < len(keys); i++ {
		var start int
		switch {
		case keys[i] == ':':
			start = i + 1
		case keys[i] == '!' && i+1 < len(keys) && keys[i+1] == '!':
			start = i + 2
		default:
			continue
		}
		end := start
		for end < len(keys) && keys[end] != '\r' && keys[end] != '\n' && keys[end] != '\x1b' {
			end++
		}
		cmd := keys[start:end]
		if keys[i] == '!' {
			cmd = ".!" + cmd
		}
		out = append(out, cmd)
		i = end
	}
	return out
}

// vimAnalyze collects what the editor command line cmd runs into r.
func vimAnalyze(cmd string, depth int, r *vimRun) {
	for _, m := range vimSystemRE.FindAllStringSubmatch(cmd, -1) {
		r.shell = append(r.shell, m[2])
	}
	for _, m := range vimSystemListRE.FindAllStringSubmatch(cmd, -1) {
		if argv, ok := vimStrings(m[1], ","); ok {
			quoted := make([]string, len(argv))
			for i, a := range argv {
				quoted[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
			}
			r.shell = append(r.shell, strings.Join(quoted, " "))
		}
	}
	for _, loc := range vimFeedkeysRE.FindAllStringIndex(cmd, -1) {
		keys, ok := vimStrings(vimStringRE.FindString(cmd[loc[1]:]), ".")
		if !ok || depth >= 3 {
			r.opaque = true
			continue
		}
		for _, ex := range vimKeysEx(strings.Join(keys, "")) {
			vimAnalyze(ex, depth+1, r)
		}
	}
	for start := 0; start <= len(cmd); {
		seg := cmd[start:]
		rest := stripVimModifiers(seg)
		off := len(seg) - len(rest)
		wm := vimWriteRE.FindStringSubmatch(rest)
		if m := vimBangRE.FindStringSubmatch(rest); m != nil && wm == nil {
			r.shell = append(r.shell, m[1])
			return
		}
		if m := vimTermRE.FindStringSubmatch(rest); m != nil {
			r.shell = append(r.shell, m[1])
			return
		}
		if m := vimNormalRE.FindStringSubmatch(rest); m != nil {
			if depth >= 3 {
				r.opaque = true
				return
			}
			for _, ex := range vimKeysEx(m[1]) {
				vimAnalyze(ex, depth+1, r)
			}
			return
		}
		if m := vimExecRE.FindStringSubmatch(rest); m != nil {
			if parts, ok := vimStrings(m[1], "."); ok && depth < 3 {
				vimAnalyze(strings.Join(parts, ""), depth+1, r)
				return
			}
			r.opaque = true
		}
		if wm != nil {
			r.writes = append(r.writes, wm[1]) // :w! FILE writes FILE; it runs no command
		}
		if em := vimEditRE.FindStringSubmatch(rest); em != nil {
			// :e FILE opens FILE for a later :w / :wq, like a FILE operand
			r.writes = append(r.writes, em[1])
		}
		i := strings.IndexByte(rest, '|')
		if i < 0 {
			break
		}
		start += off + i + 1
	}
	if len(r.shell) == 0 && vimRunRE.MatchString(cmd) {
		r.opaque = true
	}
}

// vimStrings parses a sequence of quoted vim strings separated by sep
// ("." or ".." concatenation, "," in a list). ok is false when anything
// else (a variable, a function call) is in it.
func vimStrings(expr, sep string) ([]string, bool) {
	var out []string
	rest := strings.TrimSpace(expr)
	for rest != "" {
		m := vimStringRE.FindStringSubmatch(rest)
		if m == nil {
			return nil, false
		}
		if strings.HasPrefix(strings.TrimSpace(rest), "'") {
			out = append(out, strings.ReplaceAll(m[1], "''", "'"))
		} else {
			s, err := strconv.Unquote(`"` + m[2] + `"`)
			if err != nil {
				s = m[2]
			}
			out = append(out, s)
		}
		rest = strings.TrimSpace(rest[len(m[0]):])
		if rest == "" {
			break
		}
		switch {
		case sep == "." && strings.HasPrefix(rest, ".."):
			rest = rest[2:]
		case strings.HasPrefix(rest, sep):
			rest = rest[len(sep):]
		default:
			return nil, false
		}
	}
	return out, len(out) > 0
}

// vimLaunch evaluates what a vi-family command line runs: the shell
// commands of its -c/--cmd/+ commands, of the vim script files it sources
// (-S, -u, :source FILE), of the keys it reads from a -s file and of the
// Ex commands it reads on stdin, as typed commands, and the files their
// :w FILE / :saveas FILE commands write (protected guard inputs, flow
// Claude config). Lines from which no shell command can be extracted but
// that name a remote tool (a Lua or Perl interface, string building) get
// the conservative text scan; lines that run something the guard cannot
// extract (:execute of an expression) get the unknown-script policy.
func (g *guardRun) vimLaunch(name string, args []eword, ci *cmdInfo, env *evalEnv, depth int) {
	defer g.withVia("run by " + name)()
	if env != nil {
		// VIMINIT / EXINIT set on the command line are Ex commands run
		// at startup, like -c.
		for _, k := range []string{"VIMINIT", "EXINIT"} {
			if v, ok := env.vars[k]; ok {
				g.vimLines(strings.Join(v.vals, " "), v.dynamic, false, k, nil, env, depth)
			}
		}
	}
	for _, c := range vimCommands(args) {
		g.vimLines(c.text, c.dynamic, c.obfusc, name+" -c", nil, env, depth)
	}
	for _, f := range vimScriptFiles(args) {
		g.vimSource(f, false, env, depth)
	}
	if !vimExMode(name, args) {
		// -s FILE: normal-mode keys (in Ex mode -s means silent).
		for _, f := range optArgs(args, []string{"-s"}, nil) {
			g.vimSource(f, true, env, depth)
		}
	}
	if vimExMode(name, args) && ci != nil {
		if in := ci.stdin(); in.has {
			if in.kind == stStatic {
				g.vimLines(in.text, false, false, name+" (stdin)", nil, env, depth)
			} else {
				g.unknownScript()
			}
		}
	}
}

// vimCmd is an editor command line and the line of the file it is on.
type vimCmd struct {
	line int
	text string
}

// vimLines evaluates vim command lines (frame: the vim script file they
// come from, nil for a typed command).
func (g *guardRun) vimLines(text string, dyn, obf bool, shown string, frame *scriptFrame, env *evalEnv, depth int) {
	lines := strings.Split(text, "\n")
	cmds := make([]vimCmd, len(lines))
	for i, l := range lines {
		cmds[i] = vimCmd{line: i + 1, text: l}
	}
	residual := g.vimCmds(cmds, dyn, obf, frame, env, depth)
	if frame == nil {
		frame = &scriptFrame{shown: shown}
	}
	for i := range lines {
		if !residual[i] {
			lines[i] = ""
		}
	}
	frame.text = strings.Join(lines, "\n")
	g.textScan(frame)
}

// vimKeyLines evaluates the Ex commands normal-mode keys from a -s file
// enter (frame: that file), and text-scans the file.
func (g *guardRun) vimKeyLines(text string, frame *scriptFrame, env *evalEnv, depth int) {
	var cmds []vimCmd
	for i, l := range strings.Split(text, "\n") {
		for _, ex := range vimKeysEx(l) {
			cmds = append(cmds, vimCmd{line: i + 1, text: ex})
		}
	}
	g.vimCmds(cmds, false, false, frame, env, depth)
	frame.text = text
	g.textScan(frame)
}

// vimCmds evaluates editor command lines: the shell commands they run as
// typed commands, the files they write as writes. It reports, per line,
// whether nothing was extracted from it (the residual for the text scan).
func (g *guardRun) vimCmds(cmds []vimCmd, dyn, obf bool, frame *scriptFrame, env *evalEnv, depth int) []bool {
	residual := make([]bool, len(cmds))
	for i, c := range cmds {
		if g.exhausted {
			break
		}
		if frame != nil {
			frame.line = c.line
		}
		if m := vimSourceRE.FindStringSubmatch(c.text); m != nil {
			g.vimSource(eword{text: m[1], dynamic: dyn || strings.ContainsAny(m[1], "$%#<`")}, false, env, depth)
			continue
		}
		var r vimRun
		vimAnalyze(c.text, 0, &r)
		found := false
		for _, sh := range r.shell {
			if strings.TrimSpace(sh) == "" {
				continue
			}
			found = true
			g.nestedScript([]eword{{text: sh, dynamic: dyn, obfusc: obf}}, nil, env, depth)
		}
		for _, w := range r.writes {
			g.checkWriteTargets([]writeTarget{{w: eword{text: w, dynamic: dyn || strings.ContainsAny(w, "$%#<`")},
				cmd: strings.TrimSpace(c.text)}})
		}
		if r.opaque && !found {
			g.unknownScript()
		}
		residual[i] = !found
	}
	return residual
}

// vimSource follows a vim script file a command line sources (keys: a
// -s file of normal-mode keys).
func (g *guardRun) vimSource(w eword, keys bool, env *evalEnv, depth int) {
	if w.dynamic {
		g.unknownScript()
		return
	}
	cands, known := g.execCandidates(w.text)
	if !known {
		g.unknownScript()
	}
	for _, abs := range cands {
		r := g.readExec(abs)
		switch r.kind {
		case readMissing:
			continue
		case readText, readScan:
		default:
			g.unknownScript()
			continue
		}
		real := r.real
		if real == "" {
			real = abs
		}
		if g.onStack(real) || len(g.scripts) >= maxScriptDepth {
			if !g.onStack(real) {
				f := &scriptFrame{abs: real, path: abs, shown: g.shownScript(w.text, abs), text: r.text, line: 1}
				g.withFrame(f, func() { g.textScan(f) })
			}
			continue
		}
		g.followed++
		f := &scriptFrame{abs: real, path: abs, shown: g.shownScript(w.text, abs), line: 1}
		text := r.text
		g.withFrame(f, func() {
			if keys {
				g.vimKeyLines(text, f, env, depth+1)
			} else {
				g.vimLines(text, false, false, f.shown, f, env, depth+1)
			}
		})
	}
}

// tmuxValueFlags are, per tmux command, the flags that take a value.
var tmuxValueFlags = map[string]string{
	"send-keys":      "Nct",
	"new-session":    "ceFfnstxy",
	"new-window":     "ceFnt",
	"split-window":   "ceFltp",
	"respawn-pane":   "cet",
	"respawn-window": "cet",
	"run-shell":      "cdt",
	"display-popup":  "bcdehsSTtwxy",
	"if-shell":       "t",
	"set-buffer":     "bnt",
	"paste-buffer":   "bst",
	"load-buffer":    "bt",
}

// tmuxAliases maps tmux's short command names to the long ones.
var tmuxAliases = map[string]string{
	"send": "send-keys", "new": "new-session", "neww": "new-window", "splitw": "split-window",
	"respawnp": "respawn-pane", "respawnw": "respawn-window", "run": "run-shell", "popup": "display-popup",
	"if": "if-shell", "setb": "set-buffer", "pasteb": "paste-buffer", "loadb": "load-buffer",
	// The others of tmux 3.4 (the self-protection rules name them).
	"attach": "attach-session", "bind": "bind-key", "breakp": "break-pane", "capturep": "capture-pane",
	"clearhist": "clear-history", "clock": "clock-mode", "confirm": "confirm-before", "deleteb": "delete-buffer",
	"detach": "detach-client", "display": "display-message", "displayp": "display-panes", "find": "find-window",
	"has": "has-session", "joinp": "join-pane", "killp": "kill-pane", "killw": "kill-window", "last": "last-window",
	"lastp": "last-pane", "linkw": "link-window", "ls": "list-sessions", "lsb": "list-buffers", "lsc": "list-clients",
	"lscm": "list-commands", "lsk": "list-keys", "lsp": "list-panes", "lsw": "list-windows", "lock": "lock-server",
	"lockc": "lock-client", "locks": "lock-session", "menu": "display-menu", "movep": "move-pane", "movew": "move-window",
	"next": "next-window", "nextl": "next-layout", "pipep": "pipe-pane", "prev": "previous-window",
	"prevl": "previous-layout", "refresh": "refresh-client", "rename": "rename-session", "renamew": "rename-window",
	"resizep": "resize-pane", "resizew": "resize-window", "rotatew": "rotate-window", "saveb": "save-buffer",
	"selectl": "select-layout", "selectp": "select-pane", "selectw": "select-window", "set": "set-option",
	"setenv": "set-environment", "setw": "set-window-option", "show": "show-options", "showb": "show-buffer",
	"showenv": "show-environment", "showmsgs": "show-messages", "showw": "show-window-options", "source": "source-file",
	"start": "start-server", "suspendc": "suspend-client", "swapp": "swap-pane", "swapw": "swap-window",
	"switchc": "switch-client", "unbind": "unbind-key", "unlinkw": "unlink-window", "wait": "wait-for",
}

// tmuxCommandNames are tmux 3.4's commands: tmux accepts any unique
// prefix of one ("send-ke" is send-keys).
var tmuxCommandNames = []string{
	"attach-session", "bind-key", "break-pane", "capture-pane", "choose-buffer", "choose-client",
	"choose-tree", "clear-history", "clear-prompt-history", "clock-mode", "command-prompt",
	"confirm-before", "copy-mode", "customize-mode", "delete-buffer", "detach-client", "display-menu",
	"display-message", "display-panes", "display-popup", "find-window", "has-session", "if-shell",
	"join-pane", "kill-pane", "kill-server", "kill-session", "kill-window", "last-pane", "last-window",
	"link-window", "list-buffers", "list-clients", "list-commands", "list-keys", "list-panes",
	"list-sessions", "list-windows", "load-buffer", "lock-client", "lock-server", "lock-session",
	"move-pane", "move-window", "new-session", "new-window", "next-layout", "next-window",
	"paste-buffer", "pipe-pane", "previous-layout", "previous-window", "refresh-client",
	"rename-session", "rename-window", "resize-pane", "resize-window", "respawn-pane",
	"respawn-window", "rotate-window", "run-shell", "save-buffer", "select-layout", "select-pane",
	"select-window", "send-keys", "send-prefix", "server-access", "set-buffer", "set-environment",
	"set-hook", "set-option", "set-window-option", "show-buffer", "show-environment", "show-hooks",
	"show-messages", "show-options", "show-prompt-history", "show-window-options", "source-file",
	"split-window", "start-server", "suspend-client", "swap-pane", "swap-window", "switch-client",
	"unbind-key", "unlink-window", "wait-for",
}

// tmuxCommand resolves a tmux command name as tmux does: an exact name or
// alias, else the one command it is a unique prefix of ("" when none).
func tmuxResolve(name string) string {
	if long, ok := tmuxAliases[name]; ok {
		return long
	}
	match := ""
	for _, c := range tmuxCommandNames {
		if c == name {
			return c
		}
		if strings.HasPrefix(c, name) {
			if match != "" {
				return "" // ambiguous: tmux refuses it
			}
			match = c
		}
	}
	return match
}

// tmuxFlags parses getopt-style flags (clusters allowed; a flag in value
// takes the rest of its cluster or the next word). It returns the
// positional words and the flags seen with their values.
func tmuxFlags(args []eword, value string) (pos []eword, opts map[byte]eword) {
	opts = map[byte]eword{}
	i := 0
	for i < len(args) {
		a := args[i]
		t := a.text
		if a.dynamic || t == "-" || !strings.HasPrefix(t, "-") {
			break
		}
		i++
		if t == "--" {
			break
		}
		for j := 1; j < len(t); j++ {
			c := t[j]
			if strings.IndexByte(value, c) < 0 {
				opts[c] = eword{}
				continue
			}
			v := eword{text: t[j+1:], dynamic: a.dynamic}
			if v.text == "" && i < len(args) {
				v = args[i]
				i++
			}
			opts[c] = v
			break
		}
	}
	return args[min(i, len(args)):], opts
}

// splitTmuxCommands splits a tmux command sequence at ";" words (written
// \; or ';' in the shell) and at a ";" ending a word.
func splitTmuxCommands(args []eword) [][]eword {
	var out [][]eword
	var cur []eword
	for _, a := range args {
		switch {
		case a.text == ";":
			out, cur = append(out, cur), nil
		case strings.HasSuffix(a.text, ";") && !strings.HasSuffix(a.text, `\;`) && !a.dynamic:
			a.text = strings.TrimSuffix(a.text, ";")
			out, cur = append(out, append(cur, a)), nil
		default:
			cur = append(cur, a)
		}
	}
	return append(out, cur)
}

// tmuxLaunch evaluates a tmux command line: the global -c shell command,
// then each command of the sequence.
//
// On adhoc's own tmux server (tmuxServer, with CheckOptions.Self) the
// commands that drive it also get the self-protection rules (tmuxSelf).
func (g *guardRun) tmuxLaunch(args []eword, ci *cmdInfo, env *evalEnv, depth int) {
	rest, opts := tmuxFlags(args, "cfLST")
	if c, ok := opts['c']; ok && c.text != "" {
		g.nestedScript([]eword{c}, nil, env, depth)
	}
	srv := g.tmuxServer(opts, ci, env)
	defer func(old serverKind) { g.tmuxCur = old }(g.tmuxCur)
	g.tmuxCur = srv
	if srv == srvAdhoc && hasKey(opts, 'C') {
		g.selfFind(PatternSelfTmux, "control mode", "tmux "+joinText(args))
	}
	if srv == srvAdhoc && len(rest) == 0 && !hasKey(opts, 'V') && !hasKey(opts, 'C') && !hasKey(opts, 'c') {
		// No command is new-session, which attaches a client.
		g.selfFind(PatternSelfTmux, "attaching a client to it", "tmux "+joinText(args))
	}
	for _, cmd := range splitTmuxCommands(rest) {
		if g.exhausted {
			return
		}
		g.tmuxCommand(cmd, env, depth)
	}
}

// tmuxInnerText evaluates tmux command text the server itself runs
// (if-shell, run-shell -C).
func (g *guardRun) tmuxInnerText(text string, env *evalEnv, depth int) {
	g.scriptText("tmux "+text, nil, env, depth)
}

// tmuxBuffer is what the command line put in a tmux paste buffer.
type tmuxBuffer struct {
	text    string
	known   bool // false: loaded from a file or stdin
	dynamic bool
}

// tmuxCommand evaluates one tmux command.
func (g *guardRun) tmuxCommand(cmd []eword, env *evalEnv, depth int) {
	if len(cmd) == 0 {
		return
	}
	name := ""
	if !cmd[0].dynamic {
		name = tmuxResolve(cmd[0].text)
	}
	if g.tmuxCur == srvAdhoc {
		g.tmuxSelf(name, cmd)
	}
	// What the server runs (shell commands, panes, if-shell's tmux
	// commands) has this server in its TMUX.
	defer func(old serverKind) { g.tmuxInner = old }(g.tmuxInner)
	if g.tmuxCur != 0 {
		g.tmuxInner = g.tmuxCur
	}
	value, known := tmuxValueFlags[name]
	if !known {
		// Anything else: the text scan when it names a remote tool, and
		// every vendor's dangerous patterns (the text may reach a pane).
		text := joinText(cmd)
		if remoteToolRE.MatchString(text) {
			g.fallback(text)
		}
		g.matchRules(unknownTarget(), collapse(text), false, "")
		return
	}
	pos, opts := tmuxFlags(cmd[1:], value)
	switch name {
	case "send-keys":
		g.tmuxSendKeys(pos, opts, env, depth)
	case "set-buffer":
		if len(pos) == 0 {
			return
		}
		key := opts['b'].text
		b := g.tmuxBuffers[key]
		if !hasKey(opts, 'a') {
			b = tmuxBuffer{known: true}
		}
		b.text += pos[0].text
		b.dynamic = b.dynamic || pos[0].dynamic
		g.setTmuxBuffer(key, b)
		// Whatever pane it is pasted into later may be an SSH session.
		g.matchRules(unknownTarget(), collapse(pos[0].text), false, "")
	case "load-buffer":
		g.setTmuxBuffer(opts['b'].text, tmuxBuffer{})
	case "paste-buffer":
		b, ok := g.tmuxBuffers[opts['b'].text]
		if !ok {
			b = tmuxBuffer{} // set by an earlier command: unknown
		}
		text := b.text
		if !hasKey(opts, 'r') {
			text = strings.ReplaceAll(text, "\n", "\r") // pasted lines end with Enter
		}
		g.tmuxType(opts['t'], []eword{{text: text, dynamic: b.dynamic}}, true, !b.known, env, depth)
	case "if-shell":
		if len(pos) > 0 {
			g.nestedScript(pos[:1], nil, env, depth)
		}
		for _, c := range pos[min(1, len(pos)):] {
			// The other arguments are tmux commands.
			g.tmuxInnerText(c.text, env, depth+1)
		}
	case "run-shell":
		if _, isTmux := opts['C']; isTmux {
			for _, c := range pos {
				g.tmuxInnerText(c.text, env, depth+1)
			}
			return
		}
		g.nestedScript(pos, nil, env, depth)
	default:
		g.nestedScript(pos, nil, env, depth)
	}
}

func (g *guardRun) setTmuxBuffer(key string, b tmuxBuffer) {
	if g.tmuxBuffers == nil {
		g.tmuxBuffers = map[string]tmuxBuffer{}
	}
	g.tmuxBuffers[key] = b
	if key != "" {
		g.tmuxBuffers[""] = b // the most recent buffer is pasted by default
	}
}

// withVia names the launcher whose text is evaluated until the returned
// function runs (reasons quote "run by vim: `...`").
func (g *guardRun) withVia(v string) func() {
	old := g.via
	if old == "" {
		g.via = v
	}
	return func() { g.via = old }
}

func unknownTarget() *target { return &target{label: "?", dynamic: true, kind: tkUnknown} }

// tmuxSendKeys evaluates the text send-keys types (tmuxType).
func (g *guardRun) tmuxSendKeys(pos []eword, opts map[byte]eword, env *evalEnv, depth int) {
	if _, copyMode := opts['X']; copyMode {
		// A copy-mode command; copy-pipe and pipe run their shell
		// command (the first argument after the name) as a child of the
		// tmux server.
		if len(pos) > 1 && copyPipeCommand(pos[0]) {
			g.nestedScript(pos[1:2], nil, env, depth)
		}
		return
	}
	if _, hex := opts['H']; hex {
		// Key codes in hex: decoded into the text they type.
		var b strings.Builder
		dyn := false
		for _, a := range pos {
			v, err := strconv.ParseUint(a.text, 16, 32)
			if err != nil || a.dynamic || v > utf8.MaxRune {
				dyn = true
				b.WriteString(a.text)
				continue
			}
			b.WriteRune(rune(v))
		}
		g.tmuxType(opts['t'], []eword{{text: b.String(), dynamic: dyn}}, true, false, env, depth)
		return
	}
	g.tmuxType(opts['t'], pos, hasKey(opts, 'l'), false, env, depth)
}

// tmuxType evaluates text typed into the tmux pane tgt (send-keys,
// paste-buffer): as a command typed locally, and, into an adhoc SSH window
// (-t ssh-<host>, or a pane that may be one: tmuxSSHTarget), as a command
// on that host; into any other pane (which may run ssh too) the text is
// matched against every vendor's dangerous patterns. Line editing keys are
// applied (keyEditor), one editor per pane for the whole check, so text
// split across send-keys commands (in one tmux sequence or in separate
// tmux invocations) is checked as the line it adds up to. Keys whose
// effect depends on the pane (history, completion, yank) and text the
// guard cannot know make it ask for an SSH window.
func (g *guardRun) tmuxType(tgt eword, args []eword, literal, unknown bool, env *evalEnv, depth int) {
	t := g.tmuxSSHTarget(tgt)
	e := g.tmuxEditor(tmuxPaneKey(tgt, t))
	from := len(e.lines)
	tmuxFeed(e, args, literal)
	text := e.view(from)
	if t != nil && (unknown || e.unsure) {
		cmd := collapse(text)
		if unknown {
			cmd = "tmux paste-buffer (buffer set earlier)"
		}
		g.add(finding{kind: findOpaque, host: t.label, pattern: PatternPaneKeys, cmd: cmd,
			note: "typed into tmux pane " + sanitizeText(tgt.text)})
	}
	if strings.TrimSpace(text) == "" {
		return
	}
	pane := "tmux pane"
	if tgt.text != "" {
		pane += " " + tgt.text
	}
	defer g.withVia("typed into " + pane)()
	g.scriptText(text, nil, env, depth+1)
	if t != nil {
		if e.dynamic && g.critical(t) {
			g.add(finding{kind: findObfuscated, host: t.label, pattern: PatternDynamic, cmd: collapse(text)})
		}
		g.scriptText(text, t, env, depth+1)
		return
	}
	g.matchRules(unknownTarget(), collapse(text), false, "")
}

// tmuxPaneKey names the pane text is typed into, for its line editor: the
// inventory host of an adhoc SSH window (however the target is spelled),
// else the target as written.
func tmuxPaneKey(tgt eword, t *target) string {
	if t != nil && t.known && !t.dynamic {
		return "host:" + t.host.Name
	}
	return "pane:" + tgt.text
}

// tmuxEditor is the line editor of the pane key for this check.
func (g *guardRun) tmuxEditor(key string) *keyEditor {
	if g.tmuxPanes == nil {
		g.tmuxPanes = map[string]*keyEditor{}
	}
	e, ok := g.tmuxPanes[key]
	if !ok {
		e = &keyEditor{}
		g.tmuxPanes[key] = e
	}
	return e
}

func hasKey(m map[byte]eword, c byte) bool {
	_, ok := m[c]
	return ok
}

// tmuxSendKeysText is the text send-keys types: its arguments run through
// a line editor (keyEditor), key names (unless literal) looked up as tmux
// does (case-insensitively, 0xNN key codes, C-/M-/S- modifiers). It
// returns every line state the keys produce, one per line; unsure is true
// when a key's effect cannot be known (history, completion, yank, Escape).
func tmuxSendKeysText(args []eword, literal bool) (text string, dynamic, unsure bool) {
	var e keyEditor
	tmuxFeed(&e, args, literal)
	return e.text(), e.dynamic, e.unsure
}

// tmuxFeed types send-keys arguments into the line editor e.
func tmuxFeed(e *keyEditor, args []eword, literal bool) {
	for _, a := range args {
		e.dynamic = e.dynamic || a.dynamic
		if !literal {
			// tmux looks the word up as a key name however the shell
			// quoted it.
			if k, ok := tmuxKey(a.text); ok {
				e.key(k)
				continue
			}
		}
		e.typeText(a.text)
	}
}

// Editing actions of keys typed into a shell's line editor.
type keyAction uint8

const (
	keyNone     keyAction = iota // types nothing (F-keys, C-l)
	keyText                      // types keyEditor text
	keyEnter                     // ends the line
	keyAbandon                   // C-c: abandons the line
	keyBack                      // BSpace, C-h
	keyDelete                    // DC, C-d
	keyLeft                      // Left, C-b
	keyRight                     // Right, C-f
	keyHome                      // Home, C-a
	keyEnd                       // End, C-e
	keyKillBack                  // C-u
	keyKillFwd                   // C-k
	keyKillWord                  // C-w
	keyTab                       // Tab: a blank, or completion mid-word
	keyUnsure                    // history, yank, Escape, Meta: unknown effect
)

type tmuxKeyT struct {
	act  keyAction
	text string
}

// tmuxNamedKeys maps tmux key names (lower case) to their action.
var tmuxNamedKeys = map[string]keyAction{
	"enter": keyEnter, "kpenter": keyEnter, "space": keyText, "tab": keyTab, "btab": keyUnsure,
	"bspace": keyBack, "dc": keyDelete, "delete": keyDelete, "left": keyLeft, "right": keyRight,
	"home": keyHome, "end": keyEnd, "up": keyUnsure, "down": keyUnsure, "escape": keyUnsure,
	"pageup": keyUnsure, "pgup": keyUnsure, "ppage": keyUnsure, "pagedown": keyUnsure, "pgdn": keyUnsure,
	"npage": keyUnsure, "insert": keyUnsure, "ic": keyUnsure, "any": keyNone,
}

// tmuxCtrlKeys maps a control character to its editing action.
func ctrlAction(c byte) keyAction {
	switch c {
	case '\r', '\n':
		return keyEnter
	case 0x03:
		return keyAbandon
	case 0x08, 0x7f:
		return keyBack
	case 0x04:
		return keyDelete
	case 0x02:
		return keyLeft
	case 0x06:
		return keyRight
	case 0x01:
		return keyHome
	case 0x05:
		return keyEnd
	case 0x15:
		return keyKillBack
	case 0x0b:
		return keyKillFwd
	case 0x17:
		return keyKillWord
	case '\t':
		return keyTab
	case 0x0c, 0x1a, 0x07, 0x0f, 0x1c:
		return keyNone // clear screen, suspend, bell, ...
	}
	return keyUnsure
}

// tmuxKey looks a send-keys argument up as a tmux key name: ok is false
// for an argument that is typed as text.
func tmuxKey(name string) (tmuxKeyT, bool) {
	if name == "" {
		return tmuxKeyT{}, false
	}
	if utf8.RuneCountInString(name) == 1 {
		return tmuxKeyT{}, false // a single character types itself
	}
	lower := strings.ToLower(name)
	if act, ok := tmuxNamedKeys[lower]; ok {
		if act == keyText {
			return tmuxKeyT{act: keyText, text: " "}, true
		}
		return tmuxKeyT{act: act}, true
	}
	if strings.HasPrefix(lower, "0x") {
		v, err := strconv.ParseUint(lower[2:], 16, 32)
		if err != nil || v > utf8.MaxRune {
			return tmuxKeyT{act: keyUnsure}, true
		}
		r := rune(v)
		if r < 0x20 || r == 0x7f {
			return tmuxKeyT{act: ctrlAction(byte(r))}, true
		}
		return tmuxKeyT{act: keyText, text: string(r)}, true
	}
	if lower[0] == 'f' && len(lower) <= 3 && isDigits(lower[1:]) {
		return tmuxKeyT{act: keyNone}, true // F1 .. F12
	}
	if strings.HasPrefix(lower, "kp") && len(lower) == 3 {
		return tmuxKeyT{act: keyText, text: lower[2:]}, true // KP0, KP/, ...
	}
	// Modifiers: C-x, M-x, S-x (any case, combinable), ^x.
	mods, base := "", name
	for len(base) > 2 && base[1] == '-' && strings.ContainsRune("cmsCMS", rune(base[0])) {
		mods += strings.ToLower(base[:1])
		base = base[2:]
	}
	if mods == "" && len(base) == 2 && base[0] == '^' {
		mods, base = "c", base[1:]
	}
	if mods == "" {
		return tmuxKeyT{}, false
	}
	if strings.Contains(mods, "m") {
		return tmuxKeyT{act: keyUnsure}, true
	}
	if strings.Contains(mods, "c") {
		if len(base) == 1 {
			c := base[0] | 0x20 // lower case
			switch {
			case c >= 'a' && c <= 'z':
				return tmuxKeyT{act: ctrlAction(c - 'a' + 1)}, true
			case base[0] == '?':
				return tmuxKeyT{act: keyBack}, true
			}
		}
		if k, ok := tmuxKey(base); ok && k.act == keyEnter {
			return k, true
		}
		return tmuxKeyT{act: keyUnsure}, true
	}
	// S- only: the base key, shifted.
	if k, ok := tmuxKey(base); ok {
		return k, true
	}
	if utf8.RuneCountInString(base) == 1 {
		return tmuxKeyT{act: keyText, text: strings.ToUpper(base)}, true
	}
	return tmuxKeyT{act: keyUnsure}, true
}

// keyEditor applies typed text and editing keys to a line buffer like a
// shell's line editor. Every state of a line that is ended, abandoned or
// killed is kept, so the guard checks whatever may have been run.
type keyEditor struct {
	lines   []string
	buf     []rune
	cur     int
	unsure  bool
	dynamic bool // text the guard could not resolve was typed
}

func (e *keyEditor) typeText(s string) {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			e.key(tmuxKeyT{act: ctrlAction(byte(r))})
			continue
		}
		e.insert(string(r))
	}
}

func (e *keyEditor) insert(s string) {
	rs := []rune(s)
	e.buf = append(e.buf[:e.cur], append(rs, e.buf[e.cur:]...)...)
	e.cur += len(rs)
}

// keep records the current line state.
func (e *keyEditor) keep() {
	if strings.TrimSpace(string(e.buf)) != "" {
		e.lines = append(e.lines, string(e.buf))
	}
}

func (e *keyEditor) key(k tmuxKeyT) {
	switch k.act {
	case keyText:
		e.insert(k.text)
	case keyEnter, keyAbandon:
		e.keep()
		e.buf, e.cur = nil, 0
	case keyBack:
		if e.cur > 0 {
			e.buf = append(e.buf[:e.cur-1], e.buf[e.cur:]...)
			e.cur--
		}
	case keyDelete:
		if e.cur < len(e.buf) {
			e.buf = append(e.buf[:e.cur], e.buf[e.cur+1:]...)
		}
	case keyLeft:
		e.cur = max(e.cur-1, 0)
	case keyRight:
		e.cur = min(e.cur+1, len(e.buf))
	case keyHome:
		e.cur = 0
	case keyEnd:
		e.cur = len(e.buf)
	case keyKillBack:
		e.keep()
		e.buf, e.cur = e.buf[e.cur:], 0
	case keyKillFwd:
		e.keep()
		e.buf = e.buf[:e.cur]
	case keyKillWord:
		e.keep()
		i := e.cur
		for i > 0 && e.buf[i-1] == ' ' {
			i--
		}
		for i > 0 && e.buf[i-1] != ' ' {
			i--
		}
		e.buf, e.cur = append(e.buf[:i], e.buf[e.cur:]...), i
	case keyTab:
		if e.cur > 0 && e.buf[e.cur-1] != ' ' && e.buf[e.cur-1] != '\t' {
			e.unsure = true // completion
		}
		e.insert("\t")
	case keyUnsure:
		e.unsure = true
	}
}

// text is every line state, newline-separated, the current line last.
func (e *keyEditor) text() string {
	e.keep()
	return strings.Join(e.lines, "\n")
}

// view is the line states kept since index from, then the current line
// (not yet ended), newline-separated; e is not changed.
func (e *keyEditor) view(from int) string {
	out := append([]string(nil), e.lines[min(from, len(e.lines)):]...)
	if strings.TrimSpace(string(e.buf)) != "" {
		out = append(out, string(e.buf))
	}
	return strings.Join(out, "\n")
}

// tmuxSSHTarget resolves a send-keys target that names, or may name, an
// adhoc SSH window. tmux resolves a window name exactly ("=ssh-gpu1"), as
// an fnmatch pattern ("ssh-*") or as a unique prefix ("ssh-gp"), after an
// optional "session:" and before a ".pane" suffix. A name that is (a
// prefix of) exactly one inventory host resolves to that host; a pattern
// or prefix that may name several hosts is an unresolved target (critical
// when any host is). With critical hosts in the inventory, a target that
// is not a literal window name (a pane or window id, an index, "{last}",
// a session's current window, an expansion) may be an SSH window too and
// is unresolved. nil: not an SSH window.
func (g *guardRun) tmuxSSHTarget(tw eword) *target {
	t := tw.text
	if t == "" && !tw.dynamic {
		return nil // the pane the command runs in
	}
	unresolved := func() *target {
		label := sanitizeText(t)
		if label == "" {
			label = "?"
		}
		// Name it as what it is, a tmux target that may be an SSH window,
		// not as a host (field demo remote I7: "%3 is a critical host").
		return &target{label: "tmux pane " + label, dynamic: true, kind: tkUnknown}
	}
	maybe := func() *target {
		if g.anyCritical {
			return unresolved()
		}
		return nil
	}
	if tw.dynamic {
		return maybe()
	}
	w := t
	if i := strings.IndexByte(w, ':'); i >= 0 {
		w = w[i+1:]
	}
	exact := strings.HasPrefix(w, "=")
	w = strings.TrimPrefix(w, "=")
	if i := strings.LastIndexByte(w, '.'); i > 0 {
		if p := w[i+1:]; isDigits(p) || strings.HasPrefix(p, "{") || strings.HasPrefix(p, "%") {
			if _, known := g.byName[normHost(strings.TrimPrefix(w, "ssh-"))]; !known {
				w = w[:i]
			}
		}
	}
	switch {
	case w == "" || strings.ContainsAny(w[:1], "%@{!+-~^") || isDigits(w):
		return maybe()
	case strings.ContainsAny(w, "*?["):
		for _, h := range g.hosts {
			if ok, _ := path.Match(w, "ssh-"+strings.ToLower(h.Name)); ok {
				return unresolved()
			}
		}
		return maybe()
	case !exact && strings.HasPrefix("ssh-", w):
		return maybe() // "ssh": a prefix of every SSH window's name
	}
	name, ok := strings.CutPrefix(w, "ssh-")
	if !ok || name == "" {
		return nil
	}
	if _, known := g.byName[normHost(name)]; known || exact {
		return g.resolveHost(name, false)
	}
	match := -1
	lower := strings.ToLower(name)
	for i, h := range g.hosts {
		if strings.HasPrefix(strings.ToLower(h.Name), lower) {
			if match >= 0 {
				return unresolved() // a prefix of several hosts' windows
			}
			match = i
		}
	}
	if match >= 0 {
		return g.knownTarget(match)
	}
	return g.resolveHost(name, false)
}
