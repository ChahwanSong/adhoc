package remote

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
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
}

// NewSelfContext builds the SelfContext of the hook's environment. It runs
// nothing (no tmux call).
func NewSelfContext(p paths.Paths, getenv func(string) string) *SelfContext {
	s := &SelfContext{
		SocketName:    p.Socket,
		InheritedTMUX: getenv("TMUX"),
		OwnPane:       getenv("TMUX_PANE"),
		CtlSocket:     p.CtlSocket,
		RuntimeDir:    p.RuntimeDir,
		AdhocHome:     getenv("ADHOC_HOME"),
		XDGRuntime:    getenv("XDG_RUNTIME_DIR"),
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

// sameSocket reports whether a and b both exist and are the same file
// (a hard link or a path through symlinks).
func sameSocket(a, b string) bool {
	sa, err := os.Stat(a)
	if err != nil {
		return false
	}
	sb, err := os.Stat(b)
	return err == nil && os.SameFile(sa, sb)
}

// otherDir reports whether dir is provably another directory than own: it
// exists now as a real directory (not a symlink the command line could
// repoint) that is not own.
func otherDir(dir, own string) bool {
	if dir == own {
		return false
	}
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() {
		return false
	}
	if oi, err := os.Stat(own); err == nil && os.SameFile(fi, oi) {
		return false
	}
	return true
}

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
		p := w.text
		if !filepath.IsAbs(p) {
			if g.cwd == "" || !filepath.IsAbs(g.cwd) {
				// After a cd the guard cannot follow (or with no known
				// working directory) a relative path may name any socket.
				return srvAdhoc
			}
			p = filepath.Join(g.cwd, p)
		}
		p = filepath.Clean(p)
		if p == s.TmuxSocket || resolvePath(p) == s.TmuxSocket || sameSocket(p, s.TmuxSocket) {
			return srvAdhoc
		}
		if s.isSocketName(filepath.Base(p)) && !otherDir(filepath.Dir(p), filepath.Dir(s.TmuxSocket)) {
			// adhoc's socket name in a directory the command line may
			// point at adhoc's (a symlink it creates first).
			return srvAdhoc
		}
		return srvOther
	}
	if w, ok := opts['L']; ok {
		if w.dynamic {
			return srvAdhoc
		}
		for _, n := range s.socketNames() {
			if w.text == n {
				return srvAdhoc
			}
		}
		return srvOther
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
	if v.text == "" {
		if s.SocketName == "default" {
			return srvAdhoc
		}
		return srvOther
	}
	f, _, _ := strings.Cut(v.text, ",")
	if filepath.Clean(f) == s.TmuxSocket {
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
	"echo", "printf", "basename", "dirname", "namei", "du", "grep", "egrep", "fgrep", "rg", "ag", "git", "adhoc")

// selfMention applies R4's mention rule to a local command: a program
// other than adhoc (and tmux, for the tmux socket) that names adhoc's
// control socket or tmux server socket, as a word or (for program text a
// code runner or launcher runs) anywhere in its text.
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
	which := func(w string) string {
		switch {
		case s.CtlSocket != "" && strings.HasSuffix(w, s.CtlSocket), strings.HasSuffix(w, ctlTail):
			return "control socket"
		case name != "tmux" && ((s.TmuxSocket != "" && strings.HasSuffix(w, s.TmuxSocket)) || (tmuxTail != "" && strings.HasSuffix(w, "/"+tmuxTail))):
			return "tmux server socket"
		}
		return ""
	}
	cmd := strings.TrimSpace(name + " " + joinText(args))
	if isCodeRunner(name) || launchers[name] {
		text := joinText(args)
		if in := ci.stdin(); in.has && in.kind == stStatic {
			text += "\n" + in.text
		}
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
	for _, a := range args {
		t := strings.TrimRight(a.text, "/")
		if w := which(t); w != "" {
			g.selfFind(PatternSelfSocket, w, cmd)
			return
		}
	}
}

// selfFallbackRE finds, in a command line the parser cannot read, an
// adhoc verb that changes adhoc, or a tmux command that drives a server.
var (
	selfAdhocFallbackRE = regexp.MustCompile(`(?:^|[\s;&|(` + "`" + `])adhoc\s+(?:form|guard|kill|quit|resume|suspend|new|show|rename|palette|sidebar|placeholder|exec-popup|nav|grid|focus|theme|notify|hook|hook-tmux|ssh|ssh-loop|bg|restart-daemon|self-update|daemon|setup-wsl|orchestrate\s+(?:on|off|toggle)|restore\s+[^\s-])`)
	selfTmuxFallbackRE  = regexp.MustCompile(`\btmux\b[^\n;|&]*\s(?:send-keys\s[^\n;|&]*-K|run-shell|run|if-shell|bind-key|bind|source-file|set-option|set|setw|set-hook|set-environment|display-popup|popup|respawn-pane|respawn-window|kill-server|attach|attach-session|switch-client|switchc|copy-pipe\S*)\b`)
)

// selfFallback is the conservative text scan of the self rules for a
// command line the guard cannot follow.
func (g *guardRun) selfFallback(raw string) {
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
	if selfTmuxFallbackRE.MatchString(raw) {
		g.selfFind(PatternSelfTmux, "a command the guard could not read", raw)
	}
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
