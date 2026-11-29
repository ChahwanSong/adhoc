package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// read_only prefixes that run other commands are dropped with a warning
// ([guard] and [remote.vendors]); control_persist "0" (forever to ssh)
// becomes "no"; sub-second auto_reconnect values are refused.
func TestRemoteConfigCannotWeaken(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	body := `
[guard]
read_only = ["mycheck", "sudo", "/usr/bin/env x"]

[remote]
control_persist = "0"
auto_reconnect = "200ms"

[remote.vendors.arista]
read_only = ["bash timeout 5 cat", "dir", "run bash"]
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(cfg.Guard.ReadOnly, []string{"mycheck"}) {
		t.Errorf("guard read_only = %q", cfg.Guard.ReadOnly)
	}
	if got := cfg.Remote.Vendors["arista"].ReadOnly; !slices.Equal(got, []string{"dir"}) {
		t.Errorf("arista read_only = %q", got)
	}
	if cfg.Remote.ControlPersist != "no" {
		t.Errorf("control_persist = %q", cfg.Remote.ControlPersist)
	}
	if cfg.Remote.AutoReconnect != "" {
		t.Errorf("auto_reconnect = %q", cfg.Remote.AutoReconnect)
	}
	all := strings.Join(cfg.Warnings, "\n")
	for _, want := range []string{`"sudo"`, `"/usr/bin/env x"`, `"bash timeout 5 cat"`, `"run bash"`, "control_persist", "auto_reconnect"} {
		if !strings.Contains(all, want) {
			t.Errorf("warnings lack %s:\n%s", want, all)
		}
	}
	for _, p := range []string{"show", "kubectl get", "ceph -s"} {
		if UnsafeReadOnly(p) {
			t.Errorf("UnsafeReadOnly(%q)", p)
		}
	}
}
