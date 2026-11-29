package status

import (
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/claude"
)

func TestInfoEqual(t *testing.T) {
	sa := Subagent{ID: "a1", Type: "adhoc:researcher", Started: t0}
	base := Info{
		State: Working, Detail: "background", Since: t0, Tool: "Bash",
		Subagents: map[string]Subagent{"a1": sa}, LastMessage: "끝",
		HookAt: t1, ProcAt: t0, ScreenAt: t1,
	}
	same := base
	same.Subagents = map[string]Subagent{"a1": sa}
	same.Since = t0.In(time.FixedZone("KST", 9*3600)) // same instant
	if !base.Equal(same) {
		t.Errorf("Equal(%+v, %+v) = false, want true", base, same)
	}
	if !(Info{State: Idle}).Equal(Info{State: Idle, Subagents: map[string]Subagent{}}) {
		t.Error("nil and empty Subagents should be equal")
	}

	for name, mut := range map[string]func(*Info){
		"state":     func(i *Info) { i.State = Idle },
		"tool":      func(i *Info) { i.Tool = "Read" },
		"message":   func(i *Info) { i.LastMessage = "" },
		"hookAt":    func(i *Info) { i.HookAt = t0 },
		"procAt":    func(i *Info) { i.ProcAt = t1 },
		"screenAt":  func(i *Info) { i.ScreenAt = t0 },
		"subagent":  func(i *Info) { i.Subagents = map[string]Subagent{"a2": sa} },
		"no agents": func(i *Info) { i.Subagents = nil },
		"agentType": func(i *Info) { i.Subagents = map[string]Subagent{"a1": {ID: "a1", Type: "x", Started: t0}} },
		"recent":    func(i *Info) { i.Recent = []Subagent{sa} },
		"turnAt":    func(i *Info) { i.TurnAt = t1 },
		"convAt":    func(i *Info) { i.ConvAt = t1 },
		"agentHeld": func(i *Info) {
			i.Subagents = map[string]Subagent{"a1": {ID: "a1", Type: sa.Type, Started: t0, Held: t1}}
		},
		"agentMsg": func(i *Info) {
			i.Subagents = map[string]Subagent{"a1": {ID: "a1", Type: sa.Type, Started: t0, LastMessage: "x"}}
		},
		"agentEnd": func(i *Info) {
			i.Subagents = map[string]Subagent{"a1": {ID: "a1", Type: sa.Type, Started: t0, Ended: t1}}
		},
	} {
		other := base
		mut(&other)
		if base.Equal(other) {
			t.Errorf("%s: Equal = true, want false", name)
		}
	}
}

func TestInfoAttention(t *testing.T) {
	for _, tc := range []struct {
		in   Info
		want bool
	}{
		{Info{State: NeedsInput}, true},
		{Info{State: Done, Unread: true}, true},
		{Info{State: Done}, false},
		{Info{State: Working, Unread: true}, false},
		{Info{State: Error}, false},
	} {
		if got := tc.in.Attention(); got != tc.want {
			t.Errorf("%+v.Attention() = %v, want %v", tc.in, got, tc.want)
		}
	}
}

// The v0.1 reducers must carry the hook-derived fields through unchanged.
func TestV01ReducersKeepHookFields(t *testing.T) {
	prev := Info{
		State: Working, Since: t0, Tool: "Bash",
		Subagents:   map[string]Subagent{"a1": {ID: "a1", Type: "adhoc:r", Started: t0}},
		LastMessage: "hi", HookAt: t0, ProcAt: t0, ScreenAt: t0,
	}
	check := func(name string, got Info) {
		t.Helper()
		if got.Tool != prev.Tool || len(got.Subagents) != 1 || got.LastMessage != prev.LastMessage ||
			!got.HookAt.Equal(t0) || !got.ProcAt.Equal(t0) || !got.ScreenAt.Equal(t0) {
			t.Errorf("%s dropped hook fields: %+v", name, got)
		}
	}
	check("ApplyProc", ApplyProc(prev, claude.ProcStatus{Status: "idle"}, t1))
	check("MarkSeen", MarkSeen(prev))
	// ApplyDeath keeps them too, except that the turn is over: the running
	// subagents finish at the death (a crash fires no Stop or SessionEnd).
	dead := ApplyDeath(prev, 1, 0, t1)
	if dead.Tool != prev.Tool || dead.LastMessage != prev.LastMessage || !dead.HookAt.Equal(t0) ||
		len(dead.Subagents) != 0 || len(dead.Recent) != 1 || !dead.Recent[0].Ended.Equal(t1) {
		t.Errorf("ApplyDeath: %+v", dead)
	}
}
