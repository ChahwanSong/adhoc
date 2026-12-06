package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

func withGuardNow(t *testing.T, now time.Time) {
	prev := guardNow
	guardNow = func() time.Time { return now }
	t.Cleanup(func() { guardNow = prev })
}

func TestGuardWindowStatus(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.Local)
	withGuardNow(t, now)
	ta := newTestApp(t)
	ta.d.results = map[string]any{rpc.MethodGuardWindowStatus: rpc.GuardWindowStatus{Windows: []rpc.WindowView{}}}
	if code := ta.exec("guard", "window", "status"); code != 0 || ta.out.String() != "no maintenance window open\n" {
		t.Fatalf("none: %d %q", code, ta.out.String())
	}
	ta.d.results[rpc.MethodGuardWindowStatus] = rpc.GuardWindowStatus{Windows: []rpc.WindowView{
		{SID: "a", Name: "fix\x1b[31m", Hosts: []string{"gpu3", "gpu4"}, Until: now.Add(23 * time.Minute)},
		{SID: "b", Name: "web", Hosts: []string{"gpu5"}, Until: now.Add(10 * time.Minute), NoPrompt: true},
	}}
	ta.exec("guard", "window", "status")
	want := "window fix [31m: gpu3,gpu4 until 10:23 (23m left)\nwindow web: gpu5 until 10:10 (10m left), Claude cannot prompt\n"
	if got := strings.ReplaceAll(ta.out.String(), "\x1b", ""); got != want {
		t.Errorf("two windows:\n%q\nwant\n%q", ta.out.String(), want)
	}
	if strings.Contains(ta.out.String(), "\x1b") {
		t.Error("escape printed")
	}
	if code := ta.exec("guard", "window", "status", "--json"); code != 0 || !strings.Contains(ta.out.String(), `"hosts": [`) {
		t.Errorf("json: %d %s", code, ta.out.String())
	}
	// The subagent checkbox and a no_prompt_max cap show in the line.
	ta.d.results[rpc.MethodGuardWindowStatus] = rpc.GuardWindowStatus{Windows: []rpc.WindowView{
		{SID: "a", Name: "fix", Hosts: []string{"gpu3"}, OpenedAt: now.Add(-time.Hour), Until: now.Add(23 * time.Hour), Subagents: true, NoPrompt: true},
		{SID: "b", Name: "web", Hosts: []string{"gpu5"}, OpenedAt: now.Add(-10 * time.Minute), Until: now.Add(50 * time.Minute), CappedMode: "unknown"},
	}}
	ta.exec("guard", "window", "status")
	want = "window fix: gpu3 until 09:00 (23h left), subagent commands included, Claude cannot prompt\n" +
		"window web: gpu5 until 10:50 (50m left), capped at 1h (opened while Claude's mode was unknown)\n"
	if got := ta.out.String(); got != want {
		t.Errorf("subagents and cap:\n%q\nwant\n%q", got, want)
	}
	if code := ta.exec("guard", "window", "status", "--json"); code != 0 || !strings.Contains(ta.out.String(), `"subagents": true`) {
		t.Errorf("json subagents: %d %s", code, ta.out.String())
	}
}

func TestGuardWindowClose(t *testing.T) {
	ta := newTestApp(t)
	ta.d.results = map[string]any{rpc.MethodGuardWindowClose: rpc.GuardWindowCloseResult{Closed: []string{"fix"}}}
	for _, c := range []struct {
		args []string
		call string
	}{
		{[]string{"guard", "window", "close"}, `guard.window.close {}`},
		{[]string{"guard", "window", "close", "fix"}, `guard.window.close {"sid":"fix"}`},
		{[]string{"guard", "window", "close", "--all"}, `guard.window.close {"all":true}`},
	} {
		ta.d.taken()
		if code := ta.exec(c.args...); code != 0 || ta.out.String() != "closed fix\n" {
			t.Errorf("%v: %d %q", c.args, code, ta.out.String())
		}
		if calls := ta.d.taken(); len(calls) != 1 || calls[0] != c.call {
			t.Errorf("%v: calls %q", c.args, calls)
		}
	}
	ta.d.results[rpc.MethodGuardWindowClose] = rpc.GuardWindowCloseResult{Closed: []string{}}
	ta.exec("guard", "window", "close", "web")
	if ta.out.String() != "no maintenance window open for web\n" {
		t.Errorf("none: %q", ta.out.String())
	}
}

func TestGuardWindowUsage(t *testing.T) {
	ta := newTestApp(t)
	for _, args := range [][]string{{"guard"}, {"guard", "window"}, {"guard", "window", "open"}, {"guard", "window", "open", "gpu3"},
		{"guard", "bypass", "on"}} {
		if code := ta.exec(args...); code != 2 || !strings.Contains(ta.errb.String(), guardUsage) {
			t.Errorf("%v: %d %q", args, code, ta.errb.String())
		}
	}
	if calls := ta.d.taken(); len(calls) != 0 {
		t.Errorf("calls %q", calls)
	}
	ta.d.errs = map[string]string{rpc.MethodGuardWindowStatus: `unknown method "guard.window.status"`}
	if code := ta.exec("guard", "window", "status"); code == 0 || !strings.Contains(ta.errb.String(), "older than this adhoc") {
		t.Errorf("old daemon: %d %q", code, ta.errb.String())
	}
}

func TestHelpTextHidesGuard(t *testing.T) {
	for _, w := range []string{"guard window", "\n  guard ", "maintenance", "form window"} {
		if strings.Contains(helpText, w) {
			t.Errorf("helpText mentions %q", w)
		}
	}
}

func TestListWindowLines(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.Local)
	withGuardNow(t, now)
	ta := newTestApp(t)
	ta.d.snap = rpc.Snapshot{Sessions: []rpc.SessionView{
		{ID: "aaaaaaaa-1", Short: "aaaaaaaa", Name: "fix", State: "idle", Index: 1,
			Window: &rpc.WindowView{Name: "fix\nnext", Hosts: []string{"gpu3"}, Until: now.Add(30 * time.Minute)}},
		{ID: "bbbbbbbb-2", Short: "bbbbbbbb", Name: "web", State: "idle", Index: 2},
	}}
	ta.exec("ls")
	if !strings.Contains(ta.out.String(), "\nwindow fix next: gpu3 until 10:30 (30m left)\n") {
		t.Errorf("ls:\n%s", ta.out.String())
	}
}
