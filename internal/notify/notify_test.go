package notify

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"
)

// clock is a settable test clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newClock() *clock { return &clock{t: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)} }

// ttys creates n empty regular files standing in for client ttys.
func ttys(t *testing.T, n int) []string {
	t.Helper()
	dir := t.TempDir()
	var out []string
	for i := range n {
		p := filepath.Join(dir, "tty"+string(rune('0'+i)))
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestNotifyDebounce(t *testing.T) {
	c := newClock()
	var msgs []string
	n := &Notifier{Now: c.now, TmuxMessage: func(s string) error { msgs = append(msgs, s); return nil }}

	if !n.Notify("s1", KindNeedsInput, "infra", "permission: Bash") {
		t.Fatal("first notification debounced")
	}
	c.add(9 * time.Second)
	if n.Notify("s1", KindNeedsInput, "infra", "again") {
		t.Error("same (session, kind) within 10s was not debounced")
	}
	// Other kinds and other sessions are independent.
	if !n.Notify("s1", KindDone, "infra", "done") {
		t.Error("different kind was debounced")
	}
	if !n.Notify("s2", KindNeedsInput, "api", "permission: Edit") {
		t.Error("different session was debounced")
	}
	c.add(time.Second) // 10s after the first
	if !n.Notify("s1", KindNeedsInput, "infra", "later") {
		t.Error("notification after the window was debounced")
	}
	// The window restarts from the last sent notification, not the
	// suppressed one.
	c.add(5 * time.Second)
	if n.Notify("s1", KindNeedsInput, "infra", "x") {
		t.Error("window did not restart at the last sent notification")
	}
	// A clock that jumps backwards must not suppress forever.
	c.add(-time.Hour)
	if !n.Notify("s1", KindNeedsInput, "infra", "clock went back") {
		t.Error("backwards clock suppressed the notification")
	}
	want := []string{"infra: permission: Bash", "infra: done", "api: permission: Edit", "infra: later", "infra: clock went back"}
	if strings.Join(msgs, "|") != strings.Join(want, "|") {
		t.Errorf("tmux messages = %q, want %q", msgs, want)
	}
}

func TestNotifyZeroValue(t *testing.T) {
	var n Notifier // no paths enabled, nil funcs: must not panic
	if !n.Notify("s", KindDone, "t", "b") {
		t.Error("zero Notifier debounced the first notification")
	}
	if n.Notify("s", KindDone, "t", "b") {
		t.Error("zero Notifier did not debounce (real clock)")
	}
}

func TestNotifyWritesBELToTTYs(t *testing.T) {
	paths := ttys(t, 2)
	missing := filepath.Join(t.TempDir(), "gone") // a client that detached
	n := &Notifier{Bell: true, Now: newClock().now, TTYs: func() []string { return append([]string{missing, ""}, paths...) }}
	if !n.Notify("s1", KindNeedsInput, "infra", "permission") {
		t.Fatal("debounced")
	}
	for _, p := range paths {
		if got := read(t, p); got != "\a" {
			t.Errorf("%s = %q, want a single BEL", filepath.Base(p), got)
		}
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Error("Notify created a file for a missing tty")
	}
	// Bell off and OSC off: nothing is written.
	quiet := &Notifier{Now: newClock().now, TTYs: func() []string { return paths }}
	quiet.Notify("s1", KindNeedsInput, "infra", "permission")
	for _, p := range paths {
		if got := read(t, p); got != "\a" {
			t.Errorf("disabled notifier wrote to %s: %q", filepath.Base(p), got)
		}
	}
}

func TestNotifyOSCSanitized(t *testing.T) {
	paths := ttys(t, 1)
	n := &Notifier{OSC777: true, Bell: true, Now: newClock().now, TTYs: func() []string { return paths }}
	title := "evil\x1b]0;pwned\a;name\u009b2J"
	body := "line1\nline2\x07 tab\there\x1b[31m red \u202eRTL"
	n.Notify("s1", KindDone, title, body)
	got := read(t, paths[0])

	wantTitle := "evil]0,pwned,name2J"
	wantBody := "line1 line2 tab here[31m red RTL"
	want := "\x1b]777;notify;" + wantTitle + ";" + wantBody + "\a" +
		"\x1b]9;" + wantTitle + ": " + wantBody + "\a" + "\a"
	if got != want {
		t.Errorf("tty bytes =\n%q\nwant\n%q", got, want)
	}
	// Exactly three sequence terminators/BELs and two OSC introducers: no
	// injected escape survived.
	if c := strings.Count(got, "\x1b"); c != 2 {
		t.Errorf("%d ESC bytes, want 2 (the two OSC introducers)", c)
	}
	if c := strings.Count(got, "\a"); c != 3 {
		t.Errorf("%d BEL bytes, want 3", c)
	}
}

func TestNotifyClipsLongText(t *testing.T) {
	var msg string
	n := &Notifier{Now: newClock().now, TmuxMessage: func(s string) error { msg = s; return nil }}
	n.Notify("s", KindDone, strings.Repeat("제목", 100), strings.Repeat("본문 ", 200))
	title, body, ok := strings.Cut(msg, ": ")
	if !ok {
		t.Fatalf("message %q", msg)
	}
	if n := len([]rune(title)); n != maxTitle || !strings.HasSuffix(title, "…") {
		t.Errorf("title is %d runes (%q), want %d ending in …", n, title, maxTitle)
	}
	if n := len([]rune(body)); n > maxBody || !strings.HasSuffix(body, "…") {
		t.Errorf("body is %d runes, want <= %d ending in …", n, maxBody)
	}
}

func TestSanitize(t *testing.T) {
	cases := map[string]string{
		"":                       "",
		"  plain  ":              "plain",
		"a\r\n\r\nb":             "a b",
		"한글 \x00제목\x7f":          "한글 제목",
		"bad\xffutf8":            "bad\ufffdutf8",
		"\u2066iso\u2069 \u200f": "iso",
	}
	for in, want := range cases {
		if got := sanitize(in); got != want {
			t.Errorf("sanitize(%q) = %q, want %q", in, got, want)
		}
	}
}

func decodeCommand(t *testing.T, enc string) string {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(enc)
	if err != nil || len(b)%2 != 0 {
		t.Fatalf("bad encoded command: %v", err)
	}
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = uint16(b[2*i]) | uint16(b[2*i+1])<<8
	}
	return string(utf16.Decode(u))
}

func TestEncodeCommandRoundTrip(t *testing.T) {
	s := "$x='한글 🎉'"
	if got := decodeCommand(t, encodeCommand(s)); got != s {
		t.Errorf("round trip = %q, want %q", got, s)
	}
}

func TestToastScriptQuoting(t *testing.T) {
	script := toastScript("it's ‘x’", "a;b $(rm -rf /) `x`")
	for _, want := range []string{
		`CreateTextNode('it''s ''x''')`,
		`CreateTextNode('a;b $(rm -rf /) ` + "`x`" + `')`,
		`ToastText02`,
		`WindowsPowerShell\v1.0\powershell.exe`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("script lacks %q:\n%s", want, script)
		}
	}
	if strings.ContainsAny(script, "\"‘’") {
		t.Errorf("script contains double or typographic quotes:\n%s", script)
	}
}

func TestNotifyToastAsync(t *testing.T) {
	scripts := make(chan string, 1)
	saveEnv, saveAvail := env, toastAvailable
	t.Cleanup(func() { env, toastAvailable = saveEnv, saveAvail })
	env.run = func(ctx context.Context, script string) (string, error) {
		if _, ok := ctx.Deadline(); !ok {
			t.Error("toast run has no deadline")
		}
		scripts <- script
		return "", nil
	}

	toastAvailable = func() bool { return false }
	(&Notifier{Toast: true, Now: newClock().now}).Notify("s", KindDone, "t", "b")
	toastAvailable = func() bool { return true }
	(&Notifier{Toast: false, Now: newClock().now}).Notify("s", KindDone, "t", "b")
	select {
	case s := <-scripts:
		t.Fatalf("toast shown although unavailable or disabled: %q", s)
	case <-time.After(50 * time.Millisecond):
	}

	(&Notifier{Toast: true, Now: newClock().now}).Notify("s", KindDone, "report-gpu", "turn finished")
	select {
	case s := <-scripts:
		if !strings.Contains(s, "'report-gpu'") || !strings.Contains(s, "'turn finished'") {
			t.Errorf("toast script lacks title/body:\n%s", s)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("toast never ran")
	}
}

func TestProbeToast(t *testing.T) {
	base := toastEnv{
		getenv:   func(string) string { return "" },
		readFile: func(string) ([]byte, error) { return []byte("6.8.0-generic"), nil },
		lookPath: func(string) (string, error) { return "/mnt/c/WINDOWS/powershell.exe", nil },
		run: func(context.Context, string) (string, error) {
			return "FullLanguage\r\n", nil
		},
	}
	wsl := base
	wsl.readFile = func(string) ([]byte, error) { return []byte("5.15.167.4-microsoft-standard-WSL2"), nil }

	if probeToast(base) {
		t.Error("non-WSL kernel reported toasts available")
	}
	if !probeToast(wsl) {
		t.Error("WSL + FullLanguage reported unavailable")
	}
	byEnv := base
	byEnv.getenv = func(k string) string {
		if k == "WSL_DISTRO_NAME" {
			return "Ubuntu-24.04"
		}
		return ""
	}
	if !probeToast(byEnv) {
		t.Error("WSL_DISTRO_NAME not detected")
	}
	constrained := wsl
	constrained.run = func(context.Context, string) (string, error) { return "ConstrainedLanguage\r\n", nil }
	if probeToast(constrained) {
		t.Error("ConstrainedLanguage reported available")
	}
	noPS := wsl
	noPS.lookPath = func(string) (string, error) { return "", errors.New("not found") }
	if probeToast(noPS) {
		t.Error("missing powershell.exe reported available")
	}
	failing := wsl
	failing.run = func(context.Context, string) (string, error) { return "FullLanguage", errors.New("exit 1") }
	if probeToast(failing) {
		t.Error("failed probe reported available")
	}
}
