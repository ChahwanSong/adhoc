package cli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/doctor"
)

func setupWSLApp(t *testing.T, cfgPath string) *testApp {
	t.Helper()
	ta := newTestApp(t)
	ta.doctorExec = func(context.Context, string, ...string) ([]byte, error) {
		t.Error("setup-wsl ran a command despite ADHOC_WSLCONFIG")
		return nil, exec.ErrNotFound
	}
	ta.vars[doctor.EnvWSLConfig] = cfgPath
	return ta
}

// TestSetupWSLSymlink: a symlinked .wslconfig (dotfiles, OneDrive) keeps its
// link; the target is patched and backed up next to itself.
func TestSetupWSLSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "dotfiles", "wslconfig")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("[wsl2]\nm=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, ".wslconfig")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	ta := setupWSLApp(t, link)
	if code := ta.exec("setup-wsl", "--yes"); code != 0 {
		t.Fatalf("exit %d: %s", code, ta.errb)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf(".wslconfig is no longer a symlink (%v)", err)
	}
	if b, _ := os.ReadFile(target); !strings.Contains(string(b), "instanceIdleTimeout=-1") {
		t.Errorf("target not patched: %q", b)
	}
	if backups, _ := filepath.Glob(target + ".adhoc-backup-*"); len(backups) != 1 {
		t.Errorf("backups next to the target: %q", backups)
	}
}

// TestSetupWSLRefusesUnknownEncoding: UTF-16 big-endian and NUL-holding
// files it cannot decode are left alone instead of getting UTF-8 appended.
func TestSetupWSLRefusesUnknownEncoding(t *testing.T) {
	for name, content := range map[string][]byte{
		"utf16be": append([]byte{0xFE, 0xFF}, 0, '[', 0, 'g', 0, ']', 0, '\n'),
		// Mostly Korean, so too few NULs to be recognised as UTF-16LE.
		"utf16le no bom": utf16NoBOM("#" + strings.Repeat("한국어설명", 12) + "\n[w]\n"),
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), ".wslconfig")
			if err := os.WriteFile(path, content, 0o644); err != nil {
				t.Fatal(err)
			}
			ta := setupWSLApp(t, path)
			if code := ta.exec("setup-wsl", "--yes"); code != 1 || !strings.Contains(ta.errb.String(), "not changed") {
				t.Errorf("exit %d, stderr %q", code, ta.errb)
			}
			if b, _ := os.ReadFile(path); string(b) != string(content) {
				t.Errorf("file changed: %q", b)
			}
		})
	}
}

// utf16NoBOM encodes s as BOM-less UTF-16LE (BMP only).
func utf16NoBOM(s string) []byte {
	var b []byte
	for _, r := range s {
		b = append(b, byte(r), byte(r>>8))
	}
	return b
}

// TestSetupWSLReadOnly: a read-only .wslconfig is not replaced without
// --force.
func TestSetupWSLReadOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".wslconfig")
	orig := "[wsl2]\nmemory=8GB\n"
	if err := os.WriteFile(path, []byte(orig), 0o444); err != nil {
		t.Fatal(err)
	}
	ta := setupWSLApp(t, path)
	if code := ta.exec("setup-wsl", "--yes"); code != 1 || !strings.Contains(ta.errb.String(), "read-only") {
		t.Errorf("read-only: exit %d, stderr %q", code, ta.errb)
	}
	if b, _ := os.ReadFile(path); string(b) != orig {
		t.Errorf("read-only file changed: %q", b)
	}
	if code := ta.exec("setup-wsl", "--yes", "--force"); code != 0 {
		t.Fatalf("--force: exit %d: %s", code, ta.errb)
	}
	if b, _ := os.ReadFile(path); !strings.Contains(string(b), "instanceIdleTimeout=-1") {
		t.Errorf("--force did not patch: %q", b)
	}
}

func TestBoundedIOTimesOut(t *testing.T) {
	old := wslFileTimeout
	wslFileTimeout = 100 * time.Millisecond
	defer func() { wslFileTimeout = old }()
	release := make(chan struct{})
	defer close(release)
	start := time.Now()
	_, err := boundedIO("/mnt/c/Users/u/.wslconfig", func() (int, error) {
		<-release
		return 0, nil
	})
	if err == nil || !strings.Contains(err.Error(), "not responding") {
		t.Errorf("err = %v", err)
	}
	if el := time.Since(start); el > 2*time.Second {
		t.Errorf("took %v", el)
	}
}
