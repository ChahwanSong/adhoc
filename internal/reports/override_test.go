package reports

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestOpenerOverride: ADHOC_OPENER replaces the detected opener (absolute
// paths only) and OpenArgv reports what it ran.
func TestOpenerOverride(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if o := NewOpenerEnv(env(map[string]string{EnvOpener: "relative/opener"})); o.Override != "" {
		t.Errorf("relative override accepted: %q", o.Override)
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "opened")
	script := filepath.Join(dir, "opener.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf '%s\\n' \"$1\" >> "+log+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	o := NewOpenerEnv(env(map[string]string{EnvOpener: script}))
	if o.Override != script {
		t.Fatalf("Override = %q, want %q", o.Override, script)
	}
	target := filepath.Join(dir, "r.html")
	argv, err := o.OpenArgv(context.Background(), target)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(argv, []string{script, target}) {
		t.Errorf("argv = %q", argv)
	}
	b, err := os.ReadFile(log)
	if err != nil || strings.TrimSpace(string(b)) != target {
		t.Errorf("opener saw %q, %v", b, err)
	}
	// The override still refuses targets that are not absolute paths or
	// loopback URLs.
	if _, err := o.Command(context.Background(), "-rf"); err == nil {
		t.Error("relative target accepted")
	}
}
