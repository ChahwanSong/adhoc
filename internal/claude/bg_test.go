package claude

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const statusFixtureDir = "../../testdata/fixtures/status"

func readStatusFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(statusFixtureDir, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParseAgentsJSON(t *testing.T) {
	t.Run("background entry", func(t *testing.T) {
		all, err := ParseAgentsJSON(readStatusFixture(t, "agents_json_background_entry.json"))
		if err != nil {
			t.Fatal(err)
		}
		if len(all) != 1 {
			t.Fatalf("got %d entries, want 1", len(all))
		}
		s := all[0]
		want := BGSession{
			ID: "<redacted>", SessionID: "<redacted>", Name: "<redacted-name>",
			State: "working", Status: "busy", Cwd: "<redacted-cwd>",
			StartedAt: time.UnixMilli(1795850488167), Kind: KindBackground, PID: 716372,
		}
		if s != want {
			t.Fatalf("got %+v\nwant %+v", s, want)
		}
		if !s.Background() {
			t.Fatal("Background() = false")
		}
	})

	t.Run("mixed list keeps background only", func(t *testing.T) {
		all, err := ParseAgentsJSON(readStatusFixture(t, "agents_json_mixed_list.json"))
		if err != nil {
			t.Fatal(err)
		}
		if len(all) != 6 {
			t.Fatalf("got %d entries, want 6", len(all))
		}
		// Newest first.
		for i := 1; i < len(all); i++ {
			if all[i].StartedAt.After(all[i-1].StartedAt) {
				t.Fatalf("entries not sorted newest first at %d", i)
			}
		}
		if all[0].PID != 1096642 || all[0].Status != "busy" || all[0].ID != "" {
			t.Fatalf("newest entry = %+v", all[0])
		}
		bg := BackgroundOnly(all)
		if len(bg) != 1 || bg[0].PID != 716372 || bg[0].State != "working" {
			t.Fatalf("BackgroundOnly = %+v", bg)
		}
	})

	t.Run("tolerant forms", func(t *testing.T) {
		in := `{"agents":[
			{"id":"bg-1","kind":"background","name":"a\u001b[31mred‮x","state":"waiting",
			 "waitingFor":{"type":"permission","tool":"Bash"},"startedAt":"2026-11-30T01:02:03Z",
			 "pid":"42","cwd":"/w\nx","extra":{"nested":[1,2]}},
			{"id":7,"kind":"background","waitingFor":"input","startedAt":1795850488167.0,"pid":1.5e3},
			"not an object",
			{"kind":["weird"],"state":null}
		]}`
		all, err := ParseAgentsJSON([]byte(in))
		if err != nil {
			t.Fatal(err)
		}
		if len(all) != 3 {
			t.Fatalf("got %d entries, want 3: %+v", len(all), all)
		}
		var a, b BGSession
		for _, s := range all {
			switch s.ID {
			case "bg-1":
				a = s
			case "7":
				b = s
			}
		}
		if a.Name != "a [31mred x" || a.Cwd != "/w x" {
			t.Fatalf("not sanitized: name=%q cwd=%q", a.Name, a.Cwd)
		}
		if a.WaitingFor != "permission" || a.PID != 42 || a.State != "waiting" {
			t.Fatalf("a = %+v", a)
		}
		if !a.StartedAt.Equal(time.Date(2026, 11, 30, 1, 2, 3, 0, time.UTC)) {
			t.Fatalf("a.StartedAt = %v", a.StartedAt)
		}
		if b.WaitingFor != "input" || b.PID != 1500 || !b.StartedAt.Equal(time.UnixMilli(1795850488167)) {
			t.Fatalf("b = %+v", b)
		}
		if got := BackgroundOnly(all); len(got) != 2 {
			t.Fatalf("BackgroundOnly = %+v", got)
		}
	})

	t.Run("sessions wrapper and empty array", func(t *testing.T) {
		all, err := ParseAgentsJSON([]byte(`{"sessions":[{"id":"x","kind":"background"}]}`))
		if err != nil || len(all) != 1 {
			t.Fatalf("got %v, %v", all, err)
		}
		all, err = ParseAgentsJSON([]byte(" [ ]\n"))
		if err != nil || len(all) != 0 {
			t.Fatalf("got %v, %v", all, err)
		}
	})

	t.Run("rejects", func(t *testing.T) {
		for _, in := range []string{"", "   ", "Usage: claude agents", `{"error":"x"}`, `[{"id":`, `"str"`} {
			if _, err := ParseAgentsJSON([]byte(in)); err == nil {
				t.Errorf("ParseAgentsJSON(%q) succeeded", in)
			}
		}
	})
}

func TestValidBGIDAndAttachCommand(t *testing.T) {
	for _, id := range []string{"abc", "a1b2-c3_d.e:f", strings.Repeat("a", 128)} {
		if !ValidBGID(id) {
			t.Errorf("ValidBGID(%q) = false", id)
		}
	}
	for _, id := range []string{"", "-rf", "--bg", "a b", "a;b", "<redacted>", "$(x)", "ä", strings.Repeat("a", 129)} {
		if ValidBGID(id) {
			t.Errorf("ValidBGID(%q) = true", id)
		}
	}
	argv, err := AttachCommand("", "bg-1")
	if err != nil || strings.Join(argv, " ") != "claude attach bg-1" {
		t.Fatalf("AttachCommand = %v, %v", argv, err)
	}
	if _, err := AttachCommand("claude", "--help"); err == nil {
		t.Fatal("AttachCommand accepted a flag-like id")
	}
}

func TestBGSessionsGraceful(t *testing.T) {
	fixture := readStatusFixture(t, "agents_json_mixed_list.json")
	cases := []struct {
		name   string
		run    BGRunner
		reason string // prefix; "" means success
		count  int
	}{
		{"ok", func(context.Context, string, ...string) ([]byte, error) { return fixture, nil }, "", 1},
		{"empty list", func(context.Context, string, ...string) ([]byte, error) { return []byte("[]"), nil }, "", 0},
		{"missing claude", func(context.Context, string, ...string) ([]byte, error) {
			return nil, &exec.Error{Name: "claude", Err: exec.ErrNotFound}
		}, BGReasonNotFound, 0},
		{"old claude unknown command", func(context.Context, string, ...string) ([]byte, error) {
			return nil, &BGExitError{Code: 1, Stderr: "error: unknown option '--json'\n"}
		}, BGReasonUnsupported, 0},
		{"old claude prints text", func(context.Context, string, ...string) ([]byte, error) {
			return []byte("Usage: claude [options] [command] [prompt]\n"), nil
		}, BGReasonUnsupported, 0},
		{"gateway failure", func(context.Context, string, ...string) ([]byte, error) {
			return nil, &BGExitError{Code: 2, Stderr: "API Error: 502 \x1b[31mbad gateway\nmore"}
		}, BGReasonFailed + ": API Error: 502  [31mbad gateway", 0},
		{"exit without stderr", func(context.Context, string, ...string) ([]byte, error) {
			return nil, &BGExitError{Code: 3}
		}, BGReasonFailed + ": exit status 3", 0},
		{"slow claude", func(ctx context.Context, _ string, _ ...string) ([]byte, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}, BGReasonTimeout, 0},
		{"too large", func(context.Context, string, ...string) ([]byte, error) {
			return nil, errOutputTooLarge
		}, BGReasonTooLarge, 0},
		{"other error", func(context.Context, string, ...string) ([]byte, error) {
			return nil, errors.New("boom")
		}, BGReasonFailed + ": boom", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotArgs []string
			l := BGLister{Bin: "/opt/claude", Timeout: 50 * time.Millisecond,
				Run: func(ctx context.Context, bin string, args ...string) ([]byte, error) {
					gotArgs = append([]string{bin}, args...)
					return tc.run(ctx, bin, args...)
				}}
			r := l.ListBackground(context.Background())
			if strings.Join(gotArgs, " ") != "/opt/claude agents --json" {
				t.Fatalf("argv = %v", gotArgs)
			}
			if tc.reason == "" {
				if !r.OK() {
					t.Fatalf("reason = %q", r.Reason)
				}
			} else if !strings.HasPrefix(r.Reason, tc.reason) {
				t.Fatalf("reason = %q, want prefix %q", r.Reason, tc.reason)
			}
			if len(r.Sessions) != tc.count {
				t.Fatalf("sessions = %+v, want %d", r.Sessions, tc.count)
			}
			if strings.ContainsAny(r.Reason, "\x1b\n") {
				t.Fatalf("reason not sanitized: %q", r.Reason)
			}
		})
	}
}

// writeScript writes an executable shell script into a fresh temp dir.
func writeScript(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBGSessionsGracefulExec(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	fixture := filepath.Join(statusFixtureDir, "agents_json_background_entry.json")
	abs, err := filepath.Abs(fixture)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("happy path", func(t *testing.T) {
		bin := writeScript(t, `[ "$1 $2" = "agents --json" ] || exit 9
cat '`+abs+`'
`)
		r := BGLister{Bin: bin}.ListBackground(context.Background())
		if !r.OK() || len(r.Sessions) != 1 || r.Sessions[0].State != "working" {
			t.Fatalf("result = %+v", r)
		}
	})

	t.Run("missing binary", func(t *testing.T) {
		r := BGLister{Bin: filepath.Join(t.TempDir(), "nope")}.ListBackground(context.Background())
		if r.Reason != BGReasonNotFound {
			t.Fatalf("reason = %q", r.Reason)
		}
		r = BGLister{Bin: "adhoc-test-no-such-claude-binary"}.ListBackground(context.Background())
		if r.Reason != BGReasonNotFound {
			t.Fatalf("reason = %q", r.Reason)
		}
	})

	t.Run("old claude", func(t *testing.T) {
		bin := writeScript(t, `echo "error: unknown command 'agents'" >&2; exit 1`)
		r := BGLister{Bin: bin}.ListBackground(context.Background())
		if r.Reason != BGReasonUnsupported {
			t.Fatalf("reason = %q", r.Reason)
		}
	})

	t.Run("slow claude is killed with its children", func(t *testing.T) {
		pidFile := filepath.Join(t.TempDir(), "child.pid")
		bin := writeScript(t, `sleep 30 & echo $! > '`+pidFile+`'; wait`)
		start := time.Now()
		r := BGLister{Bin: bin, Timeout: 300 * time.Millisecond}.ListBackground(context.Background())
		if r.Reason != BGReasonTimeout {
			t.Fatalf("reason = %q", r.Reason)
		}
		if el := time.Since(start); el > 5*time.Second {
			t.Fatalf("took %v", el)
		}
		b, err := os.ReadFile(pidFile)
		if err != nil {
			t.Fatal(err)
		}
		pid := strings.TrimSpace(string(b))
		deadline := time.Now().Add(3 * time.Second)
		for {
			// The orphaned sleep is reaped by init; /proc/<pid> disappears
			// (or turns into a zombie briefly).
			st, err := os.ReadFile("/proc/" + pid + "/stat")
			if err != nil || strings.Contains(string(st), ") Z ") {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("child sleep %s still running", pid)
			}
			time.Sleep(20 * time.Millisecond)
		}
	})

	t.Run("huge output", func(t *testing.T) {
		bin := writeScript(t, `printf '['; head -c 5000000 /dev/zero | tr '\0' ' '; printf ']'`)
		r := BGLister{Bin: bin}.ListBackground(context.Background())
		if r.Reason != BGReasonTooLarge {
			t.Fatalf("reason = %q", r.Reason)
		}
	})
}

func TestBGCacheRateLimits(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	now := time.Unix(1000, 0)
	var nowMu sync.Mutex
	c := &BGCache{
		Lister: BGLister{Run: func(context.Context, string, ...string) ([]byte, error) {
			calls.Add(1)
			<-release
			return nil, &exec.Error{Name: "claude", Err: exec.ErrNotFound}
		}},
		Now: func() time.Time { nowMu.Lock(); defer nowMu.Unlock(); return now },
	}
	advance := func(d time.Duration) { nowMu.Lock(); now = now.Add(d); nowMu.Unlock() }

	if _, ok := c.Last(); ok {
		t.Fatal("Last before any run")
	}
	// Concurrent callers share one run.
	var wg sync.WaitGroup
	results := make([]BGResult, 5)
	for i := range results {
		wg.Add(1)
		go func(i int) { defer wg.Done(); results[i] = c.Get(context.Background()) }(i)
	}
	for calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	if n := calls.Load(); n != 1 {
		t.Fatalf("calls = %d, want 1", n)
	}
	for _, r := range results {
		if r.Reason != BGReasonNotFound {
			t.Fatalf("reason = %q", r.Reason)
		}
	}
	// A failure is cached too: no retry spam within the interval.
	advance(10 * time.Second)
	c.Get(context.Background())
	if n := calls.Load(); n != 1 {
		t.Fatalf("calls after 10s = %d, want 1", n)
	}
	// On demand refresh runs once, then is throttled for 2 s.
	c.Refresh(context.Background())
	c.Refresh(context.Background())
	if n := calls.Load(); n != 2 {
		t.Fatalf("calls after refresh = %d, want 2", n)
	}
	advance(31 * time.Second)
	c.Get(context.Background())
	if n := calls.Load(); n != 3 {
		t.Fatalf("calls after 31s = %d, want 3", n)
	}
	if r, ok := c.Last(); !ok || r.Reason != BGReasonNotFound {
		t.Fatalf("Last = %+v, %v", r, ok)
	}
}
