package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

func TestEventsPlain(t *testing.T) {
	ta := newTestApp(t)
	ta.d.snap = rpc.Snapshot{Sessions: []rpc.SessionView{{ID: "aaaa1111", Short: "aaaa1111", Name: "alpha", Index: 1}}}
	ts := time.Date(2026, 11, 29, 10, 0, 0, 0, time.Local)
	ta.d.events = []rpc.EventView{
		{TS: ts, Kind: "PermissionRequest", Detail: "Bash"},
		{TS: ts.Add(time.Second), Kind: "Stop", Detail: "done \x1b]0;pwned\x07\nsecond line"},
	}
	if code := ta.exec("events", "alpha", "--limit", "5"); code != 0 {
		t.Fatalf("exit %d: %s", code, ta.errb)
	}
	out := ta.out.String()
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "2026-11-29 10:00:00.000") ||
		!strings.Contains(lines[0], "PermissionRequest") || !strings.Contains(lines[1], "done ]0;pwned second line") {
		t.Errorf("output:\n%s", out)
	}
	if strings.ContainsAny(out, "\x1b\x07") {
		t.Errorf("control characters reached the terminal: %q", out)
	}
	calls := ta.d.taken()
	if want := `session.events {"id":"aaaa1111","limit":5}`; calls[len(calls)-1] != want {
		t.Errorf("calls %v, want last %s", calls, want)
	}

	ta.d.events = nil
	if code := ta.exec("events", "aaaa"); code != 0 || !strings.Contains(ta.out.String(), "no events for alpha") {
		t.Errorf("empty: exit %d %q", code, ta.out)
	}
	if code := ta.exec("events", "nope"); code != 1 {
		t.Errorf("unknown session: exit %d", code)
	}
	for _, args := range [][]string{{"events"}, {"events", "a", "b"}, {"notify"}, {"notify", "now"}} {
		if code := ta.exec(args...); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
}

func TestNotifyTestNeedsServer(t *testing.T) {
	ta := newTestApp(t)
	if code := ta.exec("notify", "test"); code != 1 || !strings.Contains(ta.errb.String(), "not running") {
		t.Errorf("exit %d, stderr %q", code, ta.errb)
	}
}
