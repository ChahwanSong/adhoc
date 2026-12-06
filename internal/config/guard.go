package config

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/ChahwanSong/adhoc/internal/guardwin"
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
	// characters) to the "systemctl stop|restart <critical>" and "systemctl disable|mask|kill <critical>" rules.
	CriticalServices []string `toml:"critical_services"`
	// Window configures the maintenance window (v0.11, guardwin).
	Window GuardWindow `toml:"window"`
}

// GuardWindow is [guard.window]: the maintenance window a human opens for
// one session from the popup (M-i). Every field has a working default, so
// a missing section means the feature is on with the built-in limits.
//
//	[guard.window]
//	enable = true            # false: the popup refuses and open windows close
//	default = "30m"          # preselected duration
//	max = "24h"              # cap (at most 24h)
//	no_prompt_max = "24h"    # cap while Claude cannot prompt (at most 24h)
//	idle_close = "0"         # close after this long without a tool call; "0" = never (default)
//	coverable = [...]        # optional: only these dangerous patterns (default: all but the never list)
//	never = [...]            # more pattern names no window covers (adds to the built-in never list)
//	allow_nested = false     # open while a client runs inside another tmux/screen
type GuardWindow struct {
	Enable      *bool  `toml:"enable"`
	Default     string `toml:"default"`
	Max         string `toml:"max"`
	NoPromptMax string `toml:"no_prompt_max"`
	IdleClose   string `toml:"idle_close"`
	// Coverable, when set, narrows the covered patterns to these names
	// (nil = every dangerous pattern except guardwin.Never).
	Coverable []string `toml:"coverable"`
	// Extra adds names to Coverable (earlier v0.11 builds used it to add
	// switch patterns to a node-maintenance default).
	Extra []string `toml:"extra"`
	// Never names more patterns no window covers (built-in, vendor or
	// [[guard.patterns]] names): it adds to guardwin.Never, never removes.
	Never       []string `toml:"never"`
	AllowNested bool     `toml:"allow_nested"`
}

// GuardWindow defaults. Idle close is off by default: a window may last
// up to 24 hours, and long maintenance has quiet stretches.
const (
	DefaultWindowDur  = 30 * time.Minute
	DefaultWindowIdle = 0
)

// Enabled reports whether maintenance windows may be opened (default on).
func (w GuardWindow) Enabled() bool { return w.Enable == nil || *w.Enable }

// windowDur parses s ("" or invalid = def).
func windowDur(s string, def time.Duration) (time.Duration, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return def, true
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return def, false
	}
	return d, true
}

// MaxDur is the cap of a window (at most guardwin.HardMax).
func (w GuardWindow) MaxDur() time.Duration {
	d, _ := windowDur(w.Max, guardwin.HardMax)
	if d <= 0 || d > guardwin.HardMax {
		d = guardwin.HardMax
	}
	return d
}

// NoPromptMaxDur is the cap while Claude cannot prompt (at most
// guardwin.HardNoPromptMax).
func (w GuardWindow) NoPromptMaxDur() time.Duration {
	d, _ := windowDur(w.NoPromptMax, guardwin.HardNoPromptMax)
	if d <= 0 || d > guardwin.HardNoPromptMax {
		d = guardwin.HardNoPromptMax
	}
	return d
}

// DefaultDur is the preselected duration (clamped by the popup to the
// effective cap).
func (w GuardWindow) DefaultDur() time.Duration {
	d, _ := windowDur(w.Default, DefaultWindowDur)
	if d <= 0 {
		d = DefaultWindowDur
	}
	return min(d, w.MaxDur())
}

// IdleDur closes a window after this long without a tool call of its
// session's claude (0 = never, the default).
func (w GuardWindow) IdleDur() time.Duration {
	d, _ := windowDur(w.IdleClose, DefaultWindowIdle)
	return d
}

// CoverableSet is the covered patterns (guardwin.Effective): every
// dangerous pattern except the never list, or the coverable names, with
// [guard.window] never added to the never list.
func (w GuardWindow) CoverableSet() guardwin.Patterns {
	p, _ := guardwin.Effective(w.Coverable, w.Extra)
	return p.WithNever(w.Never...)
}

// CoverableSet is Window.CoverableSet with the [[guard.patterns]] marked
// never = true added to the never list.
func (g Guard) CoverableSet() guardwin.Patterns {
	return g.Window.CoverableSet().WithNever(g.NeverPatterns()...)
}

// NeverPatterns are the names no window covers beyond the built-in never
// list: [[guard.patterns]] with never = true, then [guard.window] never.
func (g Guard) NeverPatterns() []string {
	var out []string
	for _, p := range g.Patterns {
		if p.Never && p.Name != "" {
			out = append(out, p.Name)
		}
	}
	return append(out, g.Window.Never...)
}

// normalize reports durations that fail to parse, clamps and the coverable
// names guardwin.Effective drops.
func (w *GuardWindow) normalize() []string {
	var warnings []string
	for _, f := range []struct {
		key, val string
		def      time.Duration
		hard     time.Duration
	}{
		{"default", w.Default, DefaultWindowDur, 0},
		{"max", w.Max, guardwin.HardMax, guardwin.HardMax},
		{"no_prompt_max", w.NoPromptMax, guardwin.HardNoPromptMax, guardwin.HardNoPromptMax},
		{"idle_close", w.IdleClose, DefaultWindowIdle, 0},
	} {
		d, ok := windowDur(f.val, f.def)
		if !ok {
			def := guardwin.FormatDur(f.def)
			if f.def == 0 {
				def = "0 (off)"
			}
			warnings = append(warnings, fmt.Sprintf("[guard.window] %s %q is not a duration; using %s", f.key, f.val, def))
			continue
		}
		if f.hard > 0 && d > f.hard {
			warnings = append(warnings, fmt.Sprintf("[guard.window] %s %q is above the limit; using %s", f.key, f.val, guardwin.FormatDur(f.hard)))
		}
		// A cap under a minute leaves the popup no duration to offer.
		if f.hard > 0 && d > 0 && d < time.Minute {
			warnings = append(warnings, fmt.Sprintf("[guard.window] %s %q is under 1m, so no window can be opened", f.key, f.val))
		}
	}
	w.Coverable = trimList(w.Coverable)
	w.Extra = trimList(w.Extra)
	w.Never = trimList(w.Never)
	_, warn := guardwin.Effective(w.Coverable, w.Extra)
	return append(warnings, warn...)
}

// trimList trims entries and drops empty ones, keeping nil as nil (nil
// coverable = the default list).
func trimList(in []string) []string {
	if in == nil {
		return nil
	}
	out := []string{}
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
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
	// Never: no maintenance window covers this pattern (an irreversible
	// command of your own); it is added to the built-in never list.
	Never bool `toml:"never"`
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
	warnings = append(warnings, g.Window.normalize()...)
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
