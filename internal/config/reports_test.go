package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestReportsConfig(t *testing.T) {
	if d := Default(); d.Reports.Port != DefaultReportsPort || len(d.Reports.Dirs) != 0 {
		t.Fatalf("default reports = %+v", d.Reports)
	}
	cases := []struct {
		name, body string
		port       int
		dirs       []string
		warn       bool
	}{
		{"unset", "[ui]\ntheme = \"nord\"\n", DefaultReportsPort, nil, false},
		{"set", "[reports]\ndirs = [\"~/r\", \"/srv/reports\"]\nport = 8080\n", 8080, []string{"~/r", "/srv/reports"}, false},
		{"ephemeral", "[reports]\nport = 0\n", 0, nil, false},
		{"bad port", "[reports]\nport = 70000\n", DefaultReportsPort, nil, true},
		{"negative", "[reports]\nport = -1\n", DefaultReportsPort, nil, true},
	}
	for _, c := range cases {
		path := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(path, []byte(c.body), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if cfg.Reports.Port != c.port || !slices.Equal(cfg.Reports.Dirs, c.dirs) {
			t.Errorf("%s: reports = %+v, want port %d dirs %v", c.name, cfg.Reports, c.port, c.dirs)
		}
		warned := slices.ContainsFunc(cfg.Warnings, func(w string) bool { return strings.Contains(w, "reports.port") })
		if warned != c.warn {
			t.Errorf("%s: warnings %v, want reports.port warning %v", c.name, cfg.Warnings, c.warn)
		}
	}
}
