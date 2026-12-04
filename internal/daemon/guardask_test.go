package daemon

import (
	"os"
	"slices"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/hook"
)

// TestGuardAskEvent: a spooled GuardAsk (the guard hook's record of an
// ask) is drained into a guard-ask event, rate-limited, without changing
// the session's status; a foreign claude's is dropped.
func TestGuardAskEvent(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	a := e.newSession("a")
	e.waitReady(a)
	before, _ := view(e.state(), a)
	now := time.Now()
	at := func(ms int) int64 { return now.Add(time.Duration(ms) * time.Millisecond).UnixNano() }
	for _, ev := range []hook.Event{
		{Event: hook.GuardAsk, TS: at(0), SID: a, ToolName: "Bash", PermissionMode: "default", Message: "gpu1 · rm -rf · ssh gpu1 rm -rf /x"},
		{Event: hook.GuardAsk, TS: at(10), SID: a, ToolName: "Bash", PermissionMode: "default", Message: "gpu1 · rm -rf · ssh gpu1 rm -rf /x"},
		{Event: hook.GuardAsk, TS: at(20), SID: a, ToolName: "Bash", AgentID: "a1", AgentType: "adhoc:remote-ops", Message: "gpu1 · reboot · ssh gpu1 reboot"},
		// Another claude running inside the session (its parent is not the
		// tmux server nor the pane): dropped.
		{Event: hook.GuardAsk, TS: at(30), SID: a, ClaudePID: os.Getpid(), ToolName: "Bash", Message: "foreign"},
	} {
		if err := hook.AppendSpool(e.p.SpoolFile, ev); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		got = got[:0]
		for _, ev := range e.events(a, 0) {
			if ev.Kind == eventKindGuardAsk {
				got = append(got, ev.Detail)
			}
		}
		if len(got) >= 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	want := []string{
		"asked: gpu1 · rm -rf · ssh gpu1 rm -rf /x [mode default]",
		"asked: gpu1 · reboot · ssh gpu1 reboot (subagent adhoc:remote-ops) [mode unknown]",
	}
	time.Sleep(3 * tickInterval)
	got = got[:0]
	for _, ev := range e.events(a, 0) {
		if ev.Kind == eventKindGuardAsk {
			got = append(got, ev.Detail)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("guard-ask events %q, want %q", got, want)
	}
	after, _ := view(e.state(), a)
	if after.State != before.State || after.Detail != before.Detail {
		t.Errorf("status changed: %+v -> %+v", before, after)
	}
}

func TestGuardAskLimit(t *testing.T) {
	var l guardAskLimit
	t0 := time.Unix(1000, 0)
	if !l.allow("s", "x", t0) || l.allow("s", "x", t0.Add(30*time.Second)) || !l.allow("s", "x", t0.Add(61*time.Second)) {
		t.Fatal("repeat window")
	}
	if !l.allow("t", "x", t0) {
		t.Fatal("other session limited")
	}
	n := 0
	for i := range 300 {
		if l.allow("u", string(rune('a'+i%26))+string(rune(i)), t0.Add(time.Duration(i)*time.Second)) {
			n++
		}
	}
	if n != guardAskPerHour {
		t.Fatalf("%d recorded in an hour, want %d", n, guardAskPerHour)
	}
	if !l.allow("u", "later", t0.Add(2*time.Hour)) {
		t.Fatal("next hour limited")
	}
}
