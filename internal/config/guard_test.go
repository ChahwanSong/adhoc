package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestLoadGuard(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	data := `
[guard]
disable = [" Reboot ", ""]
allow = ['^systemctl restart docker$', '(']
read_only = ["MyCheck", "kubectl   get"]
critical_services = ["myapp*", "  "]

[[guard.patterns]]
name = "drop database"
regexp = '(?i)drop\s+database'
target = "Linux"

[[guard.patterns]]
regexp = 'ztp\b'

[[guard.patterns]]
name = "broken"
regexp = '['

[[guard.patterns]]
name = "empty"
`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	g := cfg.Guard
	if want := []string{"reboot"}; !reflect.DeepEqual(g.Disable, want) {
		t.Errorf("Disable = %q, want %q", g.Disable, want)
	}
	if want := []string{`^systemctl restart docker$`}; !reflect.DeepEqual(g.Allow, want) {
		t.Errorf("Allow = %q, want %q", g.Allow, want)
	}
	if want := []string{"mycheck", "kubectl get"}; !reflect.DeepEqual(g.ReadOnly, want) {
		t.Errorf("ReadOnly = %q, want %q", g.ReadOnly, want)
	}
	if want := []string{"myapp*"}; !reflect.DeepEqual(g.CriticalServices, want) {
		t.Errorf("CriticalServices = %q, want %q", g.CriticalServices, want)
	}
	want := []GuardPattern{
		{Name: "drop database", Regexp: `(?i)drop\s+database`, Target: GuardTargetLinux},
		{Name: `ztp\b`, Regexp: `ztp\b`, Target: GuardTargetAll},
	}
	if !reflect.DeepEqual(g.Patterns, want) {
		t.Errorf("Patterns = %+v, want %+v", g.Patterns, want)
	}
	joined := strings.Join(cfg.Warnings, "\n")
	for _, w := range []string{"allow", "#3", "#4"} {
		if !strings.Contains(joined, w) {
			t.Errorf("warnings %q lack %q", cfg.Warnings, w)
		}
	}
	if len(cfg.Warnings) != 3 {
		t.Errorf("warnings = %q, want 3", cfg.Warnings)
	}
}

func TestLoadGuardDefault(t *testing.T) {
	cfg, err := Load(filepath.Join(t.TempDir(), "missing.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg.Guard, Guard{}) {
		t.Errorf("default Guard = %+v, want zero", cfg.Guard)
	}
}

func TestLoadGuardWrongType(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[guard]\ndisable = \"reboot\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Error("Load accepted guard.disable as a string")
	}
}
