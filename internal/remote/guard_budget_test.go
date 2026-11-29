package remote

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/config"
)

// Regression tests for the second v0.7 review of the guard: bounded work,
// local file contents kept out of reasons, safe and fresh local reads,
// host normalization, more ways to hand git/rsync an ssh command.

// The check's work is bounded: distinct unparseable texts (each scanned
// by every rule) run out of budget and ask instead of keeping the
// synchronous hook past its timeout.
func TestGuardWorkBudget(t *testing.T) {
	var body strings.Builder
	for body.Len() < 30000 {
		body.WriteString("word foo bar 'x ")
	}
	var cmd strings.Builder
	cmd.WriteString("X=$(cat <<'EOF'\n" + body.String() + "\nEOF\n)\n")
	for i := 0; i < 100; i++ {
		// tr makes every text distinct, so the regexp memo never hits.
		fmt.Fprintf(&cmd, "echo \"$X\" | tr o %c | ssh gpu%d bash\n", 'a'+i%26, i)
	}
	start := time.Now()
	d := Check(cmd.String(), guardHosts(), false, config.Guard{})
	if el := time.Since(start); el > guardDeadline+time.Second {
		t.Errorf("check took %s", el)
	}
	if d.Action != ActionAsk {
		t.Errorf("Check = %+v, want ask", d)
	}

	// Many local script files: only the first is read from disk (the
	// ssh before the next may have changed files), so this stays fast.
	dir := t.TempDir()
	var files strings.Builder
	for i := 0; i < 160; i++ {
		var b strings.Builder
		for b.Len() < 60000 {
			fmt.Fprintf(&b, "word%d foo bar 'x ", i)
		}
		writeTestFile(t, dir, fmt.Sprintf("f%03d", i), b.String())
		fmt.Fprintf(&files, "ssh gpu1 bash < f%03d; ", i)
	}
	files.WriteString("ssh stor1 rm -rf /data")
	start = time.Now()
	d = CheckWith(files.String(), guardHosts(), CheckOptions{Cwd: dir})
	if el := time.Since(start); el > guardDeadline+time.Second {
		t.Errorf("files: check took %s", el)
	}
	if d.Action != ActionAsk {
		t.Errorf("files: %+v, want ask", d)
	}

	// spend: past the budget nothing more is scanned and the check asks.
	g := newGuardRun(guardHosts(), config.Guard{})
	g.scanBytes = maxScanBytes
	if g.spend(1) || !g.overBudget {
		t.Error("spend past the budget")
	}
	g.raw = "ssh gpu1 uptime"
	g.budgetFinding(g.raw)
	if d := g.decide(false); d.Action != ActionAsk || d.Pattern != PatternTooComplex {
		t.Errorf("over budget: %+v", d)
	}
	g = newGuardRun(guardHosts(), config.Guard{})
	g.deadline = time.Now().Add(-time.Second)
	if g.spend(1) {
		t.Error("spend after the deadline")
	}
}

// Text read from local files never appears in a reason (claude reads deny
// reasons; the hook runs before Claude Code's own Read rules).
func TestGuardLocalContentNotQuoted(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, dir, "secret.json", "{token: SECRETJSON-777, user: x}\n")
	writeTestFile(t, dir, "netrc", "machine api.example.com login bob password Hunter2Secret\n")
	writeTestFile(t, dir, "id_test", "-----BEGIN KEY-----\nABCDEFKEYMATERIAL\n-----END KEY-----\n")
	writeTestFile(t, dir, "hosts.sh", "ssh SECRETHOSTNAME uptime\nssh SECRETHOSTNAME reboot\n")
	cases := []struct{ cmd, secret string }{
		{`ssh stor1 bash < secret.json`, "SECRETJSON"},
		{`ssh stor1 bash < netrc`, "Hunter2"},
		{`cat id_test | tr '\n' ' ' | rev | ssh stor1 bash`, "LAIRETAM"},
		{`ssh "$H" bash < secret.json`, "SECRETJSON"},
		{`ssh gpu1 bash < hosts.sh`, "SECRETHOSTNAME"},
		{`cat secret.json > /tmp/adhoc-guard-x; ssh stor1 bash < /tmp/adhoc-guard-x`, "SECRETJSON"},
	}
	for _, c := range cases {
		d := CheckWith(c.cmd, guardHosts(), CheckOptions{Cwd: dir, Unattended: true})
		if d.Action != ActionDeny {
			t.Errorf("%q: %+v, want deny", c.cmd, d)
		}
		for _, s := range append([]string{d.Reason, d.Host}, d.Findings...) {
			if strings.Contains(s, c.secret) {
				t.Errorf("%q leaks %q: %s", c.cmd, c.secret, s)
			}
		}
	}
	// Without local files the excerpt is still shown.
	d := Check(`ssh stor1 'touch /etc/x'`, guardHosts(), false, config.Guard{})
	if !strings.Contains(d.Reason, "touch /etc/x") {
		t.Errorf("typed command not quoted: %s", d.Reason)
	}
}

// readLocal resolves symlinks before the /dev, /proc, /sys test and never
// opens anything but a regular file.
func TestGuardReadLocalSafety(t *testing.T) {
	dir := t.TempDir()
	for name, target := range map[string]string{
		"envlink": "/proc/self/environ", "procdir": "/proc", "zero": "/dev/zero", "tty": "/dev/tty",
	} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("ADHOC_GUARD_TEST_SECRET", "sk-LEAKME-0123456789 next")
	for _, cmd := range []string{
		`ssh stor1 bash < envlink`, `ssh stor1 bash < procdir/self/environ`, `ssh stor1 bash < procdir/self/cmdline`,
		`ssh gpu1 bash < zero`, `ssh gpu1 bash < tty`, `cat procdir/self/environ | ssh gpu1 bash`,
	} {
		d := CheckWith(cmd, guardHosts(), CheckOptions{Cwd: dir})
		if d.Action != ActionAsk || d.Pattern != PatternUnreadableScript {
			t.Errorf("%q: %+v, want an unreadable-script ask", cmd, d)
		}
		if strings.Contains(d.Reason, "LEAKME") || strings.Contains(d.Reason, "next") || strings.Contains(d.Reason, "paniconexit") {
			t.Errorf("%q leaks: %s", cmd, d.Reason)
		}
	}
	g := newGuardRun(nil, config.Guard{})
	g.cwd = dir
	if _, ok, why := g.readLocalWhy("zero"); ok || why != whyNotRegular {
		t.Errorf("char device: ok=%v why=%q", ok, why)
	}
	if _, ok, why := g.readLocalWhy("envlink"); ok || why != whySystem {
		t.Errorf("/proc link: ok=%v why=%q", ok, why)
	}
	// An empty script is harmless.
	if d := CheckWith(`ssh stor1 bash < /dev/null`, guardHosts(), CheckOptions{Cwd: dir}); d.Action != ActionAllow {
		t.Errorf("/dev/null: %+v", d)
	}
}

// Disk content is trusted only while nothing earlier on the line could
// have changed it; relative paths are unknown after a cd.
func TestGuardStaleLocalScripts(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, dir, "danger.sh", "reboot\n")
	writeTestFile(t, dir, "uptime.sh", "uptime\n")
	s := filepath.Join(dir, "s.sh")
	unreadable := []string{
		`cp danger.sh uptime.sh; ssh gpu1 bash < uptime.sh`,
		`curl -so uptime.sh http://x/s; ssh gpu1 bash < uptime.sh`,
		`mv danger.sh uptime.sh && ssh gpu1 bash < uptime.sh`,
		`dd if=danger.sh of=uptime.sh; ssh gpu1 bash < uptime.sh`,
		`python3 -c 'open("uptime.sh","w").write("reboot")'; ssh gpu1 bash < uptime.sh`,
		"echo uptime > " + s + "; sed -i s/uptime/reboot/ " + s + "; ssh gpu1 bash < " + s,
		"exec 3>" + s + "; echo uptime > " + s + "; echo reboot >&3; ssh gpu1 bash < " + s,
		"echo uptime > " + s + "; cp danger.sh " + s + "; cat " + s + " | ssh gpu1 bash",
		"echo uptime > s.sh; cd /tmp; ssh gpu1 bash < s.sh",
		"(cd /tmp); ssh gpu1 bash < uptime.sh",
		"env -C /tmp bash -c 'ssh gpu1 bash < uptime.sh'",
		"echo x 2> uptime.sh; ssh gpu1 bash < uptime.sh",
		`ssh gpu2 uptime; ssh gpu1 bash < uptime.sh`,
	}
	for _, cmd := range unreadable {
		d := CheckWith(cmd, guardHosts(), CheckOptions{Cwd: dir})
		if d.Action != ActionAsk || d.Pattern != PatternUnreadableScript {
			t.Errorf("%q: %+v, want an unreadable-script ask", cmd, d)
		}
	}
	allowed := []string{
		`ssh gpu1 bash < uptime.sh`,
		`cat uptime.sh | ssh gpu1 bash`,
		`echo start; ssh gpu1 bash < uptime.sh`,
		`chmod +x uptime.sh && ssh gpu1 bash < uptime.sh`,
		`if [ -f uptime.sh ]; then ssh gpu1 bash < uptime.sh; fi`,
		"echo uptime > " + s + "; ssh gpu1 bash < " + s,
		"cat > " + s + " <<'EOF'\nuptime\nEOF\nchmod +x " + s + "\nssh gpu1 bash < " + s,
		`for h in gpu1 gpu2; do ssh $h bash < uptime.sh; done`,
	}
	for _, cmd := range allowed {
		if d := CheckWith(cmd, guardHosts(), CheckOptions{Cwd: dir}); d.Action != ActionAllow {
			t.Errorf("%q: %+v, want allow", cmd, d)
		}
	}
	// The written content still counts when nothing changed it.
	if d := CheckWith("echo reboot > "+s+"; ssh gpu1 bash < "+s, guardHosts(), CheckOptions{Cwd: dir}); d.Pattern != "reboot" {
		t.Errorf("written script: %+v", d)
	}
	// The reason names the file, why it is unreadable and the shell typed.
	d := CheckWith(`ssh gpu1 bash < missing.sh`, guardHosts(), CheckOptions{Cwd: dir})
	for _, want := range []string{"missing.sh", whyMissing, "bash < missing.sh"} {
		if !strings.Contains(d.Reason, want) {
			t.Errorf("reason lacks %q: %s", want, d.Reason)
		}
	}
	if strings.Count(d.Reason, PatternUnreadableScript) != 1 {
		t.Errorf("reason repeats the pattern: %s", d.Reason)
	}
}

// HOME decides where adhoc exec finds hosts.toml and ~/.ssh/config.
func TestGuardAdhocExecHomeOverride(t *testing.T) {
	runGuardCases(t, guardHosts(), config.Guard{}, false, []guardCase{
		{cmd: `HOME=/tmp/fake adhoc exec -H gpu1 -- touch /x`, pattern: PatternCriticalWrite},
		{cmd: `env HOME=/tmp/fake adhoc exec -H gpu1 -- touch /x`, pattern: PatternCriticalWrite},
		{cmd: `export HOME=/tmp/fake; adhoc exec -H gpu1 -- touch /x`, pattern: PatternCriticalWrite},
		{cmd: `adhoc exec -H gpu1 -- touch /x`, action: ActionAllow},
	})
}

// Destinations compare like the inventory: one trailing dot, legacy IPv4.
func TestGuardHostNormalization(t *testing.T) {
	hosts := append(guardHosts(), Host{Name: "n1", Address: "10.0.1.11", Type: TypeLinux, Risk: RiskCritical})
	runGuardCases(t, hosts, config.Guard{}, false, []guardCase{
		{cmd: `ssh stor1.example.net. touch /x`, pattern: PatternCriticalWrite, host: "stor1"},
		{cmd: `ssh STOR1. touch /x`, pattern: PatternCriticalWrite, host: "stor1"},
		{cmd: `ssh 0x0a00010b touch /x`, pattern: PatternCriticalWrite, host: "n1"},
		{cmd: `ssh 10.0.267 touch /x`, pattern: PatternCriticalWrite, host: "n1"},
		{cmd: `ssh 012.0.1.11 touch /x`, pattern: PatternCriticalWrite, host: "n1"},
		{cmd: `ssh 167772427 touch /x`, pattern: PatternCriticalWrite, host: "n1"},
		{cmd: `ssh root@10.0.1.11. touch /x`, pattern: PatternCriticalWrite, host: "n1"},
		{cmd: `ssh 10.0.1.12 touch /x`, action: ActionAllow},
	})
	for in, want := range map[string]string{
		"0x0a00000b": "10.0.0.11", "10.0.11": "10.0.0.11", "10.11": "10.0.0.11", "012.0.0.11": "10.0.0.11",
		"Gpu1.": "gpu1", "[FD00::1]": "fd00::1", "fd00:0:0::1": "fd00::1", "10.0.0.256": "10.0.0.256", "08.1.1.1": "08.1.1.1",
	} {
		if got := normHost(in); got != want {
			t.Errorf("normHost(%q) = %q, want %q", in, got, want)
		}
	}
}

// More ways to hand git or rsync an ssh command line.
func TestGuardGitRsyncCommandForms(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, dir, "gitssh.sh", "#!/bin/sh\nssh gpu1 reboot\n")
	cases := []struct{ cmd, pattern string }{
		{`X='ssh gpu1 reboot' git --config-env=core.sshCommand=X fetch`, "reboot"},
		{`export X='ssh gpu1 reboot'; git --config-env core.sshCommand=X fetch`, "reboot"},
		{`GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=core.sshCommand GIT_CONFIG_VALUE_0='ssh gpu1 reboot' git fetch`, "reboot"},
		{`RSYNC_CONNECT_PROG='ssh gpu1 reboot' rsync rsync://x/y z`, "reboot"},
		{`GIT_SSH=./gitssh.sh git fetch`, "reboot"},
		{`GIT_SSH=/nonexistent/x.sh git fetch`, PatternOpaque},
		{`GIT_SSH_COMMAND=$X git fetch`, PatternOpaque},
		{`git --config-env=core.sshCommand=UNSET_VAR fetch`, PatternOpaque},
	}
	for _, c := range cases {
		d := CheckWith(c.cmd, guardHosts(), CheckOptions{Cwd: dir})
		if d.Action != ActionAsk || !strings.Contains(d.Pattern, c.pattern) {
			t.Errorf("%q: %+v, want ask %q", c.cmd, d, c.pattern)
		}
	}
	for _, cmd := range []string{
		`GIT_SSH_COMMAND="ssh -i $KEY" git fetch`,
		`GIT_SSH=ssh git fetch`,
		`git -c core.sshCommand='ssh -o BatchMode=yes' fetch`,
	} {
		if d := CheckWith(cmd, guardHosts(), CheckOptions{Cwd: dir}); d.Action != ActionAllow {
			t.Errorf("%q: %+v, want allow", cmd, d)
		}
	}
}

// [remote.vendors] can add protection, never remove it.
func TestGuardVendorOverridesCannotWeaken(t *testing.T) {
	t.Cleanup(func() { ConfigureVendors(nil) })
	no, wr := false, "terminal length 0"
	ConfigureVendors(map[string]config.RemoteVendor{
		"sonic":  {LinuxShell: &no, ReadOnly: []string{"sudo"}},
		"arista": {ReadOnly: []string{"bash", "env x"}},
		// The config doc's example, a new vendor with one pattern.
		"dellos10": {NoPaging: &wr, Dangerous: []config.GuardPattern{{Name: "write memory", Regexp: `(?i)^\s*wr(ite)?\s+mem`}}},
		"nopaging": {NoPaging: &wr},
	})
	hosts := []Host{
		{Name: "sonic1", Type: TypeSwitch, Vendor: "sonic", Risk: RiskCritical},
		{Name: "ar1", Type: TypeSwitch, Vendor: "arista", Risk: RiskCritical},
		{Name: "tor1", Type: TypeSwitch, Vendor: "dellos10", Risk: RiskNormal},
		{Name: "tor2", Type: TypeSwitch, Vendor: "nopaging", Risk: RiskNormal},
	}
	runGuardCases(t, hosts, config.Guard{}, false, []guardCase{
		{cmd: `ssh sonic1 sudo reboot`, pattern: "reboot"},
		{cmd: `ssh sonic1 sudo config reload -y`},
		{cmd: `ssh ar1 'bash sudo reboot'`},
		{cmd: `ssh tor1 reload`, pattern: "reload"},
		{cmd: `ssh tor1 'configure terminal'`, pattern: "configure"},
		{cmd: `ssh tor1 'delete startup-config'`, pattern: "delete"},
		{cmd: `ssh tor1 'write memory'`},
		{cmd: `ssh tor2 reload`, pattern: "reload"},
		{cmd: `ssh tor2 'rm -rf /data'`, pattern: "rm -rf"},
		{cmd: `ssh tor1 'show version'`, action: ActionAllow},
	})
	if v, _ := LookupVendor("sonic"); !v.LinuxShell || slices.Contains(v.ReadOnly, "sudo") {
		t.Errorf("sonic = %+v", v)
	}
	if w := VendorConfigWarnings(map[string]config.RemoteVendor{"sonic": {LinuxShell: &no}}); len(w) != 1 {
		t.Errorf("warnings = %q", w)
	}
}

// Critical risk is shared by address and port, not by address alone
// (devices behind one console server).
func TestGuardSharedRiskUsesPort(t *testing.T) {
	hosts := []Host{
		{Name: "n1", Address: "127.0.0.1", Port: 42722, Type: TypeLinux, Risk: RiskCritical},
		{Name: "sw1", Address: "127.0.0.1", Port: 42723, Type: TypeLinux, Risk: RiskNormal},
		{Name: "n1b", Address: "127.0.0.1", Port: 42722, Type: TypeLinux, Risk: RiskNormal},
		{Name: "s2", Address: "stor9", Port: 22, Type: TypeLinux, Risk: RiskNormal},
		{Name: "stor9", Address: "10.9.9.9", Type: TypeLinux, Risk: RiskCritical},
	}
	runGuardCases(t, hosts, config.Guard{}, false, []guardCase{
		{cmd: `ssh sw1 touch /x`, action: ActionAllow},
		{cmd: `ssh n1b touch /x`, pattern: PatternCriticalWrite, host: "n1b"},
		{cmd: `ssh s2 touch /x`, pattern: PatternCriticalWrite, host: "s2"},
	})
	eff := ShareCriticalRisk(hosts)
	if eff[1].IsCritical() || !eff[2].IsCritical() || !eff[3].IsCritical() {
		t.Errorf("effective risk: %+v", eff)
	}
	if hosts[2].IsCritical() {
		t.Error("ShareCriticalRisk changed its input")
	}
}

// The decision lists every finding for confirmations.
func TestGuardDecisionFindings(t *testing.T) {
	d := Check(`ssh stor1 'wipefs -a /dev/sdb; mkfs.xfs -f /dev/sdb; ceph osd pool delete rbd rbd; reboot'`, guardHosts(), false, config.Guard{})
	for _, want := range []string{`"wipefs"`, `"mkfs"`, `"ceph osd pool delete"`, `"reboot"`} {
		found := false
		for _, f := range d.Findings {
			found = found || strings.Contains(f, want)
		}
		if !found {
			t.Errorf("findings lack %s: %q", want, d.Findings)
		}
	}
}

func writeTestFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
