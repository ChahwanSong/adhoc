package doctor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/ChahwanSong/adhoc/internal/remote"
)

// Remote host checks (v0.7, spec §6.12): the OpenSSH client adhoc exec and
// the SSH windows run, the ControlMaster socket directory they share, and
// the inventory (ssh config + hosts.toml). They only read: the inventory
// files are parsed, no host is contacted, nothing is created.

// maxInventoryHosts is the inventory size past which the Hosts tab's
// reachability probes (every 30 s, 16 at a time, 3 s timeout) can no longer
// finish one round per interval when many hosts are down.
const maxInventoryHosts = 512

const sshInstallHint = "sudo apt-get install -y openssh-client"

func checkSSH(ctx context.Context, r *runner) Check {
	out, err := r.exec(ctx, "ssh", "-V")
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
		return warn("ssh not found: the Hosts tab, SSH windows and 'adhoc exec' are unavailable", sshInstallHint)
	}
	if err != nil {
		return warn("'ssh -V' failed: "+errText(err), sshInstallHint)
	}
	// OpenSSH prints its version on stderr; another client may use stdout.
	if v := firstLine(stripControl(string(out))); v != "" {
		return pass(v)
	}
	return pass("OpenSSH client available")
}

func checkControlDir(_ context.Context, r *runner) Check {
	dir := r.env.Paths.RuntimeDir
	if err := remote.ControlDirUsable(dir); err != nil {
		return warn("connection sharing off: "+err.Error(),
			"use a shorter ADHOC_HOME or XDG_RUNTIME_DIR; without it every 'adhoc exec' logs in again (OTP hosts fail)")
	}
	detail := "ControlPath " + r.tilde(dir) + "/ssh-%C"
	fi, err := r.env.Stat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		parent := existingAncestor(r.env, filepath.Dir(dir))
		if parent == "" || r.env.Access(parent, accessWrite) != nil {
			return warn(fmt.Sprintf("%s does not exist and cannot be created", r.tilde(dir)),
				"make "+r.tilde(filepath.Dir(dir))+" writable, or set ADHOC_HOME / XDG_RUNTIME_DIR")
		}
		return pass(detail + " (directory created on first use)")
	case err != nil:
		return warn("cannot stat "+r.tilde(dir)+": "+errText(err), "")
	case !fi.IsDir():
		return warn(r.tilde(dir)+" is not a directory", "remove it; adhoc recreates it")
	case fi.Mode().Perm()&0o022 != 0:
		return warn(fmt.Sprintf("%s is writable by other users (mode %o)", r.tilde(dir), fi.Mode().Perm()),
			"chmod 700 "+r.tilde(dir))
	case r.env.Access(dir, accessWrite) != nil:
		return warn(r.tilde(dir)+" is not writable: ssh cannot create ControlMaster sockets", "chmod u+w "+r.tilde(dir))
	}
	return pass(detail)
}

// existingAncestor returns dir or its nearest existing ancestor ("" when
// none can be stat'ed).
func existingAncestor(env Env, dir string) string {
	for {
		if fi, err := env.Stat(dir); err == nil {
			if fi.IsDir() {
				return dir
			}
			return ""
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func checkHosts(_ context.Context, r *runner) Check {
	sshConfig, hostsTOML, err := remote.InventoryPaths(r.env.Paths, r.env.Getenv)
	if err != nil {
		return warn(errText(err), "")
	}
	inv, err := r.env.LoadInventory(sshConfig, hostsTOML)
	if err != nil {
		// The message names the file and line; it is shown, not run.
		return fail("inventory does not load: "+oneLine(stripControl(err.Error())),
			"fix "+r.tilde(hostsTOML)+"; until then adhoc exec and quick exec refuse to run, while the Hosts tab and the guard keep using the last inventory that loaded")
	}
	sources := r.tilde(hostsTOML)
	if sshConfig != "" {
		sources = r.tilde(sshConfig) + " + " + sources
	}
	n := len(inv.Hosts)
	if n == 0 {
		return pass("no remote hosts (" + sources + ")")
	}
	var critical, switches int
	var noVendor, unknownVendor []string
	for _, h := range inv.Hosts {
		if h.IsCritical() {
			critical++
		}
		if h.IsSwitch() {
			switches++
			if h.Vendor == "" {
				noVendor = append(noVendor, h.Name)
			} else if _, ok := remote.LookupVendor(h.Vendor); !ok {
				unknownVendor = append(unknownVendor, h.Name+" ("+h.Vendor+")")
			}
		}
	}
	detail := fmt.Sprintf("%d host%s in %d group%s (%d critical, %d switch%s) from %s",
		n, plural(n), len(inv.Groups), plural(len(inv.Groups)), critical, switches, pluralES(switches), sources)
	switch {
	case n > maxInventoryHosts:
		return warn(detail+fmt.Sprintf(": more than %d hosts slows reachability probes", maxInventoryHosts),
			"keep hosts you never use out of hosts.toml and the ssh config")
	case len(noVendor) > 0:
		return warn(detail+"; switch without vendor: "+strings.Join(firstN(noVendor, 5), ", "),
			"set vendor = \"arista\" | \"cisco\" | \"juniper\" | \"sonic\" | \"cumulus\" in hosts.toml (paging and guard patterns depend on it)")
	case len(unknownVendor) > 0:
		return warn(detail+"; switch vendor adhoc does not know: "+stripControl(strings.Join(firstN(unknownVendor, 5), ", ")),
			"describe it in config.toml [remote.vendors.<name>] (no_paging, read_only, dangerous, error_markers); until then exec sends no pager-off command and the guard applies every vendor's patterns")
	}
	return pass(detail)
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func pluralES(n int) string {
	if n == 1 {
		return ""
	}
	return "es"
}

func firstN(s []string, n int) []string {
	if len(s) <= n {
		return s
	}
	return append(s[:n:n], fmt.Sprintf("+%d more", len(s)-n))
}
