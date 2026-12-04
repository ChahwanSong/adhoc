package remote

import (
	"regexp"
	"strconv"
	"strings"
)

// Remote command kinds.
type rcKind uint8

const (
	rcNone     rcKind = iota // nothing runs (interactive login, control command)
	rcScript                 // text runs in the remote shell / CLI
	rcOpaque                 // something runs that the guard cannot see
	rcUpload                 // files are written on the host
	rcDownload               // files are read from the host
)

type remoteCmd struct {
	kind rcKind
	text string // rcScript: the remote command line
	cmd  string // the local command, for findings
}

// remote checks what runs on t.
func (g *guardRun) remote(t *target, rc remoteCmd, depth int) {
	g.sawRemote = true
	switch rc.kind {
	case rcScript:
		switch t.kind {
		case tkCLI:
			g.cliRemote(t, rc.text, false, depth)
		case tkUnknown:
			g.cliRemote(t, rc.text, true, depth)
			g.remoteShell(t, rc.text, depth)
		default:
			g.remoteShell(t, rc.text, depth)
		}
	case rcOpaque, rcUpload:
		if g.quiet == 0 {
			g.remoteExtra++ // something runs or is written that no pattern sees
		}
	}
	switch rc.kind {
	case rcOpaque:
		if g.critical(t) {
			g.add(finding{kind: findOpaque, host: t.label, pattern: PatternOpaque, cmd: rc.cmd, note: unresolvedNote(t)})
		}
	case rcUpload:
		if g.critical(t) && !g.allowed(collapse(rc.cmd)) {
			g.add(finding{kind: findWrite, host: t.label, pattern: PatternCriticalWrite, cmd: rc.cmd, note: unresolvedNote(t)})
		}
	}
}

func (g *guardRun) remoteShell(t *target, text string, depth int) {
	g.scriptText(text, t, newEnv(), depth+1)
}

// cliRemote checks a switch CLI command line, split at newlines and ";".
// dangerOnly (hosts of unknown kind, also checked as a shell) applies only
// the vendor CLI patterns and skips the read-only rule.
func (g *guardRun) cliRemote(t *target, text string, dangerOnly bool, depth int) {
	for _, seg := range strings.FieldsFunc(text, func(r rune) bool { return r == '\n' || r == ';' || r == '\r' }) {
		s := collapse(seg)
		if s == "" {
			continue
		}
		low := strings.ToLower(s)
		if !dangerOnly {
			if script, ok := junosShellCommand(s); ok {
				// Junos `start shell [user root] command "..."` runs a
				// Unix command.
				lt := *t
				lt.kind = tkLinux
				lt.host.Type = TypeLinux
				lt.host.Vendor = ""
				g.remoteShell(&lt, script, depth)
				continue
			}
			for _, esc := range []string{"bash ", "run bash "} {
				if rest, ok := strings.CutPrefix(low, esc); ok {
					lt := *t
					lt.kind = tkLinux
					lt.host.Type = TypeLinux
					lt.host.Vendor = ""
					g.remoteShell(&lt, s[len(s)-len(rest):], depth)
					s = ""
					break
				}
			}
			if s == "" {
				continue
			}
		}
		before := g.addCalls
		if g.allowed(s) {
			g.countExtra(dangerOnly, before)
			continue
		}
		for _, r := range g.rulesFor(t) {
			if dangerOnly && !strings.HasPrefix(r.re.String(), cliStart) {
				continue
			}
			if g.spend(len(s)) && r.re.MatchString(s) {
				g.addAt(t, finding{kind: findDanger, host: t.label, pattern: r.name, cmd: s})
			}
		}
		g.scanBase64(t, s)
		if !dangerOnly && g.critical(t) && !g.cliReadOnly(t, s) {
			g.add(finding{kind: findWrite, host: t.label, pattern: PatternCriticalWrite, cmd: s, note: unresolvedNote(t)})
		}
		g.countExtra(dangerOnly, before)
	}
}

// countExtra counts a switch CLI line that raised no finding since before
// (remoteExtra). A host of unknown kind (dangerOnly) is also checked as a
// shell, which counts its commands.
func (g *guardRun) countExtra(dangerOnly bool, before int) {
	if !dangerOnly && g.quiet == 0 && g.addCalls == before {
		g.remoteExtra++
	}
}

var junosShellRE = regexp.MustCompile(`(?i)^start\s+shell(?:\s+(?:sh|csh|tcsh))?(?:\s+user\s+\S+)?\s+command\s+(.*)$`)

// junosShellCommand returns the Unix command of a Junos `start shell
// [sh] [user U] command "<cmd>"` line, unquoted.
func junosShellCommand(s string) (string, bool) {
	m := junosShellRE.FindStringSubmatch(s)
	if m == nil {
		return "", false
	}
	c := strings.TrimSpace(m[1])
	if len(c) >= 2 && (c[0] == '"' || c[0] == '\'') && c[len(c)-1] == c[0] {
		c = c[1 : len(c)-1]
	}
	return c, true
}

// remoteTool handles commands that reach other hosts. It reports false
// for any other command.
func (g *guardRun) remoteTool(name string, av []eword, ci *cmdInfo, at *target, env *evalEnv, depth int, stdinArgs bool) bool {
	args := av[1:]
	cmd := joinText(av)
	switch name {
	case "ssh", "autossh":
		if name == "autossh" {
			args, _ = skipOptsKeep(args, "M", "f")
		}
		g.ssh(args, ci, cmd, depth, stdinArgs)
	case "mosh":
		g.mosh(args, cmd, depth)
	case "scp":
		g.sshProgramOpts(args, depth)
		g.copyTool(args, "cDFiJlloPSX", nil, cmd)
	case "rsync":
		g.rsync(args, cmd, depth)
	case "sftp":
		ops := operands(args, "BbcDFiJlPRSsX", nil, true)
		if len(ops) == 0 {
			return true
		}
		// Batch files, stdin and an interactive session all run sftp
		// commands (rm, rename, put) the guard does not see.
		g.sshProgramOpts(args, depth)
		host, _, _ := remoteSpec(ops[0].text, true)
		g.remote(g.resolveHost(host, ops[0].dynamic), remoteCmd{kind: rcOpaque, cmd: cmd}, depth)
	case "pdsh", "pdcp", "rpdcp", "clush":
		g.pdsh(name, args, ci, env, cmd, depth, stdinArgs)
	case "ansible":
		g.ansible(args, cmd, depth)
	case "ansible-playbook", "ansible-pull", "ansible-console":
		g.ansiblePlaybook(args, cmd, depth)
	case "adhoc":
		if at == nil {
			g.adhocSelf(args, ci, env, cmd)
		}
		g.adhocExec(args, ci, cmd, depth)
	case "ipmitool":
		host := ""
		for i := 0; i < len(args); i++ {
			switch a := args[i].text; {
			case a == "-H" && i+1 < len(args):
				host = args[i+1].text
				if args[i+1].dynamic {
					host = "$?"
				}
			case strings.HasPrefix(a, "-H") && len(a) > 2:
				// -H<host>, joined as getopt allows.
				host = a[2:]
				if args[i].dynamic {
					host = "$?"
				}
			}
		}
		if host == "" {
			return false
		}
		g.sawRemote = true
		t := g.resolveHost(host, strings.HasPrefix(host, "$"))
		t.kind = tkUnknown
		g.leaf(av, ci, t)
	default:
		return false
	}
	if at != nil && (name == "scp" || name == "rsync" || name == "sftp" || name == "pdcp" || name == "rpdcp") {
		g.leaf(av, ci, at) // a transfer also writes on the host it runs on
	}
	return true
}

// sshProgramOpts checks the local commands scp/sftp options run: -S
// program and -o ProxyCommand/LocalCommand/KnownHostsCommand values (they
// may start another ssh).
func (g *guardRun) sshProgramOpts(args []eword, depth int) {
	for i := 0; i < len(args); i++ {
		a := args[i].text
		if a == "--" {
			return
		}
		if len(a) < 2 || a[0] != '-' || a[1] == '-' {
			continue
		}
		val, valDyn := a[2:], args[i].dynamic
		if val == "" && i+1 < len(args) && (a[1] == 'S' || a[1] == 'o') {
			i++
			val, valDyn = args[i].text, args[i].dynamic
		}
		switch a[1] {
		case 'S':
			g.commandVar("RSYNC_RSH", eword{text: val, dynamic: valDyn}, nil, newEnv(), depth)
		case 'o':
			k, v := splitSSHOption(val)
			if (k == "proxycommand" || k == "localcommand" || k == "knownhostscommand") && !strings.EqualFold(v, "none") {
				g.scriptText(v, nil, newEnv(), depth+1)
			}
		}
	}
}

// skipOptsKeep removes the given options (with values for those in
// argShort, alone for those in flags) and keeps the rest.
func skipOptsKeep(args []eword, argShort, flags string) ([]eword, bool) {
	var out []eword
	removed := false
	for i := 0; i < len(args); i++ {
		a := args[i].text
		if len(a) == 2 && a[0] == '-' && strings.IndexByte(argShort, a[1]) >= 0 {
			i++
			removed = true
			continue
		}
		if len(a) > 2 && a[0] == '-' && strings.IndexByte(argShort, a[1]) >= 0 {
			removed = true
			continue
		}
		if len(a) == 2 && a[0] == '-' && strings.IndexByte(flags, a[1]) >= 0 {
			removed = true
			continue
		}
		out = append(out, args[i])
	}
	return out, removed
}

// sshArgFlags are the OpenSSH client options that take a value.
const sshArgFlags = "BbcDEeFIiJLlmOoPpQRSWw"

// ssh handles "ssh [opts] dest [opts] [command...]". OpenSSH parses
// options again after the destination, up to the first non-option.
func (g *guardRun) ssh(args []eword, ci *cmdInfo, cmd string, depth int, stdinArgs bool) {
	var dest *eword
	var remoteOpt, hostOpt string
	noCmd, subsystem, ownConfig, hostOptDyn := false, false, false, false
	// routed: an option that may send the command elsewhere than the
	// destination resolves to (an existing mux master, a proxy, another
	// host key name, canonicalized names): target.mapped.
	routed := false
	i := 0
	for i < len(args) {
		a := args[i].text
		if a == "--" {
			i++
			if dest == nil && i < len(args) {
				dest = &args[i]
				i++
			}
			break
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 && !args[i].dynamic {
			i++
			for j := 1; j < len(a); j++ {
				c := a[j]
				if strings.IndexByte(sshArgFlags, c) >= 0 {
					val, valDyn := a[j+1:], false
					if val == "" && i < len(args) {
						val, valDyn = args[i].text, args[i].dynamic
						i++
					}
					switch c {
					case 'o':
						k, v := splitSSHOption(val)
						routed = routed || valDyn // an option the guard cannot read
						switch k {
						case "remotecommand":
							remoteOpt = v
						case "sessiontype":
							noCmd = noCmd || strings.EqualFold(v, "none")
							subsystem = subsystem || strings.EqualFold(v, "subsystem")
						case "hostname":
							hostOpt, hostOptDyn = v, valDyn
						case "include":
							ownConfig = true
						case "controlpath", "hostkeyalias", "proxyusefdpass", "canonicalizehostname":
							routed = routed || valDyn || !strings.EqualFold(v, "none") && !strings.EqualFold(v, "no")
						case "proxycommand", "localcommand", "knownhostscommand":
							// Run locally, and may hold another ssh.
							if !strings.EqualFold(v, "none") {
								routed = routed || k == "proxycommand"
								g.scriptText(v, nil, newEnv(), depth+1)
							}
						}
					case 'S':
						routed = routed || !strings.EqualFold(val, "none") || valDyn
					case 'F':
						ownConfig = true
					case 'O', 'W', 'Q':
						noCmd = true
					}
					break
				}
				switch c {
				case 'N', 'G', 'V':
					noCmd = true
				case 's':
					subsystem = true
				}
			}
			continue
		}
		if dest == nil {
			dest = &args[i]
			i++
			continue
		}
		break
	}
	rest := args[min(i, len(args)):]
	var t *target
	switch {
	case dest != nil:
		t = g.resolveHost(dest.text, dest.dynamic)
	case stdinArgs:
		t = &target{label: "?", dynamic: true, kind: tkUnknown}
	default:
		return
	}
	targets := []*target{t}
	if hostOpt != "" {
		// -o HostName=x connects to x whatever the destination says.
		targets = append(targets, g.resolveHost(hostOpt, hostOptDyn || strings.Contains(hostOpt, "%")))
	}
	g.sawRemote = true
	for _, t := range targets {
		t.mapped = t.mapped || routed
		if ownConfig {
			// -F: a config of the command's choosing may carry a
			// RemoteCommand, LocalCommand or another HostName.
			t.mapped = true
			g.remote(t, remoteCmd{kind: rcOpaque, cmd: cmd + " (own ssh config)"}, depth)
		}
		if noCmd {
			continue
		}
		g.sshRun(t, rest, remoteOpt, subsystem, ci, cmd, depth, stdinArgs)
	}
}

// sshRun checks what `ssh ... t [command...]` runs on t.
func (g *guardRun) sshRun(t *target, rest []eword, remoteOpt string, subsystem bool, ci *cmdInfo, cmd string, depth int, stdinArgs bool) {
	if stdinArgs {
		g.remote(t, remoteCmd{kind: rcOpaque, cmd: cmd + " (arguments from stdin)"}, depth)
	}
	text := joinText(rest)
	if text == "" {
		text = remoteOpt
	}
	if subsystem {
		g.remote(t, remoteCmd{kind: rcOpaque, cmd: cmd}, depth)
		return
	}
	in := ci.stdin()
	if text != "" {
		// The remote command reads ssh's stdin: the first command of the
		// remote script gets it (ssh host sudo -i < script, ... | ssh
		// host 'cd /x && bash -s').
		g.withInherit(in, func() {
			g.remote(t, remoteCmd{kind: rcScript, text: text, cmd: cmd}, depth)
		})
		return
	}
	if in.has { // ssh host < script, or a pipeline into ssh host: a login shell reads it
		g.stdinScript(t, in, cmd, depth)
	}
}

// stdinScript checks a script a remote login shell reads on stdin.
func (g *guardRun) stdinScript(t *target, in stdinInfo, cmd string, depth int) {
	if in.kind == stStatic {
		g.remote(t, remoteCmd{kind: rcScript, text: in.text, cmd: cmd}, depth)
		return
	}
	g.sawRemote = true
	switch t.kind {
	case tkCLI:
		// A switch CLI reading unknown input: only the critical rule.
		g.remote(t, remoteCmd{kind: rcOpaque, cmd: cmd + " < (script)"}, depth)
	default:
		g.unreadableScript(t, in, cmd)
	}
}

func splitSSHOption(s string) (key, val string) {
	s = strings.TrimSpace(s)
	i := strings.IndexAny(s, "= \t")
	if i < 0 {
		return strings.ToLower(s), ""
	}
	return strings.ToLower(s[:i]), strings.TrimLeft(s[i:], "= \t")
}

// mosh handles "mosh [opts] host [--] [command...]".
func (g *guardRun) mosh(args []eword, cmd string, depth int) {
	rest, _ := skipOpts(args, "p", []string{"--client", "--server", "--ssh", "--port", "--predict", "--family", "--bind-server"})
	if len(rest) == 0 {
		return
	}
	t := g.resolveHost(rest[0].text, rest[0].dynamic)
	rest = rest[1:]
	if len(rest) > 0 && rest[0].text == "--" {
		rest = rest[1:]
	}
	if len(rest) > 0 {
		g.remote(t, remoteCmd{kind: rcScript, text: joinText(rest), cmd: cmd}, depth)
	}
	g.sawRemote = true
}

// operands returns the non-option arguments. With permute, options may
// appear anywhere (scp, rsync); otherwise they stop at the first operand.
func operands(args []eword, argShort string, argLong []string, permute bool) []eword {
	var out []eword
	for i := 0; i < len(args); i++ {
		a := args[i].text
		if a == "--" {
			return append(out, args[i+1:]...)
		}
		if args[i].dynamic || !strings.HasPrefix(a, "-") || len(a) == 1 {
			out = append(out, args[i])
			if !permute {
				return append(out, args[i+1:]...)
			}
			continue
		}
		if strings.HasPrefix(a, "--") {
			if !strings.Contains(a, "=") && contains(argLong, a) {
				i++
			}
			continue
		}
		for j := 1; j < len(a); j++ {
			if strings.IndexByte(argShort, a[j]) >= 0 {
				if j == len(a)-1 {
					i++
				}
				break
			}
		}
	}
	return out
}

// remoteSpec splits "[user@]host:path", "scp://[user@]host[:port]/path",
// "host::module" or "rsync://host/module" into host and path. A bare
// argument (hostOnly) is a host; otherwise one without ":" or with "/"
// before the first ":" is a local path.
func remoteSpec(s string, hostOnly bool) (host, p string, ok bool) {
	for _, scheme := range []string{"scp://", "sftp://", "rsync://", "ssh://"} {
		if rest, found := strings.CutPrefix(strings.ToLower(s), scheme); found {
			rest = s[len(s)-len(rest):]
			hostPart, pathPart, _ := strings.Cut(rest, "/")
			if i := strings.LastIndexByte(hostPart, '@'); i >= 0 {
				hostPart = hostPart[i+1:]
			}
			if strings.HasPrefix(hostPart, "[") {
				if i := strings.IndexByte(hostPart, ']'); i > 0 {
					hostPart = hostPart[1:i]
				}
			} else if i := strings.IndexByte(hostPart, ':'); i >= 0 {
				hostPart = hostPart[:i]
			}
			return hostPart, "/" + pathPart, hostPart != ""
		}
	}
	if strings.HasPrefix(s, "[") {
		if i := strings.Index(s, "]:"); i > 0 {
			return s[1:i], s[i+2:], true
		}
	}
	i := strings.IndexByte(s, ':')
	if i < 0 {
		if hostOnly {
			return s, "", s != ""
		}
		return "", s, false
	}
	if i == 0 || strings.Contains(s[:i], "/") {
		return "", s, false
	}
	return s[:i], strings.TrimPrefix(s[i+1:], ":"), true
}

// copyTool handles scp-like "sources... destination" transfers.
func (g *guardRun) copyTool(args []eword, argShort string, argLong []string, cmd string) {
	ops := operands(args, argShort, argLong, true)
	if len(ops) < 2 {
		return
	}
	g.transfer(ops, cmd, false, false)
}

// transfer checks each remote operand: the last is the destination
// (written), the others sources (read).
func (g *guardRun) transfer(ops []eword, cmd string, deleteDest, removeSrc bool) {
	for i, op := range ops {
		host, p, ok := remoteSpec(op.text, false)
		if !ok {
			continue
		}
		t := g.resolveHost(host, op.dynamic)
		g.sawRemote = true
		if strings.ContainsAny(p, ";|&$`()<>\n") {
			// The legacy scp protocol (scp -O, old servers) and rsync
			// hand the remote path to the remote shell.
			g.remote(t, remoteCmd{kind: rcScript, text: p, cmd: cmd}, 0)
		}
		if i < len(ops)-1 {
			if removeSrc && !g.disabled["rsync --remove-source-files"] {
				g.addAt(t, finding{kind: findDanger, host: t.label, pattern: "rsync --remove-source-files", cmd: cmd})
			}
			continue
		}
		if deleteDest && !g.disabled["rsync --delete"] && !g.allowed(collapse(cmd)) {
			g.addAt(t, finding{kind: findDanger, host: t.label, pattern: "rsync --delete", cmd: cmd})
		}
		if diskDevRE.MatchString(p) && !g.disabled[PatternDiskRedirect] {
			g.addAt(t, finding{kind: findDanger, host: t.label, pattern: PatternDiskRedirect, cmd: cmd})
		}
		g.remote(t, remoteCmd{kind: rcUpload, cmd: cmd}, 0)
	}
}

var rsyncArgLong = []string{"--rsh", "--rsync-path", "--exclude", "--include", "--filter", "--files-from",
	"--exclude-from", "--include-from", "--temp-dir", "--partial-dir", "--compare-dest", "--copy-dest",
	"--link-dest", "--backup-dir", "--suffix", "--chmod", "--chown", "--usermap", "--groupmap", "--log-file",
	"--log-file-format", "--out-format", "--password-file", "--port", "--timeout", "--contimeout", "--bwlimit",
	"--max-size", "--min-size", "--max-delete", "--modify-window", "--iconv", "--protocol", "--remote-option",
	"--info", "--debug", "--sockopts", "--block-size", "--checksum-choice", "--compress-choice",
	"--compress-level", "--skip-compress", "--address", "--stop-after", "--stop-at", "--write-batch",
	"--only-write-batch", "--read-batch", "--checksum-seed", "--outbuf", "--early-input", "--max-alloc"}

var rsyncPathPlainRE = regexp.MustCompile(`^(?:sudo(?:\s+-\S+)*\s+)?(?:\S*/)?rsync$`)

// rsync handles rsync transfers, --delete and --rsync-path.
func (g *guardRun) rsync(args []eword, cmd string, depth int) {
	deleteDest, removeSrc := false, false
	rsyncPath := ""
	for i, a := range args {
		switch t := a.text; {
		case t == "--del" || strings.HasPrefix(t, "--delete"):
			deleteDest = true
		case t == "--remove-source-files" || t == "--remove-sent-files":
			removeSrc = true
		case strings.HasPrefix(t, "--rsync-path="):
			rsyncPath = strings.TrimPrefix(t, "--rsync-path=")
		case t == "--rsync-path" && i+1 < len(args):
			rsyncPath = args[i+1].text
		case strings.HasPrefix(t, "--rsh="):
			g.commandVar("RSYNC_RSH", eword{text: strings.TrimPrefix(t, "--rsh="), dynamic: a.dynamic}, nil, newEnv(), depth)
		case (t == "--rsh" || t == "-e") && i+1 < len(args):
			g.commandVar("RSYNC_RSH", args[i+1], nil, newEnv(), depth)
		case len(t) > 2 && t[0] == '-' && t[1] != '-' && strings.HasSuffix(t, "e") && !strings.ContainsAny(t[1:len(t)-1], "eBTfM") && i+1 < len(args):
			g.commandVar("RSYNC_RSH", args[i+1], nil, newEnv(), depth) // -avze 'ssh ...'
		}
	}
	ops := operands(args, "eBTfM", rsyncArgLong, true)
	if len(ops) < 2 {
		return
	}
	g.transfer(ops, cmd, deleteDest, removeSrc)
	if rp := collapse(rsyncPath); rp != "" && !rsyncPathPlainRE.MatchString(rp) {
		for _, op := range ops {
			if host, _, ok := remoteSpec(op.text, false); ok {
				g.remote(g.resolveHost(host, op.dynamic), remoteCmd{kind: rcScript, text: rp, cmd: cmd}, depth)
			}
		}
	}
}

// pdsh handles pdsh, pdcp, rpdcp and clush.
func (g *guardRun) pdsh(name string, args []eword, ci *cmdInfo, env *evalEnv, cmd string, depth int, stdinArgs bool) {
	argShort := "wxgXRltufmMFe"
	argLong := []string(nil)
	if name == "clush" {
		argShort = "wxgXlftuoOER"
		argLong = []string{"--nodes", "--exclude", "--group", "--exclude-group", "--user", "--fanout",
			"--connect_timeout", "--command_timeout", "--options", "--dest", "--worker", "--topology",
			"--pick", "--groupsource", "--hostfile", "--color", "--sudo-password"}
	}
	var targets []*target
	copyMode, all := false, false
	// routed: ssh options of the command's choosing (clush -o, pdsh's
	// PDSH_SSH_ARGS[_APPEND]) or another remote command module (-R
	// exec, --worker) may send the command elsewhere than the names say.
	routed := false
	if name != "clush" {
		for _, v := range []string{"PDSH_SSH_ARGS", "PDSH_SSH_ARGS_APPEND", "PDSH_RCMD_TYPE"} {
			if w, set := envValue(v, ci, env); set && (w.dynamic || w.text != "") {
				routed = routed || v != "PDSH_RCMD_TYPE" || w.dynamic || w.text != "ssh"
			}
		}
	}
	i := 0
	for i < len(args) {
		a := args[i].text
		if a == "--" {
			i++
			break
		}
		if args[i].dynamic || !strings.HasPrefix(a, "-") || len(a) == 1 {
			break
		}
		i++
		if strings.HasPrefix(a, "--") {
			key, val, hasVal := strings.Cut(a, "=")
			if !hasVal && contains(argLong, key) && i < len(args) {
				val = args[i].text
				i++
			}
			switch key {
			case "--options", "--worker":
				routed = routed || key == "--options" || val != "ssh"
				continue
			}
			switch key {
			case "--nodes":
				targets = append(targets, g.hostlist(val, args[i-1].dynamic)...)
			case "--group":
				targets = append(targets, mappedTargets(g.groupTargets(val))...)
			case "--copy":
				copyMode = true
			case "--all":
				all = true
			}
			continue
		}
		for j := 1; j < len(a); j++ {
			c := a[j]
			if strings.IndexByte(argShort, c) >= 0 {
				val := a[j+1:]
				dyn := args[i-1].dynamic
				if val == "" && i < len(args) {
					val, dyn = args[i].text, args[i].dynamic
					i++
				}
				switch c {
				case 'w':
					targets = append(targets, g.hostlist(val, dyn)...)
				case 'g':
					targets = append(targets, mappedTargets(g.groupTargets(val))...)
				case 'o':
					routed = routed || name == "clush"
				case 'R':
					routed = routed || name != "clush" && (dyn || val != "ssh")
				}
				break
			}
			switch c {
			case 'a', 'A':
				all = true
			case 'c':
				copyMode = copyMode || name == "clush"
			}
		}
	}
	if all {
		targets = append(targets, g.allHosts("all", true)...)
	}
	if len(targets) == 0 {
		targets = append(targets, &target{label: "$WCOLL", dynamic: true, kind: tkUnknown})
	}
	rest := args[min(i, len(args)):]
	rc := remoteCmd{kind: rcScript, text: joinText(rest), cmd: cmd}
	switch {
	case name == "pdcp" || copyMode:
		rc = remoteCmd{kind: rcUpload, cmd: cmd}
	case name == "rpdcp":
		rc = remoteCmd{kind: rcDownload, cmd: cmd}
	case rc.text == "":
		rc = remoteCmd{kind: rcNone, cmd: cmd}
		if in := ci.stdin(); in.has {
			rc.kind = rcOpaque
			if in.kind == stStatic {
				rc = remoteCmd{kind: rcScript, text: in.text, cmd: cmd}
			}
		}
	}
	in := ci.stdin()
	for _, t := range targets {
		t.mapped = t.mapped || routed
		g.withInherit(in, func() { g.remote(t, rc, depth) })
		if stdinArgs {
			g.remote(t, remoteCmd{kind: rcOpaque, cmd: cmd}, depth)
		}
	}
	g.sawRemote = true
}

// mappedTargets marks ts as resolved by the tool's own configuration (a
// pdsh genders or clush group of that name may hold other hosts than
// adhoc's group): target.mapped.
func mappedTargets(ts []*target) []*target {
	for _, t := range ts {
		t.mapped = true
	}
	return ts
}

// groupTargets resolves comma-separated inventory group names; an unknown
// group becomes an unresolved target.
func (g *guardRun) groupTargets(list string) []*target {
	var out []*target
	for _, name := range strings.Split(list, ",") {
		name = strings.TrimPrefix(strings.TrimSpace(name), "@")
		if name == "" {
			continue
		}
		idx, ok := g.groups[strings.ToLower(name)]
		if !ok {
			out = append(out, &target{label: "group:" + sanitizeText(name), dynamic: true, kind: tkUnknown})
			continue
		}
		for _, i := range idx {
			out = append(out, g.knownTarget(i))
		}
	}
	return out
}

// hostlist expands a pdsh/clush host list ("gpu[1-4,7],user@sw1,@grp").
func (g *guardRun) hostlist(list string, dynamic bool) []*target {
	if dynamic || strings.HasPrefix(list, "^") || list == "-" {
		return []*target{{label: sanitizeText(list), dynamic: true, kind: tkUnknown}}
	}
	var out []*target
	for _, item := range splitTopLevel(list, ',') {
		if strings.HasPrefix(item, "@") {
			out = append(out, mappedTargets(g.groupTargets(item))...)
			continue
		}
		for _, h := range expandBrackets(item, 512) {
			out = append(out, g.resolveHost(h, false))
		}
	}
	return out
}

// splitTopLevel splits s at sep outside [...] and {...}.
func splitTopLevel(s string, sep byte) []string {
	var out []string
	depth, start := 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '[', '{':
			depth++
		case ']', '}':
			depth--
		case sep:
			if depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	return append(out, s[start:])
}

// expandBrackets expands pdsh/clush ranges: "n[1-3,7]x" -> n1x n2x n3x n7x.
func expandBrackets(s string, limit int) []string {
	i := strings.IndexByte(s, '[')
	j := strings.IndexByte(s, ']')
	if i < 0 || j < i {
		return []string{s}
	}
	pre, body, post := s[:i], s[i+1:j], s[j+1:]
	var vals []string
	for _, r := range strings.Split(body, ",") {
		lo, hi, isRange := strings.Cut(r, "-")
		if !isRange {
			vals = append(vals, r)
			continue
		}
		a, err1 := strconv.Atoi(lo)
		b, err2 := strconv.Atoi(hi)
		if err1 != nil || err2 != nil || b < a {
			vals = append(vals, r)
			continue
		}
		for n := a; n <= b && len(vals) < limit; n++ {
			v := strconv.Itoa(n)
			for len(v) < len(lo) {
				v = "0" + v
			}
			vals = append(vals, v)
		}
	}
	var out []string
	for _, v := range vals {
		for _, rest := range expandBrackets(post, limit) {
			if len(out) >= limit {
				return out
			}
			out = append(out, pre+v+rest)
		}
	}
	return out
}

var ansibleArgLong = []string{"--inventory", "-i", "--module-name", "-m", "--args", "-a", "--user", "-u",
	"--limit", "-l", "--forks", "-f", "--extra-vars", "-e", "--background", "-B", "--poll", "-P", "--tree", "-t",
	"--module-path", "-M", "--connection", "-c", "--timeout", "-T", "--become-user", "--become-method",
	"--private-key", "--key-file", "--vault-id", "--vault-password-file", "--ssh-common-args",
	"--ssh-extra-args", "--scp-extra-args", "--sftp-extra-args", "--playbook-dir", "--tags", "--skip-tags",
	"--start-at-task", "--become-password-file", "--connection-password-file", "-U", "--url", "-d",
	"--directory", "-C", "--checkout"}

// ansibleArgs splits ansible arguments (options may appear anywhere) into
// option values and positionals.
func ansibleArgs(args []eword, playbook bool) (opts map[string]eword, positional []eword) {
	opts = map[string]eword{}
	canon := map[string]string{"-i": "--inventory", "-m": "--module-name", "-a": "--args", "-l": "--limit"}
	for i := 0; i < len(args); i++ {
		a := args[i].text
		if args[i].dynamic || !strings.HasPrefix(a, "-") || len(a) == 1 {
			positional = append(positional, args[i])
			continue
		}
		key, val, hasVal := strings.Cut(a, "=")
		if !strings.HasPrefix(a, "--") && len(a) > 2 && contains(ansibleArgLong, a[:2]) {
			key, val, hasVal = a[:2], a[2:], true // -mshell
		}
		if playbook && (key == "-C" || key == "--check") {
			opts["--check"] = eword{text: "1"}
			continue
		}
		if !hasVal && contains(ansibleArgLong, key) && i+1 < len(args) {
			i++
			val = args[i].text
			hasVal = true
		}
		if c, ok := canon[key]; ok {
			key = c
		}
		if hasVal {
			opts[key] = eword{text: val, dynamic: args[i].dynamic}
		} else {
			opts[key] = eword{text: "1"}
		}
	}
	return opts, positional
}

// ansiblePattern resolves an ansible host pattern against the inventory.
// Exclusions are ignored (a superset is checked); names adhoc does not
// know become unresolved targets, since ansible has its own inventory.
func (g *guardRun) ansiblePattern(p string, dynamic bool) []*target {
	// Every name goes through ansible's own inventory (-i, ansible.cfg,
	// ANSIBLE_INVENTORY), which may map it to other hosts.
	return mappedTargets(g.ansiblePattern1(p, dynamic))
}

func (g *guardRun) ansiblePattern1(p string, dynamic bool) []*target {
	if dynamic {
		return []*target{{label: sanitizeText(p), dynamic: true, kind: tkUnknown}}
	}
	var out []*target
	for _, term := range strings.FieldsFunc(p, func(r rune) bool { return r == ':' || r == ',' }) {
		term = strings.TrimLeft(term, "&")
		if term == "" || strings.HasPrefix(term, "!") {
			continue
		}
		low := strings.ToLower(term)
		switch {
		case low == "all" || low == "*":
			out = append(out, g.allHosts(term, true)...)
		case strings.ContainsAny(term, "*?[~"):
			re := globRE(low)
			for i, h := range g.hosts {
				if re != nil && re.MatchString(strings.ToLower(h.Name)) {
					out = append(out, g.knownTarget(i))
				}
			}
			out = append(out, &target{label: sanitizeText(term), dynamic: true, kind: tkUnknown})
		default:
			if idx, ok := g.groups[low]; ok {
				for _, i := range idx {
					out = append(out, g.knownTarget(i))
				}
				continue
			}
			t := g.resolveHost(term, false)
			if !t.known {
				t.dynamic = true // maybe a group in ansible's own inventory
			}
			out = append(out, t)
		}
	}
	return out
}

func globRE(glob string) *regexp.Regexp {
	if strings.HasPrefix(glob, "~") {
		return compileCached(glob[1:])
	}
	var b strings.Builder
	b.WriteString("^")
	for _, r := range glob {
		switch r {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		default:
			b.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	b.WriteString("$")
	return compileCached(b.String())
}

var (
	ansibleReadOnlyModules = map[string]bool{"ping": true, "setup": true, "gather_facts": true, "stat": true,
		"debug": true, "slurp": true, "find": true, "package_facts": true, "service_facts": true, "getent": true,
		"listen_ports_facts": true, "mount_facts": true, "wait_for": true, "assert": true}
	ansibleKVPrefixRE = regexp.MustCompile(`^(?:(?:chdir|creates|removes|executable|warn|stdin|stdin_add_newline|strip_empty_ends|cmd)=\S+\s+)+`)
	ansibleKVRE       = regexp.MustCompile(`(\w+)=("[^"]*"|'[^']*'|\S+)`)
)

// ansible handles ad-hoc "ansible PATTERN -m MODULE -a ARGS".
func (g *guardRun) ansible(args []eword, cmd string, depth int) {
	opts, pos := ansibleArgs(args, false)
	if len(pos) == 0 {
		return
	}
	targets := g.ansiblePattern(pos[0].text, pos[0].dynamic)
	if l, ok := opts["--limit"]; ok {
		targets = g.ansiblePattern(l.text, l.dynamic)
	}
	module := "command"
	if m, ok := opts["--module-name"]; ok {
		module = m.text
	}
	if i := strings.LastIndexByte(module, '.'); i >= 0 {
		module = module[i+1:]
	}
	margs := opts["--args"]
	kv := map[string]string{}
	for _, m := range ansibleKVRE.FindAllStringSubmatch(margs.text, -1) {
		kv[strings.ToLower(m[1])] = strings.Trim(m[2], `"'`)
	}
	g.sawRemote = true
	for _, t := range targets {
		switch module {
		case "shell", "command", "raw":
			if margs.dynamic {
				g.add(finding{kind: findObfuscated, host: t.label, pattern: PatternDynamic, cmd: cmd})
			}
			text := margs.text
			if module != "raw" {
				text = ansibleKVPrefixRE.ReplaceAllString(text, "")
				if c, ok := kv["cmd"]; ok && strings.HasPrefix(margs.text, "cmd=") {
					text = c
				}
			}
			g.remote(t, remoteCmd{kind: rcScript, text: text, cmd: cmd}, depth)
		case "reboot", "shutdown":
			if !g.disabled[module] {
				g.addAt(t, finding{kind: findDanger, host: t.label, pattern: module, cmd: cmd})
			}
		case "script":
			g.remote(t, remoteCmd{kind: rcOpaque, cmd: cmd}, depth)
		case "file":
			if kv["state"] == "absent" && !g.disabled["file state=absent"] {
				g.addAt(t, finding{kind: findDanger, host: t.label, pattern: "file state=absent", cmd: cmd})
			}
			g.remote(t, remoteCmd{kind: rcUpload, cmd: cmd}, depth)
		case "systemd", "service", "systemd_service", "sysvinit":
			verb := map[string]string{"stopped": "stop", "restarted": "restart", "reloaded": "restart"}[kv["state"]]
			if kv["enabled"] == "false" || kv["enabled"] == "no" {
				verb = "disable"
			}
			if verb != "" && kv["name"] != "" {
				g.matchRules(t, "systemctl "+verb+" "+kv["name"], false, "")
			}
			g.remote(t, remoteCmd{kind: rcUpload, cmd: cmd}, depth)
		default:
			if !ansibleReadOnlyModules[module] {
				g.remote(t, remoteCmd{kind: rcUpload, cmd: cmd}, depth)
			}
		}
	}
}

// ansiblePlaybook handles ansible-playbook and friends: what runs is in
// the playbook, so only the critical-host rule applies.
func (g *guardRun) ansiblePlaybook(args []eword, cmd string, depth int) {
	opts, _ := ansibleArgs(args, true)
	for _, k := range []string{"--check", "--syntax-check", "--list-hosts", "--list-tasks", "--list-tags", "--version", "--help", "-h"} {
		if _, ok := opts[k]; ok {
			return
		}
	}
	var targets []*target
	if l, ok := opts["--limit"]; ok {
		targets = g.ansiblePattern(l.text, l.dynamic)
	} else {
		targets = g.allHosts("inventory", true)
	}
	g.sawRemote = true
	for _, t := range targets {
		g.remote(t, remoteCmd{kind: rcOpaque, cmd: cmd}, depth)
	}
}

// adhocExecValueFlags are `adhoc exec`'s flags that take a value besides
// the selectors (Go flag syntax: -name, --name, -name=value, --name=value).
var adhocExecValueFlags = map[string]bool{"timeout": true, "parallel": true, "max-output": true, "connect-timeout": true}

// adhocExec handles "adhoc exec [-g group]... [-H host,...] [-t tag] [opts] -- command".
// Flags are read the way cmdExec's flag package reads them: one or two
// dashes, the value attached with "=" or as the next word.
func (g *guardRun) adhocExec(args []eword, ci *cmdInfo, cmd string, depth int) {
	if len(args) == 0 || args[0].text != "exec" {
		return
	}
	args = args[1:]
	var targets []*target
	selected := false
	// adhoc's CLI takes the command after the first "--" and its flags
	// anywhere before it; a word there that is no flag is the host list
	// (`adhoc exec gpu1 -- reboot`: the CLI refuses it with a hint to
	// write -H gpu1, so it runs nothing, and the guard reads the word as
	// the hosts it names).
	dd := -1
	for j, a := range args {
		if a.text == "--" && !a.dynamic {
			dd = j
			break
		}
	}
	i := 0
	for i < len(args) {
		a := args[i].text
		if a == "--" {
			i++
			break
		}
		plain := !strings.HasPrefix(a, "-") || len(a) == 1
		if (args[i].dynamic || plain) && i < dd {
			for _, h := range strings.Split(a, ",") {
				if h = strings.TrimSpace(h); h != "" {
					targets = append(targets, g.resolveHost(h, args[i].dynamic))
				}
			}
			selected = true
			i++
			continue
		}
		if args[i].dynamic && i > 0 {
			break
		}
		if plain {
			break
		}
		name := strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-")
		name, val, hasVal := strings.Cut(name, "=")
		dyn := args[i].dynamic
		i++
		key := map[string]string{"g": "-g", "group": "-g", "H": "-H", "host": "-H", "hosts": "-H", "t": "-t", "tag": "-t"}[name]
		if !hasVal && (key != "" || adhocExecValueFlags[name]) && i < len(args) {
			val, dyn = args[i].text, args[i].dynamic
			i++
		}
		if key == "" {
			continue
		}
		selected = true
		switch key {
		case "-g", "--group":
			if dyn {
				targets = append(targets, &target{label: sanitizeText(val), dynamic: true, kind: tkUnknown})
			} else {
				targets = append(targets, g.groupTargets(val)...)
			}
		case "-H", "--host", "--hosts":
			for _, h := range strings.Split(val, ",") {
				if h = strings.TrimSpace(h); h != "" {
					targets = append(targets, g.resolveHost(h, dyn))
				}
			}
		case "-t", "--tag":
			for _, tag := range strings.Split(val, ",") {
				tag = strings.TrimSpace(tag)
				found := false
				for hi, h := range g.hosts {
					if h.HasTag(tag) && !dyn {
						targets = append(targets, g.knownTarget(hi))
						found = true
					}
				}
				if !found {
					targets = append(targets, &target{label: "tag:" + sanitizeText(tag), dynamic: true, kind: tkUnknown})
				}
			}
		}
	}
	if !selected {
		targets = g.allHosts("all", false)
	}
	rest := args[min(i, len(args)):]
	if len(rest) == 0 {
		return
	}
	if ci != nil && (ci.adhocEnv || g.adhocEnvSet(ci.env)) {
		// Another inventory: the names may mean other hosts there.
		for _, t := range targets {
			t.dynamic = true
		}
	}
	g.sawRemote = true
	rc := remoteCmd{kind: rcScript, text: joinText(rest), cmd: cmd}
	for _, t := range targets {
		g.remote(t, rc, depth)
	}
}
