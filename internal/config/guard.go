package config

import (
	"fmt"
	"regexp"
	"strings"
)

// Guard configures the destructive remote command guard (v0.7, spec
// §6.12): the PreToolUse hook that makes claude ask before a Bash command
// runs something dangerous on a remote host. Built-in patterns live in
// internal/remote; this section only adds, removes or exempts.
//
//	[guard]
//	disable = ["reboot"]                     # built-in pattern names to drop
//	allow = ['^systemctl restart myapp$']    # remote commands never questioned
//	read_only = ["mycheck", "kubectl get"]   # extra read-only commands (critical hosts)
//	critical_services = ["myapp", "lustre*"] # more units for "systemctl stop <critical>"
//
//	[[guard.patterns]]
//	name = "drop database"
//	regexp = '(?i)drop\s+database'
//	target = "linux"                         # all (default) | linux | switch | <vendor>
type Guard struct {
	// Patterns are extra dangerous patterns.
	Patterns []GuardPattern `toml:"patterns"`
	// Disable names built-in patterns (as shown in guard reasons, e.g.
	// "reboot", "rm -rf"; case-insensitive) that no longer apply.
	Disable []string `toml:"disable"`
	// Allow holds RE2 regexps matched against each remote command (one
	// simple command, wrappers such as sudo removed, whitespace collapsed).
	// A matching command is neither dangerous nor a write on a critical
	// host. It never exempts a command the guard cannot read.
	Allow []string `toml:"allow"`
	// ReadOnly adds command prefixes ("kubectl get", "mycheck") that count
	// as read-only on risk = "critical" hosts, matched case-insensitively
	// at a word boundary.
	ReadOnly []string `toml:"read_only"`
	// CriticalServices adds systemd unit names ("*" = any run of name
	// characters) to the "systemctl stop|restart|disable <critical>" rule.
	CriticalServices []string `toml:"critical_services"`
}

// GuardPattern is one extra dangerous-command pattern.
type GuardPattern struct {
	// Name is shown in guard reasons; it defaults to Regexp.
	Name string `toml:"name"`
	// Regexp (RE2) is matched against each remote command as normalized
	// for Allow. Add (?i) for case-insensitive matching.
	Regexp string `toml:"regexp"`
	// Target selects the hosts it applies to: "" or "all" (every remote
	// host), "linux" (Linux hosts and Linux-shell switches), "switch"
	// (every switch) or a switch vendor name such as "arista".
	Target string `toml:"target"`
}

// Guard targets (GuardPattern.Target).
const (
	GuardTargetAll    = "all"
	GuardTargetLinux  = "linux"
	GuardTargetSwitch = "switch"
)

// normalize trims and lower-cases names, drops entries that cannot work
// (empty or invalid regexps) and returns a warning for each one dropped.
func (g *Guard) normalize() []string {
	var warnings []string
	pats := g.Patterns[:0:0]
	for i, p := range g.Patterns {
		p.Name = strings.TrimSpace(p.Name)
		p.Target = strings.ToLower(strings.TrimSpace(p.Target))
		if p.Target == "" {
			p.Target = GuardTargetAll
		}
		if strings.TrimSpace(p.Regexp) == "" {
			warnings = append(warnings, fmt.Sprintf("[[guard.patterns]] #%d: regexp is empty; entry ignored", i+1))
			continue
		}
		if _, err := regexp.Compile(p.Regexp); err != nil {
			warnings = append(warnings, fmt.Sprintf("[[guard.patterns]] #%d: %v; entry ignored", i+1, err))
			continue
		}
		if p.Name == "" {
			p.Name = p.Regexp
		}
		pats = append(pats, p)
	}
	g.Patterns = pats

	allow := g.Allow[:0:0]
	for _, a := range g.Allow {
		if strings.TrimSpace(a) == "" {
			continue
		}
		if _, err := regexp.Compile(a); err != nil {
			warnings = append(warnings, fmt.Sprintf("[guard] allow %q: %v; entry ignored", a, err))
			continue
		}
		allow = append(allow, a)
	}
	g.Allow = allow

	g.Disable = cleanList(g.Disable, true)
	var ro []string
	for _, p := range cleanList(g.ReadOnly, true) {
		if UnsafeReadOnly(p) {
			warnings = append(warnings, fmt.Sprintf("[guard] read_only %q: it starts with a command that runs other commands; entry ignored", p))
			continue
		}
		ro = append(ro, p)
	}
	g.ReadOnly = ro
	g.CriticalServices = cleanList(g.CriticalServices, false)
	return warnings
}

// readOnlyWrappers are commands that run another command (wrappers,
// shells, interpreters, switch CLI escapes to a shell): a read_only
// prefix starting with one would exempt whatever follows it.
var readOnlyWrappers = map[string]bool{
	"sudo": true, "su": true, "doas": true, "pkexec": true, "runuser": true, "env": true, "exec": true, "eval": true,
	"command": true, "builtin": true, "nohup": true, "setsid": true, "timeout": true, "nice": true, "ionice": true,
	"xargs": true, "parallel": true, "watch": true, "time": true, "stdbuf": true, "chroot": true, "nsenter": true,
	"sh": true, "bash": true, "dash": true, "zsh": true, "ksh": true, "mksh": true, "ash": true, "fish": true,
	"busybox": true, "python": true, "python3": true, "perl": true, "ruby": true, "node": true, "awk": true,
	"ssh": true, "run": true, "start": true, "vtysh": true, "source": true, ".": true,
}

// UnsafeReadOnly reports whether a read_only prefix (lower-case, as
// normalized) starts with a command that runs other commands, so it
// would make anything read-only ("sudo", "bash", "env").
func UnsafeReadOnly(prefix string) bool {
	f := strings.Fields(prefix)
	if len(f) == 0 {
		return false
	}
	name := f[0]
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		name = name[i+1:]
	}
	return readOnlyWrappers[name]
}

// cleanList trims entries, drops empty ones and collapses inner
// whitespace; lower-cases them when lower is set.
func cleanList(in []string, lower bool) []string {
	var out []string
	for _, s := range in {
		s = strings.Join(strings.Fields(s), " ")
		if lower {
			s = strings.ToLower(s)
		}
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}
