package doctor

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func patch(t *testing.T, in string) (string, bool) {
	t.Helper()
	out, changed := PatchWSLConfig([]byte(in))
	again, changedAgain := PatchWSLConfig(out)
	if changedAgain || !bytes.Equal(again, out) {
		t.Errorf("patch is not idempotent for %q: second pass %q", in, again)
	}
	if v, ok := IdleTimeout(out); !ok || v != "-1" {
		t.Errorf("patched %q: IdleTimeout = %q, %v", out, v, ok)
	}
	return string(out), changed
}

func TestPatchWSLConfigNew(t *testing.T) {
	got, changed := patch(t, "")
	if want := "[general]\ninstanceIdleTimeout=-1\n"; got != want || !changed {
		t.Errorf("got %q (changed %v), want %q", got, changed, want)
	}
}

func TestPatchWSLConfigExistingValue(t *testing.T) {
	in := "# my settings\n[general]\n; idle in ms\n  instanceIdleTimeout = 15000   # was 15 s\nother=1\n\n[wsl2]\nmemory=8GB\n"
	want := "# my settings\n[general]\n; idle in ms\n  instanceIdleTimeout = -1   # was 15 s\nother=1\n\n[wsl2]\nmemory=8GB\n"
	got, changed := patch(t, in)
	if got != want || !changed {
		t.Errorf("got\n%q\nwant\n%q", got, want)
	}
}

func TestPatchWSLConfigAddsToExistingGeneral(t *testing.T) {
	in := "[General]\nautoProxy=true\n\n# networking\n[wsl2]\nnetworkingMode=mirrored"
	want := "[General]\nautoProxy=true\ninstanceIdleTimeout=-1\n\n# networking\n[wsl2]\nnetworkingMode=mirrored"
	if got, _ := patch(t, in); got != want {
		t.Errorf("got\n%q\nwant\n%q", got, want)
	}
	// [general] as the last section without a trailing newline.
	in = "[wsl2]\nmemory=8GB\n[general]\nautoProxy=true"
	want = "[wsl2]\nmemory=8GB\n[general]\nautoProxy=true\ninstanceIdleTimeout=-1\n"
	if got, _ := patch(t, in); got != want {
		t.Errorf("got\n%q\nwant\n%q", got, want)
	}
}

func TestPatchWSLConfigCRLFAndBOM(t *testing.T) {
	bom := "\xEF\xBB\xBF"
	in := bom + "[wsl2]\r\nmemory=8GB\r\n"
	want := bom + "[wsl2]\r\nmemory=8GB\r\n\r\n[general]\r\ninstanceIdleTimeout=-1\r\n"
	if got, _ := patch(t, in); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	in = bom + "[general]\r\ninstanceIdleTimeout=15000\r\n"
	want = bom + "[general]\r\ninstanceIdleTimeout=-1\r\n"
	if got, _ := patch(t, in); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	// UTF-16LE with BOM (Notepad "Unicode") stays UTF-16LE.
	u16 := encodeUTF16LE("[general]\r\ninstanceIdleTimeout=60000\r\n", true)
	out, changed := PatchWSLConfig(u16)
	if !changed || !bytes.Equal(out, encodeUTF16LE("[general]\r\ninstanceIdleTimeout=-1\r\n", true)) {
		t.Errorf("UTF-16 patch = %q (changed %v)", out, changed)
	}
}

func TestPatchWSLConfigIdempotent(t *testing.T) {
	for _, in := range []string{
		"[general]\ninstanceIdleTimeout=-1\n",
		"[general]\r\n  instanceidletimeout = -1 # forever\r\n",
		"[wsl2]\nmemory=4GB\n\n[general]\ninstanceIdleTimeout=\"-1\"\n",
	} {
		out, changed := PatchWSLConfig([]byte(in))
		if changed || string(out) != in {
			t.Errorf("%q: changed=%v out=%q", in, changed, out)
		}
	}
}

func TestPatchWSLConfigOtherSections(t *testing.T) {
	in := "[wsl2]\nmemory=8GB\n# instanceIdleTimeout=-1\ninstanceIdleTimeout=-1\n"
	want := in + "\n[general]\ninstanceIdleTimeout=-1\n"
	got, changed := patch(t, in)
	if got != want || !changed {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestPatchWSLConfigDuplicateKeys(t *testing.T) {
	in := "[general]\ninstanceIdleTimeout=-1\ninstanceIdleTimeout=20000\n"
	want := "[general]\ninstanceIdleTimeout=-1\ninstanceIdleTimeout=-1\n"
	if got, _ := patch(t, in); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if v, _ := IdleTimeout([]byte(in)); v != "20000" {
		t.Errorf("effective value %q, want the last one", v)
	}
}

func TestDecodeWSLOutput(t *testing.T) {
	want := "WSL version: 2.5.10.0\nKernel version: 6.6.87.2-1\n"
	for name, in := range map[string][]byte{
		"utf16":     utf16le("WSL version: 2.5.10.0\r\nKernel version: 6.6.87.2-1\r\n"),
		"utf16 bom": encodeUTF16LE("WSL version: 2.5.10.0\r\nKernel version: 6.6.87.2-1\r\n", true),
		"utf8":      []byte(want),
		"utf8 bom":  []byte("\xEF\xBB\xBF" + want),
	} {
		got := DecodeWSLOutput(in)
		if got != want {
			t.Errorf("%s: got %q", name, got)
		}
		if v, ok := ParseWSLVersion(got); !ok || v != "2.5.10.0" {
			t.Errorf("%s: version %q %v", name, v, ok)
		}
	}
	if v, ok := ParseWSLVersion(DecodeWSLOutput(utf16le("WSL 버전: 2.4.13.0\r\n커널 버전: 5.15\r\n"))); !ok || v != "2.4.13.0" {
		t.Errorf("localized: %q %v", v, ok)
	}
	if _, ok := ParseWSLVersion(DecodeWSLOutput(utf16le("Usage: wsl.exe [Argument]\r\n"))); ok {
		t.Error("usage text parsed as a version")
	}
	v, _ := parseVersion("2.5.10.0")
	if versionLess(v, minWSLVersion) {
		t.Error("2.5.10 < 2.5.4")
	}
	v, _ = parseVersion("2.5.3")
	if !versionLess(v, minWSLVersion) {
		t.Error("2.5.3 >= 2.5.4")
	}
}

func TestWSLConfigPath(t *testing.T) {
	f := newFake(true)
	env := f.env()
	got, err := WSLConfigPath(env)
	if err != nil || got != "/mnt/c/Users/U/.wslconfig" {
		t.Fatalf("via cmd.exe: %q, %v", got, err)
	}

	f.vars[EnvWSLConfig] = "/x/.wslconfig"
	if got, err := WSLConfigPath(env); err != nil || got != "/x/.wslconfig" {
		t.Errorf("override: %q, %v", got, err)
	}
	f.vars[EnvWSLConfig] = "relative"
	if _, err := WSLConfigPath(env); err == nil {
		t.Error("relative override accepted")
	}
	delete(f.vars, EnvWSLConfig)

	// cmd.exe garbles a non-ASCII profile name (OEM code page): fall back to
	// scanning /mnt/c/Users for $USER, case-insensitively.
	f.cmds["cmd.exe"] = func(context.Context, []string) ([]byte, error) { return []byte("C:\\Users\\\xb1\xe8\r\n"), nil }
	f.dirs["/mnt/c/Users/Public"] = true
	f.dirs["/mnt/c/Users/Other"] = true
	if got, err := WSLConfigPath(env); err != nil || got != "/mnt/c/Users/U/.wslconfig" {
		t.Errorf("scan by $USER: %q, %v", got, err)
	}
	// No profile named like $USER and two people: an error naming them.
	f.vars["USER"] = "linuxname"
	if _, err := WSLConfigPath(env); err == nil || !strings.Contains(err.Error(), "Other") {
		t.Errorf("ambiguous scan: %v", err)
	}
	// A single non-system profile is used.
	delete(f.dirs, "/mnt/c/Users/Other")
	if got, err := WSLConfigPath(env); err != nil || got != "/mnt/c/Users/U/.wslconfig" {
		t.Errorf("single profile: %q, %v", got, err)
	}
}

func TestQuickWSL(t *testing.T) {
	f := newFake(false)
	if is, _ := QuickWSL(f.env()); is {
		t.Error("native Linux reported as WSL")
	}
	f = newFake(true)
	if is, idle := QuickWSL(f.env()); !is || !idle {
		t.Errorf("WSL with -1: is=%v idle=%v", is, idle)
	}
	f.files["/mnt/c/Users/U/.wslconfig"] = "[wsl2]\ninstanceIdleTimeout=-1\n" // wrong section
	if _, idle := QuickWSL(f.env()); idle {
		t.Error("-1 outside [general] accepted")
	}
	f.vars[EnvWSLConfig] = "/cfg"
	f.files["/cfg"] = "[general]\ninstanceIdleTimeout=-1\n"
	if _, idle := QuickWSL(f.env()); !idle {
		t.Error("override file ignored")
	}
	if len(f.called()) != 0 {
		t.Errorf("QuickWSL ran commands: %q", f.called())
	}
}

func TestWriteWSLConfigBackup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".wslconfig")
	orig := []byte("[wsl2]\r\nmemory=8GB\r\n")
	if err := os.WriteFile(path, orig, 0o600); err != nil {
		t.Fatal(err)
	}
	patched, _ := PatchWSLConfig(orig)
	now := time.Date(2026, 11, 29, 15, 4, 5, 0, time.Local)
	backup, err := WriteWSLConfig(path, orig, patched, now)
	if err != nil {
		t.Fatal(err)
	}
	if want := path + ".adhoc-backup-20261129-150405"; backup != want {
		t.Errorf("backup %q, want %q", backup, want)
	}
	if b, _ := os.ReadFile(backup); !bytes.Equal(b, orig) {
		t.Errorf("backup content %q", b)
	}
	if b, _ := os.ReadFile(path); !bytes.Equal(b, patched) {
		t.Errorf("file content %q", b)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v not kept", fi.Mode())
	}
	// Same second again: a distinct backup name, never an overwrite.
	again, _ := PatchWSLConfig(patched)
	b2, err := WriteWSLConfig(path, patched, again, now)
	if err != nil || b2 == backup || !strings.HasPrefix(b2, backup) {
		t.Errorf("second backup %q, %v", b2, err)
	}
	// Edited between read and write: refused.
	if _, err := WriteWSLConfig(path, orig, patched, now); err == nil {
		t.Error("stale original accepted")
	}
	// A new file needs no backup.
	fresh := filepath.Join(dir, "new", ".wslconfig")
	os.MkdirAll(filepath.Dir(fresh), 0o755)
	if b, err := WriteWSLConfig(fresh, nil, []byte("x"), now); err != nil || b != "" {
		t.Errorf("new file: backup %q, %v", b, err)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.Contains(e.Name(), "adhoc-tmp") {
			t.Errorf("temp file left: %s", e.Name())
		}
	}
}

func TestUnifiedDiff(t *testing.T) {
	a := "[wsl2]\r\nmemory=8GB\r\n"
	b := "[wsl2]\r\nmemory=8GB\r\n\r\n[general]\r\ninstanceIdleTimeout=-1\r\n"
	got := UnifiedDiff("a", "b", a, b)
	wantFull := "--- a\n+++ b\n@@ -1,2 +1,5 @@\n [wsl2]\n memory=8GB\n+\n+[general]\n+instanceIdleTimeout=-1\n"
	if got != wantFull {
		t.Errorf("got\n%s\nwant\n%s", got, wantFull)
	}
	if UnifiedDiff("a", "b", a, a) != "" {
		t.Error("equal texts produced a diff")
	}
	long := strings.Repeat("x\n", 20)
	got = UnifiedDiff("a", "b", "first\n"+long+"last\n", "FIRST\n"+long+"LAST\n")
	if strings.Count(got, "@@ -") != 2 {
		t.Errorf("distant changes should be two hunks:\n%s", got)
	}
	got = UnifiedDiff("a", "b", "", "[general]\ninstanceIdleTimeout=-1\n")
	if want := "--- a\n+++ b\n@@ -0,0 +1,2 @@\n+[general]\n+instanceIdleTimeout=-1\n"; got != want {
		t.Errorf("from empty:\n%s", got)
	}
}
