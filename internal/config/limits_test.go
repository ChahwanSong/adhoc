package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLimitsConfig(t *testing.T) {
	if d := Default(); d.Limits.MaxSessionsWarn != DefaultMaxSessionsWarn || DefaultMaxSessionsWarn != 20 {
		t.Fatalf("default limits = %+v", d.Limits)
	}
	cases := []struct {
		name, body string
		want       int
		warn       bool
	}{
		{"unset", "[ui]\ntheme = \"nord\"\n", DefaultMaxSessionsWarn, false},
		{"set", "[limits]\nmax_sessions_warn = 30\n", 30, false},
		{"off", "[limits]\nmax_sessions_warn = 0\n", 0, false},
		{"negative", "[limits]\nmax_sessions_warn = -3\n", DefaultMaxSessionsWarn, true},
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
		if cfg.Limits.MaxSessionsWarn != c.want {
			t.Errorf("%s: max_sessions_warn = %d, want %d", c.name, cfg.Limits.MaxSessionsWarn, c.want)
		}
		warned := slices.ContainsFunc(cfg.Warnings, func(w string) bool { return strings.Contains(w, "limits.max_sessions_warn") })
		if warned != c.warn {
			t.Errorf("%s: warnings %v, want max_sessions_warn warning %v", c.name, cfg.Warnings, c.warn)
		}
	}
}
