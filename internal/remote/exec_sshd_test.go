package remote

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const sshdBinary = "/usr/sbin/sshd"

// privateSSHD is an sshd started by the test on 127.0.0.1 with its own host
// key, authorized_keys and pid file, plus a matching client config. It
// never involves the user's ~/.ssh: the client always runs with -F <cfg>
// (no system config), its own known_hosts, IdentitiesOnly and no agent.
type privateSSHD struct {
	dir       string
	port      int
	sshConfig string
	user      string
	pid       int // the listening sshd
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func run(t *testing.T, name string, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, name, args...).CombinedOutput(); err != nil {
		t.Fatalf("%s %q: %v\n%s", name, args, err, out)
	}
}

func startPrivateSSHD(t *testing.T) *privateSSHD {
	t.Helper()
	if testing.Short() {
		t.Skip("starts an sshd")
	}
	for _, bin := range []string{sshdBinary} {
		if _, err := os.Stat(bin); err != nil {
			t.Skipf("%s not available", bin)
		}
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
	s := &privateSSHD{dir: t.TempDir(), port: freePort(t), user: u.Username}
	p := func(name string) string { return filepath.Join(s.dir, name) }
	for _, k := range []string{"hostkey", "id", "otherid", "wronghostkey"} {
		run(t, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "adhoc-test", "-f", p(k))
	}
	pub := func(name string) string {
		b, err := os.ReadFile(p(name + ".pub"))
		if err != nil {
			t.Fatal(err)
		}
		f := strings.Fields(string(b))
		return f[0] + " " + f[1]
	}
	write := func(name, body string) {
		if err := os.WriteFile(p(name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("authorized_keys", pub("id")+"\n")
	write("sshd_config", fmt.Sprintf(`ListenAddress 127.0.0.1:%d
HostKey %s
AuthorizedKeysFile %s
PidFile %s
UsePAM no
StrictModes no
PasswordAuthentication no
KbdInteractiveAuthentication no
PrintMotd no
PrintLastLog no
`, s.port, p("hostkey"), p("authorized_keys"), p("sshd.pid")))
	hostPat := fmt.Sprintf("[127.0.0.1]:%d", s.port)
	write("known_hosts", hostPat+" "+pub("hostkey")+"\n")
	write("known_hosts_wrong", hostPat+" "+pub("wronghostkey")+"\n")
	closed := freePort(t)
	block := func(alias, identity, knownHosts string, port int) string {
		return fmt.Sprintf(`Host %s
  HostName 127.0.0.1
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
`, alias, port, s.user, p(identity), p(knownHosts))
	}
	s.sshConfig = p("ssh_config")
	write("ssh_config", block("t1", "id", "known_hosts", s.port)+
		block("t1-sonic", "id", "known_hosts", s.port)+
		block("t1-badkey", "id", "known_hosts_wrong", s.port)+
		block("t1-nokey", "otherid", "known_hosts", s.port)+
		block("t1-closed", "id", "known_hosts", closed)+
		// A password/OTP-only host as far as BatchMode is concerned: the
		// configured key is not authorized.
		block("t1-otp", "otherid", "known_hosts", s.port))

	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, sshdBinary, "-D", "-e", "-f", p("sshd_config"))
	logf, err := os.Create(p("sshd.log"))
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr = logf, logf
	if err := cmd.Start(); err != nil {
		cancel()
		t.Skipf("cannot start sshd: %v", err)
	}
	s.pid = cmd.Process.Pid
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); logf.Close(); close(done) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("sshd did not exit")
		}
	})
	deadline := time.Now().Add(5 * time.Second)
	for {
		c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", s.port), 200*time.Millisecond)
		if err == nil {
			c.Close()
			break
		}
		select {
		case <-done:
			log, _ := os.ReadFile(p("sshd.log"))
			t.Skipf("sshd exited: %s", log)
		default:
		}
		if time.Now().After(deadline) {
			log, _ := os.ReadFile(p("sshd.log"))
			t.Fatalf("sshd did not listen: %s", log)
		}
		time.Sleep(20 * time.Millisecond)
	}
	return s
}

// closeMasters stops every ControlMaster left in dir (exec's own
// ControlMaster=auto runs leave persistent masters behind).
func closeMasters(t *testing.T, sshConfig, dir string) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), controlSocketPrefix) {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = exec.CommandContext(ctx, "ssh", "-F", sshConfig, "-o", "ControlPath="+filepath.Join(dir, e.Name()), "-O", "exit", "t1").Run()
		cancel()
	}
}

func TestExecRealSSHD(t *testing.T) {
	s := startPrivateSSHD(t)
	ctl := controlDir(t)
	t.Cleanup(func() { closeMasters(t, s.sshConfig, ctl) })
	opts := ExecOpts{SSHConfig: s.sshConfig, ControlDir: ctl, ControlPersist: "60s", Timeout: 20 * time.Second}
	hosts := []Host{
		linuxHost("t1"),
		linuxHost("t1-badkey"),
		linuxHost("t1-nokey"),
		linuxHost("t1-closed"),
		{Name: "t1-sonic", Type: TypeSwitch, Vendor: "sonic", Source: SourceSSHConfig},
	}
	rs := Exec(context.Background(), hosts, `printf 'hello 한글\n'; echo err >&2`, opts)
	m := resultMap(rs)
	if r := m["t1"]; !r.OK() || r.Stdout != "hello 한글\n" || r.Stderr != "err\n" {
		t.Errorf("t1: %+v", r)
	}
	if r := m["t1-badkey"]; r.ErrClass != ExecHostKey {
		t.Errorf("wrong host key: %+v", r)
	}
	if r := m["t1-nokey"]; r.ErrClass != ExecAuth || r.Hint == "" {
		t.Errorf("unauthorized key: %+v", r)
	}
	if r := m["t1-closed"]; r.ErrClass != ExecConnect || !strings.Contains(r.Error, "Connection refused") {
		t.Errorf("closed port: %+v", r)
	}
	// -tt: CRLF from the pty is normalized and the "Shared connection ...
	// closed." notice is dropped.
	if r := m["t1-sonic"]; !r.OK() || r.Stdout != "hello 한글\nerr\n" || r.Stderr != "" {
		t.Errorf("tty host: %+v", r)
	}

	t.Run("exit codes", func(t *testing.T) {
		rs := Exec(context.Background(), []Host{linuxHost("t1")}, "exit 7", opts)
		if r := rs[0]; r.ErrClass != ExecExit || r.ExitCode != 7 {
			t.Errorf("exit 7: %+v", r)
		}
		rs = Exec(context.Background(), []Host{linuxHost("t1")}, "echo nope >&2; exit 255", opts)
		if r := rs[0]; r.ErrClass != ExecExit || r.ExitCode != 255 {
			t.Errorf("remote exit 255: %+v", r)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		o := opts
		o.Timeout = 500 * time.Millisecond
		start := time.Now()
		// The remote sleep outlives the timeout (sshd does not stop a
		// no-pty command when the client goes away); keep it short so it
		// ends soon after the test.
		r := Exec(context.Background(), []Host{linuxHost("t1")}, "sleep 4", o)[0]
		if r.ErrClass != ExecTimeout || time.Since(start) > 4*time.Second {
			t.Errorf("timeout: %+v after %s", r, time.Since(start))
		}
	})

	t.Run("output limit", func(t *testing.T) {
		o := opts
		o.MaxOutput = 100
		r := Exec(context.Background(), []Host{linuxHost("t1")}, "head -c 200000 /dev/zero | tr '\\0' x", o)[0]
		if !r.OK() || !r.Truncated || !strings.HasPrefix(r.Stdout, strings.Repeat("x", 100)+"\n[adhoc: output truncated: first 100 of 200000 bytes") {
			t.Errorf("limit: %+v", r)
		}
	})
}

// TestExecRealSSHDExistingMaster: a host exec cannot log in to by itself
// (BatchMode, no usable key) works once a master connection exists at
// the shared ControlPath, as an adhoc SSH window leaves after the user
// typed a password/OTP.
func TestExecRealSSHDExistingMaster(t *testing.T) {
	s := startPrivateSSHD(t)
	ctl := controlDir(t)
	t.Cleanup(func() { closeMasters(t, s.sshConfig, ctl) })
	opts := ExecOpts{SSHConfig: s.sshConfig, ControlDir: ctl, ControlPersist: "60s", Timeout: 20 * time.Second}
	h := []Host{linuxHost("t1-otp")}

	if r := Exec(context.Background(), h, "echo hi", opts)[0]; r.ErrClass != ExecAuth {
		t.Fatalf("without a master: %+v", r)
	}

	// The "interactive login": same alias and mux options, with a key
	// that works standing in for the password/OTP.
	mux := MuxOptions(ctl, "60s")
	args := append([]string{"-F", s.sshConfig}, mux...)
	args = append(args, "-o", "IdentityFile="+filepath.Join(s.dir, "id"), "-f", "-N", "t1-otp")
	run(t, "ssh", args...)

	r := Exec(context.Background(), h, "echo hi", opts)[0]
	if !r.OK() || r.Stdout != "hi\n" {
		t.Fatalf("with a master: %+v", r)
	}
}
