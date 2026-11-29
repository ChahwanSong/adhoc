package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRemoteSection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	body := `
[remote]
control_persist = "30m"
auto_reconnect = "5s"

[remote.vendors.DellOS10]
no_paging = "terminal  length 0"
read_only = ["Show", "ping"]
error_markers = ["% Error", " "]
dangerous = [{ name = "write memory", regexp = '(?i)^\s*wr(ite)?\s+mem' }, { regexp = '(' }]

[remote.vendors."bad name"]
read_only = ["x"]
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	r := cfg.Remote
	if r.ControlPersist != "30m" || r.AutoReconnectDuration() != 5*time.Second {
		t.Errorf("remote = %+v", r)
	}
	v, ok := r.Vendors["dellos10"]
	if !ok || v.NoPaging == nil || *v.NoPaging != "terminal length 0" || len(v.Dangerous) != 1 ||
		v.Dangerous[0].Name != "write memory" || len(v.ErrorMarkers) != 1 || v.ReadOnly[0] != "show" {
		t.Errorf("vendor = %+v", v)
	}
	if _, ok := r.Vendors["bad name"]; ok {
		t.Error("invalid vendor name kept")
	}
	joined := strings.Join(cfg.Warnings, "\n")
	for _, want := range []string{"dangerous #2", "invalid vendor name"} {
		if !strings.Contains(joined, want) {
			t.Errorf("warnings lack %q: %q", want, cfg.Warnings)
		}
	}

	if err := os.WriteFile(path, []byte("[remote]\ncontrol_persist = \"1 0m\"\nauto_reconnect = \"2h\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, _ = Load(path)
	if cfg.Remote.ControlPersist != "" || cfg.Remote.AutoReconnect != "" || len(cfg.Warnings) != 2 {
		t.Errorf("bad values kept: %+v %q", cfg.Remote, cfg.Warnings)
	}
}
