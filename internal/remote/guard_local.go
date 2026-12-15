package remote

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// maxLocalScript caps how much of a local script file the guard reads
// (ssh host bash < script.sh); a larger file counts as unreadable.
const maxLocalScript = 64 << 10

// fileText is what the guard knows about a local file the command line
// writes itself: its content, or that it cannot be computed.
type fileText struct {
	text    string
	known   bool
	gen     int    // g.fsGen when it was written: a later untracked change makes it stale
	tainted bool   // the content came from another local file (never quoted in a reason)
	path    string // the path as spelled, a ".." kept (sameSpelling); the key is the cleaned path
	// maybe: written after a cd the guard cannot pin down, so recorded
	// in each directory the line may be in: the file there may be
	// another one, so readers check the record and the disk file both.
	maybe bool
}

// dirText is a file's text as a local shell may read it on stdin: in the
// directory dir it was found in ("" when not known), where the shell then
// runs too.
type dirText struct{ dir, text string }

// joinTexts is the texts of ds as one.
func joinTexts(ds []dirText) string {
	var b strings.Builder
	for i, d := range ds {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(d.text)
	}
	return b.String()
}

// localRead is the result of reading one local file from disk.
type localRead struct {
	text string
	ok   bool
	why  string // when !ok: why the guard could not use it
}

// stdinPaths name a shell's standard input as a script file.
var stdinPaths = map[string]bool{"/dev/stdin": true, "/dev/fd/0": true, "/proc/self/fd/0": true, "-": true}

// adhocEnvVars are the variables that change which inventory `adhoc
// exec` reads: set on the command, they make its targets unresolved.
// HOME counts because without ADHOC_HOME both hosts.toml and
// ~/.ssh/config are found under it.
var adhocEnvVars = map[string]bool{EnvSSHConfig: true, EnvHosts: true, "ADHOC_HOME": true, "HOME": true}

// commandVars hold a command line another program runs (git's ssh, rsync's
// remote shell or connect program). GIT_SSH is a program path, see
// commandVar.
var commandVars = map[string]bool{
	"GIT_SSH_COMMAND": true, "GIT_SSH": true, "RSYNC_RSH": true, "RSYNC_CONNECT_PROG": true, "CVS_RSH": true,
}

// sshPrograms are GIT_SSH values that are plain ssh clients.
var sshPrograms = map[string]bool{"ssh": true, "plink": true, "tortoiseplink": true, "putty": true}

// codeRunners run program text given on their command line or stdin.
var codeRunners = map[string]bool{
	"python": true, "python2": true, "python3": true, "perl": true, "ruby": true, "node": true, "nodejs": true,
	"php": true, "lua": true, "tclsh": true, "expect": true, "awk": true, "gawk": true, "mawk": true, "nawk": true,
	"pwsh": true, "powershell": true, "osascript": true, "deno": true, "bun": true, "julia": true,
	"Rscript": true, "R": true,
}

// launchers start a command line given as arguments in a way the guard
// does not unwrap (terminal multiplexers and emulators, cmd.exe).
var launchers = map[string]bool{
	"tmux": true, "screen": true, "dtach": true, "abduco": true, "zellij": true, "xterm": true, "urxvt": true,
	"gnome-terminal": true, "konsole": true, "x-terminal-emulator": true, "wt": true, "cmd": true,
	"wsl": true, "dbus-run-session": true, "daemonize": true,
}

// commandVar checks a variable assignment whose value is a command line
// another program runs (GIT_SSH_COMMAND='ssh gpu1 reboot' git fetch).
// GIT_SSH names a program instead: a local script is read and checked,
// anything else unreadable counts like an unknown command line. A value
// whose command word is unknown ($X) asks when any host is critical.
func (g *guardRun) commandVar(name string, val eword, at *target, env *evalEnv, depth int) {
	name = strings.TrimSuffix(name, "+")
	if !commandVars[name] {
		return
	}
	head := strings.TrimSpace(val.text)
	unknown := val.dynamic && (strings.HasPrefix(head, "$") || strings.HasPrefix(head, "`") || name == "GIT_SSH")
	if name == "GIT_SSH" && !unknown {
		if head == "" || sshPrograms[cmdName(head)] || at != nil {
			return
		}
		if text, ok := g.readLocal(head); ok {
			g.scriptText(text, nil, env, depth+1)
			return
		}
		unknown = true
	}
	if unknown {
		if at == nil {
			g.rawFallback()
			if g.anyCritical {
				g.add(finding{kind: findOpaque, host: "?", pattern: PatternOpaque, cmd: name + "=" + val.text, note: "unresolved"})
			}
		} else if g.critical(at) {
			g.add(finding{kind: findOpaque, host: at.label, pattern: PatternOpaque, cmd: name + "=" + val.text, note: unresolvedNote(at)})
		}
		return
	}
	g.scriptText(val.text, at, env, depth+1)
}

// adhocEnvSet reports whether the command line assigned one of
// adhocEnvVars earlier (export ADHOC_HOSTS=..., or a plain assignment of
// an already exported variable).
func (g *guardRun) adhocEnvSet(env *evalEnv) bool {
	if env == nil {
		return false
	}
	for k := range adhocEnvVars {
		if _, ok := env.vars[k]; ok {
			return true
		}
	}
	return false
}

// rawFallback runs the conservative text scan over the whole command line
// once: for local commands the guard cannot follow that may start ssh.
//
// A file the line read through a link it makes (bash < lk/../x.sh,
// bash -c "$(cat lk/../x.sh)") is chosen when the command runs: then
// the line asks.
func (g *guardRun) rawFallback() {
	if g.runTimeRead && len(g.hosts) > 0 {
		// Also when the scan already ran for an earlier command.
		g.add(finding{kind: findOpaque, host: "?", pattern: PatternTooComplex, note: noteRunTime, cmd: g.raw})
	}
	if g.rawDone {
		return
	}
	g.rawDone = true
	g.fallback(g.raw)
}

// localLauncher handles local programs that may start ssh from text the
// guard does not parse as shell: interpreters (python -c, a heredoc on
// stdin, awk programs), terminal multiplexers (tmux new "ssh ..."), and
// git's core.sshCommand (-c, --config-env, GIT_CONFIG_KEY_n). Program
// text that mentions a remote tool gets the conservative text scan. It
// reports whether nothing more is to be done with the command.
func (g *guardRun) localLauncher(name string, av []eword, ci *cmdInfo, env *evalEnv, depth int) bool {
	args := av[1:]
	if isInterpreter(name) {
		// python3 fix.py: the script file is scanned (guard_exec.go); the
		// arguments get the text scan below as well, and hosts named in
		// the script's own arguments count for its text scan.
		if i := interpScriptArg(name, args); i >= 0 {
			g.scriptArgs, g.scriptLang = joinText(args[i+1:]), interpFamily(name)
			if g.scriptLang == "python" && pyInteractive(args[:i], g.raw) {
				g.scriptLang = "python -i" // stdin may change it once it ran: no resolution
			}
			g.scriptSafe = g.scriptLang == "python" && pySafePath(args[:i])
			g.execFile(args[i], viaInterp, env, depth)
			g.scriptArgs, g.scriptLang, g.scriptSafe = "", "", false
		}
		if mod, ok := pythonModule(name, args); ok {
			lang := "python"
			if pyInteractive(args, g.raw) {
				lang = "python -i" // python -i -m, -im, PYTHONINSPECT: stdin may change it once it ran
			}
			g.execModule(mod, env, depth, lang)
		}
	}
	runsCode := isCodeRunner(name)
	switch {
	case makeLaunchers[name]:
		g.makeLaunch(name, args, env, depth)
		return false
	case vimLaunchers[name]:
		g.vimLaunch(name, args, ci, env, depth)
		return true
	case name == "tmux":
		g.tmuxLaunch(args, ci, env, depth)
		return true
	case runsCode || launchers[name]:
		text := joinText(args)
		stdin := ""
		// python3 parse.py, python3 -m mod: the program is the file; what
		// it reads on stdin is data unless the script makes it code. Only
		// the stdin the command is given itself is scanned with it (as in
		// v0.11.3), not one it inherits or one read before it may change.
		fileProg := false
		if isInterpreter(name) {
			_, isMod := pythonModule(name, args)
			if i := interpScriptArg(name, args); i >= 0 {
				t := args[i].text
				fileProg = !args[i].dynamic && !stdinPaths[t] && !strings.HasPrefix(t, "/dev/") && !strings.HasPrefix(t, "/proc/")
			}
			fileProg = fileProg || isMod
		}
		in := ci.stdin()
		if in.has && in.kind == stStatic && runsCode && !(fileProg && in.inherited) {
			text += "\n" + in.text
			stdin = in.text
		} else if in.has && in.partial != "" && runsCode && ci.local && !fileProg {
			text += "\n" + in.partial // python3 < x.py after make: x.py as it is now
			stdin = in.partial
		}
		if in.has && in.kind != stStatic && runsCode && !fileProg && g.runTimeRead {
			g.rawFallback() // python3 < lk/../x.py: chosen when it runs
		}
		if runsCode {
			text = programText(name, args, text)
		}
		if isInterpreter(name) {
			g.inlineInterp++ // finding.interp
			defer func() { g.inlineInterp-- }()
			if interpFamily(name) == "python" {
				g.inlinePython++ // finding.python
				defer func() { g.inlinePython-- }()
			}
		}
		if remoteToolRE.MatchString(text) {
			g.fallback(text)
			if runsCode {
				// send "reload\r" (expect), send_command('reload'): each
				// string literal as a command of its own.
				g.textScan(&scriptFrame{text: text, shown: name})
			}
		}
		if runsCode {
			var pe *pyEnv
			if src := pyInline(name, args, text, stdin); src != nil && !strings.Contains(g.raw, "PYTHONINSPECT") {
				pe = g.pyResolver(src, "", pySafePath(args))
			}
			g.interpFollow(text, nil, env, depth, pe)
		}
		return true
	case name == "git":
		sshCommand := func(v eword) { g.commandVar("GIT_SSH_COMMAND", v, nil, env, depth) }
		for i := 0; i < len(args); i++ {
			a := args[i].text
			switch {
			case a == "-c" && i+1 < len(args):
				i++
				if k, v, ok := strings.Cut(args[i].text, "="); ok && strings.EqualFold(k, "core.sshCommand") {
					sshCommand(eword{text: v, dynamic: args[i].dynamic})
				}
			case (a == "--config-env" && i+1 < len(args)) || strings.HasPrefix(a, "--config-env="):
				spec, dyn := strings.TrimPrefix(a, "--config-env="), args[i].dynamic
				if a == "--config-env" {
					i++
					spec, dyn = args[i].text, args[i].dynamic
				}
				if k, v, ok := strings.Cut(spec, "="); ok && strings.EqualFold(k, "core.sshCommand") {
					if dyn {
						sshCommand(eword{text: "$" + v, dynamic: true})
					} else {
						sshCommand(lookupVar(v, ci, env))
					}
				}
			}
		}
		g.gitConfigEnv(ci, env, sshCommand)
	}
	return false
}

// gitConfigEnv checks git configuration passed in the environment
// (GIT_CONFIG_COUNT with GIT_CONFIG_KEY_n/GIT_CONFIG_VALUE_n, and
// GIT_CONFIG_PARAMETERS) for core.sshCommand.
func (g *guardRun) gitConfigEnv(ci *cmdInfo, env *evalEnv, sshCommand func(eword)) {
	names := map[string]bool{}
	if ci != nil {
		for k := range ci.prefix {
			names[k] = true
		}
	}
	if env != nil {
		for k := range env.vars {
			names[k] = true
		}
	}
	for k := range names {
		switch {
		case strings.HasPrefix(k, "GIT_CONFIG_KEY_"):
			key := lookupVar(k, ci, env)
			if key.dynamic || strings.EqualFold(strings.TrimSpace(key.text), "core.sshCommand") {
				sshCommand(lookupVar("GIT_CONFIG_VALUE_"+strings.TrimPrefix(k, "GIT_CONFIG_KEY_"), ci, env))
			}
		case k == "GIT_CONFIG_PARAMETERS":
			if v := lookupVar(k, ci, env); v.dynamic || strings.Contains(strings.ToLower(v.text), "sshcommand") {
				g.fallback(v.text)
				if v.dynamic {
					sshCommand(eword{text: "$" + k, dynamic: true})
				}
			}
		}
	}
}

// lookupVar is the value of a variable for a command: a prefix assignment
// on it, else an earlier assignment; unknown (dynamic) otherwise.
func lookupVar(name string, ci *cmdInfo, env *evalEnv) eword {
	if ci != nil {
		if v, ok := ci.prefix[name]; ok {
			return v
		}
	}
	if env != nil {
		if v, ok := env.vars[name]; ok && !v.dynamic && len(v.vals) == 1 {
			return eword{text: v.vals[0]}
		}
	}
	return eword{text: "$" + name, dynamic: true}
}

// withInherit evaluates f with in as the stdin of the remote script's
// first commands.
func (g *guardRun) withInherit(in stdinInfo, f func()) {
	old := g.inherit
	g.inherit = &in
	defer func() { g.inherit = old }()
	f()
}

// localPath makes a local file name absolute ("" when it is relative and
// the working directory is unknown, e.g. after a cd): cleaned, unless it
// has a ".." (joinFile: the lookups resolve it as the kernel does).
func (g *guardRun) localPath(p string) string {
	switch {
	case p == "":
		return ""
	case strings.HasPrefix(p, "~/"):
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return ""
		}
		return joinFile(home, p[2:])
	case !filepath.IsAbs(p):
		if g.cwd == "" || !filepath.IsAbs(g.cwd) {
			return ""
		}
		return joinFile(g.cwd, p)
	}
	if rest, own := g.fs.ownCwd(p); own {
		// /proc/self/cwd/x: x in the command's working directory.
		if g.cwd == "" || !filepath.IsAbs(g.cwd) {
			return ""
		}
		return joinFile(g.cwd, rest)
	}
	if hasDotDot(p) {
		return p
	}
	return filepath.Clean(p)
}

// readLocal returns the content of a local script file; ok is false when
// the guard cannot know it. See readLocalWhy.
func (g *guardRun) readLocal(p string) (string, bool) {
	text, ok, _ := g.readLocalWhy(p)
	return text, ok
}

// Reasons readLocalWhy gives.
const (
	whyUnknownDir = "a relative path after the working directory changed"
	whyChanged    = "an earlier command on the line may change it"
	whyMissing    = "no such file"
	whyNotRegular = "not a regular file"
	whyTooBig     = "larger than 64 KB"
	whySystem     = "a device or kernel file"
	whyBudget     = "too much local script content to check"
	whyUnreadable = "cannot be read"
)

// readLocalWhy returns the content of a local script file and, when it
// cannot, why. The content is what the command line itself wrote there
// earlier (recordWrites), or, while no earlier local command on the line
// could have changed any file (fsGen is 0), the file on disk: a regular
// file of at most maxLocalScript bytes outside /dev, /proc and /sys
// (checked after resolving symlinks, before opening it). /dev/null is
// known to be empty. Every content returned counts as local (localReads),
// so no reason quotes it.
func (g *guardRun) readLocalWhy(p string) (string, bool, string) {
	if p == os.DevNull {
		return "", true, ""
	}
	abs := g.localPath(p)
	if abs != "" {
		return g.readLocalAt(abs)
	}
	// After a cd the guard cannot pin down (it may fail, or run in a
	// subshell): the file in every directory the line may be in, as a
	// script it runs is (execCandidates), read as one.
	// When only some of them can be read, the content is unknown, and what
	// was read is kept for a local shell to check (partialReads).
	cands, known := g.execCandidates(p)
	// The directory each candidate is in: a shell reading it runs there
	// (shellStdin), or the redirection fails and it does not run.
	dirOf := map[string]string{}
	if !filepath.IsAbs(p) && !strings.HasPrefix(p, "~") {
		for _, d := range g.candidateDirs() {
			dirOf[joinFile(d, p)] = d
		}
	}
	var b strings.Builder
	var parts []dirText
	read, all, why := false, known && len(cands) > 0, whyUnknownDir
	for _, c := range cands {
		mark := len(g.partialReads)
		text, ok, w := g.readLocalAt(c)
		for i := mark; i < len(g.partialReads); i++ {
			if g.partialReads[i].dir == "" {
				g.partialReads[i].dir = dirOf[c] // as it is now (staleRead), where it was found
			}
		}
		if !ok {
			all = false
			// The cwd is the cause; whether a file there changed or
			// is missing says less (cd "$(git rev-parse ...)").
			if w != whyMissing && w != whyChanged {
				why = w
			}
			continue
		}
		if read && b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
			b.WriteByte('\n')
		}
		b.WriteString(text)
		parts = append(parts, dirText{dirOf[c], text})
		read = true
	}
	switch {
	case read && all:
		if len(parts) > 1 {
			g.lastByDir = parts // a local shell runs each where it was found
		}
		return b.String(), true, ""
	case read:
		g.partialReads = append(g.partialReads, parts...)
	}
	return "", false, why
}

// staleRead keeps the file abs as it is now for a local shell or
// interpreter reading it on stdin (partialReads), as readExec does for a
// script it runs: an earlier command may change it, but asking about the
// current content only adds prompts.
func (g *guardRun) staleRead(abs string) {
	if m, unknown := g.mapDotDot(abs); !unknown {
		if lr, ok := g.localCache[m]; ok && lr.ok {
			// Read earlier in this check: the same bytes, not counted again.
			g.partialReads = append(g.partialReads, dirText{text: lr.text})
			return
		}
	}
	if r := g.readExec(abs); r.kind == readText {
		g.partialReads = append(g.partialReads, dirText{text: r.text})
	}
}

// readLocalAt is readLocalWhy for the absolute path abs.
func (g *guardRun) readLocalAt(abs string) (string, bool, string) {
	if n, own := g.fs.ownFD(abs); own {
		text, ok, why, _ := g.fdText(n) // cat /dev/fd/9, bash < /dev/fd/9
		return text, ok, why
	}
	spelled := abs
	m, unknown := g.mapDotDot(abs)
	if unknown {
		// lk/../x after the line may make lk a symlink: the file is chosen
		// when the command runs. The one reached if lk is a directory is
		// still checked by a local shell (partialReads).
		if c, ok := g.fs.madeAt(abs); ok && c != abs {
			if r := g.readExec(c); r.kind == readText {
				g.partialReads = append(g.partialReads, dirText{text: r.text})
			}
		}
		return "", false, whyUnreadable
	}
	abs = m // mkdir -p out && cd out && bash < ../x.sh: the kernel's file
	if ft, ok := g.written[filepath.Clean(spelled)]; ok {
		same := g.spellingOf(ft.path, spelled)
		switch {
		case same == spellOther || ft.gen != g.fsGen:
			g.staleRead(spelled)
			return "", false, whyChanged
		case !ft.known:
			if ft.text != "" {
				g.partialReads = append(g.partialReads, dirText{text: ft.text}) // what it may have copied
			}
			return "", false, "written by an earlier command whose output the guard cannot compute"
		}
		if ft.tainted {
			g.noteLocal(abs)
		}
		if same == spellSame && !ft.maybe {
			return ft.text, true, ""
		}
		// Written there, or the name is another file (a write in another
		// directory, or one that failed): the record and the disk file.
		text, ok, why := g.readLocalDisk(abs)
		switch {
		case ok:
			return ft.text + "\n" + text, true, ""
		case why == whyMissing:
			return ft.text, true, ""
		}
		g.partialReads = append(g.partialReads, dirText{text: ft.text})
		return "", false, why
	}
	if g.fsGen != 0 {
		g.staleRead(spelled)
		return "", false, whyChanged
	}
	return g.readLocalDisk(abs)
}

// readLocalDisk is readLocalAt's read of the file abs on disk (cached).
func (g *guardRun) readLocalDisk(abs string) (string, bool, string) {
	r, ok := g.localCache[abs]
	if !ok {
		r = g.readDisk(abs)
		if g.localCache == nil {
			g.localCache = map[string]localRead{}
		}
		g.localCache[abs] = r
	}
	if r.ok {
		g.noteLocal(abs)
	}
	return r.text, r.ok, r.why
}

// noteLocal records that content from the local file abs went into the
// analysis.
func (g *guardRun) noteLocal(abs string) {
	g.localReads++
	if len(g.localFiles) < 16 {
		g.localFiles = append(g.localFiles, abs)
	}
}

// readDisk reads a local script file for readLocalWhy without side
// effects on devices: it stats (following symlinks) and resolves the path
// first, and opens only a regular file, never blocking (O_NONBLOCK) and
// never a symlink swapped in meanwhile (O_NOFOLLOW, same file). At most
// the stat size is read, so a pseudo-file reads as empty.
func (g *guardRun) readDisk(abs string) localRead {
	st, err := g.fs.stat(abs)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return localRead{why: whyMissing}
	case err != nil:
		return localRead{why: whyUnreadable}
	case !st.Mode().IsRegular():
		return localRead{why: whyNotRegular}
	case st.Size() > maxLocalScript:
		return localRead{why: whyTooBig}
	}
	real, err := g.fs.evalSymlinks(abs)
	if err != nil {
		return localRead{why: whyUnreadable}
	}
	for _, pre := range []string{"/dev/", "/proc/", "/sys/"} {
		if strings.HasPrefix(real, pre) {
			return localRead{why: whySystem}
		}
	}
	if g.localBytes+int(st.Size()) > maxLocalBytes {
		return localRead{why: whyBudget}
	}
	left := int64(maxLocalBytes - g.localBytes)
	fr, err := g.fs.readFile(real, st, nil, func(size int64) bool { return size <= maxLocalScript && size <= left })
	switch {
	case err != nil: // unreadable, or the deadline came first (budgetFinding asks then)
		return localRead{why: whyUnreadable}
	case fr.fi.Size() > maxLocalScript:
		return localRead{why: whyUnreadable}
	case fr.stopped:
		return localRead{why: whyBudget}
	}
	g.localBytes += len(fr.data)
	return localRead{text: string(fr.data), ok: true}
}

// fsPureCmds are local commands that do not change files themselves (a
// redirection or tee they write through is tracked by recordWrites).
var fsPureCmds = map[string]bool{
	"echo": true, "printf": true, "true": true, "false": true, ":": true, "test": true, "[": true, "[[": true,
	"cat": true, "tee": true, "cd": true, "pushd": true, "popd": true, "pwd": true, "chmod": true, "mkdir": true,
	"ls": true, "sleep": true, "date": true, "for": true, "select": true, "in": true,
}

// shKeywords are reserved words that may precede a command.
var shKeywords = map[string]bool{
	"if": true, "then": true, "else": true, "elif": true, "do": true, "while": true, "until": true, "!": true,
	"{": true, "}": true, "fi": true, "done": true, "esac": true, "time": true,
}

// localEffects notes a local pipeline element that may change files in a
// way recordWrites does not follow (cp, sed -i, curl -o, a redirection
// of another descriptor, ...): from then on files on disk, and what the
// line wrote earlier, are no longer trusted (fsGen). words are nil for a
// compound command; last marks the pipeline's last element (the only one
// whose stdout redirection recordWrites tracks).
func (g *guardRun) localEffects(words []shWord, redirs []*shRedir, last bool) {
	pure := true
	i := 0
	for i < len(words) {
		if _, _, ok := assignment(words[i]); ok {
			i++
			continue
		}
		if l, ok := words[i].plain(); ok && shKeywords[l] {
			i++
			continue
		}
		break
	}
	if i < len(words) {
		name, ok := words[i].lit()
		name = cmdName(name)
		// exec with only redirections (exec 9<file) opens files, no
		// more (its writes are the redirections below).
		pure = ok && (fsPureCmds[name] || name == "exec" && i == len(words)-1)
		if pure && name == "tee" {
			for _, w := range words[i+1:] {
				if _, lit := w.lit(); !lit {
					pure = false
				}
			}
			pure = pure && last
		}
	}
	for _, r := range redirs {
		switch r.op {
		case ">", ">>", ">|", "&>", "&>>", "<>", ">&":
			t, lit := r.target.lit()
			if r.op == ">&" && lit && (t == "1" || t == "2" || t == "-") {
				continue // onto stdout/stderr, or closing: no file of its own
			}
			if lit && (harmlessTargets[t] || strings.HasPrefix(t, "/dev/fd/")) {
				continue
			}
			tracked := last && lit && (r.fd == "" || r.fd == "1") && r.op != "<>" && r.op != ">&"
			pure = pure && tracked
		}
	}
	if !pure {
		g.fsGen++
	}
}

// recordWrites remembers the files a local pipeline writes through a
// stdout redirection or tee, with their content when it can be computed
// (cat > /tmp/s.sh <<'EOF' ... EOF), so a later `ssh host bash <
// /tmp/s.sh` in the same command line is checked against it.
func (g *guardRun) recordWrites(pl shPipeline, env *evalEnv, depth int) {
	if len(pl.elems) == 0 {
		return
	}
	last := pl.elems[len(pl.elems)-1]
	var redirs []eredir
	var teeFiles []string
	appendTee := false
	if last.cmd != nil {
		redirs = g.expandRedirs(last.cmd.redirs, env, nil, depth)
		g.quiet++
		var av []eword
		for _, w := range last.cmd.words {
			av = append(av, g.expandWord(w, env, nil, depth, true)...)
		}
		g.quiet--
		if len(av) > 0 && cmdName(av[0].text) == "tee" {
			for _, a := range av[1:] {
				switch {
				case a.text == "-a" || a.text == "--append":
					appendTee = true
				case strings.HasPrefix(a.text, "-"):
				case !a.dynamic:
					teeFiles = append(teeFiles, a.text)
				}
			}
		}
	} else {
		redirs = g.expandRedirs(last.redirs, env, nil, depth)
	}
	type write struct {
		path   string
		append bool
	}
	var writes []write
	for _, r := range redirs {
		if (r.fd != "" && r.fd != "1") || r.dynamic {
			continue
		}
		switch r.op {
		case ">", ">|", "&>":
			writes = append(writes, write{r.target, false})
		case ">>", "&>>":
			writes = append(writes, write{r.target, true})
		}
	}
	for _, f := range teeFiles {
		writes = append(writes, write{f, appendTee})
	}
	if len(writes) == 0 {
		return
	}
	before := g.localReads
	mark := len(g.partialReads)
	text, kind := g.staticElems(pl.elems, env, depth+1, true)
	if kind != stStatic {
		// Not known; what it may be, as read in some of the directories
		// the file may be in (readLocalWhy), is still checked by readers.
		text = joinTexts(g.partialReads[mark:])
	}
	tainted := g.localReads != before
	for _, w := range writes {
		if harmlessTargets[w.path] {
			continue
		}
		places, maybe := []string{g.localPath(w.path)}, false
		if places[0] == "" {
			// After a cd the guard cannot pin down (cd build && cat >
			// run.sh <<EOF ... bash run.sh): in each directory the line
			// may be in, as a maybe (readers check the disk file too).
			dirs := g.candidateDirs()
			if filepath.IsAbs(w.path) || strings.HasPrefix(w.path, "~") || len(dirs) == 0 || g.dirsUnknown {
				g.fsGen++ // written where the guard cannot name
			}
			if filepath.IsAbs(w.path) || strings.HasPrefix(w.path, "~") || len(dirs) == 0 {
				continue
			}
			// cd "$(git rev-parse --show-toplevel)" && cat x > y.sh: the
			// directories the guard reads y.sh in later are these too.
			places, maybe = nil, true
			for _, d := range dirs {
				places = append(places, joinFile(d, w.path))
			}
		}
		for _, abs := range places {
			g.recordWrite(abs, text, kind == stStatic, tainted, w.append, maybe)
		}
	}
}

// recordWrite records that the line writes text (known: computed) to
// abs; maybe: abs is one of the places it may go.
func (g *guardRun) recordWrite(abs, text string, known, tainted, appended, maybe bool) {
	if g.written == nil {
		g.written = map[string]*fileText{}
	}
	key := filepath.Clean(abs) // one entry per file (sameSpelling tells lk/../x from x)
	ft := &fileText{text: text, known: known, gen: g.fsGen, tainted: tainted, path: abs, maybe: maybe}
	if appended {
		prev, ok := g.written[key]
		switch {
		case !ok || !prev.known || prev.gen != g.fsGen || !g.sameSpelling(prev.path, abs) || prev.maybe != maybe:
			ft = &fileText{gen: g.fsGen, maybe: maybe}
		case ft.known:
			ft.text = prev.text + text
			ft.tainted = ft.tainted || prev.tainted
		}
		ft.path = abs
	}
	g.written[key] = ft
}

// catLocal is the output of a local `cat FILE...`: every operand must be
// readable (readLocal); options other than "--" make it unknown.
func (g *guardRun) catLocal(args []string) (string, bool) {
	var b strings.Builder
	for _, a := range args {
		if a == "--" {
			continue
		}
		if strings.HasPrefix(a, "-") {
			return "", false
		}
		text, ok := g.readLocal(a)
		if !ok || b.Len()+len(text) > maxLocalScript {
			return "", false
		}
		b.WriteString(text)
	}
	return b.String(), true
}
