package remote

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/guardwin"
)

// windowCovers runs the coverage rule the way the hook and the daemon do
// for a window on gpu1 and gpu2 with the default coverable set: the
// hook's pre-check against the refs' own hosts, then the window's hosts.
func windowCovers(t *testing.T, cmd string, o CheckOptions, noPrompt bool) (bool, string, Decision) {
	t.Helper()
	d := CheckWith(cmd, r2Hosts(), o)
	if d.Action != ActionAsk {
		return false, "not an ask: " + string(d.Action), d
	}
	set := config.Guard{}.CoverableSet()
	if ok, why := guardwin.Covers(d.Refs, guardwin.Scope{Hosts: guardwin.RefHosts(d.Refs), Coverable: set, NoPrompt: noPrompt}); !ok {
		return false, why, d
	}
	ok, why := guardwin.Covers(d.Refs, guardwin.Scope{Hosts: []string{"gpu1", "gpu2"}, Coverable: set, NoPrompt: noPrompt})
	return ok, why, d
}

// TestWindowMappedTargets: a tool that resolves the target through its
// own configuration (ssh -F, ansible's inventory, pdsh/clush groups) may
// reach another host or more hosts than adhoc's inventory says, so no
// window covers it; adhoc's own inventory (ssh, pdsh -w, adhoc exec -g)
// stays coverable.
func TestWindowMappedTargets(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "ssh_config")
	if err := os.WriteFile(cfg, []byte("Host gpu1\n  HostName 10.1.0.5\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	o := CheckOptions{Cwd: dir}
	for _, cmd := range []string{
		`ssh -F ` + cfg + ` gpu1 sudo reboot`,
		`ssh -F <(printf 'Host gpu1\n HostName 10.1.0.5\n') gpu1 sudo reboot`,
		`ssh -o Include=` + cfg + ` gpu1 reboot`,
		`ssh gpu1 reboot; ssh -F ` + cfg + ` gpu1 reboot`,
		`ansible gpu1 -i ./inv -m reboot`,
		`ansible gpu1 -m reboot`,
		`ansible gpu -m reboot`,
		`ANSIBLE_INVENTORY=./inv ansible gpu1 -m reboot`,
		`ansible gpu1 -m shell -a reboot`,
		`pdsh -g gpu reboot`,
		`clush -g gpu reboot`,
		`clush --group=gpu reboot`,
		`pdsh -w @gpu reboot`,
		// options that send the command to another host (an existing
		// mux master, a proxy, another host key) than the name says
		`ssh -S /tmp/c gpu1 reboot`,
		`ssh -o ControlPath=/tmp/c gpu1 reboot`,
		`ssh -oControlPath=/tmp/c gpu1 reboot`,
		`ssh -o HostKeyAlias=stor1 -o ProxyCommand='nc 10.1.0.5 22' gpu1 reboot`,
		`ssh -o ProxyCommand='nc 10.1.0.5 22' gpu1 reboot`,
		`ssh -o ProxyUseFdpass=yes gpu1 reboot`,
		`ssh -o CanonicalizeHostname=yes gpu1 reboot`,
		`clush -o '-o HostName=10.1.0.5' -w gpu1 reboot`,
		`clush --options='-o HostName=10.1.0.5' -w gpu1 reboot`,
		`PDSH_SSH_ARGS_APPEND='-o HostName=10.1.0.5' pdsh -w gpu1 reboot`,
		`export PDSH_SSH_ARGS='-o HostName=10.1.0.5 %h'; pdsh -w gpu1 reboot`,
		`pdsh -R exec -w gpu1 ssh -o HostName=10.1.0.5 %h reboot`,
	} {
		if ok, why, d := windowCovers(t, cmd, o, false); ok {
			t.Errorf("%q: covered (refs %+v)", cmd, d.Refs)
		} else if d.Action == ActionAsk && why == "" {
			t.Errorf("%q: no reason", cmd)
		}
	}
	for _, cmd := range []string{
		`ssh gpu1 sudo reboot`,
		`ssh -J bastion gpu1 reboot`,
		`pdsh -w gpu1,gpu2 reboot`,
		`pdsh -w gpu[1-2] reboot`,
		`clush -w gpu1,gpu2 reboot`,
		`adhoc exec -g gpu -- reboot`,
		`adhoc exec gpu1 -- reboot`,
		`ssh -S none gpu1 reboot`,
		`ssh -o ControlPath=none -o ProxyCommand=none gpu1 reboot`,
		`pdsh -R ssh -w gpu1 reboot`,
	} {
		if ok, why, d := windowCovers(t, cmd, o, false); !ok {
			t.Errorf("%q: not covered: %s (refs %+v)", cmd, why, d.Refs)
		}
	}
}

// TestWindowBundled: while Claude cannot prompt, nothing else shows the
// command, so a remote command that runs anything no pattern flagged
// next to the covered one is not covered; a Claude that can prompt shows
// the whole command in its own prompt.
func TestWindowBundled(t *testing.T) {
	o := CheckOptions{Cwd: t.TempDir()}
	bundled := []string{
		`ssh gpu1 'reboot; mv /etc /etc.bak'`,
		`ssh gpu1 'systemctl restart slurmd; truncate -s 0 /var/lib/important.db'`,
		`ssh gpu1 'reboot; chmod -R 000 /'`,
		`ssh gpu1 'kubectl drain stor1 && reboot'`,
		`ssh gpu1 'cd /tmp && sudo reboot'`,
		`ssh gpu1 "sudo sh -c 'reboot; mv /etc /x'"`,
		`ssh gpu1 reboot; ssh gpu2 'mv /etc /x'`,
		`ssh gpu1 'reboot; zpool export tank'`,
		`ssh gpu1 "reboot \$(mv /etc /x)"`,
		`scp x gpu1:/tmp && ssh gpu1 reboot`,
	}
	for i, cmd := range bundled {
		if ok, _, d := windowCovers(t, cmd, o, true); ok {
			t.Errorf("no prompt: %q covered (refs %+v)", cmd, d.Refs)
		}
		if i >= 8 {
			continue // uncovered for other reasons too (indirect, an upload)
		}
		if ok, why, _ := windowCovers(t, cmd, o, false); !ok {
			t.Errorf("can prompt: %q not covered: %s", cmd, why)
		}
	}
	for _, cmd := range []string{
		`ssh gpu1 reboot`,
		`ssh gpu1 sudo reboot`,
		`ssh gpu1 'sudo systemctl restart slurmd'`,
		`ssh gpu1 reboot && ssh gpu2 reboot`,
		`ssh gpu1 'reboot; reboot'`,
		`pdsh -w gpu1,gpu2 'sudo reboot'`,
		`ssh gpu1 'sudo nvidia-smi -r'`,
		`adhoc exec gpu1 -- reboot`,
		`adhoc exec gpu1 -- sudo reboot`,
		`adhoc exec -g gpu -- reboot`,
		`ssh gpu1 'ipmitool -I lanplus -H 10.1.0.12 power cycle'`,
	} {
		if ok, why, d := windowCovers(t, cmd, o, true); !ok {
			t.Errorf("no prompt: %q not covered: %s (refs %+v)", cmd, why, d.Refs)
		}
	}
}

// TestWindowSystemctlSplit: stopping or restarting an important service
// is coverable; disabling, masking or killing it never is (it can leave
// the node unreachable after the next covered reboot).
func TestWindowSystemctlSplit(t *testing.T) {
	o := CheckOptions{Cwd: t.TempDir()}
	for cmd, pat := range map[string]string{
		`ssh gpu1 sudo systemctl stop sshd`:                PatternSystemctlStop,
		`ssh gpu1 sudo systemctl restart NetworkManager`:   PatternSystemctlStop,
		`ssh gpu1 sudo systemctl mask sshd`:                PatternSystemctlDisable,
		`ssh gpu1 sudo systemctl disable systemd-networkd`: PatternSystemctlDisable,
		`ssh gpu1 'systemctl kill -s KILL sshd'`:           PatternSystemctlDisable,
	} {
		ok, why, d := windowCovers(t, cmd, o, false)
		if d.Pattern != pat {
			t.Errorf("%q: pattern %q, want %q", cmd, d.Pattern, pat)
		}
		if want := pat == PatternSystemctlStop; ok != want {
			t.Errorf("%q: covered %v (%s), want %v", cmd, ok, why, want)
		}
	}
	if !guardwin.Never[PatternSystemctlDisable] {
		t.Error("systemctl disable|mask|kill is not on the never list")
	}
	// The v0.10 name in [guard] disable still turns both rules off.
	d := Check(`ssh gpu1 sudo systemctl mask sshd; ssh gpu1 sudo systemctl stop sshd`, r2Hosts(), false,
		config.Guard{Disable: []string{"systemctl stop|restart|disable <critical>"}})
	if d.Action != ActionAllow {
		t.Errorf("v0.10 disable name: %s %q", d.Action, d.Pattern)
	}
}

// TestCopyPipePayloadChecked: the shell command copy-pipe runs is checked
// like any other, on any tmux server.
func TestCopyPipePayloadChecked(t *testing.T) {
	for _, cmd := range []string{
		`tmux -L work send-keys -t w -X copy-pipe 'ssh stor1 reboot'`,
		`tmux -L work send-keys -t w -X copy-pipe-and-cancel 'ssh gpu1 reboot' prefix`,
	} {
		d := Check(cmd, r2Hosts(), false, config.Guard{})
		if d.Action != ActionAsk || d.Pattern != "reboot" {
			t.Errorf("%q: %s %q", cmd, d.Action, d.Pattern)
		}
	}
}

// TestWindowIPMIHost: ipmitool's -H names the BMC the command acts on,
// spaced or joined; one on a critical host is never covered.
func TestWindowIPMIHost(t *testing.T) {
	o := CheckOptions{Cwd: t.TempDir()}
	for _, cmd := range []string{
		`ssh gpu1 'ipmitool -I lanplus -H10.1.0.5 power off'`,
		`ssh gpu1 'ipmitool -I lanplus -H 10.1.0.5 power off'`,
		`ssh gpu1 'ipmitool -I lanplus -H"$B" power off'`,
	} {
		if ok, _, d := windowCovers(t, cmd, o, true); ok {
			t.Errorf("%q: covered (refs %+v)", cmd, d.Refs)
		}
	}
	for _, cmd := range []string{`ipmitool -H10.1.0.5 power off`, `ipmitool -I lanplus -H10.1.0.5 chassis power off`} {
		if d := CheckWith(cmd, r2Hosts(), o); d.Action != ActionAsk {
			t.Errorf("%q: %s, want ask", cmd, d.Action)
		}
	}
}
