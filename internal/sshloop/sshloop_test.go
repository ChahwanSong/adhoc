package sshloop

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// syncBuffer is a bytes.Buffer safe for ssh (a child writing through a
// pipe copier) and the test.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func writeScript(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestKeyAction(t *testing.T) {
	for in, want := range map[string]action{
		"\r": actionReconnect, "\n": actionReconnect, "r": actionReconnect, "ㄱ": actionReconnect,
		"q": actionClose, "Q": actionClose, "ㅂ": actionClose, "\x04": actionClose,
		"x": -1, "\x1b[A": -1, "qq": -1,
	} {
		if got := keyAction([]byte(in)); got != want {
			t.Errorf("keyAction(%q) = %d, want %d", in, got, want)
		}
	}
}

// TestRunReconnectAndClose (no terminal): ssh's exit shows the prompt
// with its status; an empty line reconnects, q closes through Close.
func TestRunReconnectAndClose(t *testing.T) {
	dir := t.TempDir()
	count := filepath.Join(dir, "count")
	ssh := filepath.Join(dir, "ssh")
	writeScript(t, ssh, `echo run >> "`+count+`"; echo "fake $*"; exit 3`+"\n")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	go func() {
		defer w.Close()
		w.WriteString("\n")
		time.Sleep(50 * time.Millisecond)
		w.WriteString("bogus\nq\n")
	}()
	out := &syncBuffer{}
	closed := 0
	err = Run(context.Background(), Config{
		Host: "gpu1", Argv: []string{ssh, "--", "gpu1"}, In: r, Out: out,
		Close: func() error { closed++; return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(count)
	if n := strings.Count(string(data), "run"); n != 2 {
		t.Errorf("ssh ran %d times, want 2", n)
	}
	if closed != 1 {
		t.Errorf("Close called %d times", closed)
	}
	text := out.String()
	for _, want := range []string{"fake -- gpu1", "disconnected from gpu1 (exit 3)", "Enter reconnect", "q close"} {
		if !strings.Contains(text, want) {
			t.Errorf("output lacks %q:\n%s", want, text)
		}
	}
}

// TestRunEndOfInputCloses: with the input gone the window closes instead
// of looping.
func TestRunEndOfInputCloses(t *testing.T) {
	dir := t.TempDir()
	ssh := filepath.Join(dir, "ssh")
	writeScript(t, ssh, "exit 255\n")
	r, w, _ := os.Pipe()
	w.Close()
	defer r.Close()
	closed := false
	done := make(chan error, 1)
	go func() {
		done <- Run(context.Background(), Config{Host: "h", Argv: []string{ssh}, In: r, Out: &syncBuffer{},
			Close: func() error { closed = true; return nil }})
	}()
	select {
	case err := <-done:
		if err != nil || !closed {
			t.Errorf("Run = %v, closed %v", err, closed)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return at the end of input")
	}
}

// TestPrepare resolves the host against the isolated inventory and builds
// the interactive ssh command: the temp ssh config (-F), no BatchMode, the
// host last after "--". Invalid names are refused.
func TestPrepare(t *testing.T) {
	root := t.TempDir()
	cfg := filepath.Join(root, "ssh_config")
	hosts := filepath.Join(root, "hosts.toml")
	if err := os.WriteFile(cfg, []byte("Host gpu1\n  HostName 127.0.0.1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hosts, []byte("[[host]]\nname = \"sw1\"\naddress = \"127.0.0.2\"\nuser = \"admin\"\ngroup = \"switch\"\ntype = \"switch\"\nvendor = \"arista\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	writeScript(t, filepath.Join(bin, "ssh"), "exit 0\n")
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	vars := map[string]string{
		"HOME": root, "ADHOC_HOME": filepath.Join(root, "h"),
		"ADHOC_SSH_CONFIG": cfg, "ADHOC_HOSTS": hosts,
	}
	getenv := func(k string) string { return vars[k] }

	c, err := Prepare("gpu1", getenv)
	if err != nil {
		t.Fatal(err)
	}
	if c.Host != "gpu1" || c.Argv[0] != filepath.Join(bin, "ssh") {
		t.Errorf("config %+v", c)
	}
	if !slices.Contains(c.Argv, cfg) || c.Argv[len(c.Argv)-2] != "--" || c.Argv[len(c.Argv)-1] != "gpu1" {
		t.Errorf("argv %q", c.Argv)
	}
	if slices.ContainsFunc(c.Argv, func(a string) bool { return strings.Contains(a, "BatchMode") }) {
		t.Errorf("argv has BatchMode: %q", c.Argv)
	}
	c, err = Prepare("SW1", getenv)
	if err != nil {
		t.Fatal(err)
	}
	if c.Host != "sw1" || !slices.Contains(c.Argv, "HostName=127.0.0.2") || !slices.Contains(c.Argv, "admin") {
		t.Errorf("hosts.toml host argv %q", c.Argv)
	}
	for _, bad := range []string{"-oProxyCommand=touch /tmp/x", "", "a b"} {
		if _, err := Prepare(bad, getenv); err == nil {
			t.Errorf("Prepare(%q) accepted", bad)
		}
	}
	// Main reports usage errors with status 2.
	if code := Main([]string{"a", "b"}, nil, &syncBuffer{}, &syncBuffer{}, getenv); code != 2 {
		t.Errorf("Main with two hosts = %d", code)
	}
}
