package remote

import (
	"bufio"
	"context"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestSSHConfigMatchesOpenSSH cross-checks the resolver against the real
// OpenSSH client: `ssh -G -F <tmp config> <alias>` prints the effective
// configuration without connecting anywhere. Includes are absolute so ssh
// never looks into the real ~/.ssh, and there is no Match exec.
func TestSSHConfigMatchesOpenSSH(t *testing.T) {
	sshBin, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("ssh client not installed")
	}
	dir := t.TempDir()
	writeFile(t, dir, "inc/a.conf", `
Host incl1
  HostName 10.2.0.1
  Port 2201
Host gpu*
  User gpu-user
`)
	cfg := writeFile(t, dir, "config", `
Include `+filepath.Join(dir, "inc", "*.conf")+`

Host gpu1 gpu2
  HostName %h.cluster.example
  Port 2022
Host gpu2
  User override-ignored
  ProxyJump jump1
Match host gpu1 user nobody-matches-this
  Port 9999
Host sw-* !sw-excluded
  User netadmin
Host sw-core sw-excluded
  HostName 172.16.0.1
Host jump1
  HostName jump.example
Host *
  Port 2200
  User default-user
`)
	sc, err := parseSSHConfig(cfg, dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, alias := range sc.aliases {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		cmd := exec.CommandContext(ctx, sshBin, "-G", "-F", cfg, alias)
		cmd.Env = []string{"HOME=" + dir, "PATH=/usr/bin:/bin"}
		out, err := cmd.Output()
		cancel()
		if err != nil {
			t.Fatalf("ssh -G %s: %v", alias, err)
		}
		g := map[string]string{}
		lines := bufio.NewScanner(strings.NewReader(string(out)))
		for lines.Scan() {
			k, v, _ := strings.Cut(lines.Text(), " ")
			if _, dup := g[k]; !dup {
				g[k] = v
			}
		}

		var h Host
		h.Name = alias
		applySSHOpts(&h, sc.resolve(alias))
		if !strings.EqualFold(h.Address, g["hostname"]) {
			t.Errorf("%s: hostname %q, ssh says %q", alias, h.Address, g["hostname"])
		}
		if strconv.Itoa(h.Port) != g["port"] {
			t.Errorf("%s: port %d, ssh says %s", alias, h.Port, g["port"])
		}
		if h.User != g["user"] {
			t.Errorf("%s: user %q, ssh says %q", alias, h.User, g["user"])
		}
		wantJump := g["proxyjump"]
		if h.Proxy != wantJump {
			t.Errorf("%s: proxy %q, ssh says %q", alias, h.Proxy, wantJump)
		}
	}
}
