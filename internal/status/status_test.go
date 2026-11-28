package status

import (
	"maps"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/claude"
)

var (
	t0 = time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	t1 = t0.Add(time.Minute)
)

func TestApplyProcTransitions(t *testing.T) {
	tests := []struct {
		name       string
		prev       Info
		status     string
		waitingFor string
		want       Info
	}{
		{"starting busy", Info{State: Starting, Since: t0}, "busy", "",
			Info{State: Working, Since: t1}},
		{"working busy keeps since", Info{State: Working, Since: t0}, "busy", "",
			Info{State: Working, Since: t0}},
		{"working waiting", Info{State: Working, Since: t0}, "waiting", "permission prompt",
			Info{State: NeedsInput, Detail: "permission prompt", Since: t1}},
		{"waiting detail change keeps since", Info{State: NeedsInput, Detail: "permission prompt", Since: t0}, "waiting", "dialog open",
			Info{State: NeedsInput, Detail: "dialog open", Since: t0}},
		{"needs input busy clears detail", Info{State: NeedsInput, Detail: "input needed", Since: t0}, "busy", "",
			Info{State: Working, Since: t1}},
		{"working idle is done", Info{State: Working, Since: t0}, "idle", "",
			Info{State: Done, Unread: true, Since: t1}},
		{"done idle stays done", Info{State: Done, Unread: true, Since: t0}, "idle", "",
			Info{State: Done, Unread: true, Since: t0}},
		{"starting idle", Info{State: Starting, Since: t0}, "idle", "",
			Info{State: Idle, Since: t1}},
		{"needs input idle", Info{State: NeedsInput, Detail: "permission prompt", Since: t0}, "idle", "",
			Info{State: Idle, Since: t1}},
		{"idle idle keeps since and unread", Info{State: Idle, Unread: true, Since: t0}, "idle", "",
			Info{State: Idle, Unread: true, Since: t0}},
		{"busy keeps unread", Info{State: Idle, Unread: true, Since: t0}, "busy", "",
			Info{State: Working, Unread: true, Since: t1}},
		{"exited busy revives", Info{State: Exited, Detail: "exit 1", Since: t0}, "busy", "",
			Info{State: Working, Since: t1}},
		{"unknown status unchanged", Info{State: Working, Detail: "x", Since: t0}, "compacting", "",
			Info{State: Working, Detail: "x", Since: t0}},
		{"empty status unchanged", Info{State: Idle, Since: t0}, "", "",
			Info{State: Idle, Since: t0}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ps := claude.ProcStatus{Status: tc.status, WaitingFor: tc.waitingFor}
			if got := ApplyProc(tc.prev, ps, t1); !got.Equal(tc.want) {
				t.Fatalf("ApplyProc(%+v, %q) = %+v, want %+v", tc.prev, tc.status, got, tc.want)
			}
		})
	}
}

func TestApplyDeath(t *testing.T) {
	tests := []struct {
		name           string
		prev           Info
		status, signal int
		want           Info
	}{
		{"clean exit", Info{State: Idle, Since: t0}, 0, 0,
			Info{State: Exited, Detail: "exit 0", Since: t1}},
		{"exit code", Info{State: Working, Since: t0}, 1, 0,
			Info{State: Exited, Detail: "exit 1", Since: t1}},
		{"signal wins", Info{State: Done, Unread: true, Since: t0}, 0, 9,
			Info{State: Exited, Detail: "signal 9", Unread: true, Since: t1}},
		{"already exited keeps since", Info{State: Exited, Detail: "exit 1", Since: t0}, 0, 15,
			Info{State: Exited, Detail: "signal 15", Since: t0}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ApplyDeath(tc.prev, tc.status, tc.signal, t1); !got.Equal(tc.want) {
				t.Fatalf("ApplyDeath = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestDoneBecomesIdleOnSeen(t *testing.T) {
	done := ApplyProc(Info{State: Working, Since: t0}, claude.ProcStatus{Status: "idle"}, t1)
	got := MarkSeen(done)
	want := Info{State: Idle, Since: t1}
	if !got.Equal(want) {
		t.Fatalf("MarkSeen(%+v) = %+v, want %+v", done, got, want)
	}

	needs := Info{State: NeedsInput, Detail: "permission prompt", Unread: true, Since: t0}
	want = Info{State: NeedsInput, Detail: "permission prompt", Since: t0}
	if got := MarkSeen(needs); !got.Equal(want) {
		t.Fatalf("MarkSeen(%+v) = %+v, want %+v", needs, got, want)
	}
}

func TestCounts(t *testing.T) {
	infos := []Info{
		{State: Working}, {State: Idle}, {State: Working},
		{State: NeedsInput}, {State: Done, Unread: true},
	}
	want := map[State]int{Working: 2, Idle: 1, NeedsInput: 1, Done: 1}
	if got := Counts(infos); !maps.Equal(got, want) {
		t.Fatalf("Counts = %v, want %v", got, want)
	}
	if got := Counts(nil); len(got) != 0 {
		t.Fatalf("Counts(nil) = %v, want empty", got)
	}
}

func TestAttention(t *testing.T) {
	for _, c := range []struct {
		info Info
		want bool
	}{
		{Info{State: NeedsInput}, true},
		{Info{State: Done, Unread: true}, true},
		{Info{State: Done}, false},
		{Info{State: Suspended, Unread: true}, true},
		{Info{State: Suspended}, false},
		{Info{State: Exited, Unread: true}, false},
		{Info{State: Idle, Unread: true}, false},
	} {
		if got := c.info.Attention(); got != c.want {
			t.Errorf("Attention(%s unread=%v) = %v, want %v", c.info.State, c.info.Unread, got, c.want)
		}
	}
}
