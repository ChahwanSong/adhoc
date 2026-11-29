package sshloop

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// A reconnect rebuilds the ssh command (Refresh), so a fixed hosts.toml
// applies without reopening the window.
func TestRunRefreshesArgvOnReconnect(t *testing.T) {
	dir := t.TempDir()
	ssh := filepath.Join(dir, "ssh")
	writeScript(t, ssh, `echo "argv $*"; exit 255`+"\n")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	go func() {
		defer w.Close()
		w.WriteString("\n")
		time.Sleep(50 * time.Millisecond)
		w.WriteString("q\n")
	}()
	out := &syncBuffer{}
	refreshed := 0
	err = Run(context.Background(), Config{
		Host: "gpu1", Argv: []string{ssh, "old", "--", "gpu1"}, In: r, Out: out,
		Refresh: func() ([]string, error) {
			refreshed++
			return []string{ssh, "new", "--", "gpu1"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	text := out.String()
	if refreshed != 1 || !strings.Contains(text, "argv old -- gpu1") || !strings.Contains(text, "argv new -- gpu1") {
		t.Errorf("refreshed %d times; output:\n%s", refreshed, text)
	}
	if !strings.Contains(text, "ssh exited 255 (connection or login failed)") {
		t.Errorf("exit 255 not explained:\n%s", text)
	}
}

// Prepare reads remote.control_persist and remote.auto_reconnect, and its
// Refresh re-reads hosts.toml.
func TestPrepareConfigAndRefresh(t *testing.T) {
	root := t.TempDir()
	cfg := filepath.Join(root, "ssh_config")
	hosts := filepath.Join(root, "hosts.toml")
	write := func(p, s string) {
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(cfg, "Host gpu1\n")
	write(hosts, "[[host]]\nname = \"gpu1\"\naddress = \"127.0.0.2\"\n")
	home := filepath.Join(root, "h")
	if err := os.MkdirAll(filepath.Join(home, "config"), 0o700); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(home, "config", "config.toml"), "[remote]\ncontrol_persist = \"30s\"\nauto_reconnect = \"5s\"\n")
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	writeScript(t, filepath.Join(bin, "ssh"), "exit 0\n")
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	vars := map[string]string{"HOME": root, "ADHOC_HOME": home, "ADHOC_SSH_CONFIG": cfg, "ADHOC_HOSTS": hosts,
		"XDG_RUNTIME_DIR": filepath.Join(root, "run")}
	c, err := Prepare("gpu1", func(k string) string { return vars[k] })
	if err != nil {
		t.Fatal(err)
	}
	if c.AutoReconnect != 5*time.Second {
		t.Errorf("AutoReconnect = %s", c.AutoReconnect)
	}
	if !slices.Contains(c.Argv, "HostName=127.0.0.2") {
		t.Errorf("argv %q", c.Argv)
	}
	if slices.Contains(c.Argv, "ControlMaster=auto") && !slices.Contains(c.Argv, "ControlPersist=30s") {
		t.Errorf("control_persist not applied: %q", c.Argv)
	}
	write(hosts, "[[host]]\nname = \"gpu1\"\naddress = \"127.0.0.3\"\n")
	argv, err := c.Refresh()
	if err != nil || !slices.Contains(argv, "HostName=127.0.0.3") {
		t.Errorf("Refresh = %q, %v", argv, err)
	}
}
