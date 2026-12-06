// Package guardwin holds the coverage rule of adhoc's maintenance window
// (v0.11, "점검 창"): a human opens a time-boxed window for one session and
// a few non-critical inventory hosts, and while it is open the remote
// guard stays silent on asks it would raise only for dangerous patterns
// on those hosts (every dangerous pattern except the hard-coded Never
// list, unless [guard.window] coverable narrows it). The guard never
// prints "allow": a covered ask becomes no output, so Claude Code's own
// permission flow still decides.
//
// The rule is one pure function, Covers, run by both the guard hook and the
// daemon; a command is skipped only when both agree, so a bug on one side
// can never widen coverage past the other. The package is stdlib only, so
// remote, rpc, hook, daemon and config can all import it.
package guardwin

import (
	"fmt"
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

// Patterns are the pattern names a window covers: every dangerous pattern
// except Never (All), or only the names in Names ([guard.window]
// coverable). Never adds names that are never covered either (a
// [[guard.patterns]] entry with never = true, [guard.window] never):
// configuration can add to the never list, never remove from it. The zero
// value covers nothing.
type Patterns struct {
	All   bool
	Names map[string]bool
	Never map[string]bool
}

// WithNever is p with names added to its never list.
func (p Patterns) WithNever(names ...string) Patterns {
	if len(names) == 0 {
		return p
	}
	never := make(map[string]bool, len(p.Never)+len(names))
	for n := range p.Never {
		never[n] = true
	}
	for _, n := range names {
		if n != "" {
			never[n] = true
		}
	}
	p.Never = never
	return p
}

// never reports whether name is never covered: on the built-in Never
// list, or added by configuration.
func (p Patterns) never(name string) bool {
	return Never[name] || Never[strings.TrimSuffix(name, " (base64)")] || p.Never[name]
}

// AllPatterns covers every dangerous pattern except Never (the default).
var AllPatterns = Patterns{All: true}

// Has reports whether the pattern name is covered: never a Never name, nor
// a pattern found in decoded text (the " (base64)" suffix).
func (p Patterns) Has(name string) bool {
	if p.never(name) || obfuscated(name) {
		return false
	}
	return p.All || p.Names[name]
}

// obfuscated reports whether a pattern name marks a match in text the
// guard decoded (base64 piped to a shell): never covered, whatever its
// base name.
func obfuscated(name string) bool { return strings.HasSuffix(name, " (base64)") }

// Scope is what a window covers: its hosts (canonical inventory names)
// and the covered patterns. NoPrompt: Claude cannot show its own
// permission prompt, so nothing else shows the command.
type Scope struct {
	Hosts     []string
	Coverable Patterns
	NoPrompt  bool
}

// Covers reports whether every ref is covered by sc: true only when there
// is at least one ref and each one is a dangerous-pattern finding, read
// directly from the command line (not indirect, not decoded, not the
// fallback text scan), whose pattern is covered and not in Never, on a known,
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
		case sc.Coverable.never(r.Pattern):
			return false, fmt.Sprintf("%q is never covered", r.Pattern)
		case obfuscated(r.Pattern):
			return false, fmt.Sprintf("%q comes from decoded text", r.Pattern)
		case !sc.Coverable.Has(r.Pattern):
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

// Never are the irreversible patterns no window covers, whatever the
// configuration says (hard-coded: config cannot change it). Every other
// dangerous pattern the guard reports (node maintenance, switch
// configuration, the user's [[guard.patterns]]) is covered by default.
var Never = setOf(
	"rm -rf", "mkfs", "dd of=/dev/", "wipefs", "parted", "fdisk|sfdisk|gdisk", "zpool destroy", "zfs destroy",
	"ceph osd pool delete", "ceph osd out|purge|destroy", "nvme format|sanitize", "shred", "blkdiscard",
	"sgdisk --zap", "lvremove|vgremove|pvremove", "mdadm --stop|--fail|--remove|--zero-superblock",
	"write to /proc/sysrq-trigger", "> /dev/<disk>", "cp|tee to /dev/<disk>", "erase", "delete", "boot system",
	"find -delete", "crontab -r", "rsync --delete", "rsync --remove-source-files", "file state=absent",
	"kill -9 1", "iptables -F", "nft flush ruleset", "systemctl isolate|rescue|emergency",
	"systemctl disable|mask|kill <critical>",
	// v0.11.0 pre-release review: config wipes on switches, forced
	// reboots that skip the disk sync, and data-destroying storage tools.
	"write erase", "request system zeroize", "format <file system>:", "reboot|halt|poweroff -ff (no sync)",
	"ceph-volume lvm zap", "sg_format --format", "hdparm --security-erase", "cryptsetup luksErase|erase",
	"zpool labelclear", "rbd rm|remove", "rados purge", "xfs_repair -L",
	// v0.11.1: IOS "copy /erase" erases the destination file system.
	"copy /erase",
)

// NeverShort is the never list in the few words the popup shows.
var NeverShort = []string{
	"rm -rf", "mkfs", "dd", "wipefs", "parted", "fdisk", "zpool/zfs destroy", "ceph destroy",
	"nvme format", "shred", "erase/delete", "write erase", "zeroize", "format flash:", "systemctl disable/mask",
	"reboot -ff", "lvm zap", "secure erase", "rbd rm", "copy /erase",
}

// labels are the plain words the popup shows for some pattern names
// (a narrowed [guard.window] coverable list).
var labels = map[string]string{
	"init 0/6":                          "init 0/6",
	"fast-reboot|warm-reboot":           "fast/warm-reboot",
	"systemctl stop|restart <critical>": "systemctl stop/restart of important services",
	"service <critical> stop|restart":   "service stop/restart of important services",
	"nvidia-smi --gpu-reset":            "nvidia-smi --gpu-reset",
	"ipmitool power off|cycle|reset":    "ipmitool power off/cycle/reset",
	"interface down":                    "interface down",
}

// Label is a pattern name in the plain words the popup shows (the name
// itself when there is no label).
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

// Effective is the covered patterns: coverable nil (the key is not set)
// covers every dangerous pattern except Never; a list covers only the
// names in it, plus the names in extra (kept from earlier v0.11 builds,
// where it added switch patterns to a node-maintenance default). Never
// names are dropped with a warning; other names are not checked here
// (the pattern names live in internal/remote), so a misspelled name
// covers nothing, which only narrows.
func Effective(coverable, extra []string) (p Patterns, warnings []string) {
	if coverable == nil {
		if len(extra) > 0 {
			warnings = append(warnings, "[guard.window] extra is not needed: every dangerous pattern except the never list is covered by default; ignored")
		}
		return AllPatterns, warnings
	}
	p.Names = map[string]bool{}
	for _, list := range []struct {
		key   string
		names []string
	}{{"coverable", coverable}, {"extra", extra}} {
		for _, n := range list.names {
			if Never[n] {
				warnings = append(warnings, fmt.Sprintf("[guard.window] %s: %q can never be covered; ignored", list.key, n))
				continue
			}
			p.Names[n] = true
		}
	}
	return p, warnings
}

// Duration limits.
const (
	// HardMax caps every window.
	HardMax = 24 * time.Hour
	// HardNoPromptMax caps a window while Claude cannot prompt: the same
	// 24 hours (the popup and the chip warn in red instead).
	HardNoPromptMax = HardMax
	// MinDur is the shortest window.
	MinDur = time.Minute
)

// Presets are the durations the popup offers (moved with ←/→); a custom
// duration up to the cap can be typed as well.
var Presets = []time.Duration{30 * time.Minute, time.Hour, 2 * time.Hour, 4 * time.Hour, 8 * time.Hour, 24 * time.Hour}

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

// ParseDur reads a duration typed in the popup: Go's form ("90m", "3h",
// "1h30m") or a bare number of minutes ("90").
func ParseDur(s string) (time.Duration, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return 0, fmt.Errorf("type a duration such as 90m, 3h or 1h30m")
	}
	if strings.Trim(s, "0123456789") == "" {
		s += "m"
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("%q is not a duration (try 90m, 3h or 1h30m)", s)
	}
	return d, nil
}

// CheckDur reports why d cannot be a window's duration under cap: under a
// minute, over the cap, or not whole minutes (nil = it can).
func CheckDur(d, cap time.Duration) error {
	switch {
	case d < MinDur:
		return fmt.Errorf("a window lasts at least 1m")
	case d > cap:
		return fmt.Errorf("at most %s", FormatDur(cap))
	case d%time.Minute != 0:
		return fmt.Errorf("use whole minutes")
	}
	return nil
}

// LeftText is a remaining time rounded up to the minute, as the
// countdowns show it: "23m", "5h12m", "24h" (callers show times under a
// minute their own way).
func LeftText(left time.Duration) string {
	return FormatDur((left + time.Minute - 1).Truncate(time.Minute))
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
