package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestLoadSuspendIdleAfter: limits.suspend_idle_after (v0.10) defaults to
// 0 (off); a negative value warns and stays off, one below a minute (also
// a bare number, which TOML decodes as nanoseconds) warns and uses 1m.
func TestLoadSuspendIdleAfter(t *testing.T) {
	if d := Default(); d.Limits.SuspendIdleAfter != 0 {
		t.Fatalf("default suspend_idle_after = %v, want 0", d.Limits.SuspendIdleAfter)
	}
	cases := []struct {
		name, body string
		want       time.Duration
		warn       string
	}{
		{"unset", "[limits]\nmax_sessions_warn = 5\n", 0, ""},
		{"zero", "[limits]\nsuspend_idle_after = \"0\"\n", 0, ""},
		{"30m", "[limits]\nsuspend_idle_after = \"30m\"\n", 30 * time.Minute, ""},
		{"negative", "[limits]\nsuspend_idle_after = \"-1m\"\n", 0, "limits.suspend_idle_after -1m0s is negative; using 0 (off)"},
		{"short", "[limits]\nsuspend_idle_after = \"10s\"\n", time.Minute,
			`limits.suspend_idle_after 10s is shorter than 1m (a bare number is nanoseconds: write it like "30m"); using 1m`},
		{"bare", "[limits]\nsuspend_idle_after = 30\n", time.Minute,
			`limits.suspend_idle_after 30ns is shorter than 1m (a bare number is nanoseconds: write it like "30m"); using 1m`},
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
		if cfg.Limits.SuspendIdleAfter != c.want {
			t.Errorf("%s: suspend_idle_after = %v, want %v", c.name, cfg.Limits.SuspendIdleAfter, c.want)
		}
		var got []string
		for _, w := range cfg.Warnings {
			if strings.Contains(w, "suspend_idle_after") {
				got = append(got, w)
			}
		}
		switch {
		case c.warn == "" && len(got) != 0:
			t.Errorf("%s: unexpected warnings %q", c.name, got)
		case c.warn != "" && (len(got) != 1 || got[0] != c.warn):
			t.Errorf("%s: warnings %q, want %q", c.name, got, c.warn)
		}
	}
}
