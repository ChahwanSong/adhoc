package orchestrate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestLoad covers orchestration.protocol_file: no file is the default; a
// file's text is substituted; a missing, empty or oversized file falls
// back to the default with an error to warn about.
func TestLoad(t *testing.T) {
	def := Protocol(4, "")
	if got, err := Load(4, ""); err != nil || got != def {
		t.Fatalf("Load(no file) = %q, %v", got, err)
	}

	dir := t.TempDir()
	custom := filepath.Join(dir, "orch.txt")
	if err := os.WriteFile(custom, []byte("\nUse {{roles}}; at most {{max_parallel}} at once.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Load(4, custom)
	if err != nil {
		t.Fatalf("Load(custom): %v", err)
	}
	if want := "Use " + strings.Join(Roles(), ", ") + "; at most 4 at once."; got != want {
		t.Errorf("Load(custom) = %q, want %q", got, want)
	}

	empty := filepath.Join(dir, "empty.txt")
	big := filepath.Join(dir, "big.txt")
	if err := os.WriteFile(empty, []byte(" \n\t"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Hangul counts by characters, not bytes: 9999 runes pass, 10000 do not.
	if err := os.WriteFile(big, []byte(strings.Repeat("가", MaxContextLen)), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(dir, "missing.txt"), empty, big} {
		got, err := Load(4, path)
		if err == nil || got != def {
			t.Errorf("Load(%s) = %.40q, %v; want the default and an error", filepath.Base(path), got, err)
		}
	}
	if err := os.WriteFile(big, []byte(strings.Repeat("가", MaxContextLen-1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := Load(4, big); err != nil || got == def {
		t.Errorf("Load(9999 runes) = %.20q, %v; want the file", got, err)
	}
}
