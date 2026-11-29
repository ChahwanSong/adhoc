package config

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Remote configures adhoc's remote-node features (v0.7, spec §6.12):
// exec and SSH window connection settings and switch vendors beyond the
// built-in table.
//
//	[remote]
//	control_persist = "10m"     # how long an idle shared connection stays up
//	auto_reconnect = "5s"       # SSH windows reconnect after a lost connection
//
//	[remote.vendors.dellos10]   # a vendor the built-in table lacks
//	no_paging = "terminal length 0"
//	read_only = ["show", "ping"]
//	error_markers = ["% Error"]
//	dangerous = [{ name = "write memory", regexp = '(?i)^\s*wr(ite)?\s+mem' }]
//
//	[remote.vendors.arista]     # extends the built-in entry
//	read_only = ["dir"]
//
// A vendor the built-in table lacks is guarded with every built-in
// vendor's dangerous patterns (and the Linux ones) in addition to its
// own, like a switch of unknown vendor. read_only entries that start with
// a command running other commands (sudo, bash, env, ...) are ignored.
type Remote struct {
	// ControlPersist is ssh's ControlPersist for the shared connections
	// SSH windows open (and exec reuses): "" = 10m, a duration such as
	// "10m" or "30s", "no", or "yes"/"0", which keep an idle connection
	// up indefinitely (until `adhoc ssh --close` or ssh -O exit).
	ControlPersist string `toml:"control_persist"`
	// AutoReconnect, when set (e.g. "5s", at least 1s), makes an SSH
	// window reconnect that long after a connected session was lost,
	// unless a key is pressed; failed attempts back off (doubling up to
	// 5m) and stop after a few, and a window that never connected (a
	// refused login, a wrong host key) asks instead. Empty or "0" always
	// asks (Enter reconnects, q closes).
	AutoReconnect string `toml:"auto_reconnect"`
	// Vendors extends or adds switch vendors, by lower-case name.
	Vendors map[string]RemoteVendor `toml:"vendors"`
}

// RemoteVendor is one [remote.vendors.<name>] table. For a built-in
// vendor, set fields replace (no_paging, linux_shell) or extend
// (read_only, dangerous, error_markers) the built-in values.
type RemoteVendor struct {
	// NoPaging is the command that turns the CLI pager off; exec types it
	// before the command (with ssh -tt). nil keeps the built-in value.
	NoPaging *string `toml:"no_paging"`
	// LinuxShell marks devices with a Linux shell (Linux dangerous
	// patterns apply too). nil keeps the built-in value.
	LinuxShell *bool `toml:"linux_shell"`
	// ReadOnly lists command prefixes that never change state, for
	// critical hosts.
	ReadOnly []string `toml:"read_only"`
	// Dangerous lists CLI commands the guard asks about.
	Dangerous []GuardPattern `toml:"dangerous"`
	// ErrorMarkers are texts the CLI prints when it rejects a command
	// ("% Invalid input"); exec reports such a run as "cli-error".
	ErrorMarkers []string `toml:"error_markers"`
}

// AutoReconnectDuration parses AutoReconnect (0 when unset or invalid).
func (r Remote) AutoReconnectDuration() time.Duration {
	d, err := time.ParseDuration(strings.TrimSpace(r.AutoReconnect))
	if err != nil || d < 0 {
		return 0
	}
	return d
}

// MaxAutoReconnect and MinAutoReconnect bound remote.auto_reconnect (0
// turns it off).
const (
	MaxAutoReconnect = time.Hour
	MinAutoReconnect = time.Second
)

var (
	controlPersistRE = regexp.MustCompile(`^(?:yes|no|\d+[smhdw]?(?:\d+[smhdw])*)$`)
	vendorNameRE     = regexp.MustCompile(`^[a-z0-9_][a-z0-9._-]*$`)
)

// normalize validates the section and returns a warning for each value
// it drops.
func (r *Remote) normalize() []string {
	var warnings []string
	r.ControlPersist = strings.ToLower(strings.TrimSpace(r.ControlPersist))
	if r.ControlPersist != "" && !controlPersistRE.MatchString(r.ControlPersist) {
		warnings = append(warnings, fmt.Sprintf("[remote] control_persist %q: want a duration such as \"10m\"; using the default", r.ControlPersist))
		r.ControlPersist = ""
	}
	if strings.Trim(r.ControlPersist, "0smhdw") == "" && r.ControlPersist != "" {
		// ssh reads 0 as "forever", which nobody writing "0" means.
		warnings = append(warnings, fmt.Sprintf("[remote] control_persist %q: ssh keeps such a connection open forever; using \"no\" (write \"yes\" for forever)", r.ControlPersist))
		r.ControlPersist = "no"
	}
	if a := strings.TrimSpace(r.AutoReconnect); a != "" {
		d, err := time.ParseDuration(a)
		if err != nil || d < 0 || d > MaxAutoReconnect || (d > 0 && d < MinAutoReconnect) {
			warnings = append(warnings, fmt.Sprintf("[remote] auto_reconnect %q: want 0 or a duration from 1s to 1h such as \"5s\"; reconnecting asks", a))
			r.AutoReconnect = ""
		}
	}
	if len(r.Vendors) == 0 {
		r.Vendors = nil
		return warnings
	}
	names := make([]string, 0, len(r.Vendors))
	for n := range r.Vendors {
		names = append(names, n)
	}
	sort.Strings(names)
	out := map[string]RemoteVendor{}
	for _, n := range names {
		v := r.Vendors[n]
		key := strings.ToLower(strings.TrimSpace(n))
		if !vendorNameRE.MatchString(key) {
			warnings = append(warnings, fmt.Sprintf("[remote.vendors.%q]: invalid vendor name (letters, digits, . _ -); entry ignored", n))
			continue
		}
		if v.NoPaging != nil {
			np := strings.Join(strings.Fields(*v.NoPaging), " ")
			v.NoPaging = &np
		}
		var ro []string
		for _, p := range cleanList(v.ReadOnly, true) {
			if UnsafeReadOnly(p) {
				warnings = append(warnings, fmt.Sprintf("[remote.vendors.%s] read_only %q: it starts with a command that runs other commands; entry ignored", key, p))
				continue
			}
			ro = append(ro, p)
		}
		v.ReadOnly = ro
		var pats []GuardPattern
		for i, p := range v.Dangerous {
			p.Name = strings.TrimSpace(p.Name)
			if strings.TrimSpace(p.Regexp) == "" {
				warnings = append(warnings, fmt.Sprintf("[remote.vendors.%s] dangerous #%d: regexp is empty; entry ignored", key, i+1))
				continue
			}
			if _, err := regexp.Compile(p.Regexp); err != nil {
				warnings = append(warnings, fmt.Sprintf("[remote.vendors.%s] dangerous #%d: %v; entry ignored", key, i+1, err))
				continue
			}
			if p.Name == "" {
				p.Name = p.Regexp
			}
			p.Target = key
			pats = append(pats, p)
		}
		v.Dangerous = pats
		var marks []string
		for _, m := range v.ErrorMarkers {
			if m = strings.TrimSpace(m); m != "" {
				marks = append(marks, m)
			}
		}
		v.ErrorMarkers = marks
		out[key] = v
	}
	r.Vendors = out
	return warnings
}
