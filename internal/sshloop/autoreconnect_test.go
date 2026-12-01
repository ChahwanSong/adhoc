package sshloop

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Automatic reconnects start only after a session that connected, back
// off, and stop after maxAutoTries; a window that never connected (a
// refused login, a changed host key: also exit 255) asks instead.
func TestNextAuto(t *testing.T) {
	base := 5 * time.Second
	short, long := time.Second, minSession+time.Second

	if w, n, _ := nextAuto(base, -1, 255, short); w != 0 || n != -1 {
		t.Errorf("first connect failed: wait %s next %d, want to ask", w, n)
	}
	if w, n, _ := nextAuto(0, -1, 255, long); w != 0 || n != -1 {
		t.Errorf("auto off: wait %s next %d", w, n)
	}
	if w, n, _ := nextAuto(base, 2, 0, long); w != 0 || n != -1 {
		t.Errorf("session ended normally: wait %s next %d", w, n)
	}
	// A lost session, then attempts that fail at once.
	w, n, _ := nextAuto(base, -1, 255, long)
	waits := []time.Duration{w}
	for n >= 0 {
		var gave bool
		w, n, gave = nextAuto(base, n, 255, short)
		if gave {
			break
		}
		waits = append(waits, w)
	}
	want := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second}
	if len(waits) != len(want) {
		t.Fatalf("waits %v, want %v", waits, want)
	}
	for i := range want {
		if waits[i] != want[i] {
			t.Errorf("waits %v, want %v", waits, want)
			break
		}
	}
	if w, _, _ := nextAuto(time.Hour, 3, 255, short); w != maxBackoff {
		t.Errorf("backoff cap: %s", w)
	}
}

// Sub-second auto-reconnect intervals are refused.
func TestMainRejectsTinyAutoReconnect(t *testing.T) {
	var errOut bytes.Buffer
	if code := Main([]string{"--auto-reconnect", "200ms", "gpu1"}, nil, &bytes.Buffer{}, &errOut, func(string) string { return "" }); code != 2 {
		t.Errorf("exit %d (%s), want 2", code, errOut.String())
	}
}

// A malformed hosts.toml stops the window instead of connecting by the
// bare alias (maybe another machine, user or port); a reconnect's
// Refresh reports it and keeps the last good command.
func TestPrepareMalformedHosts(t *testing.T) {
	root := t.TempDir()
	cfg := filepath.Join(root, "ssh_config")
	hosts := filepath.Join(root, "hosts.toml")
	write := func(p, s string) {
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(cfg, "Host gpu1\n")
	write(hosts, "[[host]]\nname = \"gpu1\"\naddress = \"10.0.1.11\"\nuser = \"ops\"\nport = 2222\n")
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	writeScript(t, filepath.Join(bin, "ssh"), "exit 0\n")
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	vars := map[string]string{"HOME": root, "ADHOC_HOME": filepath.Join(root, "h"), "ADHOC_SSH_CONFIG": cfg, "ADHOC_HOSTS": hosts,
		"XDG_RUNTIME_DIR": filepath.Join(root, "run")}
	getenv := func(k string) string { return vars[k] }
	c, err := Prepare("gpu1", getenv)
	if err != nil {
		t.Fatal(err)
	}
	write(hosts, "[[host]]\nname = \"gpu1\"\naddress = \"10.0.1.11\"\nrisk = \"critcal\"\n")
	if _, err := c.Refresh(); err == nil {
		t.Error("Refresh accepted a malformed hosts.toml")
	}
	if _, err := Prepare("gpu1", getenv); err == nil || !strings.Contains(err.Error(), "critcal") {
		t.Errorf("Prepare = %v, want the hosts.toml error", err)
	}
}

// TestPromptConnectionLost: status 255 after a session that connected is
// a lost connection, not a failed login (field demo remote I6).
func TestPromptConnectionLost(t *testing.T) {
	for _, c := range []struct {
		connected bool
		want      string
	}{{true, "connection lost (ssh exited 255)"}, {false, "connection or login failed"}} {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		w.WriteString("q\n")
		w.Close()
		out := &bytes.Buffer{}
		if act := prompt(context.Background(), Config{Host: "gpu1", In: r, Out: out}, false, 255, c.connected, 0); act != actionClose {
			t.Errorf("connected %v: action %v", c.connected, act)
		}
		r.Close()
		if !strings.Contains(out.String(), c.want) {
			t.Errorf("connected %v: %q lacks %q", c.connected, out.String(), c.want)
		}
	}
}
