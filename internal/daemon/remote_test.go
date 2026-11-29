package daemon

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/remote"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/tmux"
)

// Every inventory in these tests points at 127.0.0.1 only; the daemon
// reads it through ADHOC_SSH_CONFIG / ADHOC_HOSTS (never ~/.ssh), and ssh
// is a fake script on PATH.

// remoteFixture is a temp inventory plus a fake ssh.
type remoteFixture struct {
	dir       string
	sshConfig string
	hostsTOML string
	bin       string // directory holding the fake ssh
}

// fakeSSH prints its argv and a prompt, echoes lines, and exits on
// "exit" (0) or "drop" (255, a lost connection).
const fakeSSH = `#!/bin/sh
echo "fake-ssh $*"
printf 'remote$ '
while IFS= read -r line; do
  case "$line" in
    exit) exit 0 ;;
    drop) exit 255 ;;
  esac
  echo "ran: $line"
  printf 'remote$ '
done
exit 0
`

// withRemote makes the daemon and the panes read the fixture's inventory
// and find the fake ssh first on PATH; the hosts loop probes every probe.
func withRemote(f *remoteFixture, probe time.Duration) envOpt {
	return func(e *testEnv, vars map[string]string) {
		vars[remote.EnvSSHConfig] = f.sshConfig
		vars[remote.EnvHosts] = f.hostsTOML
		vars["PATH"] = f.bin + ":" + os.Getenv("PATH")
		// tmux gives new windows the environment of the client that asks
		// for them, here this process (the in-process daemon's tmux calls).
		e.t.Setenv("PATH", vars["PATH"])
		prev := e.beforeRun
		e.beforeRun = func(d *Daemon) {
			if prev != nil {
				prev(d)
			}
			d.getenv = func(k string) string { return vars[k] }
			d.hosts.interval = probe
			d.hosts.statEvery = 100 * time.Millisecond
			d.hosts.timeout = time.Second
		}
	}
}

func newRemoteFixture(t *testing.T, sshConfig, hostsTOML string) *remoteFixture {
	t.Helper()
	dir := t.TempDir()
	f := &remoteFixture{
		dir:       dir,
		sshConfig: filepath.Join(dir, "ssh_config"),
		hostsTOML: filepath.Join(dir, "hosts.toml"),
		bin:       filepath.Join(dir, "bin"),
	}
	if err := os.MkdirAll(f.bin, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(f.bin, "ssh"), fakeSSH, 0o755)
	writeFile(t, f.sshConfig, sshConfig, 0o600)
	writeFile(t, f.hostsTOML, hostsTOML, 0o600)
	return f
}

func writeFile(t *testing.T, path, data string, mode os.FileMode) {
	t.Helper()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

// listener accepts and closes TCP connections on 127.0.0.1 until the test
// ends; it returns the port.
func listener(t *testing.T) int {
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

// closedPort is a 127.0.0.1 port nothing listens on (connections are
// refused).
func closedPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	return port
}

func hostView(s rpc.Snapshot, name string) (rpc.HostView, bool) {
	for _, h := range s.Hosts {
		if h.Name == name {
			return h, true
		}
	}
	return rpc.HostView{}, false
}

// TestHostsSnapshotAndCache: the inventory (ssh config + hosts.toml) is
// in the snapshot with TCP reachability (a local listener is up, a closed
// port is down), the guard's hosts cache is written, an edited hosts.toml
// is picked up from its mtime, and a broken one keeps the last good
// inventory (and cache) with the error shown.
func TestHostsSnapshotAndCache(t *testing.T) {
	up, down := listener(t), closedPort(t)
	f := newRemoteFixture(t,
		fmt.Sprintf("Host up1\n  HostName 127.0.0.1\n  Port %d\nHost down1\n  HostName 127.0.0.1\n  Port %d\nHost *\n  User nobody\n", up, down),
		fmt.Sprintf("[groups.storage]\ndescription = \"Ceph \\u001b[31mcluster\"\n\n[[host]]\nname = \"crit1\"\naddress = \"127.0.0.1\"\nport = %d\ngroup = \"storage\"\nrisk = \"critical\"\ntags = [\"ceph\"]\n", up))
	e := newEnv(t, withRemote(f, 300*time.Millisecond))
	e.startDaemon()

	s := e.waitState("three probed hosts", 10*time.Second, func(s rpc.Snapshot) bool {
		if len(s.Hosts) != 3 {
			return false
		}
		for _, h := range s.Hosts {
			if h.Reach == nil {
				return false
			}
		}
		return true
	})
	u, _ := hostView(s, "up1")
	d, _ := hostView(s, "down1")
	c, _ := hostView(s, "crit1")
	if !u.Reach.OK || u.Group != remote.GroupSSHConfig || u.Type != remote.TypeLinux || u.Port != up {
		t.Errorf("up1 = %+v reach %+v", u, u.Reach)
	}
	if d.Reach.OK || d.Reach.Err != remote.ReachRefused {
		t.Errorf("down1 reach = %+v", d.Reach)
	}
	if !c.Reach.OK || c.Risk != remote.RiskCritical || c.Group != "storage" || len(c.Tags) != 1 {
		t.Errorf("crit1 = %+v", c)
	}
	if s.Hosts[0].Name != "crit1" || s.Hosts[len(s.Hosts)-1].Group != remote.GroupSSHConfig {
		t.Errorf("hosts not sorted by group with ssh-config last: %+v", s.Hosts)
	}
	var desc string
	for _, g := range s.HostGroups {
		if g.Name == "storage" {
			desc = g.Description
		}
	}
	if desc != "Ceph [31mcluster" {
		t.Errorf("group description = %q (control characters must be gone)", desc)
	}

	cacheFile := remote.HostsCacheFile(e.p.StateDir)
	cache, err := remote.ReadHostsCache(cacheFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(cache.Hosts) != 3 {
		t.Fatalf("cache hosts = %+v", cache.Hosts)
	}
	if st, err := os.Stat(cacheFile); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("cache mode = %v (%v)", st.Mode(), err)
	}

	// An edit is picked up from the file's mtime.
	writeFile(t, f.hostsTOML, fmt.Sprintf("[[host]]\nname = \"crit1\"\naddress = \"127.0.0.1\"\nport = %d\ngroup = \"storage\"\nrisk = \"critical\"\n\n[[host]]\nname = \"new1\"\naddress = \"127.0.0.1\"\nport = %d\ngroup = \"gpu\"\n", up, up), 0o600)
	e.waitState("new1 probed", 10*time.Second, func(s rpc.Snapshot) bool {
		h, ok := hostView(s, "new1")
		return ok && h.Reach != nil && h.Reach.OK
	})
	waitFor(t, 5*time.Second, "cache with new1", func() bool {
		c, err := remote.ReadHostsCache(cacheFile)
		return err == nil && len(c.Hosts) == 4
	})

	// A typo keeps the last good inventory and says why.
	writeFile(t, f.hostsTOML, "[[host]]\nname = \"crit1\"\nrisk = \"critcal\"\n", 0o600)
	s = e.waitState("inventory error", 10*time.Second, func(s rpc.Snapshot) bool { return s.HostsErr != "" })
	if len(s.Hosts) != 4 || !strings.Contains(s.HostsErr, "critcal") {
		t.Errorf("after a broken hosts.toml: %d hosts, error %q", len(s.Hosts), s.HostsErr)
	}
	if c, err := remote.ReadHostsCache(cacheFile); err != nil || len(c.Hosts) != 4 {
		t.Errorf("cache after a broken hosts.toml: %+v, %v", c.Hosts, err)
	}
	e.mustCall(rpc.MethodHostsRefresh, nil, nil)
}

// TestHostsProbeRoundStreams: hosts probed early in a round are in the
// snapshot while the round still waits on a host that drops SYNs.
func TestHostsProbeRoundStreams(t *testing.T) {
	f := newRemoteFixture(t, "Host up1\n  HostName 127.0.0.1\nHost slow1\n  HostName 127.0.0.1\n", "")
	e := newEnv(t, withRemote(f, time.Hour))
	release := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	prev := e.beforeRun
	e.beforeRun = func(d *Daemon) {
		prev(d)
		d.hosts.flushEvery = 20 * time.Millisecond
		d.hosts.probe = func(ctx context.Context, hosts []remote.Host, _ int, _ time.Duration, each func(string, remote.Reach)) map[string]remote.Reach {
			up := remote.Reach{OK: true, Latency: time.Millisecond, At: time.Now()}
			each("up1", up)
			select {
			case <-release:
			case <-ctx.Done():
				return map[string]remote.Reach{"up1": up, "slow1": {Err: remote.ReachCanceled, At: time.Now()}}
			}
			slow := remote.Reach{Err: remote.ReachTimeout, Latency: time.Second, At: time.Now()}
			each("slow1", slow)
			return map[string]remote.Reach{"up1": up, "slow1": slow}
		}
	}
	e.startDaemon()
	s := e.waitState("up1 reachable mid-round", 10*time.Second, func(s rpc.Snapshot) bool {
		h, ok := hostView(s, "up1")
		return ok && h.Reach != nil && h.Reach.OK
	})
	if h, _ := hostView(s, "slow1"); h.Reach != nil {
		t.Errorf("slow1 has a result before its dial ended: %+v", h.Reach)
	}
	close(release)
	e.waitState("slow1 timed out", 10*time.Second, func(s rpc.Snapshot) bool {
		h, ok := hostView(s, "slow1")
		return ok && h.Reach != nil && h.Reach.Err == remote.ReachTimeout
	})
}

// TestFocusHostsTab: focus hosts selects the sidebar and names the tab in
// the snapshot with a new TabSeq.
func TestFocusHostsTab(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	e.mustCall(rpc.MethodUIFocus, rpc.FocusParams{Target: rpc.FocusSlot}, nil)
	before := e.state().TabSeq
	e.mustCall(rpc.MethodUIFocus, rpc.FocusParams{Target: rpc.FocusHosts}, nil)
	s := e.state()
	if s.Tab != rpc.TabHosts || s.TabSeq != before+1 || s.Focus != rpc.FocusSidebar {
		t.Errorf("after focus hosts: tab %q seq %d (was %d) focus %q", s.Tab, s.TabSeq, before, s.Focus)
	}
	e.mustCall(rpc.MethodUIFocus, rpc.FocusParams{Target: rpc.FocusSessions}, nil)
	if s := e.state(); s.Tab != rpc.TabSessions || s.TabSeq != before+2 {
		t.Errorf("after focus sessions: tab %q seq %d", s.Tab, s.TabSeq)
	}
}

func (e *testEnv) capture(pane string) string {
	e.t.Helper()
	out, err := e.tm.Run(context.Background(), "capture-pane", "-p", "-J", "-t", pane)
	if err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *testEnv) sshPane(host string) (tmux.Pane, bool) {
	e.t.Helper()
	for _, p := range e.panes() {
		if p.SID == rpc.SSHPrefix+host {
			return p, true
		}
	}
	return tmux.Pane{}, false
}

func (e *testEnv) sendKeys(pane string, keys ...string) {
	e.t.Helper()
	if _, err := e.tm.Run(context.Background(), append([]string{"send-keys", "-t", pane}, keys...)...); err != nil {
		e.t.Fatal(err)
	}
}

// waitUntil polls cond for up to d.
func waitUntil(d time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(25 * time.Millisecond)
	}
	return true
}

func sshState(host, want string) func(rpc.Snapshot) bool {
	return func(s rpc.Snapshot) bool {
		h, ok := hostView(s, host)
		return ok && h.SSH == want
	}
}

// sshRunning is true while ssh runs in host's window: "connected", or
// "connecting" once the host's probe failed (the fixture's port 1 refuses
// the probe while the fake ssh runs on).
func sshRunning(host string) func(rpc.Snapshot) bool {
	return func(s rpc.Snapshot) bool {
		h, ok := hostView(s, host)
		return ok && (h.SSH == rpc.SSHConnected || h.SSH == rpc.SSHConnecting)
	}
}

// TestSSHWindow: ssh.open runs `adhoc ssh-loop` (with ssh a fake) in a
// hidden window shown in the slot; its state follows the pane (connected
// while ssh runs, disconnected at the reconnect prompt); Enter reconnects,
// q closes the window and gives the slot back to the placeholder; a second
// open shows the same window; ssh.close and a dead ssh-loop also close it.
func TestSSHWindow(t *testing.T) {
	f := newRemoteFixture(t, "Host gpu1\n  HostName 127.0.0.1\n  Port 1\n", "")
	e := newEnv(t, withRemote(f, time.Hour))
	e.startDaemon()
	e.waitState("gpu1 in the inventory", 10*time.Second, func(s rpc.Snapshot) bool { _, ok := hostView(s, "gpu1"); return ok })

	e.mustCall(rpc.MethodSSHOpen, rpc.SSHParams{Host: "gpu1"}, nil)
	s := e.waitState("gpu1 connected and shown", 10*time.Second, func(s rpc.Snapshot) bool {
		return s.ShownSSH == "gpu1" && sshRunning("gpu1")(s)
	})
	if s.Shown != "" {
		t.Errorf("Shown = %q while an SSH window is in the slot", s.Shown)
	}
	p, ok := e.sshPane("gpu1")
	if !ok {
		t.Fatal("no ssh pane")
	}
	if got := e.global(tmux.OptShown); got != p.ID {
		t.Errorf("@adhoc_shown = %q, want %s", got, p.ID)
	}
	if !waitUntil(5*time.Second, func() bool { return strings.Contains(e.capture(p.ID), "fake-ssh") }) {
		envOut, _ := e.tm.Run(context.Background(), "show-environment", "-g", "PATH")
		t.Fatalf("no fake ssh output in the window (server %s):\n%s", envOut, e.capture(p.ID))
	}
	out := e.capture(p.ID)
	if !strings.Contains(out, "-F "+f.sshConfig) || !strings.Contains(out, "-- gpu1") || strings.Contains(out, "BatchMode") {
		t.Errorf("ssh argv: %q", out)
	}
	if lbl, _ := e.tm.Run(context.Background(), "show-options", "-pqv", "-t", p.ID, tmux.OptLabel); lbl != "ssh gpu1" {
		t.Errorf("border label = %q", lbl)
	}

	// A lost connection: the prompt, then Enter reconnects.
	e.sendKeys(p.ID, "-l", "drop")
	e.sendKeys(p.ID, "Enter")
	e.waitState("gpu1 disconnected", 10*time.Second, sshState("gpu1", rpc.SSHDisconnected))
	waitFor(t, 5*time.Second, "reconnect prompt", func() bool {
		return strings.Contains(e.capture(p.ID), "disconnected from gpu1: ssh exited 255")
	})
	e.sendKeys(p.ID, "Enter")
	e.waitState("gpu1 reconnected", 10*time.Second, sshRunning("gpu1"))
	waitFor(t, 5*time.Second, "second ssh run", func() bool { return strings.Count(e.capture(p.ID), "fake-ssh ") == 2 })

	// Opening again shows the same window.
	e.mustCall(rpc.MethodUIFocus, rpc.FocusParams{Target: rpc.FocusSidebar}, nil)
	e.mustCall(rpc.MethodSSHOpen, rpc.SSHParams{Host: "gpu1"}, nil)
	if s := e.state(); s.Focus != rpc.FocusSlot || s.ShownSSH != "gpu1" {
		t.Errorf("second open: focus %q shown %q", s.Focus, s.ShownSSH)
	}
	n := 0
	for _, q := range e.panes() {
		if q.SID == rpc.SSHPrefix+"gpu1" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d ssh panes after a second open", n)
	}

	// exit, then q at the prompt closes the window.
	e.sendKeys(p.ID, "-l", "exit")
	e.sendKeys(p.ID, "Enter")
	e.waitState("gpu1 disconnected after exit", 10*time.Second, sshState("gpu1", rpc.SSHDisconnected))
	e.sendKeys(p.ID, "-l", "q")
	s = e.waitState("gpu1 closed", 10*time.Second, func(s rpc.Snapshot) bool {
		h, _ := hostView(s, "gpu1")
		return s.ShownSSH == "" && h.SSH == ""
	})
	if _, ok := e.sshPane("gpu1"); ok {
		t.Error("ssh pane survived q")
	}
	if got, ph := e.global(tmux.OptShown), e.role(tmux.RolePlaceholder).ID; got != ph {
		t.Errorf("@adhoc_shown = %q, want the placeholder %s", got, ph)
	}
	if s.Focus != rpc.FocusSidebar {
		t.Errorf("focus = %q after closing the shown SSH window", s.Focus)
	}

	// ssh.close closes an open window, its name matched ignoring case as
	// ssh.open matches it; closing again says there is no window.
	e.mustCall(rpc.MethodSSHOpen, rpc.SSHParams{Host: "gpu1"}, nil)
	e.waitState("gpu1 reopened", 10*time.Second, sshRunning("gpu1"))
	e.mustCall(rpc.MethodSSHClose, rpc.SSHParams{Host: "GPU1"}, nil)
	e.waitState("gpu1 closed by rpc", 10*time.Second, sshState("gpu1", ""))
	if err := e.call(rpc.MethodSSHClose, rpc.SSHParams{Host: "gpu1"}, nil); err == nil || !strings.Contains(err.Error(), "no SSH window") {
		t.Errorf("closing a closed window: %v", err)
	}

	// A dead ssh-loop (killed from outside) is reaped.
	e.mustCall(rpc.MethodSSHOpen, rpc.SSHParams{Host: "gpu1"}, nil)
	e.waitState("gpu1 open again", 10*time.Second, sshRunning("gpu1"))
	p, _ = e.sshPane("gpu1")
	if err := syscall.Kill(p.PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "dead ssh pane reaped", func() bool { _, ok := e.sshPane("gpu1"); return !ok })

	// Invalid names are refused.
	for _, bad := range []string{"-oProxyCommand=x", "", "a b"} {
		if err := e.call(rpc.MethodSSHOpen, rpc.SSHParams{Host: bad}, nil); err == nil {
			t.Errorf("ssh.open %q succeeded", bad)
		}
	}

	// A host that is not in the inventory still gets a Hosts row while
	// its window is open, in the open-windows group.
	e.mustCall(rpc.MethodSSHOpen, rpc.SSHParams{Host: "typo-host"}, nil)
	s = e.waitState("typo-host row", 10*time.Second, func(s rpc.Snapshot) bool {
		h, ok := hostView(s, "typo-host")
		return ok && h.Group == rpc.GroupOpenWindows && h.SSH != ""
	})
	if !slices.ContainsFunc(s.HostGroups, func(g rpc.HostGroup) bool { return g.Name == rpc.GroupOpenWindows }) {
		t.Errorf("groups %+v lack the open-windows group", s.HostGroups)
	}
	e.mustCall(rpc.MethodSSHClose, rpc.SSHParams{Host: "typo-host"}, nil)
	e.waitState("typo-host row gone", 10*time.Second, func(s rpc.Snapshot) bool { _, ok := hostView(s, "typo-host"); return !ok })
}

func TestParseStatGroups(t *testing.T) {
	stat := "4242 (ad hoc) x) S 1 4242 4242 34816 4250 4194560 0 0"
	pg, tp, ok := parseStatGroups([]byte(stat))
	if !ok || pg != 4242 || tp != 4250 {
		t.Errorf("parseStatGroups = %d %d %v", pg, tp, ok)
	}
	if _, _, ok := parseStatGroups([]byte("garbage")); ok {
		t.Error("garbage parsed")
	}
	// Our own process: tpgid is -1 without a terminal or a real group.
	if pg, _, ok := procGroups(os.Getpid()); !ok || pg != syscall.Getpgrp() {
		t.Errorf("procGroups(self) = %d %v, want %d", pg, ok, syscall.Getpgrp())
	}
}

// TestHostsStateMerge: probe results survive a reload unless the host's
// address, port or proxy changed; notes are cleaned and capped; groups no
// host uses are dropped; an unchanged reload reports no change.
func TestHostsStateMerge(t *testing.T) {
	h := newHostsState()
	a := remote.Host{Name: "a", Address: "10.0.0.1", Port: 22, Group: "g", Type: "linux", Risk: "normal",
		Notes: "x\x1b[2Jy\n" + strings.Repeat("n", 300)}
	b := remote.Host{Name: "b", Address: "10.0.0.2", Port: 22, Group: "g", Type: "linux", Risk: "normal"}
	inv := remote.Inventory{Hosts: []remote.Host{a, b}, Groups: []remote.Group{{Name: "g"}, {Name: "unused"}}}
	if !h.setInventory(inv) {
		t.Fatal("first inventory: no change")
	}
	if h.setInventory(inv) {
		t.Error("same inventory reported a change")
	}
	h.setReach(map[string]remote.Reach{"a": {OK: true}, "b": {OK: true}, "zz": {OK: true}})
	views, groups, _ := h.snapshot()
	if len(views) != 2 || views[0].Reach == nil || !views[0].Reach.OK || len(groups) != 1 {
		t.Fatalf("views %+v groups %+v", views, groups)
	}
	if n := views[0].Notes; strings.ContainsAny(n, "\x1b\n") || len([]rune(n)) != maxHostNotes {
		t.Errorf("notes = %q (%d runes)", n, len([]rune(n)))
	}
	b.Port = 2222
	h.setInventory(remote.Inventory{Hosts: []remote.Host{a, b}})
	views, _, _ = h.snapshot()
	if views[0].Reach == nil || views[1].Reach != nil {
		t.Errorf("after b's port changed: a %+v b %+v", views[0].Reach, views[1].Reach)
	}
	if h.setError("boom") != true || h.setError("boom") {
		t.Error("setError change reporting")
	}
	if !h.setInventory(remote.Inventory{Hosts: []remote.Host{a, b}}) {
		t.Error("clearing the error is a change")
	}
	if _, _, err := h.snapshot(); err != "" {
		t.Errorf("error kept: %q", err)
	}
}
