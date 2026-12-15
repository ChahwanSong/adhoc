package remote

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/ChahwanSong/adhoc/internal/paths"
)

// This file holds the guard's self-protection rules (v0.11 Phase 0): a
// claude in an adhoc pane runs as the same user as adhoc, so one Bash
// call could otherwise drive adhoc's own tmux server (keys, run-shell,
// bindings, options), its control CLI or socket, or its database without
// a human prompt. These findings (findSelf) ask in interactive sessions
// and deny in flows; nothing ever lifts them.

// Pattern names of the self-protection rules.
const (
	PatternSelfTmux   = "control of adhoc's tmux server"
	PatternSelfCLI    = "adhoc session control"
	PatternSelfSocket = "adhoc's control socket"
)

// Names of the objects adhoc creates in its tmux server (tmux.DefaultSession,
// MainWindowName, GridWindowName, DaemonWindowName; a test keeps them in
// step). Session windows are "s-<id>", flow windows "flow-<id>", adhoc's
// SSH windows "ssh-<host>".
const (
	selfTmuxSession = "adhoc"
	selfMainWindow  = "main"
	selfGridWindow  = "grid"
	selfDaemonWin   = "adhocd"
)

// SelfContext describes the adhoc instance the guard protects: where its
// tmux server and control socket are, and what the hook's environment
// says about the pane claude runs in. nil (CheckOptions.Self) turns the
// tmux-server and socket rules off; the adhoc-verb rules always run.
type SelfContext struct {
	// TmuxSocket is the absolute path of adhoc's tmux server socket: the
	// first field of the inherited $TMUX when $ADHOC_SID is set (claude
	// runs in an adhoc pane), else computed as tmux does
	// ($TMUX_TMPDIR or /tmp, then tmux-<uid>/<SocketName>).
	TmuxSocket string
	// SocketName is the `tmux -L` name ($ADHOC_SOCKET or "adhoc").
	SocketName string
	// InheritedTMUX is the hook's $TMUX (the value a command sees unless
	// it sets or unsets TMUX itself).
	InheritedTMUX string
	// TmuxTmpDir is the hook's $TMUX_TMPDIR: where `tmux -L <label>` looks
	// for its socket unless the command line sets it.
	TmuxTmpDir string
	// OwnPane is $TMUX_PANE, the caller's own pane.
	OwnPane string
	// CtlSocket and RuntimeDir are paths.Paths' daemon socket and its
	// directory.
	CtlSocket  string
	RuntimeDir string
	// AdhocHome and XDGRuntime are the hook's $ADHOC_HOME and
	// $XDG_RUNTIME_DIR: an adhoc command that sets ADHOC_HOME to another
	// value talks to another instance.
	AdhocHome  string
	XDGRuntime string
	// Home is the hook's $HOME, for a "~/" the shell expands in a socket
	// path ("" = os.UserHomeDir).
	Home string
}

// NewSelfContext builds the SelfContext of the hook's environment. It runs
// nothing (no tmux call).
func NewSelfContext(p paths.Paths, getenv func(string) string) *SelfContext {
	s := &SelfContext{
		SocketName:    p.Socket,
		InheritedTMUX: getenv("TMUX"),
		TmuxTmpDir:    getenv("TMUX_TMPDIR"),
		OwnPane:       getenv("TMUX_PANE"),
		CtlSocket:     p.CtlSocket,
		RuntimeDir:    p.RuntimeDir,
		AdhocHome:     getenv("ADHOC_HOME"),
		XDGRuntime:    getenv("XDG_RUNTIME_DIR"),
		Home:          getenv("HOME"),
	}
	if s.SocketName == "" {
		s.SocketName = paths.DefaultSocket
	}
	if f, _, _ := strings.Cut(s.InheritedTMUX, ","); getenv("ADHOC_SID") != "" && filepath.IsAbs(f) {
		s.TmuxSocket = filepath.Clean(f)
	} else {
		s.TmuxSocket = DefaultTmuxSocket(getenv, s.SocketName)
	}
	return s
}

// DefaultTmuxSocket is the socket path tmux uses for `-L name`.
func DefaultTmuxSocket(getenv func(string) string, name string) string {
	dir := getenv("TMUX_TMPDIR")
	if dir == "" || !filepath.IsAbs(dir) {
		dir = "/tmp"
	}
	return filepath.Join(dir, fmt.Sprintf("tmux-%d", os.Getuid()), name)
}

// socketNames are the -L names that reach adhoc's server: SocketName and
// the base name of TmuxSocket (they differ only in test setups).
func (s *SelfContext) socketNames() []string {
	out := []string{s.SocketName}
	if b := filepath.Base(s.TmuxSocket); b != "" && b != "." && b != "/" && b != s.SocketName {
		out = append(out, b)
	}
	return out
}

func (s *SelfContext) isSocketName(n string) bool {
	for _, x := range s.socketNames() {
		if n == x {
			return true
		}
	}
	return false
}

// joinRaw joins a relative path to dir without cleaning it, so canonPath
// still sees each ".." (filepath.Join would drop them lexically).
func joinRaw(dir, rel string) string { return strings.TrimRight(dir, "/") + "/" + rel }

// expandHome expands the "~" or "~/" the shell expands in a word (and
// after "=" in an assignment) with the hook's home; ok is false for a
// "~" it cannot expand (~user, ~-, no home).
func (s *SelfContext) expandHome(p string) (string, bool) {
	if p != "~" && !strings.HasPrefix(p, "~/") {
		if strings.HasPrefix(p, "~") {
			return p, false
		}
		return p, true
	}
	home := s.Home
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if home == "" || !filepath.IsAbs(home) {
		return p, false
	}
	return joinRaw(home, strings.TrimPrefix(p[1:], "/")), true
}

// absSocketPath makes a socket path from the command line absolute, as
// tmux would open it: "~/" expanded, a relative path joined to the
// working directory without cleaning. ok is false when that cannot be
// known (a "~" it cannot expand, or a relative path after a cd the
// guard cannot follow).
func (g *guardRun) absSocketPath(p string) (string, bool) {
	p, ok := g.self.expandHome(p)
	if !ok {
		return "", false
	}
	if filepath.IsAbs(p) {
		rest, own := g.fs.ownCwd(p)
		if !own {
			return p, true
		}
		p = rest // /proc/self/cwd/x: x in the command's working directory
	}
	if g.cwd == "" || !filepath.IsAbs(g.cwd) {
		return "", false
	}
	return joinRaw(g.cwd, p), true
}

// linkMakers are the local programs that can make or replace a file
// system entry (a symlink, hard link, fifo, a renamed or copied file):
// one may point a socket path or tmux label at adhoc's socket before the
// line's tmux runs. Code runners (python3 -c, perl -e, ...) can too.
var linkMakers = setOf("ln", "cp", "mv", "install", "link", "mkfifo", "mknod", "rsync", "tar", "cpio", "unzip", "rename",
	"busybox", "socat", "gio")

// linkRiskRE finds a link maker or a code runner in a command position
// anywhere in the command line as typed (after a separator, "(", "$(",
// "{", a reserved word or a wrapper such as sudo), so a link made after
// the tmux command in the text (a background job that sleeps first)
// still counts; data words such as 'npm install' do not. Text run by
// bash -c and the like is evaluated in order (noteLinkRisk).
var linkRiskRE = regexp.MustCompile(`(?:^|[;&|({]|` + "`" + `|\$\(|\b(?:then|do|else|sudo|doas|env|nohup|exec|command|xargs|nice|ionice|setsid|stdbuf|time))\s*(?:\S*/)?(?:ln|cp|mv|install|link|mkfifo|mknod|rsync|tar|cpio|unzip|rename|busybox|socat|gio|python[0-9.]*|perl[0-9.]*|ruby[0-9.]*|node|nodejs|php[0-9.]*|lua[0-9.]*|tclsh[0-9.]*|deno|bun|osascript)(?:$|[\s;&|)]|` + "`" + `)`)

// noteLinkRisk records that a program evaluated on the line may make a
// link (linkMakers, a code runner, or a program the guard cannot name).
func (g *guardRun) noteLinkRisk(name string) {
	if linkMakers[name] || isCodeRunner(name) {
		g.linkRisk = true
	}
}

// fsRisk reports whether the command line may make or replace a file
// system entry before a tmux command runs: then no socket path or label
// can be proven to be another server's than adhoc's.
func (g *guardRun) fsRisk() bool {
	if g.linkRisk {
		return true
	}
	if !g.linkRiskScanned {
		g.linkRiskScanned = true
		g.linkRiskRaw = linkRiskRE.MatchString(g.raw)
	}
	return g.linkRiskRaw
}

// canonPath is the path the kernel reaches for the absolute path p: the
// longest prefix that exists is resolved with filepath.EvalSymlinks (so a
// ".." after a symlink steps back from the link's target, as the kernel
// does, where a lexical filepath.Clean would not), and the rest, which
// does not exist yet, is joined and cleaned. ok is false when that rest
// holds a ".." (the command line may create its first part as a symlink
// before tmux runs, so nothing can be proven about it) or p is relative.
//
// A check asks through its fsView (fsView.canon), which makes each lookup
// once.
func canonPath(p string) (c string, ok bool) { return (*fsView)(nil).canon(p) }

// isAdhocSocket reports whether the absolute path p may reach adhoc's
// tmux server socket: it is the socket (as written, cleaned, after
// resolving symlinks on either side, or the same file), or nothing can be
// proven about it (canonPath). v makes the lookups.
func (s *SelfContext) isAdhocSocket(v *fsView, p string) bool {
	c, ok := v.canon(p)
	if !ok {
		return true
	}
	own := s.TmuxSocket
	ownC, _ := v.canon(own)
	return filepath.Clean(p) == own || c == own || c == ownC || v.sameFile(p, own)
}

// unsafeLabel reports whether a `tmux -L` label is a path rather than a
// name: tmux joins it to its socket directory as given, so "./adhoc",
// "../tmux-1000/adhoc" or "a/../adhoc" reach other sockets (adhoc's
// among them). Such labels, and "", "." and "..", count as adhoc's server.
func unsafeLabel(l string) bool {
	return l == "" || l == "." || l == ".." || strings.Contains(l, "/")
}

// labelDirs are the directories `tmux -L <label>` may join the label to
// for the command ci runs: tmux uses $TMUX_TMPDIR (the command line's
// value, else the hook's) or /tmp, then tmux-<uid>; /tmp/tmux-<uid> is its
// fallback, and adhoc's own socket directory is added in case adhoc runs
// with another $TMUX_TMPDIR than the hook sees. known is false when the
// command line's $TMUX_TMPDIR cannot be known (dynamic, or relative after
// a cd the guard cannot follow).
func (g *guardRun) labelDirs(ci *cmdInfo, env *evalEnv) (dirs []string, known bool) {
	s := g.self
	tmp := s.TmuxTmpDir
	if v, set := envValue("TMUX_TMPDIR", ci, env); set {
		if v.dynamic || strings.ContainsAny(v.text, "$`") {
			return nil, false
		}
		tmp = v.text
	}
	tmp, ok := s.expandHome(tmp)
	if !ok {
		return nil, false
	}
	if tmp != "" && !filepath.IsAbs(tmp) {
		if g.cwd == "" || !filepath.IsAbs(g.cwd) {
			return nil, false
		}
		tmp = joinRaw(g.cwd, tmp)
	}
	uid := fmt.Sprintf("tmux-%d", os.Getuid())
	add := func(d string) {
		if d != "" && !slices.Contains(dirs, d) {
			dirs = append(dirs, d)
		}
	}
	if tmp != "" {
		add(joinRaw(tmp, uid))
	}
	add(filepath.Join("/tmp", uid))
	if s.TmuxSocket != "" {
		add(filepath.Dir(s.TmuxSocket))
	}
	return dirs, true
}

// sameSocket reports whether a and b both exist and are the same file
// (a hard link or a path through symlinks).
func sameSocket(a, b string) bool { return (*fsView)(nil).sameFile(a, b) }

// otherDir reports whether dir is provably another directory than own: it
// exists now as a real directory (not a symlink the command line could
// repoint) that is not own.
func otherDir(dir, own string) bool { return (*fsView)(nil).otherDir(dir, own) }

// serverKind is the tmux server a tmux command reaches.
type serverKind uint8

const (
	srvOther serverKind = iota + 1
	srvAdhoc
)

// envValue is the value of an environment variable for the command ci
// runs: its NAME=value prefix (or env NAME=value, env -u NAME), else a
// value the command line set earlier (export, unset). set is false when
// the command line says nothing, so the inherited value applies.
func envValue(name string, ci *cmdInfo, env *evalEnv) (v eword, set bool) {
	if ci != nil {
		if w, ok := ci.prefix[name]; ok {
			return w, true
		}
	}
	if env != nil {
		if vv, ok := env.vars[name]; ok {
			if vv.dynamic || len(vv.vals) != 1 {
				return eword{text: "$" + name, dynamic: true}, true
			}
			return eword{text: vv.vals[0]}, true
		}
	}
	return eword{}, false
}

// tmuxServer resolves which server a tmux invocation reaches (R1): -S,
// then -L, then the TMUX in effect. A value the guard cannot know counts
// as adhoc's server.
func (g *guardRun) tmuxServer(opts map[byte]eword, ci *cmdInfo, env *evalEnv) serverKind {
	s := g.self
	if s == nil {
		return srvOther
	}
	if w, ok := opts['S']; ok {
		if w.dynamic {
			return srvAdhoc
		}
		// A relative path after a cd the guard cannot follow, or a "~"
		// it cannot expand, may name any socket.
		p, ok := g.absSocketPath(w.text)
		if !ok || g.fsRisk() {
			// The line may make the path a link to adhoc's socket first.
			return srvAdhoc
		}
		return s.pathServer(g.fs, p)
	}
	if w, ok := opts['L']; ok {
		// tmux joins the label to its socket directory as given (no
		// check for "/" or ".."), so a label that is a path, or one that
		// resolves to adhoc's socket there (a symlink), is adhoc's.
		if w.dynamic || s.isSocketName(w.text) || unsafeLabel(w.text) || g.fsRisk() {
			return srvAdhoc
		}
		return g.labelServer(w.text, ci, env)
	}
	v, set := envValue("TMUX", ci, env)
	if !set {
		if g.tmuxInner != 0 {
			return g.tmuxInner // run by a tmux server (run-shell, if-shell, a pane it starts)
		}
		v = eword{text: s.InheritedTMUX}
	}
	if v.dynamic {
		return srvAdhoc
	}
	f, _, _ := strings.Cut(v.text, ",")
	if f == "" {
		// An empty $TMUX (or one whose path field is empty, "," ...):
		// tmux uses the label "default" in its socket directory.
		if s.SocketName == "default" || g.fsRisk() {
			return srvAdhoc
		}
		return g.labelServer("default", ci, env)
	}
	if !set && f == s.TmuxSocket {
		return srvAdhoc // the adhoc pane's own $TMUX
	}
	// tmux connects to $TMUX's path as given: relative to the working
	// directory.
	p, ok := g.absSocketPath(f)
	if !ok || g.fsRisk() {
		return srvAdhoc
	}
	return s.pathServer(g.fs, p)
}

// labelServer is the server `tmux -L label` reaches (label is a plain
// name): adhoc's when it resolves to adhoc's socket in any directory tmux
// may look in, or when that directory cannot be known.
func (g *guardRun) labelServer(label string, ci *cmdInfo, env *evalEnv) serverKind {
	dirs, known := g.labelDirs(ci, env)
	if !known {
		return srvAdhoc
	}
	for _, d := range dirs {
		if g.self.isAdhocSocket(g.fs, joinRaw(d, label)) {
			return srvAdhoc
		}
	}
	return srvOther
}

// pathServer is the server of a socket path (tmux -S, or $TMUX's first
// field), absolute: adhoc's unless it is provably another socket. It is
// adhoc's when it may be adhoc's socket (isAdhocSocket: as written,
// cleaned, resolved, the same file, or a part the command line may still
// create holds ".."), or when it names adhoc's socket name in a directory
// that is not provably another one (a symlink the command line creates
// first could point it at adhoc's). v makes the lookups.
func (s *SelfContext) pathServer(v *fsView, p string) serverKind {
	if s.isAdhocSocket(v, p) {
		return srvAdhoc
	}
	c, _ := v.canon(p)
	ownDir := filepath.Dir(s.TmuxSocket)
	if oc, ok := v.canon(s.TmuxSocket); ok {
		ownDir = filepath.Dir(oc)
	}
	if s.isSocketName(filepath.Base(c)) && !v.otherDir(filepath.Dir(c), ownDir) {
		return srvAdhoc
	}
	return srvOther
}

// selfFind records a self-protection finding.
func (g *guardRun) selfFind(pattern, sub, cmd string) {
	g.add(finding{kind: findSelf, pattern: pattern, why: sub, cmd: cmd})
}

// tmuxSelf applies R2 to one tmux command (name resolved, "" = unknown)
// on adhoc's server.
func (g *guardRun) tmuxSelf(name string, cmd []eword) {
	text := "tmux " + joinText(cmd)
	ask := func(sub string) { g.selfFind(PatternSelfTmux, sub, text) }
	if len(cmd) == 0 {
		return
	}
	if name == "" {
		ask("a tmux command the guard does not know")
		return
	}
	value := tmuxValueFlags[name]
	if value == "" {
		value = tmuxSelfValueFlags[name]
	}
	pos, opts := tmuxFlags(cmd[1:], value)
	if why := tmuxFormatJob(name, cmd[1:], len(pos), opts); why != "" {
		ask(why)
		return
	}
	switch name {
	case "choose-tree", "choose-client", "choose-buffer", "customize-mode", "display-panes", "find-window":
		// Their templates run tmux commands (run-shell) as the server,
		// and their modes take a command prompt from keys typed into the
		// pane.
		ask("a chooser or mode that runs tmux commands")
	case "send-keys", "paste-buffer":
		if name == "send-keys" && hasKey(opts, 'K') {
			ask("send-keys -K, which presses keys as a client")
			return
		}
		if name == "send-keys" && hasKey(opts, 'X') && (len(pos) == 0 || copyPipeCommand(pos[0])) {
			// copy-pipe and pipe run a shell command as a child of the
			// tmux server, whatever pane they target.
			ask("a copy-mode command that runs a shell command")
			return
		}
		t, ok := opts['t']
		if !ok {
			ask("keys typed into its own pane")
			return
		}
		if why := g.selfPaneTarget(t); why != "" {
			ask(why)
		}
	case "run-shell", "if-shell":
		ask(name)
	case "new-window", "split-window", "new-session":
		if n, ok := opts['n']; ok && !n.dynamic && n.text != "" && !names0(n.text) {
			g.madeTmux(n.text)
		}
		if s, ok := opts['s']; ok && !s.dynamic && s.text != "" && name == "new-session" && !names0(s.text) {
			g.madeTmux(s.text)
		}
		if len(pos) > 0 || hasKey(opts, 'e') {
			ask("starting a command in it")
			return
		}
		if name == "new-session" && (!hasKey(opts, 'd') || hasKey(opts, 'A')) {
			// -A attaches to an existing session whatever -d says.
			// A client this command runs gets adhoc's key bindings and
			// popups on a terminal the command owns.
			ask("attaching a client to it")
		}
	case "attach-session", "switch-client":
		ask("attaching a client to it")
	case "respawn-pane", "respawn-window":
		ask("respawning a pane")
	case "pipe-pane":
		if len(pos) > 0 {
			ask("pipe-pane")
		}
	case "display-popup", "display-menu", "command-prompt", "confirm-before":
		ask("a menu or prompt of its own")
	case "bind-key", "unbind-key", "source-file":
		ask("key bindings or its configuration")
	case "set-option", "set-window-option", "set-hook", "set-environment":
		ask("an option, hook or environment change")
	case "kill-server", "kill-session", "kill-window", "kill-pane":
		ask("killing part of it")
	case "server-access":
		ask("server-access")
	}
}

// formatEvalRE finds a format modifier that expands a value again (E:,
// T:), which may hold a #() job.
var formatEvalRE = regexp.MustCompile(`#\{[^}]*[ET]:`)

// tmuxFormatJob says why a tmux command's arguments may run a shell
// command as a child of the server ("" = they cannot): a #() format job,
// a format modifier that expands a value again, or an argument the guard
// cannot read (any of them may be expanded as a format). The keys of
// send-keys without -F and set-buffer's data are not expanded.
func tmuxFormatJob(name string, args []eword, npos int, opts map[byte]eword) string {
	// The positional words are the last npos of args (tmuxFlags).
	literalFrom := len(args)
	if (name == "send-keys" && !hasKey(opts, 'F')) || name == "set-buffer" {
		literalFrom = len(args) - npos
	}
	for i, w := range args {
		if i >= literalFrom {
			break
		}
		if w.dynamic {
			return "an argument the guard cannot read (a format may run a command)"
		}
		if strings.Contains(w.text, "#(") || formatEvalRE.MatchString(w.text) {
			return "a #() format job, which runs a shell command"
		}
	}
	return ""
}

// tmuxSelfValueFlags are the value flags of tmux commands R2 parses that
// tmuxValueFlags does not list.
var tmuxSelfValueFlags = map[string]string{
	"pipe-pane":      "t",
	"attach-session": "cft",
	"switch-client":  "cOtT",
}

// copyPipeCommand reports whether the copy-mode command w (send-keys -X)
// runs a shell command: copy-pipe and pipe in all their forms, or a name
// the guard cannot know.
func copyPipeCommand(w eword) bool {
	if w.dynamic {
		return true
	}
	n := strings.ToLower(w.text)
	return strings.HasPrefix(n, "copy-pipe") || strings.HasPrefix(n, "pipe")
}

// selfPaneTarget says why typing into the pane target t of adhoc's server
// asks ("" = allowed): the caller's own pane, a pane id, an index or a
// special token (which may name any pane), or one of adhoc's own windows.
// adhoc's SSH windows (ssh-<host>) keep the remote checks, and other plain
// window names (build, work) are windows claude made.
func (g *guardRun) selfPaneTarget(t eword) string {
	const other = "keys typed into one of adhoc's panes"
	if t.dynamic {
		return other
	}
	v := t.text
	switch {
	case v == "":
		return "keys typed into its own pane"
	case g.self != nil && v == g.self.OwnPane:
		return "keys typed into its own pane"
	case strings.HasPrefix(v, "%"), strings.HasPrefix(v, "@"), strings.ContainsAny(v, "{}!^$+*?["), v == "-":
		return other
	}
	if g.tmuxMade[v] {
		return ""
	}
	sess, rest, hasSess := strings.Cut(v, ":")
	if !hasSess {
		rest = v
	}
	win, pane, hasPane := rest, "", false
	if i := strings.LastIndexByte(rest, '.'); i >= 0 {
		win, pane, hasPane = rest[:i], rest[i+1:], true
	}
	if g.tmuxMade[win] {
		return ""
	}
	// =name asks for an exact match; without it tmux also takes a name
	// that only starts the window's name (ma is main).
	exact := strings.HasPrefix(win, "=")
	win = strings.TrimPrefix(win, "=")
	sess = strings.TrimPrefix(sess, "=")
	names := func(w string) bool {
		for _, n := range []string{selfMainWindow, selfGridWindow, selfDaemonWin, selfTmuxSession, "s-", "flow-"} {
			if w == n || (!exact && strings.HasPrefix(n, w)) || ((n == "s-" || n == "flow-") && strings.HasPrefix(w, n)) {
				return true
			}
		}
		return false
	}
	switch {
	case strings.HasPrefix(win, "ssh-"):
		return ""
	case win == "":
		return other // the current window of a session
	case isDigits(win) || (hasPane && (pane == "" || isDigits(pane)) && win == ""):
		return other
	case names(win):
		return other
	}
	return ""
}

// names0 reports a name that is (or names the kind of) one of adhoc's own
// windows or its session.
func names0(w string) bool {
	switch w {
	case selfMainWindow, selfGridWindow, selfDaemonWin, selfTmuxSession:
		return true
	}
	return strings.HasPrefix(w, "s-") || strings.HasPrefix(w, "flow-") || strings.HasPrefix(w, "ssh-")
}

// madeTmux records a window or session name the command line creates.
func (g *guardRun) madeTmux(name string) {
	if g.tmuxMade == nil {
		g.tmuxMade = map[string]bool{}
	}
	g.tmuxMade[name] = true
}

// adhocVerbClass is how the guard treats an adhoc CLI invocation.
type adhocVerbClass uint8

const (
	verbRead     adhocVerbClass = iota // read-only: allowed everywhere
	verbAttended                       // read-only, but not for flow workers
	verbChange                         // changes adhoc's state or UI
)

// adhocChangeVerbs are the CLI verbs that change adhoc itself.
var adhocChangeVerbs = setOf("form", "palette", "sidebar", "placeholder", "exec-popup", "quit", "kill", "resume",
	"suspend", "new", "show", "rename", "nav", "grid", "focus", "theme", "notify", "hook", "hook-tmux", "ssh",
	"ssh-loop", "bg", "restart-daemon", "self-update", "daemon", "setup-wsl", "guard")

// classifyAdhoc classifies `adhoc ARGS` (R3) and names its verb for the
// reason ("" = none: adhoc's launcher). ok is false for an unknown verb,
// which the CLI rejects (nothing to protect).
func classifyAdhoc(args []eword) (verb string, cls adhocVerbClass, ok bool) {
	if len(args) == 0 {
		return "", verbChange, true
	}
	a0 := args[0]
	if a0.dynamic {
		return a0.text, verbChange, true
	}
	sub := func(i int) string {
		if i < len(args) && !args[i].dynamic {
			return args[i].text
		}
		return "\x00"
	}
	verb = a0.text
	switch verb {
	case "exec", "list", "ls", "version", "help", "-h", "--help", "usage", "events":
		return verb, verbRead, true
	case "doctor":
		return verb, verbAttended, true
	case "restore":
		for _, a := range args[1:] {
			if a.dynamic || !strings.HasPrefix(a.text, "-") {
				return verb, verbChange, true
			}
		}
		return verb, verbRead, true
	case "orchestrate":
		if sub(1) == "status" {
			return verb + " status", verbRead, true
		}
		return verb, verbChange, true
	case "guard":
		if sub(1) == "window" && sub(2) == "status" {
			return "guard window status", verbAttended, true
		}
		return verb, verbChange, true
	case "worktree":
		if sub(1) == "list" {
			return verb + " list", verbRead, true
		}
		return verb, verbChange, true
	case "flow":
		switch s := sub(1); s {
		case "list", "ls", "show", "logs":
			return verb + " " + s, verbRead, true
		}
		return verb, verbChange, true
	case "report", "reports":
		switch s := sub(1); s {
		case "list", "ls":
			return verb + " " + s, verbAttended, true
		}
		return verb, verbChange, true
	case "git":
		for _, a := range args[1:] {
			if a.dynamic || a.text == "--popup" || a.text == "-popup" {
				return verb + " --popup", verbChange, true
			}
		}
		return verb, verbAttended, true
	}
	if strings.HasPrefix(verb, "-") {
		return "", verbChange, true // the launcher with flags
	}
	if adhocChangeVerbs[verb] {
		return verb, verbChange, true
	}
	return verb, verbRead, false
}

// adhocOtherInstance reports whether an adhoc command talks to another
// adhoc instance than the protected one: ADHOC_HOME is set for it to
// another value (a value the guard cannot know counts as another
// instance only while the protected instance has no ADHOC_HOME, since
// any ADHOC_HOME then names other directories).
func (g *guardRun) adhocOtherInstance(ci *cmdInfo, env *evalEnv) bool {
	own := ""
	if g.self != nil {
		own = g.self.AdhocHome
	}
	v, set := envValue("ADHOC_HOME", ci, env)
	if !set {
		return false
	}
	if v.dynamic {
		return own == ""
	}
	return filepath.Clean(v.text) != filepath.Clean(own) && !(v.text == "" && own == "")
}

// adhocSelf applies R3 to a local `adhoc ARGS` command.
func (g *guardRun) adhocSelf(args []eword, ci *cmdInfo, env *evalEnv, cmd string) {
	verb, cls, ok := classifyAdhoc(args)
	if !ok || cls == verbRead || g.adhocOtherInstance(ci, env) {
		return
	}
	if g.flowMode {
		shown := "adhoc"
		if verb != "" {
			shown += " " + sanitizeText(verb)
		}
		g.add(finding{kind: findLocal, pattern: PatternLocal + shown + " (changes adhoc's state)", cmd: cmd})
		return
	}
	if cls == verbAttended {
		return
	}
	g.selfFind(PatternSelfCLI, "", cmd)
}

// selfInspectors only inspect the paths they name (or print them): a
// socket path among their arguments connects to nothing.
var selfInspectors = setOf("ls", "stat", "file", "test", "[", "[[", "realpath", "readlink", "lsof", "ss", "fuser",
	"echo", "printf", "basename", "dirname", "namei", "du", "grep", "egrep", "fgrep", "rg", "ag", "git", "adhoc",
	// shell builtins that only set variables (the tmux rule reads $TMUX)
	"export", "local", "declare", "typeset", "readonly", "unset")

// selfMention applies R4's mention rule to a local command: a program
// other than adhoc (and tmux, for the tmux socket) that names adhoc's
// control socket or tmux server socket, as a word or (for program text a
// code runner or launcher runs) anywhere in its text. Paths are compared
// after "~" expansion, cleaning, resolving symlinks and by inode, also
// inside an argument (socat's UNIX-CONNECT:<path>,retry=1, --opt=<path>).
// A program that makes links (ln, cp -s, mv, install, ...) is also caught
// when it points anything at the tmux socket or its directory, or puts an
// entry into that directory, with relative link targets read the way the
// link will (from the link's directory).
func (g *guardRun) selfMention(name string, args []eword, ci *cmdInfo) {
	s := g.self
	if s == nil || selfInspectors[name] || wrapperNames[name] || len(args) == 0 {
		return
	}
	ctlTail := "adhoc/ctl.sock"
	tmuxTail := ""
	if d, b := filepath.Base(filepath.Dir(s.TmuxSocket)), filepath.Base(s.TmuxSocket); strings.HasPrefix(d, "tmux-") {
		tmuxTail = d + "/" + b
	}
	cmd := strings.TrimSpace(name + " " + joinText(args))
	if isCodeRunner(name) || launchers[name] {
		text := joinText(args)
		if in := ci.stdin(); in.has && in.kind == stStatic {
			text += "\n" + in.text
		}
		text = normSlashes(text)
		for _, needle := range []string{s.CtlSocket, ctlTail, s.TmuxSocket, tmuxTail} {
			if needle == "" || (name == "tmux" && (needle == s.TmuxSocket || needle == tmuxTail)) {
				continue
			}
			if strings.Contains(text, needle) {
				w := "control socket"
				if needle == s.TmuxSocket || needle == tmuxTail {
					w = "tmux server socket"
				}
				g.selfFind(PatternSelfSocket, w, cmd)
				return
			}
		}
		return
	}
	if linkMakers[name] && g.selfLinkMention(args) {
		g.selfFind(PatternSelfSocket, "tmux socket link", cmd)
		return
	}
	for _, a := range args {
		if g.fs.stopped() {
			return // out of time: the check asks (budgetFinding)
		}
		for _, c := range mentionCandidates(a.text) {
			if w := g.socketMention(name, c, ctlTail, tmuxTail); w != "" {
				g.selfFind(PatternSelfSocket, w, cmd)
				return
			}
		}
	}
}

// normSlashes collapses "//" and "/./" in program text, so a socket path
// spelled with them is still found.
func normSlashes(t string) string {
	for strings.Contains(t, "//") {
		t = strings.ReplaceAll(t, "//", "/")
	}
	for strings.Contains(t, "/./") {
		t = strings.ReplaceAll(t, "/./", "/")
	}
	return t
}

// mentionCandidates are the paths an argument may name: the argument
// itself, and each part of it split at ":", "," and "=" (socat addresses,
// --opt=value).
func mentionCandidates(a string) []string {
	out := []string{a}
	if strings.ContainsAny(a, ":,=") {
		for _, f := range strings.FieldsFunc(a, func(r rune) bool { return r == ':' || r == ',' || r == '=' }) {
			if f != a {
				out = append(out, f)
			}
		}
	}
	return out
}

// sameFilePath reports whether the absolute paths a and b reach the same
// file: equal once cleaned or resolved (canonPath), or the same inode.
func sameFilePath(a, b string) bool { return (*fsView)(nil).samePath(a, b) }

// socketMention says which of adhoc's sockets the path word c names ("" =
// none): by suffix as written, or after making it absolute ("~", the
// working directory) and comparing cleaned, resolved and by inode.
func (g *guardRun) socketMention(name, c, ctlTail, tmuxTail string) string {
	s := g.self
	t := strings.TrimRight(c, "/")
	ctl := func(p string) bool {
		return (s.CtlSocket != "" && strings.HasSuffix(p, s.CtlSocket)) || strings.HasSuffix(p, ctlTail)
	}
	tm := func(p string) bool {
		return name != "tmux" && ((s.TmuxSocket != "" && strings.HasSuffix(p, s.TmuxSocket)) ||
			(tmuxTail != "" && strings.HasSuffix(p, "/"+tmuxTail)))
	}
	switch {
	case ctl(t):
		return "control socket"
	case tm(t):
		return "tmux server socket"
	}
	p, ok := g.absSocketPath(t)
	if !ok || p == "" {
		return ""
	}
	cl := filepath.Clean(p)
	switch {
	case ctl(cl) || g.fs.samePath(p, s.CtlSocket):
		return "control socket"
	case name != "tmux" && (tm(cl) || g.fs.samePath(p, s.TmuxSocket)):
		return "tmux server socket"
	}
	return ""
}

// selfLinkMention reports whether a link maker's arguments point anything
// at adhoc's tmux socket or its directory, or put an entry into that
// directory: each argument (and an option's value) is made absolute from
// the working directory and, for a link target, from the directory of
// every other argument (where a symlink reads it).
func (g *guardRun) selfLinkMention(args []eword) bool {
	s := g.self
	if s.TmuxSocket == "" {
		return false
	}
	sock := s.TmuxSocket
	dir := filepath.Dir(sock)
	if dir == "/" || dir == "." {
		return false
	}
	var words []string
	for _, a := range args {
		if a.dynamic {
			continue
		}
		t := a.text
		if strings.HasPrefix(t, "-") {
			if _, v, ok := strings.Cut(t, "="); ok {
				t = v
			} else {
				continue
			}
		}
		if t != "" {
			words = append(words, t)
		}
	}
	var abs []string
	for _, w := range words {
		if p, ok := g.absSocketPath(w); ok {
			abs = append(abs, p)
		}
	}
	hit := func(p string) bool {
		cl := filepath.Clean(p)
		return g.fs.samePath(p, sock) || g.fs.samePath(p, dir) || g.fs.samePath(filepath.Dir(cl), dir)
	}
	for _, p := range abs {
		if hit(p) {
			return true
		}
	}
	for _, w := range words {
		if filepath.IsAbs(w) || strings.HasPrefix(w, "~") {
			continue
		}
		for _, o := range abs {
			if g.fs.stopped() {
				return false // out of time: the check asks (budgetFinding)
			}
			if hit(joinRaw(filepath.Dir(o), w)) || hit(joinRaw(o, w)) {
				return true
			}
		}
	}
	return false
}

// selfFallbackRE finds, in a command line the parser cannot read, an
// adhoc verb that changes adhoc, or a tmux command that drives a server.
var (
	selfAdhocFallbackRE = regexp.MustCompile(`(?:^|[\s;&|(` + "`" + `])adhoc\s+(?:form|guard|kill|quit|resume|suspend|new|show|rename|palette|sidebar|placeholder|exec-popup|nav|grid|focus|theme|notify|hook|hook-tmux|ssh|ssh-loop|bg|restart-daemon|self-update|daemon|setup-wsl|orchestrate\s+(?:on|off|toggle)|restore\s+[^\s-])`)
	selfTmuxFallbackRE  = regexp.MustCompile(`\btmux\b[^\n;|&]*\s(?:send-keys\s[^\n;|&]*-K|run-shell|run|if-shell|bind-key|bind|source-file|set-option|set|setw|set-hook|set-environment|display-popup|popup|respawn-pane|respawn-window|kill-server|attach|attach-session|switch-client|switchc|copy-pipe\S*)\b`)
)

// selfFallback is the conservative text scan of the self rules for a
// command line the guard cannot follow.
func (g *guardRun) selfFallback(raw string) { g.selfFallbackWith(raw, true) }

// selfFallbackWith is selfFallback, with the tmux scan only when tmux is
// set.
func (g *guardRun) selfFallbackWith(raw string, tmux bool) {
	if selfAdhocFallbackRE.MatchString(raw) {
		if g.flowMode {
			g.add(finding{kind: findLocal, pattern: PatternLocal + "adhoc (changes adhoc's state)", cmd: raw})
		} else {
			g.selfFind(PatternSelfCLI, "", raw)
		}
	}
	s := g.self
	if s == nil {
		return
	}
	if strings.Contains(raw, "adhoc/ctl.sock") || (s.CtlSocket != "" && strings.Contains(raw, s.CtlSocket)) {
		g.selfFind(PatternSelfSocket, "control socket", raw)
	}
	if tmux && selfTmuxFallbackRE.MatchString(raw) {
		g.selfFind(PatternSelfTmux, "a command the guard could not read", raw)
	}
}

// tmuxRunRE is a tmux command in a command line's text and what follows
// it up to the next separator.
var tmuxRunRE = regexp.MustCompile(`\btmux\b([^\n;|&]*)`)

// otherTmuxOnly reports whether every tmux the text names is a plain
// command to another server than adhoc's: "-L name" (the name of that
// server, a plain name), then at once one of the tmux commands that run
// no shell command and read no commands (tmuxPlainCmds, by its exact name:
// tmux also takes a command's unique prefix, which is not trusted), and
// nothing in it that can run or hide a command (quotes, expansions,
// escapes, redirections). Every "tmux" in the text must be one of these,
// so one inside quotes (tmux -L x run-shell "tmux -L adhoc ...") is not
// overlooked. Such a line does not touch adhoc's server, read in full or
// not.
func (g *guardRun) otherTmuxOnly(raw string) bool {
	ms := tmuxRunRE.FindAllStringSubmatch(raw, -1)
	if len(ms) == 0 || strings.Count(raw, "tmux") != len(ms) {
		return false
	}
	own := "adhoc"
	if g.self != nil && g.self.SocketName != "" {
		own = g.self.SocketName
	}
	for _, m := range ms {
		if strings.ContainsAny(m[1], "\"'`$\\(){}<>#") || strings.Contains(m[0], "TMUX") {
			return false
		}
		f := strings.Fields(m[1])
		if len(f) < 3 || f[0] != "-L" || f[1] == own || f[1] == "default" || strings.ContainsAny(f[1], "/.~") ||
			!tmuxPlainCmds[f[2]] {
			return false
		}
	}
	return true
}

// tmuxPlainCmds are tmux commands (and their aliases) that run no shell
// command, start no pane and read no commands from elsewhere.
var tmuxPlainCmds = map[string]bool{
	"set-option": true, "set": true, "show-options": true, "show": true, "set-window-option": true, "setw": true,
	"show-window-options": true, "showw": true, "list-sessions": true, "ls": true, "list-windows": true, "lsw": true,
	"list-panes": true, "lsp": true, "list-clients": true, "lsc": true, "list-buffers": true, "lsb": true,
	"list-keys": true, "lsk": true, "list-commands": true, "lscm": true, "has-session": true, "has": true,
	"kill-server": true, "kill-session": true, "kill-window": true, "killw": true, "kill-pane": true, "killp": true,
	"capture-pane": true, "capturep": true, "show-buffer": true, "showb": true, "rename-session": true,
	"rename": true, "rename-window": true, "renamew": true, "select-window": true, "selectw": true,
	"select-pane": true, "selectp": true, "resize-pane": true, "resizep": true, "server-info": true, "info": true,
}

// selfText is the reason sentence of a findSelf finding (without the
// final period). It never names how adhoc's own controls are opened.
func (g *guardRun) selfText(f finding) string {
	cmd := g.shownCmd(f)
	confirm := ". Confirm it yourself"
	if g.unattended {
		confirm = ""
	}
	switch f.pattern {
	case PatternSelfTmux:
		return fmt.Sprintf("adhoc's tmux server runs your sessions and its keys open adhoc's own controls; this command (%s) would act on it from inside a session: %s%s",
			f.why, cmd, confirm)
	case PatternSelfSocket:
		if f.why == "tmux socket link" {
			return fmt.Sprintf("this makes a link to adhoc's tmux server socket, or an entry in its directory, from inside a session (a later tmux command could reach adhoc's server through it): %s%s", cmd, confirm)
		}
		if f.why == "tmux server socket" {
			return fmt.Sprintf("this connects to adhoc's tmux server socket from inside a session (only tmux should talk to it): %s%s", cmd, confirm)
		}
		return fmt.Sprintf("this connects to adhoc's control socket from inside a session (only adhoc should talk to it): %s%s", cmd, confirm)
	}
	return fmt.Sprintf("this changes adhoc itself (its sessions, keys or daemon) from inside a session: %s%s", cmd, confirm)
}

// AskSummary is the one-line summary of an ask the guard logs:
// "<hosts> · <pattern> · <command excerpt>", sanitized, the excerpt at
// most 120 runes (cmd is the command line as typed, or a file tool's
// path).
func AskSummary(d Decision, cmd string) string {
	var parts []string
	if h := sanitizeText(d.Host); h != "" {
		parts = append(parts, h)
	}
	if p := sanitizeText(d.Pattern); p != "" {
		parts = append(parts, p)
	}
	ex := strings.Join(strings.Fields(sanitizeText(cmd)), " ")
	if r := []rune(ex); len(r) > 120 {
		ex = string(r[:119]) + "…"
	}
	if ex != "" {
		parts = append(parts, ex)
	}
	return strings.Join(parts, " · ")
}
