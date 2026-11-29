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
//	read_only = ["bash timeout 10 cat"]
type Remote struct {
	// ControlPersist is ssh's ControlPersist for the shared connections
	// of exec and SSH windows ("" = 10m). A duration such as "10m",
	// "30s", or "yes"/"no".
	ControlPersist string `toml:"control_persist"`
	// AutoReconnect, when set (e.g. "5s"), makes SSH windows reconnect
	// that long after a lost connection unless a key is pressed. Empty or
	// "0" asks (Enter reconnects, q closes).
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

// MaxAutoReconnect bounds remote.auto_reconnect.
const MaxAutoReconnect = time.Hour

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
	if a := strings.TrimSpace(r.AutoReconnect); a != "" {
		d, err := time.ParseDuration(a)
		if err != nil || d < 0 || d > MaxAutoReconnect {
			warnings = append(warnings, fmt.Sprintf("[remote] auto_reconnect %q: want a duration from 0 to 1h such as \"5s\"; reconnecting asks", a))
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
		v.ReadOnly = cleanList(v.ReadOnly, true)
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
