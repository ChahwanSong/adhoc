package remote

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/config"
)

// sshG runs `ssh -G args...` (prints the resolved configuration, never
// connects) and returns its hostname, port and user.
func sshG(t *testing.T, args ...string) (host, port, user string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ssh", append([]string{"-G"}, args...)...).Output()
	if err != nil {
		t.Fatalf("ssh -G %q: %v", args, err)
	}
	for _, l := range strings.Split(string(out), "\n") {
		k, v, _ := strings.Cut(l, " ")
		switch k {
		case "hostname":
			host = v
		case "port":
			port = v
		case "user":
			user = v
		}
	}
	return host, port, user
}

// argvForG turns exec/interactive ssh args (ending in "-- host [cmd]")
// into `ssh -G` args for host.
func argvForG(args []string, host string) []string {
	i := slices.Index(args, "--")
	return append(slices.Clone(args[:i]), host)
}

// A hosts.toml annotation (group, risk) must not change where ssh
// connects: only fields hosts.toml sets go on the command line.
func TestExecArgsKeepSSHResolution(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh not available")
	}
	dir := t.TempDir()
	cfg := writeFile(t, dir, "ssh_config", `
Match originalhost gpu1
  Port 2222
  HostName 10.1.1.1
Host gpu1
  User ops
Host stor1
  HostName 10.0.1.11
Match host 10.0.1.11
  Port 2223
`)
	toml := writeFile(t, dir, "hosts.toml", `
[[host]]
name = "gpu1"
group = "gpu"
risk = "critical"

[[host]]
name = "stor1"
group = "storage"

[[host]]
name = "nas1"
address = "10.9.9.9"
user = "admin"
port = 2200
`)
	inv, err := load(cfg, toml, dir)
	if err != nil {
		t.Fatal(err)
	}
	m := hostMap(inv.Hosts)
	opts := ExecOpts{SSHConfig: cfg}
	for _, name := range []string{"gpu1", "stor1"} {
		wh, wp, wu := sshG(t, "-F", cfg, name)
		ea, _ := ExecArgs(m[name], "uptime", opts)
		if h, p, u := sshG(t, argvForG(ea, name)...); h != wh || p != wp || u != wu {
			t.Errorf("exec %s: ssh -G gives %s@%s:%s, alias alone %s@%s:%s (args %q)", name, u, h, p, wu, wh, wp, ea)
		}
		ia := InteractiveArgs(m[name], opts)
		if h, p, u := sshG(t, argvForG(ia, name)...); h != wh || p != wp || u != wu {
			t.Errorf("window %s: ssh -G gives %s@%s:%s, alias alone %s@%s:%s", name, u, h, p, wu, wh, wp)
		}
	}
	// Fields hosts.toml sets are passed.
	ea, _ := ExecArgs(m["nas1"], "uptime", opts)
	if h, p, u := sshG(t, argvForG(ea, "nas1")...); h != "10.9.9.9" || p != "2200" || u != "admin" {
		t.Errorf("nas1: %s@%s:%s (args %q)", u, h, p, ea)
	}
}

// Batch runs turn forwarding and LocalCommand off; windows do not.
func TestExecArgsNoForwarding(t *testing.T) {
	ea, _ := ExecArgs(linuxHost("h"), "true", ExecOpts{})
	for _, want := range []string{"-a", "-x", "ClearAllForwardings=yes", "PermitLocalCommand=no"} {
		if !slices.Contains(ea, want) {
			t.Errorf("exec args %q lack %q", ea, want)
		}
	}
	if ia := InteractiveArgs(linuxHost("h"), ExecOpts{}); slices.Contains(ia, "-a") {
		t.Errorf("window args %q turn agent forwarding off", ia)
	}
	mux := MuxOptions(t.TempDir(), "")
	if o := optValues(mux); o["ServerAliveInterval"] == "" || o["ServerAliveCountMax"] == "" {
		t.Errorf("mux options %q have no keepalive", mux)
	}
}

// Aliases on one Host line share the hosts.toml type, vendor and risk.
func TestInventoryHostLineMates(t *testing.T) {
	dir := t.TempDir()
	cfg := writeFile(t, dir, "ssh_config", "Host stor1 s1 stor1-mgmt\n  User root\nHost other\n")
	toml := writeFile(t, dir, "hosts.toml", `
[[host]]
name = "stor1"
group = "storage"
risk = "critical"

[[host]]
name = "stor1-mgmt"
group = "mgmt"
`)
	inv, err := load(cfg, toml, dir)
	if err != nil {
		t.Fatal(err)
	}
	m := hostMap(inv.Hosts)
	if !m["s1"].IsCritical() || m["s1"].Group != GroupSSHConfig {
		t.Errorf("s1 = %+v, want critical in group ssh-config", m["s1"])
	}
	if m["stor1-mgmt"].IsCritical() || m["other"].IsCritical() {
		t.Error("an alias with its own entry, or another Host line, inherited the risk")
	}
}

// ProxyCommand seen first, even "none", makes ssh ignore a later
// ProxyJump.
func TestSSHConfigProxyPrecedence(t *testing.T) {
	dir := t.TempDir()
	cfg := writeFile(t, dir, "ssh_config", "Host pa\n  ProxyCommand none\nHost pb\n  ProxyJump none\nHost *\n  ProxyJump jumper\n  ProxyCommand ssh -W %h:%p x\n")
	inv, err := load(cfg, "", dir)
	if err != nil {
		t.Fatal(err)
	}
	m := hostMap(inv.Hosts)
	if m["pa"].Proxy != "" || m["pb"].Proxy != "" {
		t.Errorf("pa proxy %q, pb proxy %q, want direct", m["pa"].Proxy, m["pb"].Proxy)
	}
}

// A config passed to ssh with -F may not use relative Includes: ssh
// would read them from the real ~/.ssh.
func TestSSHConfigRelativeIncludeOutsideHome(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "inc.conf", "Host incl1\n  HostName 10.9.9.9\n")
	cfg := writeFile(t, dir, "config", "Include inc.conf\n")
	_, err := load(cfg, "", filepath.Join(dir, "home"))
	if err == nil || !strings.Contains(err.Error(), "relative Include") {
		t.Fatalf("err = %v, want a relative-Include error", err)
	}
	abs := writeFile(t, dir, "config2", "Include "+filepath.Join(dir, "inc.conf")+"\n")
	inv, err := load(abs, "", filepath.Join(dir, "home"))
	if err != nil || len(inv.Hosts) != 1 || inv.Hosts[0].Address != "10.9.9.9" {
		t.Fatalf("absolute Include: %+v %v", inv.Hosts, err)
	}
}

// Switch CLIs that reject a command exit 0; exec reports cli-error.
func TestCLIErrorMarkers(t *testing.T) {
	sw := Host{Name: "leaf1", Type: TypeSwitch, Vendor: "arista"}
	if line, bad := cliError(sw, "leaf1#leaf1#% Invalid input (at token 0: uptime)\n"); !bad || line != "% Invalid input (at token 0: uptime)" {
		t.Errorf("arista error not found: %q %v", line, bad)
	}
	if _, bad := cliError(sw, "Arista vEOS\nUptime: 1 week\n"); bad {
		t.Error("normal output flagged")
	}
	jun := Host{Name: "j", Type: TypeSwitch, Vendor: "juniper"}
	if _, bad := cliError(jun, "                ^\nsyntax error, expecting <command>.\n"); !bad {
		t.Error("junos syntax error not found")
	}
}

// config.toml can add a vendor (pager-off command, patterns, error
// markers) and extend a built-in one.
func TestConfigureVendors(t *testing.T) {
	t.Cleanup(func() { ConfigureVendors(nil) })
	np := "terminal length 0"
	ConfigureVendors(map[string]config.RemoteVendor{
		"dellos10": {NoPaging: &np, ReadOnly: []string{"show"}, ErrorMarkers: []string{"% Error"},
			Dangerous: []config.GuardPattern{{Name: "write memory", Regexp: `(?i)^\s*wr(ite)?\s+mem`}}},
		"arista": {ReadOnly: []string{"bash timeout 5 cat", "dir"}},
	})
	h := Host{Name: "d1", Type: TypeSwitch, Vendor: "dellos10"}
	if got := NoPagingCommand(h); got != np {
		t.Errorf("NoPagingCommand = %q", got)
	}
	if _, stdin := ExecArgs(h, "show version", ExecOpts{}); !strings.HasPrefix(stdin, np+"\n") {
		t.Errorf("stdin %q lacks the pager-off command", stdin)
	}
	if _, bad := cliError(h, "% Error: bad"); !bad {
		t.Error("configured error marker not used")
	}
	hosts := []Host{{Name: "d1", Type: TypeSwitch, Vendor: "dellos10", Risk: RiskNormal}}
	if d := Check(`ssh d1 'write memory'`, hosts, false, config.Guard{}); d.Action != ActionAsk || !slices.Contains(d.Findings, `d1 matches "write memory"`) {
		t.Errorf("configured pattern: %+v", d)
	}
	if d := Check(`ssh d1 'show version'`, hosts, false, config.Guard{}); d.Action != ActionAllow {
		t.Errorf("show on a configured vendor: %+v", d)
	}
	// A prefix that runs other commands would make anything read-only.
	if v, _ := LookupVendor("arista"); slices.Contains(v.ReadOnly, "bash timeout 5 cat") || !slices.Contains(v.ReadOnly, "dir") || !slices.Contains(v.ReadOnly, "show") {
		t.Errorf("arista read-only = %q", v.ReadOnly)
	}
	ConfigureVendors(nil)
	if _, ok := LookupVendor("dellos10"); ok {
		t.Error("ConfigureVendors(nil) kept the configured vendor")
	}
}

// Timeout and cancel never claim the remote command stopped.
func TestExecTimeoutWording(t *testing.T) {
	bin := t.TempDir()
	script := "#!/bin/sh\nexec sleep 5\n"
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	r := Exec(context.Background(), []Host{linuxHost("h")}, "sleep 10", ExecOpts{SSHBinary: filepath.Join(bin, "ssh"), Timeout: 200 * time.Millisecond})[0]
	if r.ErrClass != ExecTimeout || !strings.Contains(r.Error, "may still be running") || strings.Contains(r.Error, "was stopped") {
		t.Errorf("timeout result: %+v", r)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(200 * time.Millisecond); cancel() }()
	r = Exec(ctx, []Host{linuxHost("h")}, "sleep 10", ExecOpts{SSHBinary: filepath.Join(bin, "ssh")})[0]
	if r.ErrClass != ExecCanceled || !strings.Contains(r.Error, "may still be running") {
		t.Errorf("canceled result: %+v", r)
	}
}

// sshdChildren lists the processes descended from pid (via /proc).
func sshdChildren(pid int) []int {
	parent := map[int]int{}
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		p, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat"))
		if err != nil {
			continue
		}
		s := string(b)
		i := strings.LastIndexByte(s, ')')
		if i < 0 {
			continue
		}
		f := strings.Fields(s[i+1:])
		if len(f) > 1 {
			pp, _ := strconv.Atoi(f[1])
			parent[p] = pp
		}
	}
	var out []int
	for p := range parent {
		for q := parent[p]; q > 1; q = parent[q] {
			if q == pid {
				out = append(out, p)
				break
			}
		}
	}
	return out
}

// A master whose peer goes silent notices it (keepalive), exits, and the
// next exec connects afresh instead of hanging on the stale master.
func TestExecRealSSHDStaleMaster(t *testing.T) {
	s := startPrivateSSHD(t)
	oldI, oldC := serverAliveInterval, serverAliveCountMax
	serverAliveInterval, serverAliveCountMax = 1, 2
	t.Cleanup(func() { serverAliveInterval, serverAliveCountMax = oldI, oldC })
	ctl := controlDir(t)
	t.Cleanup(func() { closeMasters(t, s.sshConfig, ctl) })
	opts := ExecOpts{SSHConfig: s.sshConfig, ControlDir: ctl, ControlPersist: "60s", Timeout: 8 * time.Second}
	h := []Host{linuxHost("t1")}
	if r := Exec(context.Background(), h, "echo hi", opts)[0]; !r.OK() {
		t.Fatalf("first exec: %+v", r)
	}
	// Freeze the session processes of the master's connection (the
	// listening sshd keeps accepting new ones).
	stopped := sshdChildren(s.pid)
	if len(stopped) == 0 {
		t.Skip("no sshd session process found")
	}
	for _, p := range stopped {
		_ = syscall.Kill(p, syscall.SIGSTOP)
	}
	t.Cleanup(func() {
		for _, p := range stopped {
			_ = syscall.Kill(p, syscall.SIGCONT)
		}
	})
	time.Sleep(time.Duration(serverAliveInterval*(serverAliveCountMax+2)) * time.Second)
	r := Exec(context.Background(), h, "echo again", opts)[0]
	if !r.OK() || r.Stdout != "again\n" {
		t.Fatalf("exec after the peer went silent: %+v", r)
	}
}
