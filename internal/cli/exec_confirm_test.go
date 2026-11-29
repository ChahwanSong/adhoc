package cli

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// openPTY returns a pseudo-terminal pair (no external package): the
// master, written to as the user's keyboard, and the slave terminal.
func openPTY(t *testing.T) (master, slave *os.File) {
	t.Helper()
	// Non-blocking, so os.NewFile puts it in the poller and read
	// deadlines work.
	fd, err := syscall.Open("/dev/ptmx", syscall.O_RDWR|syscall.O_NOCTTY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	var unlock int32
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.TIOCSPTLCK, uintptr(unsafe.Pointer(&unlock))); e != 0 {
		syscall.Close(fd)
		t.Skipf("unlockpt: %v", e)
	}
	var n uint32
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.TIOCGPTN, uintptr(unsafe.Pointer(&n))); e != 0 {
		syscall.Close(fd)
		t.Skipf("ptsname: %v", e)
	}
	m := os.NewFile(uintptr(fd), "ptmx")
	s, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		m.Close()
		t.Skipf("open pts: %v", err)
	}
	t.Cleanup(func() { s.Close(); m.Close() })
	return m, s
}

// On a terminal, exec asks before a dangerous command even when its
// output goes to a pipe (adhoc exec ... | tee log) or is --json: the
// question goes to stderr, the answer comes from stdin. The question
// lists every finding and the command.
func TestExecConfirmWithPipedStdout(t *testing.T) {
	for _, extra := range [][]string{nil, {"--json"}} {
		ea := newExecApp(t)
		master, slave := openPTY(t)
		ea.stdin, ea.stderr = slave, slave // stdout stays a buffer (a pipe)
		if _, err := master.WriteString("n\n"); err != nil {
			t.Fatal(err)
		}
		args := append(append([]string{"exec", "-H", "ok1"}, extra...), "--", "wipefs -a /dev/sdb; reboot")
		code := ea.exitCode(args, ea.run(args))
		if code != 1 {
			t.Errorf("%v: exit %d, want 1 (not run)", extra, code)
		}
		if _, err := os.Stat(filepath.Join(ea.rec, "argv-ok1")); err == nil {
			t.Errorf("%v: the command ran without a yes", extra)
		}
		shown := readPTY(t, master)
		for _, want := range []string{"Run anyway?", "All findings:", `"reboot"`, "Command: wipefs -a /dev/sdb; reboot"} {
			if !strings.Contains(shown, want) {
				t.Errorf("%v: prompt lacks %q:\n%s", extra, want, shown)
			}
		}
	}
}

// readPTY returns what was written to the terminal so far.
func readPTY(t *testing.T, master *os.File) string {
	t.Helper()
	_ = master.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	var b strings.Builder
	r := bufio.NewReader(master)
	for {
		line, err := r.ReadString('\n')
		b.WriteString(line)
		if err != nil {
			return b.String()
		}
	}
}

// The quick-exec log is owner-only even over an existing file, and
// replaced atomically.
func TestWriteExecLogPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "exec-last-1.log")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeExecLog(path, []byte("new output\n")); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v (%v), want 0600", fi.Mode(), err)
	}
	if b, _ := os.ReadFile(path); string(b) != "new output\n" {
		t.Errorf("content %q", b)
	}
	if m, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".exec-last-*")); len(m) != 0 {
		t.Errorf("temp files left: %v", m)
	}
}

// The pager is $PAGER, else less, else more; none means no 'v'.
func TestPagerCommandFallback(t *testing.T) {
	bin := t.TempDir()
	for _, name := range []string{"more", "mypager"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	vars := map[string]string{}
	a := &app{getenv: func(k string) string { return vars[k] }}
	if c := a.pagerCommand("/x.log"); c == nil || filepath.Base(c.Path) != "more" {
		t.Errorf("without less: %v", c)
	}
	vars["PAGER"] = "mypager -R"
	if c := a.pagerCommand("/x.log"); c == nil || filepath.Base(c.Path) != "mypager" || c.Args[len(c.Args)-1] != "/x.log" {
		t.Errorf("$PAGER: %v", c)
	}
	t.Setenv("PATH", t.TempDir())
	vars["PAGER"] = ""
	if c := a.pagerCommand("/x.log"); c != nil {
		t.Errorf("no pager installed: %v", c)
	}
}
