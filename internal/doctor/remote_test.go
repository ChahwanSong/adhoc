package doctor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/remote"
)

func TestDoctorSSH(t *testing.T) {
	f := newFake(false)
	got := run(t, f.env(), false)
	expect(t, got, "ssh", LevelOK, "OpenSSH client available")

	f.cmds["ssh"] = func(context.Context, []string) ([]byte, error) { return []byte("OpenSSH_9.6p1 \x1b[31mUbuntu\n"), nil }
	got = run(t, f.env(), false)
	expect(t, got, "ssh", LevelOK, "OpenSSH_9.6p1 [31mUbuntu")

	delete(f.cmds, "ssh")
	got = run(t, f.env(), false)
	expect(t, got, "ssh", LevelWarn, "openssh-client")

	f.cmds["ssh"] = func(context.Context, []string) ([]byte, error) {
		return nil, &ExitError{Code: 255, Stderr: []byte("broken")}
	}
	got = run(t, f.env(), false)
	expect(t, got, "ssh", LevelWarn, "broken")
	for _, c := range f.called() {
		if strings.HasPrefix(c, "ssh") && c != "ssh -V" {
			t.Errorf("doctor ran %q: it must never connect anywhere", c)
		}
	}
}

func TestDoctorControlDir(t *testing.T) {
	f := newFake(false)
	got := run(t, f.env(), false)
	expect(t, got, "ssh.control", LevelOK, "ControlPath /h/run/ssh-%C")

	// Missing directory under a writable parent: created on first use.
	delete(f.dirs, "/h/run")
	f.dirs["/h"] = true
	got = run(t, f.env(), false)
	expect(t, got, "ssh.control", LevelOK, "created on first use")

	// Missing directory, parent read-only: warn.
	f.readOnly = map[string]bool{"/h": true}
	got = run(t, f.env(), false)
	expect(t, got, "ssh.control", LevelWarn, "cannot be created")

	// Existing but not writable.
	f.dirs["/h/run"] = true
	f.readOnly = map[string]bool{"/h/run": true}
	got = run(t, f.env(), false)
	expect(t, got, "ssh.control", LevelWarn, "not writable")

	// A path too long for a unix socket turns connection sharing off.
	env := f.env()
	env.Paths.RuntimeDir = "/" + strings.Repeat("d", 80)
	got = run(t, env, false)
	expect(t, got, "ssh.control", LevelWarn, "connection sharing off")
}

// TestDoctorControlDirReal runs the check against a real directory with
// the OS Stat and Access.
func TestDoctorControlDirReal(t *testing.T) {
	f := newFake(false)
	env := f.env()
	dir := filepath.Join(shortDir(t), "run")
	if err := os.Mkdir(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	env.Paths.RuntimeDir = dir
	env.Stat, env.Access = os.Stat, nil
	got := run(t, env, false)
	expect(t, got, "ssh.control", LevelWarn, "writable by other users")
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	got = run(t, env, false)
	expect(t, got, "ssh.control", LevelOK, "ssh-%C")
}

// shortDir is a temp directory short enough for ControlDirUsable.
func shortDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if remote.ControlDirUsable(filepath.Join(dir, "run")) == nil {
		return dir
	}
	dir, err := os.MkdirTemp("/tmp", "adhoc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func TestDoctorHosts(t *testing.T) {
	f := newFake(false)
	got := run(t, f.env(), false)
	expect(t, got, "hosts", LevelOK, "no remote hosts")
	if len(f.invCalls) != 1 || f.invCalls[0] != "/home/u/.ssh/config|/h/config/hosts.toml" {
		t.Errorf("LoadInventory calls %q", f.invCalls)
	}

	f.inv = remote.Inventory{
		Hosts: []remote.Host{
			{Name: "gpu1", Group: "gpu", Type: remote.TypeLinux, Risk: remote.RiskNormal},
			{Name: "stor1", Group: "storage", Type: remote.TypeLinux, Risk: remote.RiskCritical},
			{Name: "leaf1", Group: "switch", Type: remote.TypeSwitch, Vendor: "arista", Risk: remote.RiskNormal},
		},
		Groups: []remote.Group{{Name: "gpu"}, {Name: "storage"}, {Name: "switch"}},
	}
	got = run(t, f.env(), false)
	expect(t, got, "hosts", LevelOK, "3 hosts in 3 groups (1 critical, 1 switch) from ~/.ssh/config + /h/config/hosts.toml")

	f.inv.Hosts = append(f.inv.Hosts, remote.Host{Name: "spine1", Group: "switch", Type: remote.TypeSwitch})
	got = run(t, f.env(), false)
	expect(t, got, "hosts", LevelWarn, "switch without vendor: spine1")

	f.inv.Hosts = f.inv.Hosts[:3]
	for i := range maxInventoryHosts {
		f.inv.Hosts = append(f.inv.Hosts, remote.Host{Name: fmt.Sprintf("n%d", i), Group: "gpu", Type: remote.TypeLinux})
	}
	got = run(t, f.env(), false)
	expect(t, got, "hosts", LevelWarn, "slows reachability probes")

	// A parse error fails with the message (control characters removed)
	// and names the file to fix.
	f.invErr = errors.New("/h/config/hosts.toml: host \"gpu1\": invalid risk \"critcal\"\x1b[2J\nsecond line")
	got = run(t, f.env(), false)
	expect(t, got, "hosts", LevelFail, `invalid risk "critcal"[2J`)
	if c := got["hosts"]; strings.Contains(c.Detail, "second line") || strings.ContainsRune(c.Detail, '\x1b') {
		t.Errorf("detail not one clean line: %q", c.Detail)
	}
	expect(t, got, "hosts", LevelFail, "fix /h/config/hosts.toml")

	// ADHOC_SSH_CONFIG=none skips the ssh config.
	f.invErr = nil
	f.inv.Hosts = f.inv.Hosts[:3]
	f.vars[remote.EnvSSHConfig] = remote.SSHConfigNone
	f.invCalls = nil
	got = run(t, f.env(), false)
	if len(f.invCalls) != 1 || f.invCalls[0] != "|/h/config/hosts.toml" {
		t.Errorf("LoadInventory calls %q", f.invCalls)
	}
	expect(t, got, "hosts", LevelOK, "from /h/config/hosts.toml")
}

// TestDoctorHostsRealFiles parses real (temporary) inventory files with
// the default LoadInventory; nothing under the user's ~/.ssh is read.
func TestDoctorHostsRealFiles(t *testing.T) {
	dir := t.TempDir()
	sshCfg := filepath.Join(dir, "ssh_config")
	hosts := filepath.Join(dir, "hosts.toml")
	if err := os.WriteFile(sshCfg, []byte("Host jump\n  HostName 192.0.2.1\nHost *\n  ServerAliveInterval 30\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hosts, []byte("[[host]]\nname = \"gpu1\"\naddress = \"192.0.2.11\"\ngroup = \"gpu\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFake(false)
	f.vars[remote.EnvSSHConfig] = sshCfg
	f.vars[remote.EnvHosts] = hosts
	env := f.env()
	env.LoadInventory = nil
	got := run(t, env, false)
	expect(t, got, "hosts", LevelOK, "2 hosts in 2 groups")

	if err := os.WriteFile(hosts, []byte("[[host]]\nname = \"gpu1\"\nrisk = \"critcal\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got = run(t, env, false)
	expect(t, got, "hosts", LevelFail, "critcal")
}
