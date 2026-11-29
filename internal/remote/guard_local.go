package remote

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// maxLocalScript caps how much of a local script file the guard reads
// (ssh host bash < script.sh); a larger file counts as unreadable.
const maxLocalScript = 64 << 10

// fileText is what the guard knows about a local file the command line
// writes itself: its content, or that it cannot be computed.
type fileText struct {
	text  string
	known bool
}

// stdinPaths name a shell's standard input as a script file.
var stdinPaths = map[string]bool{"/dev/stdin": true, "/dev/fd/0": true, "/proc/self/fd/0": true, "-": true}

// adhocEnvVars are the variables that change which inventory `adhoc
// exec` reads: set on the command, they make its targets unresolved.
var adhocEnvVars = map[string]bool{EnvSSHConfig: true, EnvHosts: true, "ADHOC_HOME": true}

// commandVars hold a command line another program runs (git's ssh, rsync's
// remote shell).
var commandVars = map[string]bool{"GIT_SSH_COMMAND": true, "GIT_SSH": true, "RSYNC_RSH": true, "CVS_RSH": true}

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
func (g *guardRun) commandVar(name string, val eword, at *target, env *evalEnv, depth int) {
	if !commandVars[strings.TrimSuffix(name, "+")] {
		return
	}
	if val.dynamic {
		if at == nil {
			g.rawFallback()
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
func (g *guardRun) rawFallback() {
	if g.rawDone {
		return
	}
	g.rawDone = true
	g.fallback(g.raw)
}

// localLauncher handles local programs that may start ssh from text the
// guard does not parse as shell: interpreters (python -c, a heredoc on
// stdin, awk programs), terminal multiplexers (tmux new "ssh ..."), and
// git's core.sshCommand. Program text that mentions a remote tool gets
// the conservative text scan. It reports whether nothing more is to be
// done with the command.
func (g *guardRun) localLauncher(name string, av []eword, ci *cmdInfo, env *evalEnv, depth int) bool {
	args := av[1:]
	switch {
	case codeRunners[name] || launchers[name]:
		text := joinText(args)
		if in := ci.stdin(); in.has && in.kind == stStatic && codeRunners[name] {
			text += "\n" + in.text
		}
		if remoteToolRE.MatchString(text) {
			g.fallback(text)
		}
		return true
	case name == "git":
		for i := 0; i+1 < len(args); i++ {
			if args[i].text != "-c" {
				continue
			}
			k, v, ok := strings.Cut(args[i+1].text, "=")
			if ok && strings.EqualFold(k, "core.sshCommand") {
				g.commandVar("GIT_SSH_COMMAND", eword{text: v, dynamic: args[i+1].dynamic}, nil, env, depth)
			}
		}
	}
	return false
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
// the working directory is unknown).
func (g *guardRun) localPath(p string) string {
	switch {
	case p == "":
		return ""
	case strings.HasPrefix(p, "~/"):
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return ""
		}
		p = filepath.Join(home, p[2:])
	case !filepath.IsAbs(p):
		if g.cwd == "" || !filepath.IsAbs(g.cwd) {
			return ""
		}
		p = filepath.Join(g.cwd, p)
	}
	return filepath.Clean(p)
}

// readLocal returns the content of a local script file: what the command
// line itself wrote there earlier, or the file on disk when it is a
// regular file of at most maxLocalScript bytes. ok is false otherwise.
func (g *guardRun) readLocal(p string) (string, bool) {
	abs := g.localPath(p)
	if abs == "" {
		return "", false
	}
	if ft, ok := g.written[abs]; ok {
		return ft.text, ft.known
	}
	for _, pre := range []string{"/dev/", "/proc/", "/sys/"} {
		if strings.HasPrefix(abs, pre) {
			return "", false
		}
	}
	// O_NONBLOCK: a FIFO must not block the hook.
	f, err := os.OpenFile(abs, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > maxLocalScript {
		return "", false
	}
	b, err := io.ReadAll(io.LimitReader(f, maxLocalScript+1))
	if err != nil || len(b) > maxLocalScript {
		return "", false
	}
	return string(b), true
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
	text, kind := g.staticElems(pl.elems, env, depth+1, true)
	for _, w := range writes {
		abs := g.localPath(w.path)
		if abs == "" || harmlessTargets[w.path] {
			continue
		}
		if g.written == nil {
			g.written = map[string]*fileText{}
		}
		ft := &fileText{text: text, known: kind == stStatic}
		if w.append {
			prev, ok := g.written[abs]
			if !ok || !prev.known {
				ft = &fileText{}
			} else if ft.known {
				ft.text = prev.text + text
			}
		}
		g.written[abs] = ft
	}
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
