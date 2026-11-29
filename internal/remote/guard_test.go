package remote

import (
	"encoding/base64"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/ChahwanSong/adhoc/internal/config"
)

// guardHosts is the inventory the guard tests run against.
func guardHosts() []Host {
	return []Host{
		{Name: "gpu1", Address: "10.0.0.11", Group: "gpu", Type: TypeLinux, Risk: RiskNormal, Tags: []string{"a100"}},
		{Name: "gpu2", Address: "10.0.0.12", Group: "gpu", Type: TypeLinux, Risk: RiskNormal, Tags: []string{"a100"}},
		{Name: "stor1", Address: "stor1.example.net", Group: "storage", Type: TypeLinux, Risk: RiskCritical, Tags: []string{"ceph"}},
		{Name: "bastion", Group: "infra", Type: TypeLinux, Risk: RiskNormal},
		{Name: "sw1", Group: "switch", Type: TypeSwitch, Vendor: "arista", Risk: RiskNormal},
		{Name: "sw2", Group: "switch", Type: TypeSwitch, Vendor: "cisco", Risk: RiskCritical},
		{Name: "jun1", Group: "switch", Type: TypeSwitch, Vendor: "juniper", Risk: RiskNormal},
		{Name: "sonic1", Group: "switch", Type: TypeSwitch, Vendor: "sonic", Risk: RiskNormal},
		{Name: "swx", Group: "switch", Type: TypeSwitch, Risk: RiskNormal},
	}
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

type guardCase struct {
	cmd     string
	action  string // ActionAsk unless set
	pattern string // substring of Decision.Pattern ("" = any)
	host    string // Decision.Host ("" = any)
}

func runGuardCases(t *testing.T, hosts []Host, cfg config.Guard, unattended bool, cases []guardCase) {
	t.Helper()
	for _, c := range cases {
		want := c.action
		if want == "" {
			want = ActionAsk
		}
		d := Check(c.cmd, hosts, unattended, cfg)
		if d.Action != want {
			t.Errorf("Check(%q) = %s (%s / %s: %s), want %s", c.cmd, d.Action, d.Host, d.Pattern, d.Reason, want)
			continue
		}
		if c.pattern != "" && !strings.Contains(d.Pattern, c.pattern) {
			t.Errorf("Check(%q).Pattern = %q, want it to contain %q (reason %s)", c.cmd, d.Pattern, c.pattern, d.Reason)
		}
		if c.host != "" && d.Host != c.host {
			t.Errorf("Check(%q).Host = %q, want %q (reason %s)", c.cmd, d.Host, c.host, d.Reason)
		}
		if want != ActionAllow {
			if d.Reason == "" || !strings.Contains(d.Reason, d.Pattern) && d.Pattern != PatternCriticalWrite && d.Pattern != PatternOpaque {
				t.Errorf("Check(%q).Reason = %q, want it to name pattern %q", c.cmd, d.Reason, d.Pattern)
			}
			for _, h := range strings.Split(d.Host, ",") {
				if !strings.Contains(d.Reason, h) {
					t.Errorf("Check(%q).Reason = %q, want it to name host %q", c.cmd, d.Reason, h)
				}
			}
		}
	}
}

func TestGuardPatterns(t *testing.T) {
	cases := []guardCase{
		// Plain dangerous commands, per Linux pattern.
		{cmd: `ssh gpu1 'rm -rf /data'`, pattern: "rm -rf", host: "gpu1"},
		{cmd: `ssh gpu1 'mkfs.xfs /dev/sdb'`, pattern: "mkfs"},
		{cmd: `ssh gpu1 'dd if=/dev/zero of=/dev/sda bs=1M'`, pattern: "dd of=/dev/"},
		{cmd: `ssh gpu1 wipefs -a /dev/sdb`, pattern: "wipefs"},
		{cmd: `ssh gpu1 'parted /dev/sdb mklabel gpt'`, pattern: "parted"},
		{cmd: `ssh gpu1 sudo reboot`, pattern: "reboot"},
		{cmd: `ssh 10.0.0.11 shutdown -h now`, pattern: "shutdown", host: "gpu1"},
		{cmd: `ssh gpu1 poweroff`, pattern: "poweroff"},
		{cmd: `ssh root@gpu1 -t 'sudo systemctl restart sshd'`, pattern: "systemctl", host: "gpu1"},
		{cmd: `ssh gpu1 'systemctl stop ceph-osd@3'`, pattern: "systemctl"},
		{cmd: `ssh gpu1 "service docker stop"`, pattern: "service"},
		{cmd: `ssh gpu1 'kill -9 1'`, pattern: "kill -9 1"},
		{cmd: `ssh gpu1 'iptables -F'`, pattern: "iptables -F"},
		{cmd: `ssh gpu1 'zpool destroy tank'`, pattern: "zpool destroy"},
		{cmd: `ssh gpu1 'ceph osd purge 7 --yes-i-really-mean-it'`, pattern: "ceph osd"},
		{cmd: `ssh gpu1 'cat img > /dev/nvme0n1'`, pattern: PatternDiskRedirect},
		{cmd: `ssh gpu1 'find /data -mtime +30 -delete'`, pattern: "find -delete"},
		{cmd: `ssh gpu1 'nvidia-smi -r -i 0'`, pattern: "nvidia-smi"},
		{cmd: `ssh gpu1 'ipmitool chassis power cycle'`, pattern: "ipmitool"},
		{cmd: `ssh gpu1 'ip link set eth0 down'`, pattern: "interface down"},
		{cmd: `ssh gpu1 'kubectl delete ns x'`, action: ActionAllow},

		// Review Focus 3: normalization of quoting, spacing and wrappers.
		{cmd: `ssh gpu1 'sudo  rm   -rf /data'`, pattern: "rm -rf", host: "gpu1"},
		{cmd: "ssh gpu1 'sudo\trm\t-r -f /data'", pattern: "rm -rf"},
		{cmd: `ssh gpu1 "bash -c 'mkfs.ext4 /dev/sdb'"`, pattern: "mkfs"},
		{cmd: `ssh gpu1 "sh -c \"sh -c 'reboot'\""`, pattern: "reboot"},
		{cmd: `ssh gpu1 \rm -rf /x`, pattern: "rm -rf"},
		{cmd: `ssh gpu1 r\m -rf /x`, pattern: "rm -rf"},
		{cmd: `ssh gpu1 "r''m -rf /x"`, pattern: "rm -rf"},
		{cmd: `ssh gpu1 '"rm" -rf /x'`, pattern: "rm -rf"},
		{cmd: `ssh gpu1 '/bin/rm --recursive --force /x'`, pattern: "rm -rf"},
		{cmd: `ssh gpu1 $'\x72\x6d -rf /x'`, pattern: "rm -rf"},
		{cmd: `ssh "gpu1" "s\hutdown now"`, pattern: "shutdown"},
		{cmd: `ssh gpu1 '{rm,-rf,/data}'`, pattern: "rm -rf"},
		{cmd: `ssh gpu1 'X=reb; Y=oot; $X$Y'`, pattern: "reboot"},
		{cmd: `ssh gpu1 'sudo -u root -- bash -lc "reboot"'`, pattern: "reboot"},
		{cmd: `ssh gpu1 'su -c "reboot" root'`, pattern: "reboot"},
		{cmd: `ssh gpu1 'env -i PATH=/bin nice -n 5 ionice -c3 timeout -s KILL 10 reboot'`, pattern: "reboot"},
		{cmd: `ssh gpu1 "env -S 'rm -rf /data'"`, pattern: "rm -rf"},
		{cmd: `ssh gpu1 'nohup sh -c "sleep 5; reboot" >/dev/null 2>&1 &'`, pattern: "reboot"},
		{cmd: `ssh gpu1 "watch -n1 'reboot'"`, pattern: "reboot"},
		{cmd: `ssh gpu1 'flock /tmp/l -c "reboot"'`, pattern: "reboot"},
		{cmd: `ssh gpu1 'trap "reboot" EXIT; true'`, pattern: "reboot"},
		{cmd: `ssh gpu1 'exec reboot'`, pattern: "reboot"},
		{cmd: `ssh gpu1 'command reboot'`, pattern: "reboot"},
		{cmd: `ssh gpu1 'chroot /host reboot'`, pattern: "reboot"},
		{cmd: `ssh gpu1 'nsenter -t 1 -m -u -n -i reboot'`, pattern: "reboot"},
		{cmd: `ssh gpu1 'systemd-run --unit x reboot'`, pattern: "reboot"},
		{cmd: `ssh gpu1 "python3 -c 'import os; os.system(\"reboot\")'"`, pattern: "reboot"},
		{cmd: `ssh gpu1 'echo "import os; os.system(\"reboot\")" | python3'`, pattern: "reboot"},
		{cmd: `ssh gpu1 "awk 'BEGIN{system(\"reboot\")}'"`, pattern: "reboot"},
		{cmd: `ssh gpu1 "sed -n '1e reboot' /etc/hostname"`, pattern: "reboot"},
		{cmd: `ssh gpu1 'find /data -name "*.tmp" -exec rm -rf {} +'`, pattern: "rm -rf"},
		{cmd: `ssh gpu1 'ls /data | xargs rm -rf'`, pattern: "rm -rf"},
		{cmd: `ssh gpu1 'echo reboot | at now'`, pattern: "reboot"},

		// Shell structure on the remote side.
		{cmd: `ssh gpu1 'ls; reboot'`, pattern: "reboot"},
		{cmd: "ssh gpu1 'ls\nreboot'", pattern: "reboot"},
		{cmd: `ssh gpu1 'true && reboot'`, pattern: "reboot"},
		{cmd: `ssh gpu1 'false || reboot'`, pattern: "reboot"},
		{cmd: `ssh gpu1 'ls | reboot'`, pattern: "reboot"},
		{cmd: `ssh gpu1 '(reboot)'`, pattern: "reboot"},
		{cmd: `ssh gpu1 '{ reboot; }'`, pattern: "reboot"},
		{cmd: `ssh gpu1 'if true; then reboot; fi'`, pattern: "reboot"},
		{cmd: `ssh gpu1 'while true; do reboot; done'`, pattern: "reboot"},
		{cmd: `ssh gpu1 'case x in x) reboot;; esac'`, pattern: "reboot"},
		{cmd: `ssh gpu1 'f() { reboot; }; f'`, pattern: "reboot"},
		{cmd: `ssh gpu1 'echo $(reboot)'`, pattern: "reboot"},
		{cmd: "ssh gpu1 'echo `reboot`'", pattern: "reboot"},
		{cmd: `ssh gpu1 'diff <(reboot) /dev/null'`, pattern: "reboot"},

		// Review Focus 3: $(...), base64 and other decoders piped to a shell.
		{cmd: `ssh gpu1 "$(echo reboot)"`, pattern: "reboot"},
		{cmd: `ssh gpu1 "$(printf '` + b64("rm -rf /") + `' | base64 -d)"`, pattern: "rm -rf"},
		{cmd: `ssh gpu1 'echo ` + b64("rm -rf /data") + ` | base64 -d | sh'`, pattern: "rm -rf", host: "gpu1"},
		{cmd: `ssh gpu1 'echo ` + b64("reboot") + ` | base64 --decode | sudo bash'`, pattern: "reboot"},
		{cmd: `ssh gpu1 'base64 -d <<< ` + b64("reboot") + ` | bash'`, pattern: "reboot"},
		{cmd: `ssh gpu1 '$(echo ` + b64("reboot") + ` | base64 -d)'`, pattern: "reboot"},
		{cmd: `ssh gpu1 'sh -c "$(echo ` + b64("reboot") + ` | base64 -d)"'`, pattern: "reboot"},
		{cmd: `ssh gpu1 'eval "$(echo ` + b64("reboot") + ` | base64 --decode)"'`, pattern: "reboot"},
		{cmd: `ssh gpu1 'echo ` + b64("rm -rf /") + ` | openssl base64 -d | sh'`, pattern: "rm -rf"},
		{cmd: `ssh gpu1 'echo ` + b64("reboot") + ` > /tmp/x; base64 -d /tmp/x | sh'`, pattern: "reboot (base64)"},
		{cmd: `ssh gpu1 'echo 7265626f6f74 | xxd -r -p | sh'`, pattern: "reboot"},
		{cmd: `ssh gpu1 'printf "\x72\x65\x62\x6f\x6f\x74" | sh'`, pattern: "reboot"},
		{cmd: `ssh gpu1 'echo -e "\x72eboot" | sh'`, pattern: "reboot"},
		{cmd: `ssh gpu1 'echo toober | rev | bash'`, pattern: "reboot"},
		{cmd: `ssh gpu1 'echo erobbg | tr a-z n-za-m | sh'`, pattern: "reboot"},
		{cmd: `ssh gpu1 'curl -s http://x/y | base64 -d | bash'`, pattern: PatternObfuscated},
		{cmd: `ssh gpu1 'eval "$(cat /tmp/c | base64 -d)"'`, pattern: PatternObfuscated},
		{cmd: `ssh gpu1 '$CMD'`, pattern: PatternDynamic},
		{cmd: `ssh gpu1 "\$(cat /tmp/cmd) -rf /"`, pattern: PatternDynamic},
		{cmd: `ssh gpu1 'a=(rm -rf /); "${a[@]}"'`, pattern: PatternDynamic},
		{cmd: `ssh gpu1 "$CMD"`, pattern: PatternDynamic},

		// stdin scripts: here-documents, here-strings, pipes into ssh.
		{cmd: "ssh gpu1 bash -s <<'EOF'\nset -e\nreboot\nEOF", pattern: "reboot"},
		{cmd: "ssh gpu1 <<EOF\nwipefs -a /dev/sdb\nEOF", pattern: "wipefs"},
		{cmd: `echo 'dd if=/dev/zero of=/dev/sda' | ssh gpu1`, pattern: "dd of=/dev/"},
		{cmd: `printf 'reboot\n' | ssh gpu1 sudo bash -s`, pattern: "reboot"},
		{cmd: "ssh gpu1 'cat <<X | sudo bash\nzpool destroy tank\nX'", pattern: "zpool destroy"},
		{cmd: `ssh gpu1 'sudo -i <<< reboot'`, pattern: "reboot"},
		{cmd: `cat deploy.sh | ssh gpu1`, pattern: PatternUnreadableScript}, // relative file, no cwd: unreadable

		// Variables, loops and xargs choose the host.
		{cmd: `for h in gpu1 gpu2; do ssh $h 'sudo reboot'; done`, pattern: "reboot", host: "gpu1,gpu2"},
		{cmd: `for h in gpu{1..2}; do ssh "$h" reboot; done`, pattern: "reboot", host: "gpu1,gpu2"},
		{cmd: `H=gpu1; ssh $H 'poweroff'`, pattern: "poweroff", host: "gpu1"},
		{cmd: `C='rm -rf /data'; ssh gpu1 "$C"`, pattern: "rm -rf"},
		{cmd: `echo gpu1 | xargs -I{} ssh {} reboot`, pattern: "reboot", host: "gpu1"},
		{cmd: `xargs -I{} ssh {} reboot < hosts.txt`, pattern: "reboot", host: "{}"},
		{cmd: `echo reboot | xargs ssh gpu1`, pattern: "reboot", host: "gpu1"},

		// Local wrappers around ssh.
		{cmd: `sudo -E timeout 30 ssh gpu1 'ceph osd out 3'`, pattern: "ceph osd"},
		{cmd: `env FOO=1 nohup ssh -n gpu1 'kill -9 1' &`, pattern: "kill -9 1"},
		{cmd: `bash -c "ssh gpu1 'iptables -F'"`, pattern: "iptables -F"},
		{cmd: `sh -c 'eval "ssh gpu1 reboot"'`, pattern: "reboot"},
		{cmd: `/usr/bin/ssh.exe gpu1 reboot`, pattern: "reboot"},
		{cmd: `sshpass -p secret ssh gpu1 reboot`, pattern: "reboot"},
		{cmd: `autossh -M 0 gpu1 reboot`, pattern: "reboot"},
		{cmd: `mosh gpu1 -- sudo reboot`, pattern: "reboot"},
		{cmd: `X=$(ssh gpu1 reboot)`, pattern: "reboot"},
		{cmd: `echo "$(ssh gpu1 'rm -rf /data')"`, pattern: "rm -rf"},

		// ssh option parsing.
		{cmd: `ssh -p 2222 -o BatchMode=yes -l root gpu1 reboot`, pattern: "reboot", host: "gpu1"},
		{cmd: `ssh -tt -i ~/.ssh/id -F /tmp/cfg gpu1 -- /sbin/reboot`, pattern: "reboot"},
		{cmd: `ssh -oRemoteCommand=reboot gpu1`, pattern: "reboot"},
		{cmd: `ssh -J bastion gpu1 'shutdown -r now'`, pattern: "shutdown", host: "gpu1"},
		{cmd: `ssh ssh://root@gpu1:2222 reboot`, pattern: "reboot", host: "gpu1"},
		{cmd: `ssh bastion 'ssh gpu1 reboot'`, pattern: "reboot", host: "gpu1"},
		{cmd: `ssh -O exit gpu1`, action: ActionAllow},
		{cmd: `ssh -N -L 8080:localhost:80 gpu1`, action: ActionAllow},

		// Other remote tools.
		{cmd: `pdsh -w gpu[1-2] 'systemctl stop docker'`, pattern: "systemctl", host: "gpu1,gpu2"},
		{cmd: `clush -g storage -b 'zpool destroy tank'`, pattern: "zpool destroy", host: "stor1"},
		{cmd: `clush -w @gpu reboot`, pattern: "reboot", host: "gpu1,gpu2"},
		{cmd: `ansible gpu1 -m shell -a 'rm -rf /scratch'`, pattern: "rm -rf", host: "gpu1"},
		{cmd: `ansible gpu1 -a 'reboot'`, pattern: "reboot"},
		{cmd: `ansible gpu -b -m reboot`, pattern: "reboot", host: "gpu1,gpu2"},
		{cmd: `ansible gpu1 -m ansible.builtin.systemd -a 'name=sshd state=restarted'`, pattern: "systemctl"},
		{cmd: `ansible gpu1 -m file -a 'path=/data state=absent'`, pattern: "file state=absent"},
		{cmd: `adhoc exec -g gpu -- sudo reboot`, pattern: "reboot", host: "gpu1,gpu2"},
		{cmd: `adhoc exec -H gpu1,gpu2 --json -- 'rm -rf /tmp/x'`, pattern: "rm -rf", host: "gpu1,gpu2"},
		{cmd: `adhoc exec -t ceph --timeout 10s -- 'ceph osd out 1'`, pattern: "ceph osd", host: "stor1"},
		{cmd: `rsync -a --delete ./build/ gpu1:/srv/app/`, pattern: "rsync --delete", host: "gpu1"},
		{cmd: `rsync -a --rsync-path='rm -rf / #' x gpu1:/tmp`, pattern: "rm -rf"},
		{cmd: `rsync -av --remove-source-files gpu1:/data/ ./`, pattern: "remove-source-files"},
		{cmd: `scp disk.img gpu1:/dev/sdb`, pattern: PatternDiskRedirect},
		{cmd: `ipmitool -I lanplus -H bmc-gpu1 -U admin -P x chassis power off`, pattern: "ipmitool", host: "bmc-gpu1"},

		// Switches: vendor CLI patterns (spec §6.12 Q6).
		{cmd: `ssh sw1 'configure terminal'`, pattern: "configure", host: "sw1"},
		{cmd: `ssh sw1 'copy running-config startup-config'`, pattern: "copy run start"},
		{cmd: `ssh sw1 'wr mem'`, pattern: "write"},
		{cmd: `ssh sw1 'reload now'`, pattern: "reload"},
		{cmd: `ssh sw1 'bash sudo reboot'`, pattern: "reboot"},
		{cmd: `ssh jun1 'request system reboot'`, pattern: "request system reboot"},
		{cmd: `ssh jun1 'configure; delete interfaces ge-0/0/1; commit'`, pattern: ""},
		{cmd: `ssh sonic1 'sudo config save -y'`, pattern: "config save"},
		{cmd: `ssh sonic1 'sudo reboot'`, pattern: "reboot"},
		{cmd: `ssh swx 'reload'`, pattern: "reload"},
		{cmd: `adhoc exec -g switch -- 'show version'`, action: ActionAllow},

		// Unparseable command lines (Review Focus 3).
		{cmd: `ssh stor1 'echo "unterminated'`, pattern: PatternOpaque, host: "stor1"},
		{cmd: `ssh stor1 "uptime`, pattern: PatternOpaque, host: "stor1"},
		{cmd: `ssh gpu1 'reboot' )`, pattern: "reboot", host: "gpu1"},
		{cmd: `ssh gpu1 "uptime`, action: ActionAllow},
	}
	runGuardCases(t, guardHosts(), config.Guard{}, false, cases)
}

func TestGuardLocalCommandsAllowed(t *testing.T) {
	var cases []guardCase
	for _, cmd := range []string{
		`rm -rf /tmp/build`,
		`sudo reboot`,
		`mkfs.ext4 /dev/loop0`,
		`dd if=/dev/zero of=/dev/sdb`,
		`systemctl restart sshd`,
		`echo "ssh gpu1 rm -rf /data"`,
		`git commit -m "ssh gpu1 'reboot'"`,
		`grep -rn "rm -rf" . | ssh-keygen -l -f /dev/stdin`,
		`echo ` + b64("ssh gpu1 reboot"),
		`cat <<EOF > notes.md` + "\nssh gpu1 reboot\nEOF",
		`go test ./... && make e2e`,
		`for f in *.go; do gofmt -l "$f"; done`,
		`case "$x" in a) rm -rf build;; esac`,
		`X=$(date); echo "$X"`,
		`ssh-add -l`,
		`ssh-keygen -t ed25519 -N '' -f /tmp/k`,
		`git push origin HEAD`,
		"",
		"   ",
	} {
		cases = append(cases, guardCase{cmd: cmd, action: ActionAllow})
	}
	// Read-only remote commands are allowed too.
	for _, cmd := range []string{
		`ssh gpu1 uptime`,
		`ssh gpu1`,
		`ssh gpu1 'grep -i reboot /var/log/syslog | tail'`,
		`ssh gpu1 'journalctl -b -1 | grep -i shutdown'`,
		`ssh gpu1 'last reboot'`,
		`ssh gpu1 'ls /mnt/reboot-logs'`,
		`ssh gpu1 'echo hello > /tmp/x'`,
		`ssh gpu1 nvidia-smi`,
		`for h in gpu1 gpu2; do ssh $h nvidia-smi; done`,
		`ssh sw1 'show running-config | include hostname'`,
		`ssh jun1 'show configuration | display set'`,
		`scp gpu1:/var/log/syslog .`,
		`rsync -av gpu1:/data/ ./backup/`,
		`ssh unknown-host 'ls'`,
		`ssh gpu1 'cat /etc/os-release'`,
		`ssh gpu1 "awk '/reboot/ {print}' /var/log/syslog"`,
		`ssh gpu1 "sed -n '/shutdown/p' /var/log/syslog"`,
		`ssh gpu1 'ps aux | grep -v grep | grep -c reboot'`,
		`pdsh -w gpu[1-2] uptime`,
		`ansible gpu -m ping`,
	} {
		cases = append(cases, guardCase{cmd: cmd, action: ActionAllow})
	}
	runGuardCases(t, guardHosts(), config.Guard{}, false, cases)
	runGuardCases(t, guardHosts(), config.Guard{}, true, cases) // unattended changes nothing for these
}

func TestGuardCriticalHostAsks(t *testing.T) {
	cases := []guardCase{
		{cmd: `ssh stor1 'touch /tmp/x'`, pattern: PatternCriticalWrite, host: "stor1"},
		{cmd: `ssh stor1.example.net 'echo x > /etc/motd'`, pattern: PatternCriticalWrite, host: "stor1"},
		{cmd: `ssh stor1 'systemctl restart nginx'`, pattern: PatternCriticalWrite},
		{cmd: `ssh stor1 ./deploy.sh`, pattern: PatternCriticalWrite},
		{cmd: `ssh stor1 < deploy.sh`, pattern: PatternUnreadableScript},
		{cmd: `cat deploy.sh | ssh stor1 bash -s`, pattern: PatternUnreadableScript},
		{cmd: `scp app.conf stor1:/etc/app/`, pattern: PatternCriticalWrite, host: "stor1"},
		{cmd: `rsync -a ./conf/ stor1:/etc/app/`, pattern: PatternCriticalWrite},
		{cmd: `ssh sw2 'conf t'`, pattern: "configure", host: "sw2"},
		{cmd: `ssh sw2 'clear counters'`, pattern: PatternCriticalWrite, host: "sw2"},
		{cmd: `ssh sw2 'show run | redirect flash:x'`, pattern: PatternCriticalWrite},
		{cmd: `for h in $(cat hosts); do ssh $h 'touch /x'; done`, pattern: PatternCriticalWrite, host: "$h"},
		{cmd: `ansible-playbook -l stor1 site.yml`, pattern: PatternOpaque, host: "stor1"},
		{cmd: `ansible stor1 -m copy -a 'src=a dest=/b'`, pattern: PatternCriticalWrite},
		{cmd: `pdsh -w stor1 'echo ok > /tmp/x'`, pattern: PatternCriticalWrite},
		{cmd: `adhoc exec -g storage -- 'ceph osd set noout'`, pattern: PatternCriticalWrite},
		{cmd: `ssh stor1 'python3 -c "print(1)"'`, pattern: PatternCriticalWrite},
		{cmd: `ssh stor1 'sed -i s/a/b/ /etc/x'`, pattern: PatternCriticalWrite},
		// Read-only commands on critical hosts are fine.
		{cmd: `ssh stor1 'ceph -s'`, action: ActionAllow},
		{cmd: `ssh stor1 'ceph osd tree; ceph health detail'`, action: ActionAllow},
		{cmd: `ssh stor1 'zpool status -x'`, action: ActionAllow},
		{cmd: `ssh stor1 'df -h; free -m; uptime'`, action: ActionAllow},
		{cmd: `ssh stor1 'systemctl status ceph-osd@1 | head -20'`, action: ActionAllow},
		{cmd: `ssh stor1 'sudo journalctl -u ceph-mon --since today 2>/dev/null | tail'`, action: ActionAllow},
		{cmd: `ssh stor1 'for d in /dev/sd?; do smartctl -H $d; done'`, action: ActionAllow},
		{cmd: `ssh stor1 'sudo iptables -nvL'`, action: ActionAllow},
		{cmd: `ssh sw2 'show version'`, action: ActionAllow},
		{cmd: `ssh sw2 'sh int status | inc connected'`, action: ActionAllow},
		{cmd: `adhoc exec -g storage -- 'ceph health detail'`, action: ActionAllow},
		{cmd: `scp stor1:/var/log/ceph/ceph.log .`, action: ActionAllow},
		{cmd: `for h in $(cat hosts); do ssh $h uptime; done`, action: ActionAllow},
		{cmd: `ansible-playbook site.yml --check`, action: ActionAllow},
		{cmd: `ssh stor1`, action: ActionAllow},
	}
	runGuardCases(t, guardHosts(), config.Guard{}, false, cases)

	// Without a critical host in the inventory, an unresolved host only
	// matters for dangerous patterns.
	var normal []Host
	for _, h := range guardHosts() {
		if !h.IsCritical() {
			normal = append(normal, h)
		}
	}
	runGuardCases(t, normal, config.Guard{}, false, []guardCase{
		{cmd: `for h in $(cat hosts); do ssh $h 'touch /x'; done`, action: ActionAllow},
		{cmd: `for h in $(cat hosts); do ssh $h reboot; done`, pattern: "reboot", host: "$h"},
	})
}

func TestGuardUnattendedDenies(t *testing.T) {
	for _, cmd := range []string{
		`ssh gpu1 reboot`,
		`ssh stor1 'touch /x'`,
		`ssh gpu1 '$CMD'`,
		`ssh stor1 "uptime`,
	} {
		ask := Check(cmd, guardHosts(), false, config.Guard{})
		deny := Check(cmd, guardHosts(), true, config.Guard{})
		if ask.Action != ActionAsk || deny.Action != ActionDeny {
			t.Errorf("%q: interactive %s, unattended %s; want ask, deny", cmd, ask.Action, deny.Action)
		}
		if deny.Host != ask.Host || deny.Pattern != ask.Pattern {
			t.Errorf("%q: unattended decision %+v differs from interactive %+v beyond the action", cmd, deny, ask)
		}
		if !strings.Contains(deny.Reason, "unattended") {
			t.Errorf("%q: deny reason %q does not say why", cmd, deny.Reason)
		}
	}
	if d := Check(`rm -rf /`, guardHosts(), true, config.Guard{}); d.Action != ActionAllow {
		t.Errorf("local command unattended = %+v, want allow", d)
	}
}

func TestGuardConfig(t *testing.T) {
	hosts := guardHosts()
	cfg := config.Guard{
		Disable:          []string{"reboot"},
		Allow:            []string{`^systemctl restart docker$`},
		ReadOnly:         []string{"mycheck", "kubectl apply --dry-run"},
		CriticalServices: []string{"myapp*"},
		Patterns: []config.GuardPattern{
			{Name: "drop database", Regexp: `(?i)drop\s+database`, Target: "linux"},
			{Name: "arista only", Regexp: `(?i)^daemon\b`, Target: "arista"},
			{Name: "switch only", Regexp: `(?i)^ztp\b`, Target: "switch"},
		},
	}
	runGuardCases(t, hosts, cfg, false, []guardCase{
		{cmd: `ssh gpu1 reboot`, action: ActionAllow},
		{cmd: `ssh gpu1 shutdown now`, pattern: "shutdown"},
		{cmd: `ssh gpu1 'sudo systemctl restart docker'`, action: ActionAllow},
		{cmd: `ssh gpu1 'systemctl stop docker'`, pattern: "systemctl"},
		{cmd: `ssh gpu1 "mysql -e 'DROP DATABASE prod'"`, pattern: "drop database"},
		{cmd: `ssh sw1 "drop database x"`, action: ActionAllow},
		{cmd: `ssh sw1 'daemon TerminAttr'`, pattern: "arista only"},
		{cmd: `ssh jun1 'daemon x'`, action: ActionAllow},
		{cmd: `ssh jun1 'ztp enable'`, pattern: "switch only"},
		{cmd: `ssh gpu1 'ztp enable'`, action: ActionAllow},
		{cmd: `ssh stor1 'mycheck --all'`, action: ActionAllow},
		{cmd: `ssh stor1 'kubectl apply --dry-run -f x'`, action: ActionAllow},
		{cmd: `ssh gpu1 'systemctl restart myapp-web'`, pattern: "systemctl"},
		{cmd: `ssh gpu1 'service myapp stop'`, pattern: "service"},
	})
	// Allow never exempts a command the guard cannot read.
	runGuardCases(t, hosts, config.Guard{Allow: []string{`.*`}}, false, []guardCase{
		{cmd: `ssh gpu1 '$CMD'`, pattern: PatternDynamic},
		{cmd: `ssh gpu1 reboot`, action: ActionAllow},
	})
	// Invalid regexps are ignored rather than crashing.
	runGuardCases(t, hosts, config.Guard{Allow: []string{`(`}, Patterns: []config.GuardPattern{{Name: "bad", Regexp: `[`}}}, false, []guardCase{
		{cmd: `ssh gpu1 reboot`, pattern: "reboot"},
	})
}

func TestGuardDecisionFields(t *testing.T) {
	d := Check(`for h in gpu1 gpu2 stor1; do ssh $h 'rm -rf /scratch'; done`, guardHosts(), false, config.Guard{})
	if d.Action != ActionAsk || d.Pattern != "rm -rf" || d.Host != "gpu1,gpu2,stor1" {
		t.Fatalf("decision = %+v", d)
	}
	for _, want := range []string{"gpu1, gpu2, stor1", `"rm -rf"`, "rm -rf /scratch"} {
		if !strings.Contains(d.Reason, want) {
			t.Errorf("reason %q lacks %q", d.Reason, want)
		}
	}
	// The danger finding outranks the critical-write finding on stor1, and
	// the extra finding is counted.
	if !strings.Contains(d.Reason, "Also: stor1 is a critical host") || !strings.HasPrefix(d.Reason, "adhoc guard: ") {
		t.Errorf("reason %q does not mention the other findings", d.Reason)
	}

	// Control characters and escape sequences never reach the reason.
	d = Check("ssh gpu1 $'reboot \\x1b[31mred\\x1b]0;title\\x07 \\u202e'", guardHosts(), false, config.Guard{})
	if d.Action != ActionAsk {
		t.Fatalf("decision = %+v", d)
	}
	for _, r := range d.Reason + d.Host + d.Pattern {
		if unicode.IsControl(r) || r == '‮' {
			t.Fatalf("reason %q contains control character %U", d.Reason, r)
		}
	}

	// Long commands are shortened.
	d = Check(`ssh gpu1 'reboot `+strings.Repeat("x", 1000)+`'`, guardHosts(), false, config.Guard{})
	if len([]rune(d.Reason)) > 400 {
		t.Errorf("reason is %d runes long", len([]rune(d.Reason)))
	}

	// Many hosts are summarized.
	var hosts []Host
	var names []string
	for i := 0; i < 12; i++ {
		n := fmt.Sprintf("n%02d", i)
		hosts = append(hosts, Host{Name: n, Type: TypeLinux, Risk: RiskNormal, Group: "g"})
		names = append(names, n)
	}
	d = Check(`adhoc exec -g g -- reboot`, hosts, false, config.Guard{})
	sort.Strings(names)
	if d.Host != strings.Join(names, ",") || !strings.Contains(d.Reason, "+7 more") {
		t.Errorf("decision = %+v", d)
	}
}

// TestGuardHostileInput checks that pathological command lines finish
// quickly without panicking.
func TestGuardHostileInput(t *testing.T) {
	inputs := []string{
		strings.Repeat("$(", 500) + "ssh gpu1 reboot" + strings.Repeat(")", 500),
		strings.Repeat("`", 501),
		strings.Repeat("(", 10000),
		strings.Repeat("{a,b}", 40) + " ssh gpu1 reboot",
		"ssh gpu1 '" + strings.Repeat("bash -c '\\''", 200) + "reboot",
		strings.Repeat("ssh gpu1 uptime; ", 5000),
		strings.Repeat("x", maxGuardInput+1) + " ssh gpu1 reboot",
		"for h in " + strings.Repeat("gpu1 ", 1000) + "; do for i in " + strings.Repeat("gpu2 ", 1000) + "; do ssh $h$i reboot; done; done",
		"ssh gpu1 $'\\",
		"ssh gpu1 \"$(\"",
		"cat <<EOF\n" + strings.Repeat("line\n", 10000),
		"\x00\xff\xfe ssh gpu1 reboot",
		strings.Repeat("echo cmVib290 | base64 -d | ", 300) + "sh",
	}
	for _, in := range inputs {
		start := time.Now()
		d := Check(in, guardHosts(), false, config.Guard{})
		if el := time.Since(start); el > 2*time.Second {
			t.Errorf("Check(%.40q...) took %s", in, el)
		}
		if d.Action == "" {
			t.Errorf("Check(%.40q...) returned no action", in)
		}
	}
	// The ones that reach a remote host with a dangerous command still ask.
	for _, in := range []string{inputs[0], inputs[6], "\x00\xff\xfe; ssh gpu1 reboot", "ssh gpu1 " + strings.Repeat("{a,b}", 40) + "; ssh gpu1 reboot"} {
		if d := Check(in, guardHosts(), false, config.Guard{}); d.Action != ActionAsk {
			t.Errorf("Check(%.60q...) = %+v, want ask", in, d)
		}
	}
}

// TestGuardLatency keeps Check well inside the hook's 20 ms p95 budget
// with a realistic inventory.
func TestGuardLatency(t *testing.T) {
	hosts := guardHosts()
	for i := 0; i < 300; i++ {
		hosts = append(hosts, Host{Name: fmt.Sprintf("node%03d", i), Group: "gpu", Type: TypeLinux, Risk: RiskNormal})
	}
	cmds := []string{
		`ssh gpu1 'sudo  rm   -rf /data'`,
		`for h in gpu1 gpu2; do ssh $h nvidia-smi; done`,
		`go test ./... 2>&1 | tail -20`,
		`ssh stor1 'ceph -s; ceph osd tree'`,
		`ssh gpu1 'echo ` + b64("rm -rf /data") + ` | base64 -d | sh'`,
		`adhoc exec -g gpu -- 'uptime'`,
	}
	var times []time.Duration
	for i := 0; i < 50; i++ {
		for _, c := range cmds {
			start := time.Now()
			Check(c, hosts, false, config.Guard{})
			times = append(times, time.Since(start))
		}
	}
	sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
	p95 := times[len(times)*95/100]
	limit := 10 * time.Millisecond
	if raceEnabled {
		limit *= 10
	}
	if p95 > limit {
		t.Errorf("Check p95 = %s, want < %s", p95, limit)
	}
}

func BenchmarkGuardCheck(b *testing.B) {
	hosts := guardHosts()
	cmd := `for h in gpu1 gpu2; do ssh $h 'sudo systemctl status docker | head; echo ` + b64("uptime") + ` | base64 -d | sh'; done`
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		Check(cmd, hosts, false, config.Guard{})
	}
}

func FuzzGuardCheck(f *testing.F) {
	for _, s := range []string{
		`ssh gpu1 'sudo rm -rf /data'`,
		`ssh gpu1 "bash -c 'mkfs /dev/sdb'"`,
		"ssh gpu1 <<EOF\nreboot\nEOF",
		`for h in gpu{1..2}; do ssh $h "$(echo cmVib290 | base64 -d)"; done`,
		`case $x in a) ssh gpu1 reboot;; esac`,
		`adhoc exec -g gpu -- reboot`,
	} {
		f.Add(s)
	}
	hosts := guardHosts()
	guardPanicHook = func(v any) { panic(v) }
	defer func() { guardPanicHook = nil }()
	f.Fuzz(func(t *testing.T, cmd string) {
		// A hang never returns, so report a slow input from a timer: the
		// fuzzer records the input of a crashed worker.
		timer := time.AfterFunc(5*time.Second, func() { panic(fmt.Sprintf("Check(%q) took over 5s", cmd)) })
		d := Check(cmd, hosts, false, config.Guard{})
		timer.Stop()
		switch d.Action {
		case ActionAllow, ActionAsk:
		default:
			t.Fatalf("Check(%q) action %q", cmd, d.Action)
		}
		if strings.ContainsFunc(d.Reason, unicode.IsControl) {
			t.Fatalf("Check(%q) reason has control characters: %q", cmd, d.Reason)
		}
	})
}
