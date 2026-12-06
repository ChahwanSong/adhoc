package remote

import (
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/ChahwanSong/adhoc/internal/config"
)

// Pattern is one dangerous-command pattern. Regexp (RE2 syntax) is
// matched against a single command as run on the remote side, with
// whitespace collapsed; patterns carry their own (?i) where case does not
// matter. They deliberately err towards matching (e.g. `last reboot`),
// since a match only makes the guard ask.
type Pattern struct {
	Name   string `json:"name" toml:"name"`     // shown in guard reasons, e.g. "copy run start"
	Regexp string `json:"regexp" toml:"regexp"` // RE2
}

// Compile compiles p.Regexp.
func (p Pattern) Compile() (*regexp.Regexp, error) { return regexp.Compile(p.Regexp) }

// Vendor is how adhoc treats one switch vendor (spec §6.12, builder-check
// Q6). The built-in table is extended by config.toml's
// [remote.vendors.<name>] tables (ConfigureVendors).
type Vendor struct {
	Name string `json:"name"`
	// NoPaging is the command that turns the CLI pager off; exec prepends
	// it (with `ssh -tt`) so output never stops at a --More-- prompt.
	// "" when the device needs none.
	NoPaging string `json:"no_paging,omitempty"`
	// LinuxShell marks devices that run a Linux shell (SONiC, Cumulus):
	// LinuxDangerous patterns apply to them as well.
	LinuxShell bool `json:"linux_shell,omitempty"`
	// ReadOnly lists lower-case command prefixes that never change state,
	// for the risk = "critical" rule (anything else asks).
	ReadOnly []string `json:"read_only,omitempty"`
	// Dangerous lists vendor CLI commands that change or reload the
	// device configuration.
	Dangerous []Pattern `json:"dangerous"`
	// ErrorMarkers are texts the CLI prints when it rejects a command;
	// exec reports a run whose output holds one as ExecCLIError.
	ErrorMarkers []string `json:"error_markers,omitempty"`
}

// Regexp building blocks: wb/we are word boundaries that also treat "/"
// as a boundary (so /sbin/reboot matches) but not "." or "-" (so
// reboot.log or my-reboot do not).
const (
	wb = `(?:^|[^\w.-])`
	we = `(?:$|[^\w.-])`
	// anyArgs skips any number of arguments, lazily.
	anyArgs = `(?:\S+\s+)*?`
	// diskDev is a whole block device (or a partition of one).
	diskDev = `/dev/(?:sd[a-z]|nvme\d|hd[a-z]|vd[a-z]|xvd[a-z]|md\d|md/|dm-\d|mapper/|disk/|mmcblk\d|rbd\d|zd\d|nbd\d)`
)

// criticalServices are systemd units whose stop/restart/disable on a
// remote host is treated as dangerous (regexp fragments, matched
// case-insensitively, with an optional ".service" suffix).
var criticalServices = []string{
	`sshd?`, `network(?:ing)?`, `networkmanager`, `systemd-networkd`, `systemd-resolved`,
	`docker`, `containerd`, `kubelet`, `ceph[\w@.:-]*`, `nfs-server`, `nfs-kernel-server`,
	`multipathd`, `iscsid`, `lustre[\w@.-]*`, `zfs[\w@.-]*`, `nvidia-fabricmanager`,
	`slurmd`, `slurmctld`, `frr`, `bgpd`,
}

// CriticalServices returns the built-in critical systemd unit patterns.
func CriticalServices() []string { return slices.Clone(criticalServices) }

var linuxDangerous = []Pattern{
	{"rm -rf", `(?i)` + wb + `rm\s+` + anyArgs + `(?:-[a-z]*r[a-z]*|--recursive)` + we},
	{"mkfs", `(?i)` + wb + `(?:mkfs(?:\.\w+)?|mke2fs)` + we},
	{"dd of=/dev/", `(?i)` + wb + `dd\s+` + anyArgs + `of=/dev/`},
	{"wipefs", `(?i)` + wb + `wipefs` + we},
	{"parted", `(?i)` + wb + `parted` + we},
	{"reboot", `(?i)` + wb + `reboot` + we},
	{"shutdown", `(?i)` + wb + `shutdown` + we},
	{"poweroff", `(?i)` + wb + `poweroff` + we},
	{"halt", `(?i)` + wb + `halt` + we},
	{"init 0/6", `(?i)` + wb + `(?:init|telinit)\s+[06]` + we},
	systemctlPatterns(criticalServices)[0],
	systemctlPatterns(criticalServices)[1],
	{"kill -9 1", `(?i)` + wb + `kill\s+` + anyArgs + `(?:-(?:9|kill|sigkill)|(?:-s|--signal)\s+(?:9|kill|sigkill))\s+` + anyArgs + `-?1` + we},
	{"fast-reboot|warm-reboot", `(?i)` + wb + `(?:fast|warm|soft|cold)-reboot` + we},
	{"systemctl isolate|rescue|emergency", `(?i)` + wb + `systemctl\s+` + anyArgs + `(?:isolate|rescue|emergency|kexec|soft-reboot)` + we},
	{"write to /proc/sysrq-trigger", `(?i)` + wb + `(?:tee|dd|cp)\s+` + anyArgs + `(?:of=)?/proc/sysrq-trigger` + we},
	{"cp|tee to /dev/<disk>", `(?i)` + wb + `(?:tee\s+` + anyArgs + `|(?:cp|install)\s+(?:\S+\s+)+)` + diskDev + `\S*(?:\s|$)`},
	{"fdisk|sfdisk|gdisk", `(?i)` + wb + `(?:[sgc]?fdisk\s+(?:(?:--wipe\S*|--force|-f|--no-reread|-[wW]\s+\S+)\s+)*(?:--delete\s+)?/dev/|sfdisk\s+` + anyArgs + `--delete)`},
	{"iptables -F", wb + `ip6?tables(?:-legacy|-nft)?\s+` + anyArgs + `(?:-F|--flush)` + we},
	{"nft flush ruleset", `(?i)` + wb + `nft\s+flush\s+ruleset` + we},
	{"zpool destroy", `(?i)` + wb + `zpool\s+destroy` + we},
	{"zfs destroy", `(?i)` + wb + `zfs\s+destroy` + we},
	{"ceph osd out|purge|destroy", `(?i)` + wb + `ceph\s+` + anyArgs + `osd\s+(?:out|purge|destroy|rm)` + we},
	{"ceph osd pool delete", `(?i)` + wb + `ceph\s+` + anyArgs + `osd\s+pool\s+(?:delete|rm)` + we},
}

// LinuxDangerous returns the built-in dangerous patterns for Linux hosts
// (plan v0.7 Guard constraint, plus close relatives such as halt and
// zfs destroy).
func LinuxDangerous() []Pattern { return slices.Clone(linuxDangerous) }

// Switch CLI patterns. Cisco/Arista/Junos accept unambiguous prefixes, so
// the common abbreviations (wr, conf t, req sys reboot) are covered.
// Each is anchored at the start of a command (after optional whitespace
// or a command separator).
const cliStart = `(?i)(?:^|[;\n]\s*)\s*`

var (
	patWrite = Pattern{"write", cliStart + `wr(?:i(?:te?)?)?` + we}
	// patWriteErase wipes the saved configuration (IOS/EOS "write
	// erase", "wr er"), like "erase startup-config": irreversible.
	// The device accepts any unambiguous prefix, and "erase" is the only
	// write subcommand starting with e, so "wr e" is write erase too.
	patWriteErase = Pattern{"write erase", cliStart + `wr(?:i(?:te?)?)?\s+e(?:r(?:a(?:se?)?)?)?` + we}
	// patCopyErase erases the destination file system before copying
	// (IOS "copy /erase <src> <dst>"): irreversible like format.
	patCopyErase = Pattern{"copy /erase", cliStart + `copy\s+(?:\S+\s+)*?/erase` + we}
	// patFormat formats a switch file system (format flash:, format
	// bootflash:).
	patFormat    = Pattern{"format <file system>:", cliStart + `format\s+(?:\S+\s+)*?[\w-]*:\S*` + we}
	patCopyStart = Pattern{"copy run start", cliStart + `copy\s+\S+\s+start\S*` + we}
	patCopy      = Pattern{"copy", cliStart + `copy` + we}
	patReload    = Pattern{"reload", cliStart + `reload` + we}
	patConfigure = Pattern{"configure", cliStart + `conf(?:i(?:g(?:u(?:re?)?)?)?)?` + we}
	patErase     = Pattern{"erase", cliStart + `erase` + we}
	patDelete    = Pattern{"delete", cliStart + `del(?:e(?:te?)?)?` + we}
	patCommit    = Pattern{"commit", cliStart + `comm(?:it?)?` + we}
	patJunosSys  = Pattern{"request system reboot", cliStart + `req\w*\s+sys\w*\s+(?:reb|hal|pow)[\w-]*` + we}
	// patJunosZeroize erases a Junos device's configuration and data.
	patJunosZeroize = Pattern{"request system zeroize", cliStart + `req\w*\s+sys\w*\s+zer[\w-]*` + we}
	patBootSystem   = Pattern{"boot system", cliStart + `boot\s+sys\w*` + we}
	patVtysh        = Pattern{"vtysh conf|clear|write", `(?i)` + wb + `vtysh\s+` + anyArgs + `(?:-c|--command)\s+(?:conf|clear|wr|write|copy|reload|no\s)\S*` + we}
	patConfigSave   = Pattern{"config save|reload", cliStart + `config\s+(?:save|reload|load\w*)` + we}
	patNVApply      = Pattern{"nv config apply", cliStart + `nv\s+config\s+apply` + we}
	patNetCommit    = Pattern{"net commit", cliStart + `net\s+commit` + we}
)

// iosErrors are the error lines of IOS-style CLIs (Arista EOS, Cisco).
var iosErrors = []string{"% Invalid input", "% Incomplete command", "% Ambiguous command", "% Unrecognized command", "% Invalid command"}

var builtinVendors = map[string]Vendor{
	"arista": {
		Name:         "arista",
		ErrorMarkers: iosErrors,
		NoPaging:     "terminal length 0",
		ReadOnly:     []string{"show", "sh", "ping", "traceroute", "terminal length 0"},
		Dangerous:    []Pattern{patWrite, patWriteErase, patCopyErase, patCopyStart, patReload, patConfigure, patErase, patDelete, patBootSystem, patFormat},
	},
	"cisco": {
		Name:         "cisco",
		ErrorMarkers: iosErrors,
		NoPaging:     "terminal length 0",
		ReadOnly:     []string{"show", "sh", "ping", "traceroute", "terminal length 0"},
		Dangerous:    []Pattern{patWrite, patWriteErase, patCopyErase, patCopy, patReload, patConfigure, patErase, patDelete, patBootSystem, patFormat},
	},
	"juniper": {
		Name:         "juniper",
		ErrorMarkers: []string{"syntax error", "unknown command", "error: "},
		NoPaging:     "set cli screen-length 0",
		ReadOnly:     []string{"show", "ping", "traceroute", "set cli screen-length 0"},
		Dangerous:    []Pattern{patCommit, patJunosSys, patJunosZeroize, patDelete, patConfigure},
	},
	"sonic": {
		Name:       "sonic",
		LinuxShell: true,
		ReadOnly:   []string{"show"},
		Dangerous:  []Pattern{patConfigSave, patNVApply, patNetCommit, patVtysh},
	},
	"cumulus": {
		Name:       "cumulus",
		LinuxShell: true,
		ReadOnly:   []string{"nv show", "net show"},
		Dangerous:  []Pattern{patConfigSave, patNVApply, patNetCommit, patVtysh},
	},
}

func cloneVendor(v Vendor) Vendor {
	v.ReadOnly = slices.Clone(v.ReadOnly)
	v.Dangerous = slices.Clone(v.Dangerous)
	v.ErrorMarkers = slices.Clone(v.ErrorMarkers)
	return v
}

// vendorTable is the built-in table merged with the configured vendors
// (ConfigureVendors); nil means built-in only.
var vendorTable atomic.Pointer[map[string]Vendor]

// ConfigureVendors merges config.toml's [remote.vendors] tables over the
// built-in vendor table for this process (LookupVendor, NoPagingCommand,
// DangerousFor, the guard): an entry for a built-in vendor replaces its
// no_paging (and linux_shell, except that a built-in Linux-shell vendor
// stays one) when set and extends its other lists; other entries add
// vendors. read_only prefixes that run other commands (sudo, bash, ...)
// are dropped. Configuration can add protection, never remove a built-in
// one. nil restores the built-in table.
func ConfigureVendors(cfg map[string]config.RemoteVendor) {
	if len(cfg) == 0 {
		vendorTable.Store(nil)
		return
	}
	t := make(map[string]Vendor, len(builtinVendors)+len(cfg))
	for k, v := range builtinVendors {
		t[k] = cloneVendor(v)
	}
	for name, c := range cfg {
		name = strings.ToLower(strings.TrimSpace(name))
		if name == "" {
			continue
		}
		v, ok := t[name]
		if !ok {
			v = Vendor{Name: name}
		}
		if c.NoPaging != nil {
			v.NoPaging = *c.NoPaging
		}
		if c.LinuxShell != nil && (*c.LinuxShell || !v.LinuxShell) {
			v.LinuxShell = *c.LinuxShell
		}
		for _, p := range c.ReadOnly {
			if !config.UnsafeReadOnly(strings.ToLower(p)) {
				v.ReadOnly = append(v.ReadOnly, p)
			}
		}
		for _, p := range c.Dangerous {
			if _, err := regexp.Compile(p.Regexp); err == nil {
				v.Dangerous = append(v.Dangerous, Pattern{Name: p.Name, Regexp: p.Regexp})
			}
		}
		v.ErrorMarkers = append(v.ErrorMarkers, c.ErrorMarkers...)
		t[name] = v
	}
	vendorTable.Store(&t)
}

// VendorConfigWarnings lists the settings in cfg that ConfigureVendors
// ignores because they would weaken a built-in vendor (doctor and the
// launcher show them; unsafe read_only entries are already in the config
// warnings).
func VendorConfigWarnings(cfg map[string]config.RemoteVendor) []string {
	var out []string
	names := make([]string, 0, len(cfg))
	for n := range cfg {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		c := cfg[name]
		key := strings.ToLower(strings.TrimSpace(name))
		if b, builtin := builtinVendors[key]; builtin && b.LinuxShell && c.LinuxShell != nil && !*c.LinuxShell {
			out = append(out, "[remote.vendors."+key+"] linux_shell = false is ignored: "+key+" runs a Linux shell, so the Linux dangerous patterns stay")
		}
	}
	return out
}

func vendors() map[string]Vendor {
	if t := vendorTable.Load(); t != nil {
		return *t
	}
	return builtinVendors
}

// LookupVendor returns the vendor entry for name (case-insensitive):
// built-in, or configured (ConfigureVendors).
func LookupVendor(name string) (Vendor, bool) {
	v, ok := vendors()[strings.ToLower(strings.TrimSpace(name))]
	if !ok {
		return Vendor{}, false
	}
	return cloneVendor(v), true
}

// BuiltinVendor reports whether name is in the built-in vendor table.
func BuiltinVendor(name string) bool {
	_, ok := builtinVendors[strings.ToLower(strings.TrimSpace(name))]
	return ok
}

// Vendors returns every known vendor (built-in and configured), sorted
// by name.
func Vendors() []Vendor {
	t := vendors()
	out := make([]Vendor, 0, len(t))
	for _, v := range t {
		out = append(out, cloneVendor(v))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// cliError reports the first line of out that begins with one of h's
// vendor error markers (the device rejected the command): at the start of
// the line, after leading blanks, a "^" caret line, or a CLI prompt
// ("sw1#", "user@sw2> "). A marker inside a line (a log message that
// says "error: ", a search for "% Invalid") does not count.
func cliError(h Host, out string) (string, bool) {
	v, ok := LookupVendor(h.Vendor)
	if !ok || len(v.ErrorMarkers) == 0 {
		return "", false
	}
	for _, line := range strings.Split(out, "\n") {
		// heads are the line and what follows each leading prompt
		// ("sw1#sw1#% Invalid"); the reported text is the matching head,
		// without the echoed prompts (field demo remote I3: "sw1> sw1> %
		// Invalid input").
		heads := []string{strings.TrimSpace(line)}
		for rest, n := heads[0], 0; n < 4; n++ {
			i := strings.IndexAny(rest, "#>")
			if i <= 0 || i >= 64 || strings.ContainsAny(rest[:i], " \t") {
				break
			}
			rest = strings.TrimSpace(rest[i+1:])
			heads = append(heads, rest)
		}
		for _, m := range v.ErrorMarkers {
			m = strings.ToLower(strings.TrimSpace(m))
			for _, h := range heads {
				if m != "" && strings.HasPrefix(strings.ToLower(h), m) {
					return h, true
				}
			}
		}
	}
	return "", false
}

// NoPagingCommand returns the pager-off command exec prepends for h, or ""
// (Linux hosts, Linux-shell switches, unknown vendors).
func NoPagingCommand(h Host) string {
	if !h.IsSwitch() {
		return ""
	}
	v, _ := LookupVendor(h.Vendor)
	return v.NoPaging
}

// DangerousFor returns the built-in dangerous patterns that apply to h:
// LinuxDangerous for Linux hosts; the vendor's patterns for switches (plus
// LinuxDangerous for Linux-shell switches). A switch with an unknown or
// missing vendor, or a vendor only config.toml defines, gets every
// vendor's patterns and LinuxDangerous, so an unrecognised device is
// guarded at least as strictly as a known one.
func DangerousFor(h Host) []Pattern {
	if !h.IsSwitch() {
		return LinuxDangerous()
	}
	if v, ok := LookupVendor(h.Vendor); ok && BuiltinVendor(h.Vendor) {
		if v.LinuxShell {
			return append(LinuxDangerous(), v.Dangerous...)
		}
		return v.Dangerous
	}
	out := LinuxDangerous()
	for _, v := range Vendors() {
		for _, p := range v.Dangerous {
			if !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
	}
	return out
}
