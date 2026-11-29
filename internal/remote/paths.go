package remote

import (
	"fmt"
	"path/filepath"

	"github.com/ChahwanSong/adhoc/internal/paths"
)

// Environment overrides for the inventory sources.
const (
	// EnvSSHConfig names the ssh client config to read instead of
	// ~/.ssh/config; the value "none" reads no ssh config at all.
	EnvSSHConfig = "ADHOC_SSH_CONFIG"
	// EnvHosts names the hosts.toml to read instead of
	// <ConfigDir>/hosts.toml.
	EnvHosts = "ADHOC_HOSTS"
)

// SSHConfigNone is the EnvSSHConfig value that disables the ssh config.
const SSHConfigNone = "none"

// InventoryPaths returns the ssh config and hosts.toml paths adhoc reads
// (both read-only):
//
//   - ssh config: $ADHOC_SSH_CONFIG ("none" → "", meaning skip); else, under
//     ADHOC_HOME test isolation, <ConfigDir>/ssh_config so an isolated run
//     never sees the user's real hosts; else ~/.ssh/config.
//   - hosts.toml: $ADHOC_HOSTS; else <ConfigDir>/hosts.toml
//     (~/.config/adhoc/hosts.toml by default).
//
// Overrides must be absolute paths.
func InventoryPaths(p paths.Paths, getenv func(string) string) (sshConfig, hostsTOML string, err error) {
	switch v := getenv(EnvSSHConfig); {
	case v == SSHConfigNone:
		sshConfig = ""
	case v != "":
		if !filepath.IsAbs(v) {
			return "", "", fmt.Errorf("remote: %s %q is not absolute", EnvSSHConfig, v)
		}
		sshConfig = filepath.Clean(v)
	case getenv("ADHOC_HOME") != "":
		sshConfig = filepath.Join(p.ConfigDir, "ssh_config")
	default:
		if p.Home == "" || !filepath.IsAbs(p.Home) {
			return "", "", fmt.Errorf("remote: HOME is not set (needed for ~/.ssh/config)")
		}
		sshConfig = filepath.Join(p.Home, ".ssh", "config")
	}

	if v := getenv(EnvHosts); v != "" {
		if !filepath.IsAbs(v) {
			return "", "", fmt.Errorf("remote: %s %q is not absolute", EnvHosts, v)
		}
		hostsTOML = filepath.Clean(v)
	} else {
		if p.ConfigDir == "" {
			return "", "", fmt.Errorf("remote: unresolved config directory")
		}
		hostsTOML = filepath.Join(p.ConfigDir, "hosts.toml")
	}
	return sshConfig, hostsTOML, nil
}
