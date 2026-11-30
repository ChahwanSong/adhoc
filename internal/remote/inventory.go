// Package remote is adhoc's view of the user's remote machines (spec
// §6.12): an inventory built from the ssh client config and hosts.toml,
// TCP reachability probing, and per-vendor data for switches.
//
// Everything here only reads configuration files; paths are always passed
// in by the caller so tests never touch the user's real ~/.ssh.
package remote

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/BurntSushi/toml"
)

// Host types (hosts.toml `type`).
const (
	TypeLinux  = "linux"
	TypeSwitch = "switch"
)

// Risk levels (hosts.toml `risk`).
const (
	RiskNormal   = "normal"
	RiskCritical = "critical"
)

// Host sources.
const (
	SourceSSHConfig = "ssh-config"
	SourceHostsTOML = "hosts.toml"
	SourceBoth      = "ssh-config+hosts.toml"
)

// GroupSSHConfig is the group of hosts found only in the ssh config;
// GroupDefault is the group of a hosts.toml entry that names none.
const (
	GroupSSHConfig = "ssh-config"
	GroupDefault   = "ungrouped"
)

// DefaultSSHPort is the port assumed when neither the ssh config nor
// hosts.toml sets one.
const DefaultSSHPort = 22

// Host is one remote machine. Name is what the user types (`ssh <Name>`,
// `adhoc exec -H <Name>`); for hosts from the ssh config it is the Host
// alias, so ssh applies the full config (ProxyJump, IdentityFile, ...) when
// adhoc runs it.
type Host struct {
	Name    string   `json:"name"`
	Address string   `json:"address"` // HostName, or Name when unset
	User    string   `json:"user,omitempty"`
	Port    int      `json:"port"`
	Group   string   `json:"group"`
	Type    string   `json:"type"`             // TypeLinux | TypeSwitch
	Vendor  string   `json:"vendor,omitempty"` // lower-cased, see vendors.go
	Risk    string   `json:"risk"`             // RiskNormal | RiskCritical
	Notes   string   `json:"notes,omitempty"`
	Tags    []string `json:"tags,omitempty"`
	Source  string   `json:"source"` // SourceSSHConfig | SourceHostsTOML | SourceBoth

	// Proxy is the effective ProxyJump value, or "command" for a
	// ProxyCommand; "" when ssh connects directly. A proxied host's
	// address is usually not reachable from here, so Probe skips it.
	Proxy string `json:"proxy,omitempty"`

	// explicit holds the connection fields hosts.toml sets itself. Only
	// these are passed to ssh (-o HostName, -l, -p): Address, User and
	// Port above may come from adhoc's partial reading of the ssh config
	// (no Match blocks, no /etc/ssh/ssh_config) and are for display and
	// probing; ssh resolves the rest from the alias itself.
	explicit connFields
}

// connFields are connection settings written in hosts.toml.
type connFields struct {
	Address string
	User    string
	Port    int
}

// IsSwitch reports whether h is a network switch.
func (h Host) IsSwitch() bool { return h.Type == TypeSwitch }

// IsCritical reports whether h has risk = "critical".
func (h Host) IsCritical() bool { return h.Risk == RiskCritical }

// HasTag reports whether h carries tag.
func (h Host) HasTag(tag string) bool { return slices.Contains(h.Tags, tag) }

// Group is a hosts.toml `[groups.<name>]` table, or a group only
// referenced by hosts (empty Description).
type Group struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// Inventory is the merged result of the ssh config and hosts.toml.
type Inventory struct {
	Hosts  []Host  // sorted by Group, then Name
	Groups []Group // sorted by Name; every group a host uses is present
	// Files are the source files read or looked for: the ssh config,
	// every file it Includes, and hosts.toml. Globs are the ssh config's
	// Include patterns (absolute), whose new matches would be read too.
	Files []string
	Globs []string
}

// LoadInventory returns the hosts from the ssh client config at
// sshConfigPath and hosts.toml at hostsTOMLPath. See Load.
func LoadInventory(sshConfigPath, hostsTOMLPath string) ([]Host, error) {
	inv, err := Load(sshConfigPath, hostsTOMLPath)
	if err != nil {
		return nil, err
	}
	return inv.Hosts, nil
}

// Load reads and merges the ssh client config (following Include,
// ignoring wildcard/negated Host patterns) and hosts.toml. Either path may
// be "" to skip that source, and a missing file is treated as empty. Hosts
// only in the ssh config get group "ssh-config", type "linux", risk
// "normal". A hosts.toml entry whose name matches an ssh alias (ignoring
// case) annotates that host; other entries are added, still resolving
// HostName/User/Port/ProxyJump through matching ssh config blocks as ssh
// itself would. Malformed hosts.toml (bad TOML, unknown keys, invalid
// type/risk/port/name, duplicate names) is an error, so a typo such as
// risk = "critcal" can never silently downgrade a host.
func Load(sshConfigPath, hostsTOMLPath string) (Inventory, error) {
	home, _ := os.UserHomeDir()
	return load(sshConfigPath, hostsTOMLPath, home)
}

func load(sshConfigPath, hostsTOMLPath, home string) (Inventory, error) {
	sc, err := parseSSHConfig(sshConfigPath, home)
	if err != nil {
		return Inventory{}, err
	}
	hf, err := readHostsTOML(hostsTOMLPath)
	if err != nil {
		return Inventory{}, err
	}

	byName := map[string]int{} // lower-cased name -> index in hosts
	var hosts []Host
	for _, alias := range sc.aliases {
		h := Host{Name: alias, Group: GroupSSHConfig, Type: TypeLinux, Risk: RiskNormal, Source: SourceSSHConfig}
		applySSHOpts(&h, sc.resolve(alias))
		byName[strings.ToLower(alias)] = len(hosts)
		hosts = append(hosts, h)
	}

	for _, th := range hf.Hosts {
		key := strings.ToLower(th.Name)
		i, ok := byName[key]
		if !ok {
			h := Host{Name: th.Name, Source: SourceHostsTOML}
			applySSHOpts(&h, sc.resolve(th.Name))
			i = len(hosts)
			byName[key] = i
			hosts = append(hosts, h)
		} else {
			hosts[i].Source = SourceBoth
		}
		h := &hosts[i]
		if th.Address != "" {
			h.Address = th.Address
		}
		if th.User != "" {
			h.User = th.User
		}
		if th.Port != 0 {
			h.Port = th.Port
		}
		h.explicit = connFields{Address: th.Address, User: th.User, Port: th.Port}
		h.Group, h.Type, h.Vendor, h.Risk = th.Group, th.Type, th.Vendor, th.Risk
		h.Tags, h.Notes = th.Tags, th.Notes
	}

	// Aliases declared on the same ssh Host line may name the same
	// machine (Host stor1 s1), or different machines that only share
	// settings (Host core-sw1 gpu1 / User admin). A critical one makes the
	// others that have no hosts.toml entry of their own critical too
	// (asking more is the safe mistake), but type and vendor are never
	// copied: a Linux host taken for a switch would lose the Linux
	// dangerous patterns.
	annotated := map[string]bool{}
	for _, th := range hf.Hosts {
		annotated[strings.ToLower(th.Name)] = true
	}
	for _, th := range hf.Hosts {
		src := hosts[byName[strings.ToLower(th.Name)]]
		for _, mate := range sc.mates[strings.ToLower(th.Name)] {
			j, ok := byName[mate]
			if !ok || annotated[mate] {
				continue
			}
			if src.IsCritical() {
				hosts[j].Risk = RiskCritical
			}
		}
	}

	groups := map[string]Group{}
	for name, g := range hf.Groups {
		groups[name] = g
	}
	for _, h := range hosts {
		if _, ok := groups[h.Group]; !ok {
			groups[h.Group] = Group{Name: h.Group}
		}
	}
	inv := Inventory{Hosts: hosts, Files: slices.Clone(sc.files), Globs: slices.Clone(sc.globs)}
	if hostsTOMLPath != "" {
		inv.Files = append(inv.Files, hostsTOMLPath)
	}
	for _, g := range groups {
		inv.Groups = append(inv.Groups, g)
	}
	sort.Slice(inv.Groups, func(i, j int) bool { return groupLess(inv.Groups[i].Name, inv.Groups[j].Name) })
	sort.SliceStable(inv.Hosts, func(i, j int) bool {
		a, b := inv.Hosts[i], inv.Hosts[j]
		if a.Group != b.Group {
			return groupLess(a.Group, b.Group)
		}
		return a.Name < b.Name
	})
	return inv, nil
}

// groupLess orders groups by name, with the catch-all "ssh-config" group
// last.
func groupLess(a, b string) bool {
	if (a == GroupSSHConfig) != (b == GroupSSHConfig) {
		return b == GroupSSHConfig
	}
	return a < b
}

// applySSHOpts fills h's connection fields from resolved ssh options,
// falling back to the host name and port 22. Values adhoc could not pass
// safely (or that need ssh's runtime tokens) are dropped: ssh still
// resolves them itself when it connects by alias.
func applySSHOpts(h *Host, o sshHostOpts) {
	h.Address = h.Name
	if o.HostName != "" && validAddress(o.HostName) {
		h.Address = o.HostName
	}
	if validUser(o.User) {
		h.User = o.User
	}
	h.Port = DefaultSSHPort
	if o.Port != 0 {
		h.Port = o.Port
	}
	h.Proxy = sanitizeText(o.ProxyJump)
}

// tomlHost is one [[host]] entry of hosts.toml.
type tomlHost struct {
	Name    string   `toml:"name"`
	Address string   `toml:"address"`
	User    string   `toml:"user"`
	Port    int      `toml:"port"`
	Group   string   `toml:"group"`
	Type    string   `toml:"type"`
	Vendor  string   `toml:"vendor"`
	Tags    []string `toml:"tags"`
	Risk    string   `toml:"risk"`
	Notes   string   `toml:"notes"`
}

type tomlGroup struct {
	Description string `toml:"description"`
}

type hostsFile struct {
	Host   []tomlHost           `toml:"host"`
	Groups map[string]tomlGroup `toml:"groups"`
}

// parsedHosts is hosts.toml after validation and normalization.
type parsedHosts struct {
	Hosts  []tomlHost
	Groups map[string]Group
}

func readHostsTOML(path string) (parsedHosts, error) {
	if path == "" {
		return parsedHosts{}, nil
	}
	data, err := readConfigFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return parsedHosts{}, nil
	}
	if err != nil {
		return parsedHosts{}, fmt.Errorf("hosts.toml: %w", err)
	}
	return parseHostsTOML(path, data)
}

func parseHostsTOML(path, data string) (parsedHosts, error) {
	var hf hostsFile
	md, err := toml.Decode(data, &hf)
	if err != nil {
		return parsedHosts{}, fmt.Errorf("%s: %w", path, err)
	}
	if und := md.Undecoded(); len(und) > 0 {
		keys := make([]string, len(und))
		for i, k := range und {
			keys[i] = k.String()
		}
		return parsedHosts{}, fmt.Errorf("%s: unknown keys: %s", path, strings.Join(keys, ", "))
	}

	out := parsedHosts{Groups: map[string]Group{}}
	for name, g := range hf.Groups {
		if !validName(name) {
			return parsedHosts{}, fmt.Errorf("%s: [groups.%q]: invalid group name (use ASCII letters, digits, '.', '_', '-')", path, name)
		}
		out.Groups[name] = Group{Name: name, Description: sanitizeText(g.Description)}
	}

	seen := map[string]bool{}
	for i, h := range hf.Host {
		where := fmt.Sprintf("%s: host #%d", path, i+1)
		h.Name = strings.TrimSpace(h.Name)
		if h.Name == "" {
			return parsedHosts{}, fmt.Errorf("%s: name is required", where)
		}
		if !validName(h.Name) {
			return parsedHosts{}, fmt.Errorf("%s: invalid name %q (letters, digits, '.', '_', '-'; no wildcards)", where, h.Name)
		}
		where = fmt.Sprintf("%s: host %q", path, h.Name)
		key := strings.ToLower(h.Name)
		if seen[key] {
			return parsedHosts{}, fmt.Errorf("%s: duplicate host", where)
		}
		seen[key] = true

		h.Address = strings.TrimSpace(h.Address)
		if h.Address != "" && !validAddress(h.Address) {
			return parsedHosts{}, fmt.Errorf("%s: invalid address %q", where, h.Address)
		}
		h.User = strings.TrimSpace(h.User)
		if h.User != "" && !validUser(h.User) {
			return parsedHosts{}, fmt.Errorf("%s: invalid user %q", where, h.User)
		}
		if h.Port < 0 || h.Port > 65535 {
			return parsedHosts{}, fmt.Errorf("%s: port %d out of range", where, h.Port)
		}

		h.Group = strings.TrimSpace(h.Group)
		if h.Group == "" {
			h.Group = GroupDefault
		}
		if !validName(h.Group) {
			return parsedHosts{}, fmt.Errorf("%s: invalid group %q (use ASCII letters, digits, '.', '_', '-')", where, h.Group)
		}

		h.Type = strings.ToLower(strings.TrimSpace(h.Type))
		switch h.Type {
		case "":
			h.Type = TypeLinux
		case TypeLinux, TypeSwitch:
		default:
			return parsedHosts{}, fmt.Errorf("%s: type %q must be %q or %q", where, h.Type, TypeLinux, TypeSwitch)
		}

		h.Vendor = strings.ToLower(strings.TrimSpace(h.Vendor))
		if h.Vendor != "" && !validName(h.Vendor) {
			return parsedHosts{}, fmt.Errorf("%s: invalid vendor %q", where, h.Vendor)
		}

		h.Risk = strings.ToLower(strings.TrimSpace(h.Risk))
		switch h.Risk {
		case "":
			h.Risk = RiskNormal
		case RiskNormal, RiskCritical:
		default:
			return parsedHosts{}, fmt.Errorf("%s: risk %q must be %q or %q", where, h.Risk, RiskNormal, RiskCritical)
		}

		var tags []string
		for _, t := range h.Tags {
			t = strings.TrimSpace(t)
			if t == "" || !validTag(t) {
				return parsedHosts{}, fmt.Errorf("%s: invalid tag %q", where, t)
			}
			if !slices.Contains(tags, t) {
				tags = append(tags, t)
			}
		}
		h.Tags = tags
		h.Notes = sanitizeText(h.Notes)
		out.Hosts = append(out.Hosts, h)
	}
	return out, nil
}

var (
	// nameRE covers host aliases, group and vendor names: never starting
	// with '-' (it would read as an ssh/adhoc option) and free of shell
	// and tmux metacharacters.
	nameRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)
	// addressRE also allows IPv6 literals (with optional brackets and
	// zone) and ':'.
	addressRE = regexp.MustCompile(`^[A-Za-z0-9_\[][A-Za-z0-9._:%\[\]-]*$`)
	userRE    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._@\\-]*$`)
)

const maxFieldLen = 253

func validName(s string) bool    { return len(s) <= maxFieldLen && nameRE.MatchString(s) }
func validAddress(s string) bool { return len(s) <= maxFieldLen && addressRE.MatchString(s) }
func validUser(s string) bool    { return len(s) <= maxFieldLen && userRE.MatchString(s) }

// validTag accepts printable tags without whitespace or a leading '-'.
func validTag(s string) bool {
	if len(s) > maxFieldLen || strings.HasPrefix(s, "-") {
		return false
	}
	for _, r := range s {
		if unicode.IsSpace(r) || !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// sanitizeText makes free text (notes, descriptions) safe to draw: control
// characters (including ESC and the C1 range), line/paragraph separators
// and bidi overrides become spaces; invalid UTF-8 is replaced.
func sanitizeText(s string) string {
	s = strings.ToValidUTF8(s, "�")
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		switch {
		case unicode.IsControl(r),
			r == ' ', r == ' ',
			r >= '‪' && r <= '‮',
			r >= '⁦' && r <= '⁩':
			return ' '
		}
		return r
	}, s))
}
