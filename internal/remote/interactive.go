package remote

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// InteractiveArgs returns the ssh argument list (without the program
// name) of an interactive login to h, as adhoc's SSH windows run it:
// unlike ExecArgs no BatchMode (password and OTP prompts work, which is
// the point: the ControlMaster this login creates under opts.ControlDir
// then serves `adhoc exec` without prompting) and no -T/-tt (ssh
// allocates a pty because its stdin is the window's terminal), and no
// ConnectTimeout: the user's own setting applies, so a bastion that asks
// for a password or OTP before the banner has all the time it needs.
// Hosts from hosts.toml pass their address, user and port explicitly, as
// in ExecArgs; ssh-config hosts are left to ssh by alias (ProxyJump,
// Match). ControlMaster, ControlPath and ControlPersist are adhoc's
// (MuxOptions), whatever the ssh config says.
func InteractiveArgs(h Host, opts ExecOpts) []string {
	opts = opts.withDefaults()
	var args []string
	if opts.SSHConfig != "" {
		args = append(args, "-F", opts.SSHConfig)
	}
	args = append(args, MuxOptions(opts.ControlDir, opts.ControlPersist)...)
	args = append(args, explicitConnArgs(h)...)
	return append(args, "--", h.Name)
}

// SSHConfigFlag is the `ssh -F` argument matching the inventory adhoc
// read from sshCfg (see InventoryPaths): "" for the user's default
// ~/.ssh/config (so ssh also applies /etc/ssh/ssh_config, as a plain
// `ssh host` would); the override or the isolated config otherwise, or
// os.DevNull when that file is absent or disabled, so a test or isolated
// run never falls back to ~/.ssh/config.
func SSHConfigFlag(getenv func(string) string, sshCfg string) string {
	if getenv(EnvSSHConfig) == "" && getenv("ADHOC_HOME") == "" {
		return ""
	}
	if sshCfg == "" {
		return os.DevNull
	}
	if _, err := os.Stat(sshCfg); errors.Is(err, fs.ErrNotExist) {
		return os.DevNull
	}
	return filepath.Clean(sshCfg)
}

// FindHost returns the inventory host named name (ignoring case, as ssh
// matches Host aliases), or, for a name that is a valid alias but not in
// the inventory (a host matched only by a wildcard ssh Host block), a
// host ssh resolves itself (Source SourceCommandLine). ok is false for
// names that are not valid host aliases (empty, option-like, ...).
func FindHost(inv []Host, name string) (h Host, ok bool) {
	for _, x := range inv {
		if strings.EqualFold(x.Name, name) {
			return x, true
		}
	}
	if !validName(name) {
		return Host{}, false
	}
	return Host{Name: name, Address: name, Group: GroupSSHConfig, Type: TypeLinux, Risk: RiskNormal, Source: SourceCommandLine}, true
}
