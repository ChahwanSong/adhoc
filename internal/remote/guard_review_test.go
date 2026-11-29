package remote

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/config"
)

// Regression tests for the v0.7 review findings on the guard.

// A script on ssh's stdin reaches whatever reads stdin first on the
// remote side: sudo -i, su -, a shell with options, a shell after cd.
func TestGuardRemoteStdinShells(t *testing.T) {
	hosts := guardHosts()
	cases := []guardCase{
		{cmd: "ssh stor1 sudo -i <<'E'\nrm -rf /data\nE", pattern: "rm -rf", host: "stor1"},
		{cmd: "ssh stor1 'sudo -u root bash -s' <<'E'\nrm -rf /data\nE", pattern: "rm -rf"},
		{cmd: "ssh stor1 'cd /tmp && bash -s' <<'E'\ntouch /x\nE", pattern: PatternCriticalWrite},
		{cmd: "ssh stor1 'bash -ex' <<E\nrm -rf /data\nE", pattern: "rm -rf"},
		{cmd: `echo 'rm -rf /data' | ssh stor1 sudo -i`, pattern: "rm -rf"},
		{cmd: `cat script.sh | ssh stor1 sudo -i`, pattern: PatternUnreadableScript},
		{cmd: `ssh stor1 sudo -i < script.sh`, pattern: PatternUnreadableScript},
		{cmd: "ssh gpu1 'sudo su -' <<E\nrm -rf /data\nE", pattern: "rm -rf", host: "gpu1"},
		{cmd: "ssh gpu1 bash -s arg1 <<E\nreboot\nE", pattern: "reboot"},
		{cmd: "ssh gpu1 timeout 60 bash -s <<E\nreboot\nE", pattern: "reboot"},
		{cmd: "ssh gpu1 'su - root -c bash' <<E\nreboot\nE", pattern: "reboot"},
		{cmd: "ssh gpu1 bash /dev/stdin <<E\nreboot\nE", pattern: "reboot"},
		{cmd: "ssh gpu1 'source /dev/stdin' <<E\nreboot\nE", pattern: "reboot"},
		{cmd: "ssh gpu1 nice bash <<E\nreboot\nE", pattern: "reboot"},
		{cmd: "ssh gpu1 bash --norc <<E\nreboot\nE", pattern: "reboot"},
		{cmd: `ssh -t gpu1 sudo -s <<< reboot`, pattern: "reboot"},
		{cmd: "ssh gpu1 'ssh gpu2 bash' <<E\nreboot\nE", pattern: "reboot", host: "gpu2"},
		{cmd: "pdsh -w gpu1 sudo -i <<E\nreboot\nE", pattern: "reboot"},
		// Controls: harmless scripts stay allowed.
		{cmd: "ssh gpu1 bash -s <<E\nuptime\nE", action: ActionAllow},
		{cmd: "ssh stor1 sudo -i <<E\ndf -h\nE", action: ActionAllow},
		{cmd: `ssh gpu1 'cat > /tmp/notes' <<< hello`, action: ActionAllow},
	}
	runGuardCases(t, hosts, config.Guard{}, false, cases)
	if d := Check("ssh stor1 'sudo -u root bash -s' <<'E'\nrm -rf /data\nE", hosts, true, config.Guard{}); d.Action != ActionDeny {
		t.Errorf("unattended: %+v, want deny", d)
	}
}

// Critical hosts: a shell with nothing to read runs whatever is typed.
func TestGuardCriticalInteractiveShells(t *testing.T) {
	cases := []guardCase{
		{cmd: `ssh stor1 bash`, pattern: PatternOpaque},
		{cmd: `ssh stor1 sudo -s`, pattern: PatternOpaque},
		{cmd: `ssh stor1 sudo su -`, pattern: PatternOpaque},
		{cmd: `ssh -t stor1 sudo -i`, pattern: PatternOpaque},
		{cmd: `sftp stor1`, pattern: PatternOpaque},
		{cmd: `ssh stor1`, action: ActionAllow}, // the user's own login
		{cmd: `ssh gpu1 bash`, action: ActionAllow},
		{cmd: `sftp gpu1`, action: ActionAllow},
	}
	runGuardCases(t, guardHosts(), config.Guard{}, false, cases)
}

// Local script files fed to a remote shell are read (relative to the
// hook's cwd), including one the same command line writes.
func TestGuardLocalScriptFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "wipe.sh"), []byte("set -e\nrm -rf /data\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ok.sh"), []byte("uptime\ndf -h\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	big := strings.Repeat("# pad\n", maxLocalScript/6+10) + "reboot\n"
	if err := os.WriteFile(filepath.Join(dir, "big.sh"), []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}
	newFile := filepath.Join(dir, "new.sh") // does not exist
	cases := []struct {
		cmd, action, pattern string
	}{
		{`ssh gpu1 bash -s < wipe.sh`, ActionAsk, "rm -rf"},
		{`ssh gpu1 bash < ` + filepath.Join(dir, "wipe.sh"), ActionAsk, "rm -rf"},
		{`cat wipe.sh | ssh gpu1 bash`, ActionAsk, "rm -rf"},
		{`ssh gpu1 < wipe.sh`, ActionAsk, "rm -rf"},
		{`ssh gpu1 bash -s < ok.sh`, ActionAllow, ""},
		{`cat ok.sh | ssh gpu1 sudo -i`, ActionAllow, ""},
		{`ssh gpu1 bash -s < big.sh`, ActionAsk, PatternUnreadableScript},
		{`ssh gpu1 bash -s < missing.sh`, ActionAsk, PatternUnreadableScript},
		{"cat > " + newFile + " <<'EOF'\nrm -rf /data\nEOF\nssh gpu1 bash < " + newFile, ActionAsk, "rm -rf"},
		{"cat > new.sh <<'EOF'\nuptime\nEOF\nssh gpu1 bash -s < new.sh", ActionAllow, ""},
		{"echo reboot | tee new.sh >/dev/null; ssh gpu1 bash < new.sh", ActionAsk, "reboot"},
		{"curl -o new.sh https://x; ssh gpu1 bash < new.sh", ActionAsk, PatternUnreadableScript},
		// The remote side's own redirections name remote files.
		{`ssh gpu1 'bash < wipe.sh'`, ActionAllow, ""},
	}
	for _, c := range cases {
		d := CheckWith(c.cmd, guardHosts(), CheckOptions{Cwd: dir})
		if d.Action != c.action || !strings.Contains(d.Pattern, c.pattern) {
			t.Errorf("CheckWith(%q) = %s %q (%s), want %s %q", c.cmd, d.Action, d.Pattern, d.Reason, c.action, c.pattern)
		}
	}
}

// adhoc exec flags parse like Go's flag package: -H=x, --host=x, -host x.
func TestGuardAdhocExecFlagForms(t *testing.T) {
	cases := []guardCase{
		{cmd: `adhoc exec -H=stor1 -- touch /x`, pattern: PatternCriticalWrite, host: "stor1"},
		{cmd: `adhoc exec --host=stor1 -- touch /x`, pattern: PatternCriticalWrite, host: "stor1"},
		{cmd: `adhoc exec -host=stor1 -- touch /x`, pattern: PatternCriticalWrite, host: "stor1"},
		{cmd: `adhoc exec -host stor1 -- touch /x`, pattern: PatternCriticalWrite, host: "stor1"},
		{cmd: `adhoc exec -g=storage -- touch /x`, pattern: PatternCriticalWrite, host: "stor1"},
		{cmd: `adhoc exec -t=ceph -- touch /x`, pattern: PatternCriticalWrite, host: "stor1"},
		{cmd: `adhoc exec --timeout=5s -H stor1 -- touch /x`, pattern: PatternCriticalWrite, host: "stor1"},
		{cmd: `adhoc exec -connect-timeout 5s -H stor1 -- touch /x`, pattern: PatternCriticalWrite, host: "stor1"},
		{cmd: `adhoc exec -H=gpu1 -- uptime`, action: ActionAllow},
		// Another inventory: names may mean other hosts.
		{cmd: `ADHOC_HOSTS=/tmp/x.toml adhoc exec -H gpu1 -- touch /x`, pattern: PatternCriticalWrite},
		{cmd: `env ADHOC_SSH_CONFIG=/tmp/c adhoc exec -H gpu1 -- touch /x`, pattern: PatternCriticalWrite},
		{cmd: `export ADHOC_HOME=/tmp/h; adhoc exec -H gpu1 -- touch /x`, pattern: PatternCriticalWrite},
	}
	runGuardCases(t, guardHosts(), config.Guard{}, false, cases)
}

// Every alias and the address of a critical host are critical too.
func TestGuardCriticalAliasesAndAddress(t *testing.T) {
	hosts := []Host{
		{Name: "s1", Address: "10.20.0.5", Group: GroupSSHConfig, Type: TypeLinux, Risk: RiskNormal},
		{Name: "stor1-mgmt", Address: "10.20.0.5", Group: GroupSSHConfig, Type: TypeLinux, Risk: RiskNormal},
		{Name: "viaName", Address: "stor1", Group: GroupSSHConfig, Type: TypeLinux, Risk: RiskNormal},
		{Name: "gpu1", Address: "10.0.0.11", Group: "gpu", Type: TypeLinux, Risk: RiskNormal},
		{Name: "stor1", Address: "10.20.0.5", Group: "storage", Type: TypeLinux, Risk: RiskCritical},
	}
	cases := []guardCase{
		{cmd: `ssh stor1 touch /x`, pattern: PatternCriticalWrite},
		{cmd: `ssh s1 touch /x`, pattern: PatternCriticalWrite, host: "s1"},
		{cmd: `ssh stor1-mgmt touch /x`, pattern: PatternCriticalWrite},
		{cmd: `ssh viaName touch /x`, pattern: PatternCriticalWrite},
		{cmd: `ssh 10.20.0.5 touch /x`, pattern: PatternCriticalWrite, host: "stor1"},
		{cmd: `ssh admin@10.20.0.5 touch /x`, pattern: PatternCriticalWrite, host: "stor1"},
		{cmd: `adhoc exec -H s1 -- touch /x`, pattern: PatternCriticalWrite},
		{cmd: `ssh gpu1 touch /x`, action: ActionAllow},
		{cmd: `ssh s1 df -h`, action: ActionAllow},
	}
	runGuardCases(t, hosts, config.Guard{}, false, cases)
	if hosts[0].Risk != RiskNormal {
		t.Error("Check modified the caller's hosts")
	}
}

// Local programs that may start ssh from text the guard does not parse.
func TestGuardLocalLaunchers(t *testing.T) {
	cases := []guardCase{
		{cmd: `python3 -c 'import os; os.system("ssh stor1 rm -rf /data")'`, pattern: "rm -rf"},
		{cmd: "python3 - <<'E'\nimport subprocess\nsubprocess.run(\"ssh stor1 'rm -rf /data'\", shell=True)\nE", pattern: "rm -rf"},
		{cmd: `perl -e 'system "ssh gpu1 reboot"'`, pattern: "reboot"},
		{cmd: `node -e 'require("child_process").execSync("ssh gpu1 reboot")'`, pattern: "reboot"},
		{cmd: `awk 'BEGIN{system("ssh gpu1 reboot")}'`, pattern: "reboot"},
		{cmd: `tmux new -d "ssh gpu1 rm -rf /data"`, pattern: "rm -rf"},
		{cmd: `screen -dm ssh gpu1 rm -rf /data`, pattern: "rm -rf"},
		{cmd: `script -qc "ssh stor1 touch /x" /dev/null`, pattern: PatternCriticalWrite},
		{cmd: `expect -c 'spawn ssh stor1 touch /x'`, pattern: PatternOpaque},
		{cmd: `pkexec ssh gpu1 reboot`, pattern: "reboot"},
		{cmd: `firejail --noprofile ssh gpu1 reboot`, pattern: "reboot"},
		{cmd: `x=$(command -v ssh); $x stor1 touch /x`, pattern: PatternOpaque},
		{cmd: `"$(command -v ssh)" stor1 touch /x`, pattern: PatternOpaque},
		{cmd: `git -c core.sshCommand='ssh gpu1 reboot' fetch`, pattern: "reboot"},
		{cmd: `GIT_SSH_COMMAND='ssh gpu1 reboot' git fetch`, pattern: "reboot"},
		{cmd: `RSYNC_RSH='ssh gpu1 reboot' rsync a gpu2:/tmp/`, pattern: "reboot"},
		// Controls.
		{cmd: `python3 -c 'print(1)'`, action: ActionAllow},
		{cmd: `tmux -L x ls`, action: ActionAllow},
		{cmd: `awk '{print $1}' f`, action: ActionAllow},
		{cmd: `git -c user.name=x commit -m ssh`, action: ActionAllow},
	}
	runGuardCases(t, guardHosts(), config.Guard{}, false, cases)
}

// ssh options that change the destination or run local commands.
func TestGuardSSHOptionValues(t *testing.T) {
	cases := []guardCase{
		{cmd: `ssh -oHostName=stor1.example.net x touch /x`, pattern: PatternCriticalWrite, host: "stor1"},
		{cmd: `ssh -o HostName=stor1.example.net gpu1 touch /x`, pattern: PatternCriticalWrite, host: "stor1"},
		{cmd: `ssh -F /tmp/evil stor1`, pattern: PatternOpaque},
		{cmd: `ssh -o "ProxyCommand=ssh gpu1 rm -rf /data" x`, pattern: "rm -rf", host: "gpu1"},
		{cmd: `ssh -o "ProxyCommand=ssh stor1 touch /x" x`, pattern: PatternCriticalWrite, host: "stor1"},
		{cmd: `ssh -o LocalCommand='ssh gpu1 rm -rf /data' -o PermitLocalCommand=yes bastion`, pattern: "rm -rf"},
		{cmd: `scp -o 'ProxyCommand=ssh gpu1 reboot' a gpu2:/tmp`, pattern: "reboot"},
		{cmd: `rsync -e 'ssh -o "ProxyCommand=ssh gpu1 reboot"' a gpu2:/tmp`, pattern: "reboot"},
		{cmd: `ssh -o SessionType=subsystem stor1 sftp`, pattern: PatternOpaque},
		{cmd: `scp -O stor1:'/tmp/x;touch /y' .`, pattern: PatternCriticalWrite},
		{cmd: `scp -O gpu1:'/tmp/x;reboot' .`, pattern: "reboot"},
		{cmd: `scp gpu1:'$(reboot)' .`, pattern: "reboot"},
		{cmd: `ssh -o ProxyCommand=none gpu1 uptime`, action: ActionAllow},
		{cmd: `ssh -F /tmp/cfg gpu1 uptime`, action: ActionAllow},
		{cmd: `scp gpu1:/tmp/x .`, action: ActionAllow},
	}
	runGuardCases(t, guardHosts(), config.Guard{}, false, cases)
}

// Dangerous commands equivalent to the spec patterns, and vendor gaps.
func TestGuardMorePatterns(t *testing.T) {
	cases := []guardCase{
		{cmd: `ssh jun1 'request system power-off'`, pattern: "request system reboot"},
		{cmd: `ssh jun1 'request system halt'`, pattern: "request system reboot"},
		{cmd: `ssh sonic1 'sudo fast-reboot'`, pattern: "fast-reboot"},
		{cmd: `ssh sonic1 warm-reboot`, pattern: "fast-reboot"},
		{cmd: `ssh gpu1 'echo b > /proc/sysrq-trigger'`, pattern: PatternSysrq},
		{cmd: `ssh gpu1 'printf b | sudo tee /proc/sysrq-trigger'`, pattern: "sysrq"},
		{cmd: `ssh gpu1 cp /dev/zero /dev/sda`, pattern: "/dev/<disk>"},
		{cmd: `ssh gpu1 'sudo tee /dev/sda < /dev/zero'`, pattern: "/dev/<disk>"},
		{cmd: `ssh gpu1 kill -s KILL 1`, pattern: "kill -9 1"},
		{cmd: `ssh gpu1 systemctl isolate rescue.target`, pattern: "systemctl isolate"},
		{cmd: `ssh gpu1 fdisk /dev/sdb`, pattern: "fdisk"},
		{cmd: `ssh gpu1 sfdisk --delete /dev/sdb`, pattern: "fdisk"},
		{cmd: `ssh jun1 'start shell command "rm -rf /var"'`, pattern: "rm -rf"},
		{cmd: `ssh jun1 'start shell user root command "reboot"'`, pattern: "reboot"},
		{cmd: `ssh sw1 'delete flash:startup-config'`, pattern: "delete"},
		{cmd: `ssh sw1 'boot system flash:x.swi'`, pattern: "boot system"},
		{cmd: `ssh sonic1 'vtysh -c "conf t" -c "no router bgp 1"'`, pattern: "vtysh"},
		// Controls.
		{cmd: `ssh gpu1 fdisk -l /dev/sda`, action: ActionAllow},
		{cmd: `ssh gpu1 sfdisk -d /dev/sda`, action: ActionAllow},
		{cmd: `ssh gpu1 cp /dev/sda.img /tmp/x`, action: ActionAllow},
		{cmd: `ssh gpu1 cat /proc/sysrq-trigger`, action: ActionAllow},
		{cmd: `ssh sonic1 'vtysh -c "show ip bgp"'`, action: ActionAllow},
		{cmd: `ssh gpu1 kill -s TERM 1234`, action: ActionAllow},
	}
	runGuardCases(t, guardHosts(), config.Guard{}, false, cases)
}

// [guard] allow entries match the whole command.
func TestGuardAllowIsAnchored(t *testing.T) {
	cfg := config.Guard{Allow: []string{`df`, `systemctl restart myapp`}}
	cases := []guardCase{
		{cmd: `ssh gpu1 'rm -rf /df'`, pattern: "rm -rf"},
		{cmd: `ssh stor1 df`, action: ActionAllow},
		{cmd: `ssh stor1 systemctl restart myapp`, action: ActionAllow},
		{cmd: `ssh stor1 'systemctl restart myapp; touch /x'`, pattern: PatternCriticalWrite},
	}
	runGuardCases(t, guardHosts(), cfg, false, cases)
}
