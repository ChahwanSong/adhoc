//go:build e2e

package e2e

// Remote nodes (v0.7, plan Task 4): the Hosts tab, SSH windows, the
// quick-exec popup and the PreToolUse guard, end to end.
//
// Safety: every test builds its own inventory (ADHOC_SSH_CONFIG and
// ADHOC_HOSTS point at temp files) and only ever reaches 127.0.0.x: a TCP
// listener of the test, a closed port, or a private sshd the test starts
// (own host key, authorized_keys, pid file; ForceCommand runs a fixed
// /bin/sh, never the login shell's rc files). The ssh client always runs
// with -F <temp ssh_config> (adhoc passes it under ADHOC_HOME isolation),
// its own known_hosts and identity, no agent; the user's ~/.ssh is never
// read.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/remote"
	"github.com/ChahwanSong/adhoc/internal/rpc"
)

const sshdBinary = "/usr/sbin/sshd"

// freePort returns a TCP port on 127.0.0.1 that was free a moment ago.
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// listenTCP accepts (and drops) connections on 127.0.0.1 until the test
// ends: a reachable "ssh port" for the probe.
func listenTCP(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func writeFile(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

// inventoryEnv points adhoc's inventory at sshConfig ("none" for no ssh
// config) and hostsTOML.
func inventoryEnv(sshConfig, hostsTOML string) Option {
	return WithEnv(remote.EnvSSHConfig+"="+sshConfig, remote.EnvHosts+"="+hostsTOML)
}

// privateSSHD is an sshd the test runs on 127.0.0.1 and 127.0.0.2 (two
// addresses, so two aliases get separate ControlMaster sockets) with its
// own host key and authorized_keys, plus the client config for it.
type privateSSHD struct {
	t         *testing.T
	dir       string
	port      int
	user      string
	SSHConfig string // client config: one Host block per alias

	cmd  *exec.Cmd
	done chan struct{}
}

// startSSHD starts a private sshd and writes a client config with a Host
// block for each alias (alias i on 127.0.0.<1+i%2>). The remote side runs
// rshell (ForceCommand): with no command an interactive /bin/sh whose
// prompt is "<alias>@e2e$ " ($E2E_ALIAS comes from the client's SetEnv),
// else /bin/sh -c <command>.
func startSSHD(t *testing.T, aliases ...string) *privateSSHD {
	t.Helper()
	if _, err := os.Stat(sshdBinary); err != nil {
		t.Skipf("%s not available", sshdBinary)
	}
	for _, bin := range []string{"ssh", "ssh-keygen"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not available", bin)
		}
	}
	u, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	s := &privateSSHD{t: t, dir: t.TempDir(), port: freePort(t), user: u.Username}
	p := func(name string) string { return filepath.Join(s.dir, name) }
	for _, k := range []string{"hostkey", "id"} {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		out, err := exec.CommandContext(ctx, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "adhoc-e2e", "-f", p(k)).CombinedOutput()
		cancel()
		if err != nil {
			t.Fatalf("ssh-keygen: %v\n%s", err, out)
		}
	}
	pub := func(name string) string {
		b, err := os.ReadFile(p(name + ".pub"))
		if err != nil {
			t.Fatal(err)
		}
		f := strings.Fields(string(b))
		return f[0] + " " + f[1]
	}
	if err := os.Mkdir(p("rhome"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, p("rshell"), fmt.Sprintf(`#!/bin/sh
# The only program the e2e sshd runs (ForceCommand).
HOME=%s; export HOME
HISTFILE=/dev/null; export HISTFILE
unset ENV
cd "$HOME" || exit 1
if [ -n "$SSH_ORIGINAL_COMMAND" ]; then exec /bin/sh -c "$SSH_ORIGINAL_COMMAND"; fi
PS1="${E2E_ALIAS:-remote}@e2e\$ "; export PS1
exec /bin/sh -i
`, p("rhome")), 0o700)
	writeFile(t, p("authorized_keys"), pub("id")+"\n", 0o600)
	writeFile(t, p("sshd_config"), fmt.Sprintf(`ListenAddress 127.0.0.1:%[1]d
ListenAddress 127.0.0.2:%[1]d
HostKey %[2]s
AuthorizedKeysFile %[3]s
PidFile %[4]s
AllowUsers %[5]s
UsePAM no
StrictModes no
PasswordAuthentication no
KbdInteractiveAuthentication no
PermitUserRC no
PermitUserEnvironment no
AllowAgentForwarding no
AllowTcpForwarding no
X11Forwarding no
PrintMotd no
PrintLastLog no
AcceptEnv E2E_ALIAS
ForceCommand %[6]s
`, s.port, p("hostkey"), p("authorized_keys"), p("sshd.pid"), s.user, p("rshell")), 0o600)
	writeFile(t, p("known_hosts"), fmt.Sprintf("[127.0.0.1]:%d %s\n[127.0.0.2]:%d %s\n", s.port, pub("hostkey"), s.port, pub("hostkey")), 0o600)
	var cfg strings.Builder
	for i, a := range aliases {
		fmt.Fprintf(&cfg, `Host %s
  HostName 127.0.0.%d
  Port %d
  User %s
  IdentityFile %s
  IdentitiesOnly yes
  IdentityAgent none
  PasswordAuthentication no
  KbdInteractiveAuthentication no
  UserKnownHostsFile %s
  GlobalKnownHostsFile /dev/null
  StrictHostKeyChecking yes
  UpdateHostKeys no
  SetEnv E2E_ALIAS=%s
`, a, 1+i%2, s.port, s.user, p("id"), p("known_hosts"), a)
	}
	s.SSHConfig = p("ssh_config")
	writeFile(t, s.SSHConfig, cfg.String(), 0o600)
	s.start()
	t.Cleanup(s.stop)
	return s
}

// start runs sshd and waits until it listens.
func (s *privateSSHD) start() {
	t := s.t
	t.Helper()
	logf, err := os.OpenFile(filepath.Join(s.dir, "sshd.log"), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	s.cmd = exec.Command(sshdBinary, "-D", "-e", "-f", filepath.Join(s.dir, "sshd_config"))
	s.cmd.Stdout, s.cmd.Stderr = logf, logf
	if err := s.cmd.Start(); err != nil {
		logf.Close()
		t.Skipf("cannot start sshd: %v", err)
	}
	s.done = make(chan struct{})
	go func(cmd *exec.Cmd, done chan struct{}) { _ = cmd.Wait(); logf.Close(); close(done) }(s.cmd, s.done)
	deadline := time.Now().Add(5 * time.Second)
	for {
		c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(s.port), 200*time.Millisecond)
		if err == nil {
			c.Close()
			return
		}
		select {
		case <-s.done:
			log, _ := os.ReadFile(filepath.Join(s.dir, "sshd.log"))
			t.Fatalf("sshd exited: %s", log)
		default:
		}
		if time.Now().After(deadline) {
			log, _ := os.ReadFile(filepath.Join(s.dir, "sshd.log"))
			t.Fatalf("sshd did not listen: %s", log)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// stop kills sshd and every process it started (the per-connection sshd
// processes and the remote shells), so open connections drop as if the
// host went away, and waits for sshd to exit. Calling it again is a
// no-op.
func (s *privateSSHD) stop() {
	if s.cmd == nil {
		return
	}
	pid := s.cmd.Process.Pid
	kids := descendants(pid)
	_ = s.cmd.Process.Kill()
	for _, k := range kids {
		_ = syscall.Kill(k, syscall.SIGKILL)
	}
	select {
	case <-s.done:
	case <-time.After(5 * time.Second):
		s.t.Errorf("sshd %d did not exit", pid)
	}
	// Connections accepted just before the kill may still be closing.
	deadline := time.Now().Add(5 * time.Second)
	for _, k := range kids {
		for syscall.Kill(k, 0) == nil && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
	}
	s.cmd = nil
}

// descendants lists every process below pid (children first by depth).
func descendants(pid int) []int {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	children := map[int][]int{}
	for _, e := range ents {
		p, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		// "pid (comm) state ppid ..."; comm may contain spaces/parens.
		i := strings.LastIndexByte(string(stat), ')')
		if i < 0 {
			continue
		}
		f := strings.Fields(string(stat[i+1:]))
		if len(f) < 2 {
			continue
		}
		pp, _ := strconv.Atoi(f[1])
		children[pp] = append(children[pp], p)
	}
	var out []int
	queue := []int{pid}
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		for _, c := range children[p] {
			out = append(out, c)
			queue = append(queue, c)
		}
	}
	return out
}

// killSSHLeftovers stops ssh processes of this test still running after
// it (a ControlMaster with ControlPersist outlives its window): those
// whose command line names one of the test's paths.
func killSSHLeftovers(t *testing.T, marks ...string) {
	ents, _ := os.ReadDir("/proc")
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		cmdline, err := os.ReadFile("/proc/" + e.Name() + "/cmdline")
		if err != nil {
			continue
		}
		argv := strings.Split(string(cmdline), "\x00")
		if filepath.Base(argv[0]) != "ssh" && !strings.HasPrefix(argv[0], "ssh:") {
			continue
		}
		for _, m := range marks {
			if m != "" && strings.Contains(string(cmdline), m) {
				t.Logf("killing leftover ssh %d: %q", pid, strings.Join(argv, " "))
				_ = syscall.Kill(pid, syscall.SIGTERM)
				break
			}
		}
	}
}

// hostView returns host name of s.
func hostView(s rpc.Snapshot, name string) (rpc.HostView, bool) {
	for _, v := range s.Hosts {
		if v.Name == name {
			return v, true
		}
	}
	return rpc.HostView{}, false
}

// probed reports whether every named host has a probe result in s.
func probed(s rpc.Snapshot, names ...string) bool {
	for _, n := range names {
		v, ok := hostView(s, n)
		if !ok || v.Reach == nil {
			return false
		}
	}
	return true
}

// sshPaneScreen captures the SSH window of host.
func (h *Harness) sshPaneScreen(host string) string {
	p, ok := h.SessionPane(rpc.SSHPrefix + host)
	if !ok {
		return "(no ssh pane for " + host + ")"
	}
	return h.PaneScreen(p.ID)
}

// waitSSHPane waits until host's SSH window shows substr.
func (h *Harness) waitSSHPane(host, substr string, d time.Duration) string {
	h.t.Helper()
	var s string
	deadline := time.Now().Add(d)
	for {
		s = h.sshPaneScreen(host)
		if strings.Contains(s, substr) {
			return s
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out after %s waiting for %q in the SSH window of %s\nwindow:\n%s\nscreen:\n%s", d, substr, host, s, h.Screen())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func sshState(host, want string) func(rpc.Snapshot) bool {
	return func(s rpc.Snapshot) bool {
		v, ok := hostView(s, host)
		return ok && v.SSH == want
	}
}

// TestHostsTab: the inventory from a temp ssh config and hosts.toml shows
// in the Hosts tab (M-h) grouped, with reachability from real TCP probes:
// a listener of the test is up, a closed port is down; "/" filters; Tab
// goes back to Sessions.
func TestHostsTab(t *testing.T) {
	up := listenTCP(t)
	closed := freePort(t)
	dir := t.TempDir()
	sshCfg := filepath.Join(dir, "ssh_config")
	hostsTOML := filepath.Join(dir, "hosts.toml")
	writeFile(t, sshCfg, fmt.Sprintf(`Host stor1
  HostName 127.0.0.1
  Port %[1]d
Host stor2
  HostName 127.0.0.1
  Port %[2]d
Host jump-only
  HostName 127.0.0.1
  Port %[1]d
  ProxyJump stor1
Host *
  ServerAliveInterval 30
`, up, closed), 0o600)
	writeFile(t, hostsTOML, fmt.Sprintf(`[groups.storage]
description = "ceph storage nodes"

[[host]]
name = "stor1"
group = "storage"
risk = "critical"
tags = ["ceph"]

[[host]]
name = "stor2"
group = "storage"

[[host]]
name = "sw1"
address = "127.0.0.1"
port = %d
group = "net"
type = "switch"
vendor = "arista"
`, up), 0o600)

	h := New(t, inventoryEnv(sshCfg, hostsTOML))
	s := h.WaitState(func(s rpc.Snapshot) bool { return probed(s, "stor1", "stor2", "sw1") }, 20*time.Second)
	if s.HostsErr != "" {
		t.Errorf("HostsErr = %q", s.HostsErr)
	}
	want := map[string]struct {
		ok    bool
		group string
	}{"stor1": {true, "storage"}, "stor2": {false, "storage"}, "sw1": {true, "net"}}
	for name, w := range want {
		v, _ := hostView(s, name)
		if v.Reach.OK != w.ok || v.Group != w.group {
			t.Errorf("%s: group %q reach %+v, want group %q ok=%v", name, v.Group, *v.Reach, w.group, w.ok)
		}
	}
	if v, _ := hostView(s, "stor2"); v.Reach.Err != "refused" {
		t.Errorf("stor2 probe error = %q, want refused", v.Reach.Err)
	}
	if v, ok := hostView(s, "jump-only"); !ok || v.Proxy == "" || v.Reach == nil || !v.Reach.Skipped {
		t.Errorf("jump-only (ProxyJump) = %+v, want a skipped probe", v)
	}
	if v, _ := hostView(s, "stor1"); v.Risk != "critical" {
		t.Errorf("stor1 risk = %q", v.Risk)
	}
	if v, _ := hostView(s, "sw1"); v.Type != "switch" || v.Vendor != "arista" {
		t.Errorf("sw1 = %+v", v)
	}
	// The guard's cache is written by the daemon, private.
	cache := filepath.Join(h.AdhocHome, "state", remote.HostsCacheName)
	if fi, err := os.Stat(cache); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("hosts cache: %v %v", fi, err)
	}

	// The sidebar: tab line with counts while on Sessions; Flows is in it
	// with no flows yet (v0.10.4: Tab must reach it), without a "0".
	h.WaitSidebar("the tab line", 10*time.Second, func(sb string) bool {
		return strings.Contains(sb, "Sessions 0") && strings.Contains(sb, "Hosts 2/4") && strings.Contains(sb, "Flows") &&
			!strings.Contains(sb, "Flows 0")
	})
	h.Keys("M-h")
	sb := h.WaitSidebar("the Hosts tab", 10*time.Second, func(sb string) bool {
		return strings.Contains(sb, "stor1") && strings.Contains(sb, "sw1") && strings.Contains(sb, "storage")
	})
	for _, frag := range []string{"▾ net", "▾ storage 1/2", "▣ stor1 !", "⇄ sw1", "refused", "proxy"} {
		if !strings.Contains(sb, frag) {
			t.Errorf("Hosts tab lacks %q:\n%s", frag, sb)
		}
	}
	if st := h.State(); st.Tab != rpc.TabHosts || st.Focus != rpc.FocusSidebar {
		t.Errorf("after M-h: tab %q focus %q", st.Tab, st.Focus)
	}
	// Latency of a reachable host ("<1ms", "3ms").
	if !strings.Contains(sb, "ms") {
		t.Errorf("no latency shown:\n%s", sb)
	}

	// The detail panel of the selected host.
	// Rows: net, sw1, storage, stor1, stor2, ssh-config, jump-only (the
	// catch-all ssh-config group sorts last).
	h.Keys("Home")
	for range 3 {
		h.Keys("j")
	}
	h.WaitSidebar("the detail panel of stor1", 5*time.Second, func(sb string) bool {
		return strings.Contains(sb, "ceph") && strings.Contains(sb, "127.0.0.1:"+strconv.Itoa(up))
	})

	// "/" filters by name, group, address, tags or notes.
	h.Keys("/")
	h.Type("stor2")
	h.WaitSidebar("the filtered list", 5*time.Second, func(sb string) bool {
		return strings.Contains(sb, "stor2") && !strings.Contains(sb, "sw1") && !strings.Contains(sb, "▣ stor1")
	})
	h.Keys("Enter") // keep the filter, leave the input
	h.WaitSidebar("the list keys", 5*time.Second, func(sb string) bool { return !strings.Contains(sb, "esc clear") })
	h.Keys("Escape") // clears the filter
	h.WaitSidebar("the full list again", 5*time.Second, func(sb string) bool {
		return strings.Contains(sb, "sw1") && strings.Contains(sb, "▣ stor1")
	})

	// A host coming up shows after a re-probe (r).
	ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(closed))
	if err != nil {
		t.Skipf("cannot listen on the closed port again: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	h.Keys("r")
	h.WaitState(func(s rpc.Snapshot) bool { v, _ := hostView(s, "stor2"); return v.Reach != nil && v.Reach.OK }, 10*time.Second)
	h.WaitSidebar("stor2 up", 5*time.Second, func(sb string) bool { return strings.Contains(sb, "▾ storage 2/2") })

	// Tab goes back to Sessions.
	h.Keys("Tab")
	h.WaitSidebar("the Sessions tab", 5*time.Second, func(sb string) bool { return !strings.Contains(sb, "▾ storage") })
}

// TestOpenSSHWindow: Enter on a host in the Hosts tab opens its SSH window
// in the slot, logged in to a private sshd (the remote prompt shows);
// killing the sshd drops the connection to the reconnect prompt; with the
// sshd back, Enter reconnects; exit then q closes the window.
func TestOpenSSHWindow(t *testing.T) {
	sshd := startSSHD(t, "e2e1")
	hostsTOML := filepath.Join(t.TempDir(), "hosts.toml")
	writeFile(t, hostsTOML, "[[host]]\nname = \"e2e1\"\ngroup = \"lab\"\n", 0o600)
	h := New(t, ShortRoot(), inventoryEnv(sshd.SSHConfig, hostsTOML))
	runDir := filepath.Join(h.AdhocHome, "run")
	if err := remote.ControlDirUsable(runDir); err != nil {
		t.Fatalf("harness run dir: %v", err)
	}
	t.Cleanup(func() { killSSHLeftovers(t, sshd.SSHConfig, runDir) })
	h.WaitState(func(s rpc.Snapshot) bool { return probed(s, "e2e1") }, 20*time.Second)

	h.Keys("M-h")
	h.WaitSidebar("e2e1 in the Hosts tab", 10*time.Second, func(sb string) bool { return strings.Contains(sb, "e2e1") })
	h.Keys("Home", "j", "Enter")
	s := h.WaitState(func(s rpc.Snapshot) bool {
		return s.ShownSSH == "e2e1" && sshState("e2e1", rpc.SSHConnected)(s)
	}, 10*time.Second)
	if s.Focus != rpc.FocusSlot {
		t.Errorf("focus = %q after opening the SSH window", s.Focus)
	}
	h.waitSSHPane("e2e1", "e2e1@e2e$", 15*time.Second)
	// What the user sees: the remote prompt next to the sidebar.
	h.WaitScreen("e2e1@e2e$", 5*time.Second)
	h.WaitSidebar("the open-window mark", 5*time.Second, func(sb string) bool { return strings.Contains(sb, "e2e1 ▸") })

	// Typing goes to the remote shell.
	h.Type("echo marker-$((6*7))")
	h.Keys("Enter")
	h.waitSSHPane("e2e1", "marker-42", 5*time.Second)

	// The window's ssh is the ControlMaster exec reuses.
	if m, _ := filepath.Glob(filepath.Join(runDir, "ssh-*")); len(m) != 1 {
		t.Errorf("control sockets in %s: %v", runDir, m)
	}
	out, err := h.CLI("exec", "-H", "e2e1", "--json", "--", "echo via-master")
	if err != nil {
		t.Fatalf("exec through the window's master: %v\n%s", err, out)
	}
	var res struct {
		OK      int `json:"ok"`
		Results []struct {
			Stdout string `json:"stdout"`
		} `json:"results"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil || res.OK != 1 || len(res.Results) != 1 || res.Results[0].Stdout != "via-master\n" {
		t.Errorf("exec --json = %s (%v)", out, err)
	}

	// The host goes away: the window drops to the reconnect prompt.
	sshd.stop()
	h.waitSSHPane("e2e1", "disconnected from e2e1", 15*time.Second)
	h.WaitState(sshState("e2e1", rpc.SSHDisconnected), 10*time.Second)
	h.WaitScreen("Enter reconnect", 5*time.Second)
	h.WaitSidebar("the waiting-window mark", 5*time.Second, func(sb string) bool { return strings.Contains(sb, "e2e1 ◦") })

	// It comes back: Enter reconnects.
	sshd.start()
	h.Keys("Enter")
	h.WaitState(sshState("e2e1", rpc.SSHConnected), 10*time.Second)
	h.WaitFor("a second remote prompt", 15*time.Second, func() bool {
		return strings.Count(h.sshPaneScreen("e2e1"), "e2e1@e2e$") >= 2
	})
	h.Type("echo back-$((40+2))")
	h.Keys("Enter")
	h.waitSSHPane("e2e1", "back-42", 5*time.Second)

	// exit, then q at the prompt closes the window; the slot gets the
	// placeholder back.
	h.Type("exit")
	h.Keys("Enter")
	h.WaitState(sshState("e2e1", rpc.SSHDisconnected), 10*time.Second)
	h.waitSSHPane("e2e1", "session ended", 5*time.Second)
	h.Type("q")
	h.WaitState(func(s rpc.Snapshot) bool { return s.ShownSSH == "" && sshState("e2e1", "")(s) }, 10*time.Second)
	if _, ok := h.SessionPane(rpc.SSHPrefix + "e2e1"); ok {
		t.Error("the SSH window survived q")
	}
}

// TestExecPopup: x on a group header opens the quick-exec popup; the
// command runs on both hosts of the group (two aliases of the private
// sshd) and the popup shows each host's output and the summary.
func TestExecPopup(t *testing.T) {
	sshd := startSSHD(t, "e2e1", "e2e2")
	hostsTOML := filepath.Join(t.TempDir(), "hosts.toml")
	writeFile(t, hostsTOML, `[groups.lab]
description = "two aliases of the test sshd"

[[host]]
name = "e2e1"
group = "lab"

[[host]]
name = "e2e2"
group = "lab"
`, 0o600)
	h := New(t, ShortRoot(), inventoryEnv(sshd.SSHConfig, hostsTOML))
	runDir := filepath.Join(h.AdhocHome, "run")
	t.Cleanup(func() { killSSHLeftovers(t, sshd.SSHConfig, runDir) })
	h.WaitState(func(s rpc.Snapshot) bool { return probed(s, "e2e1", "e2e2") }, 20*time.Second)

	h.Keys("M-h")
	h.WaitSidebar("the lab group", 10*time.Second, func(sb string) bool { return strings.Contains(sb, "▾ lab 2/2") })
	h.Keys("Home", "x")
	h.WaitScreen("group lab", 10*time.Second)
	h.Type("echo hello-$E2E_ALIAS")
	h.Keys("Enter")
	scr := h.WaitScreen("2 hosts · 2 ok · 0 failed", 30*time.Second)
	for _, frag := range []string{"hello-e2e1", "hello-e2e2"} {
		if !strings.Contains(scr, frag) {
			t.Errorf("popup lacks %q:\n%s", frag, scr)
		}
	}
	h.WaitScreen("enter: another command", 5*time.Second)

	// Another round: a failing command is reported per host.
	h.Keys("Enter")
	h.WaitScreen("group lab", 10*time.Second)
	// The prompt is pre-filled with the last command; replace it.
	h.Keys("C-u")
	h.Type("exit 3")
	h.Keys("Enter")
	scr = h.WaitScreen("2 hosts · 0 ok · 2 failed", 30*time.Second)
	if !strings.Contains(scr, "exit 3") {
		t.Errorf("popup lacks the exit status:\n%s", scr)
	}
	h.WaitScreen("enter: another command", 5*time.Second)
	h.Type("q")
	h.WaitFor("the popup to close", 10*time.Second, func() bool {
		return !strings.Contains(h.Screen(), "enter: another command")
	})
	// exec reuses an SSH window's master but never becomes one (its
	// master, without agent/X11 forwarding, would serve later windows).
	if m, _ := filepath.Glob(filepath.Join(runDir, "ssh-*")); len(m) != 0 {
		t.Errorf("exec left control sockets in %s: %v", runDir, m)
	}
}

// decision is one line of fakeclaude's decision log.
type decision struct {
	AdhocSid string `json:"adhocSid"`
	AgentID  string `json:"agentId"`
	Mode     string `json:"permissionMode"`
	Command  string `json:"command"`
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
}

func readDecisions(t *testing.T, path string) []decision {
	t.Helper()
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []decision
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var d decision
		if err := json.Unmarshal(sc.Bytes(), &d); err != nil {
			t.Fatalf("decision line %q: %v", sc.Text(), err)
		}
		out = append(out, d)
	}
	return out
}

// TestGuardBlocksInSession: a session's Bash tool call goes through the
// plugin's sync PreToolUse guard hook, which reads the daemon's hosts
// cache: a destructive command on an inventory host asks (the permission
// dialog shows the reason), so does anything but read-only on a critical
// host; read-only remote and local commands pass silently. The same call
// in an unattended claude (a flow worker) is denied.
func TestGuardBlocksInSession(t *testing.T) {
	closed := freePort(t)
	hostsTOML := filepath.Join(t.TempDir(), "hosts.toml")
	writeFile(t, hostsTOML, fmt.Sprintf(`[[host]]
name = "gpu1"
address = "127.0.0.1"
port = %[1]d
group = "gpu"

[[host]]
name = "stor1"
address = "127.0.0.1"
port = %[1]d
group = "storage"
risk = "critical"
`, closed), 0o600)
	h := New(t, inventoryEnv(remote.SSHConfigNone, hostsTOML))
	cachePath := filepath.Join(h.AdhocHome, "state", remote.HostsCacheName)
	h.WaitState(func(s rpc.Snapshot) bool { return probed(s, "gpu1", "stor1") }, 20*time.Second)
	h.WaitFor("the hosts cache", 10*time.Second, func() bool {
		c, err := remote.ReadHostsCache(cachePath)
		if err != nil {
			return false
		}
		_, ok1 := remote.FindHost(c.Hosts, "gpu1")
		for _, x := range c.Hosts {
			if x.Name == "stor1" && x.IsCritical() && ok1 {
				return true
			}
		}
		return false
	})

	id := h.NewSession("guarded")
	h.WaitSession(id, 10*time.Second, func(v rpc.SessionView) bool { return v.State == "idle" })
	decLog := h.FakeLog + ".decisions"
	waitDecisions := func(n int) []decision {
		t.Helper()
		var ds []decision
		h.WaitFor(fmt.Sprintf("%d guard decisions", n), 15*time.Second, func() bool {
			ds = readDecisions(t, decLog)
			return len(ds) >= n
		})
		return ds
	}

	// A destructive command on gpu1: the guard asks, the session waits on
	// the permission dialog showing the reason; "n" refuses.
	h.SessionLine(id, `/fake bash ssh gpu1 'rm -rf /data'`)
	ds := waitDecisions(1)
	if d := ds[0]; d.Decision != "ask" || d.Command != `ssh gpu1 'rm -rf /data'` || d.AdhocSid != id ||
		!strings.Contains(d.Reason, "gpu1") || !strings.Contains(d.Reason, "rm -rf") {
		t.Errorf("decision = %+v, want ask naming gpu1 and rm -rf", d)
	}
	h.WaitSession(id, 10*time.Second, func(v rpc.SessionView) bool { return v.State == "needs_input" })
	pane := h.sessionPaneID(id)
	h.WaitFor("the permission dialog with the guard's reason", 5*time.Second, func() bool {
		s := h.PaneScreen(pane)
		return strings.Contains(s, "Hook PreToolUse:Bash requires confirmation") &&
			strings.Contains(s, `dangerous pattern "rm -rf"`) && strings.Contains(s, "Do you want to proceed?")
	})
	h.SessionLine(id, "n")
	h.WaitSession(id, 10*time.Second, func(v rpc.SessionView) bool { return v.State != "needs_input" })

	// Anything but read-only on a critical host asks.
	h.SessionLine(id, `/fake bash ssh stor1 touch /tmp/x`)
	ds = waitDecisions(2)
	if d := ds[1]; d.Decision != "ask" || !strings.Contains(d.Reason, "stor1") {
		t.Errorf("critical host decision = %+v, want ask", d)
	}
	h.WaitSession(id, 10*time.Second, func(v rpc.SessionView) bool { return v.State == "needs_input" })
	h.SessionLine(id, "n")
	h.WaitSession(id, 10*time.Second, func(v rpc.SessionView) bool { return v.State != "needs_input" })

	// Read-only remote and local destructive commands: no objection (the
	// hook prints nothing, the normal permission flow applies).
	h.SessionLine(id, `/fake bash ssh stor1 ceph status`)
	h.SessionLine(id, `/fake bash ssh gpu1 uptime`)
	h.SessionLine(id, `/fake bash rm -rf ./build`)
	ds = waitDecisions(5)
	for _, d := range ds[2:5] {
		if d.Decision != "" {
			t.Errorf("decision for %q = %q (%s), want none", d.Command, d.Decision, d.Reason)
		}
	}
	h.WaitSession(id, 10*time.Second, func(v rpc.SessionView) bool { return v.State != "needs_input" && v.State != "working" })

	// A stale cache is not trusted: the hook reads the inventory from the
	// files the session's environment names, so stor1 is still critical.
	// It leaves the cache to the daemon (v0.11.3), which writes it again
	// at a probe round (checked at the end of the test).
	writeFile(t, cachePath, `{"version":1,"written":"2020-01-01T00:00:00Z","hosts":[]}`+"\n", 0o600)
	h.SessionLine(id, `/fake bash ssh stor1 touch /tmp/y`)
	ds = waitDecisions(6)
	if d := ds[5]; d.Decision != "ask" || !strings.Contains(d.Reason, "stor1") {
		t.Errorf("decision with a stale cache = %+v, want ask", d)
	}
	h.WaitSession(id, 10*time.Second, func(v rpc.SessionView) bool { return v.State == "needs_input" })
	h.SessionLine(id, "n")

	// Unattended (a flow worker, no one to answer): the same call is
	// denied. fakeclaude runs outside tmux with the installed plugin and
	// reads its input from a pipe.
	unLog := filepath.Join(h.Root, "unattended.log")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, FakeBin(), "--session-id", "0b6f7d2e-5c1a-4e8b-9d3f-2a1b0c9d8e7f")
	cmd.Dir = h.Work
	cmd.Env = append(h.Env(),
		"ADHOC_FLOW=e2e-flow",
		"CLAUDE_CODE_PLUGIN_DIRS="+filepath.Join(h.AdhocHome, "data", "plugin"),
		"FAKECLAUDE_LOG="+unLog)
	cmd.Stdin = strings.NewReader("/fake bash ssh gpu1 'rm -rf /data'\n/fake bash rm -rf ./build\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("unattended fakeclaude: %v\n%s", err, out)
	}
	un := readDecisions(t, unLog+".decisions")
	if len(un) != 2 || un[0].Decision != "deny" || !strings.Contains(un[0].Reason, "gpu1") || un[1].Decision != "" {
		t.Errorf("unattended decisions = %+v, want deny then none", un)
	}

	// The daemon alone brings the cache back.
	h.WaitFor("the daemon to write the hosts cache again", 60*time.Second, func() bool {
		c, err := remote.ReadHostsCache(cachePath)
		return err == nil && len(c.Hosts) == 2 && time.Since(c.Written) < time.Minute
	})
}
