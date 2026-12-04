// Package guardwin holds the coverage rule of adhoc's maintenance window
// (v0.11, "점검 창"): a human opens a time-boxed window for one session and
// a few non-critical inventory hosts, and while it is open the remote
// guard stays silent on asks it would raise only for node-maintenance
// patterns on those hosts. The guard never prints "allow": a covered ask
// becomes no output, so Claude Code's own permission flow still decides.
//
// The rule is one pure function, Covers, run by both the guard hook and the
// daemon; a command is skipped only when both agree, so a bug on one side
// can never widen coverage past the other. The package is stdlib only, so
// remote, rpc, hook, daemon and config can all import it.
package guardwin

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// Ref is one guard finding in the structured form coverage reads: its
// kind, the pattern that fired and the host it fired for.
type Ref struct {
	Kind    string `json:"kind"`
	Pattern string `json:"pattern"`
	// Host is the canonical inventory name of the target ("" = unknown).
	Host string `json:"host,omitempty"`
	// Label is the target as the command wrote it.
	Label string `json:"label,omitempty"`
	// Known: Host is in the inventory. Dynamic: the target could not be
	// resolved before it runs. Critical: the host is risk = "critical"
	// (or shares a critical host's address).
	Known    bool `json:"known,omitempty"`
	Dynamic  bool `json:"dynamic,omitempty"`
	Critical bool `json:"critical,omitempty"`
	// Indirect: the finding comes from a followed local script, text a
	// launcher types (tmux send-keys, vim -c) or a local file's content.
	Indirect bool `json:"indirect,omitempty"`
	// Fallback: the finding comes from the text scan of a command line
	// the parser could not read.
	Fallback bool `json:"fallback,omitempty"`
	// Mapped: the tool resolves the target through its own configuration
	// (ssh -F, an ansible inventory, a pdsh or clush group), which may
	// name another host or more hosts than adhoc's inventory says.
	Mapped bool `json:"mapped,omitempty"`
	// Bundled: the same tool call runs other remote commands that no
	// pattern flagged (reboot; mv /etc /x). Only a window of a Claude that
	// can prompt (whose own prompt shows the whole command) covers it.
	Bundled bool `json:"bundled,omitempty"`
}

// Ref kinds (the guard's finding kinds).
const (
	KindDanger     = "danger"
	KindObfuscated = "obfuscated"
	KindWrite      = "write"
	KindOpaque     = "opaque"
	KindProtected  = "protected"
	KindLocal      = "local"
	KindSelf       = "self"
)

// Scope is what a window covers: its hosts (canonical inventory names)
// and the coverable pattern names. NoPrompt: Claude cannot show its own
// permission prompt (NoPrompt), so nothing else shows the command.
type Scope struct {
	Hosts     []string
	Coverable map[string]bool
	NoPrompt  bool
}

// Covers reports whether every ref is covered by sc: true only when there
// is at least one ref and each one is a dangerous-pattern finding, read
// directly from the command line (not indirect, not the fallback text
// scan), whose pattern is coverable and not in Never, on a known,
// resolved, non-critical inventory host listed in sc.Hosts that the tool
// does not map through its own configuration; while Claude cannot prompt,
// no other remote command may ride along (Bundled). why names the first
// ref that fails (logs and tests only; never shown to claude).
func Covers(refs []Ref, sc Scope) (ok bool, why string) {
	if len(refs) == 0 {
		return false, "no findings"
	}
	for _, r := range refs {
		switch {
		case r.Kind != KindDanger:
			return false, fmt.Sprintf("%s finding %q", r.Kind, r.Pattern)
		case r.Indirect:
			return false, fmt.Sprintf("%q is indirect", r.Pattern)
		case r.Fallback:
			return false, fmt.Sprintf("%q comes from the text fallback", r.Pattern)
		case Never[r.Pattern]:
			return false, fmt.Sprintf("%q is never covered", r.Pattern)
		case !sc.Coverable[r.Pattern]:
			return false, fmt.Sprintf("%q is not coverable", r.Pattern)
		case !r.Known || r.Dynamic || r.Host == "":
			return false, fmt.Sprintf("%q on an unknown or unresolved host %q", r.Pattern, r.Label)
		case r.Mapped:
			return false, fmt.Sprintf("%q on %q, which the tool resolves through its own configuration", r.Pattern, r.Label)
		case sc.NoPrompt && r.Bundled:
			return false, fmt.Sprintf("%q runs with other remote commands while Claude cannot prompt", r.Pattern)
		case r.Critical:
			return false, fmt.Sprintf("%q on critical host %s", r.Pattern, r.Host)
		case !HostIn(sc.Hosts, r.Host):
			return false, fmt.Sprintf("%q on %s, which the window does not name", r.Pattern, r.Host)
		}
	}
	return true, ""
}

// RefHosts are the distinct hosts of refs, in order.
func RefHosts(refs []Ref) []string {
	var out []string
	for _, r := range refs {
		if r.Host != "" && !HostIn(out, r.Host) {
			out = append(out, r.Host)
		}
	}
	return out
}

// NormHost is the form HostIn compares: lower case, one trailing dot
// trimmed.
func NormHost(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	if len(h) > 1 {
		h = strings.TrimSuffix(h, ".")
	}
	return h
}

// HostIn reports whether h is in list (case-insensitive, one trailing dot
// trimmed).
func HostIn(list []string, h string) bool {
	n := NormHost(h)
	if n == "" {
		return false
	}
	for _, x := range list {
		if NormHost(x) == n {
			return true
		}
	}
	return false
}

// Claude Code permission modes that can show a permission prompt.
var promptModes = map[string]bool{"default": true, "acceptEdits": true, "plan": true}

// NoPrompt reports whether Claude Code cannot show its own permission
// prompt in mode, so nothing else asks for a command the window covers:
// false only for default, acceptEdits and plan; true for
// bypassPermissions, auto, dontAsk, unknown values and a missing field
// (known false).
func NoPrompt(mode string, known bool) bool {
	return !known || !promptModes[mode]
}

// DefaultCoverable are the node-maintenance patterns a window covers by
// default (names as the guard reports them: internal/remote vendors.go and
// guard.go).
var DefaultCoverable = []string{
	"reboot", "shutdown", "poweroff", "halt", "init 0/6", "fast-reboot|warm-reboot",
	"systemctl stop|restart <critical>", "service <critical> stop|restart",
	"nvidia-smi --gpu-reset", "ipmitool power off|cycle|reset", "interface down",
}

// SwitchOptIn are the switch configuration patterns [guard.window] extra
// may add.
var SwitchOptIn = []string{
	"configure", "commit", "write", "copy run start", "reload", "request system reboot",
	"vtysh conf|clear|write", "config save|reload", "nv config apply", "net commit",
}

// Never are the irreversible patterns no window covers, whatever the
// configuration says.
var Never = setOf(
	"rm -rf", "mkfs", "dd of=/dev/", "wipefs", "parted", "fdisk|sfdisk|gdisk", "zpool destroy", "zfs destroy",
	"ceph osd pool delete", "ceph osd out|purge|destroy", "nvme format|sanitize", "shred", "blkdiscard",
	"sgdisk --zap", "lvremove|vgremove|pvremove", "mdadm --stop|--fail|--remove|--zero-superblock",
	"write to /proc/sysrq-trigger", "> /dev/<disk>", "cp|tee to /dev/<disk>", "erase", "delete", "boot system",
	"find -delete", "crontab -r", "rsync --delete", "rsync --remove-source-files", "file state=absent",
	"kill -9 1", "iptables -F", "nft flush ruleset", "systemctl isolate|rescue|emergency",
	"systemctl disable|mask|kill <critical>",
)

// NeverShort is the never list in the few words the popup shows.
var NeverShort = []string{
	"rm -rf", "mkfs", "dd", "wipefs", "parted", "fdisk", "zpool/zfs destroy", "ceph destroy",
	"nvme format", "shred", "erase/delete", "systemctl disable/mask",
}

// labels are the plain words the popup shows for coverable patterns.
var labels = map[string]string{
	"init 0/6":                          "init 0/6",
	"fast-reboot|warm-reboot":           "fast/warm-reboot",
	"systemctl stop|restart <critical>": "systemctl stop/restart of important services",
	"service <critical> stop|restart":   "service stop/restart of important services",
	"nvidia-smi --gpu-reset":            "nvidia-smi --gpu-reset",
	"ipmitool power off|cycle|reset":    "ipmitool power off/cycle/reset",
	"interface down":                    "interface down",
}

// Label is a coverable pattern name in the plain words the popup shows
// (the name itself when there is no label).
func Label(name string) string {
	if l, ok := labels[name]; ok {
		return l
	}
	return name
}

func setOf(names ...string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}

// Effective is the coverable set: coverable (nil = DefaultCoverable) may
// only name DefaultCoverable entries, so it can shrink the default; extra
// may name SwitchOptIn entries or the user's own [[guard.patterns]] names
// (userPatterns). Never names, and names outside those sets, are dropped
// with a warning.
func Effective(coverable, extra, userPatterns []string) (set map[string]bool, warnings []string) {
	set = map[string]bool{}
	if coverable == nil {
		coverable = DefaultCoverable
	}
	for _, n := range coverable {
		switch {
		case Never[n]:
			warnings = append(warnings, fmt.Sprintf("[guard.window] coverable: %q can never be covered; ignored", n))
		case !slices.Contains(DefaultCoverable, n):
			warnings = append(warnings, fmt.Sprintf("[guard.window] coverable: %q is not a coverable pattern name; ignored", n))
		default:
			set[n] = true
		}
	}
	for _, n := range extra {
		switch {
		case Never[n]:
			warnings = append(warnings, fmt.Sprintf("[guard.window] extra: %q can never be covered; ignored", n))
		case slices.Contains(SwitchOptIn, n) || slices.Contains(userPatterns, n) || slices.Contains(DefaultCoverable, n):
			set[n] = true
		default:
			warnings = append(warnings, fmt.Sprintf("[guard.window] extra: %q is not a coverable pattern name; ignored", n))
		}
	}
	return set, warnings
}

// Duration limits.
const (
	// HardMax caps every window.
	HardMax = 2 * time.Hour
	// HardNoPromptMax caps a window while Claude cannot prompt.
	HardNoPromptMax = 30 * time.Minute
)

// Presets are the durations the popup offers (moved with ←/→).
var Presets = []time.Duration{15 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour}

// Cap is the effective longest window: max (clamped to HardMax), or
// noPromptMax (clamped to HardNoPromptMax) when Claude cannot prompt.
func Cap(max, noPromptMax time.Duration, noPrompt bool) time.Duration {
	if max <= 0 || max > HardMax {
		max = HardMax
	}
	if noPrompt {
		if noPromptMax <= 0 || noPromptMax > HardNoPromptMax {
			noPromptMax = HardNoPromptMax
		}
		max = min(max, noPromptMax)
	}
	return max
}

// Durations are the presets at most the effective cap (Cap). A cap below
// the shortest preset (max = "10m") is offered on its own, in whole
// minutes, so a short max shortens windows instead of leaving nothing to
// pick; a cap under a minute offers nothing (config warns about it).
func Durations(max, noPromptMax time.Duration, noPrompt bool) []time.Duration {
	c := Cap(max, noPromptMax, noPrompt)
	var out []time.Duration
	for _, d := range Presets {
		if d <= c {
			out = append(out, d)
		}
	}
	if len(out) == 0 && c >= time.Minute {
		out = append(out, c.Truncate(time.Minute))
	}
	return out
}

// FormatDur is a duration as the UI shows it: "15m", "1h", "1h30m".
func FormatDur(d time.Duration) string {
	d = d.Round(time.Minute)
	h, m := int(d.Hours()), int(d.Minutes())%60
	switch {
	case h == 0:
		return fmt.Sprintf("%dm", m)
	case m == 0:
		return fmt.Sprintf("%dh", h)
	}
	return fmt.Sprintf("%dh%dm", h, m)
}
