package rpc

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

// v0.1 peers must keep decoding v0.2 snapshots and vice versa: the v0.2
// SessionView fields are optional and omitted when empty.
func TestSessionViewJSONBackwardCompatible(t *testing.T) {
	v01 := `{"id":"x","short":"x","name":"n","cwd":"/","state":"idle","detail":"","profile":"","unread":false,"pinned":false,"dead":false,"index":1,"since":"2026-11-29T10:00:00Z"}`
	var got SessionView
	if err := json.Unmarshal([]byte(v01), &got); err != nil {
		t.Fatal(err)
	}
	if got.Tool != "" || got.Subagents != 0 || got.LastMessage != "" || got.Attention || got.Git != nil {
		t.Errorf("v0.1 JSON decoded with v0.2 fields set: %+v", got)
	}

	b, err := json.Marshal(SessionView{ID: "x", Since: time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{`"tool"`, `"subagents"`, `"lastMessage"`, `"attention"`, `"orchestrate"`, `"agents"`, `"git"`} {
		if strings.Contains(string(b), k) {
			t.Errorf("empty %s not omitted: %s", k, b)
		}
	}

	full := SessionView{ID: "x", Tool: "Bash", Subagents: 3, LastMessage: "완료", Attention: true,
		Agents: []AgentView{
			{ID: "a1", Type: "adhoc:implementer", State: AgentRunning, Since: time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)},
			{ID: "a2", Type: "adhoc:reviewer", State: AgentDone, Since: time.Date(2026, 11, 29, 10, 1, 0, 0, time.UTC), Summary: "통과"},
		},
		Git: &GitView{Branch: "feat/한글", Dirty: true, Conflicts: 1, Ahead: 2, Behind: 3, Stale: true}}
	b, err = json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	var back SessionView
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, full) {
		t.Errorf("round trip = %+v, want %+v", back, full)
	}
}

// v0.8: Flows are omitted when there are none (older peers see the same
// JSON) and round-trip with their tasks.
func TestSnapshotFlowsOptional(t *testing.T) {
	b, err := json.Marshal(Snapshot{Version: "v"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"flows"`) {
		t.Errorf("empty Flows not omitted: %s", b)
	}
	at := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	s := Snapshot{Flows: []FlowView{{ID: "3f2a9c1b", Goal: "README에 사용법", Cwd: "/w", State: "running", Detail: "level 1",
		Done: 1, Total: 2, Running: true, Created: at, Updated: at,
		Tasks: []FlowTaskView{
			{ID: "a", Title: "A", Role: "explorer", Kind: "read", State: "done", Attempt: 1, Started: at, Ended: at, Session: true},
			{ID: "b", Role: "implementer", Kind: "write", State: "needs_approval", Approve: []string{"Bash(rm -rf build)"}},
		}}}}
	b, err = json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var back Snapshot
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back.Flows, s.Flows) {
		t.Errorf("round trip = %+v", back.Flows)
	}
	if strings.Contains(string(b), `"ended":"0001`) || strings.Contains(string(b), `"needsRule"`) {
		t.Errorf("zero task fields not omitted: %s", b)
	}
}

// A v0.3 snapshot carries Restore only while a restore runs, so v0.2 peers
// see the same JSON as before; a v0.2 snapshot decodes with Restore nil.
func TestSnapshotRestoreOptional(t *testing.T) {
	b, err := json.Marshal(Snapshot{Version: "v"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"restore"`) {
		t.Errorf("nil Restore not omitted: %s", b)
	}
	var back Snapshot
	if err := json.Unmarshal(b, &back); err != nil || back.Restore != nil {
		t.Errorf("decode = %+v, %v", back, err)
	}
	b, err = json.Marshal(Snapshot{Restore: &RestoreStatus{Running: true, Done: 1, Total: 3}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"restore":{"running":true,"done":1,"total":3}`) {
		t.Errorf("restore JSON = %s", b)
	}
}

// v0.10.5: the killEnded and restore results omit what is empty and
// round-trip.
func TestKillEndedTypesJSON(t *testing.T) {
	b, err := json.Marshal(KillEndedResult{})
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{}` {
		t.Errorf("empty KillEndedResult = %s", b)
	}
	res := KillEndedResult{
		Killed:  []KilledSession{{ID: "a1", Name: "api"}, {ID: "w1", Name: "wt", Worktree: "/r/.wt/wt", Branch: "adhoc/wt"}},
		Skipped: []KillSkip{{ID: "s1", Name: "s", Reason: "s is no longer ended (suspended)"}},
	}
	if b, err = json.Marshal(res); err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(b), `"worktree"`) != 1 {
		t.Errorf("empty worktree not omitted: %s", b)
	}
	var back KillEndedResult
	if err := json.Unmarshal(b, &back); err != nil || !reflect.DeepEqual(back, res) {
		t.Errorf("round trip = %+v, %v", back, err)
	}

	at := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	arch := ArchivedResult{Keep: 200, Sessions: []ArchivedView{
		{ID: "x", Short: "x", Name: "작업", Cwd: "/w", ClaudeSessionID: "u", KilledAt: at},
		{ID: "y", Short: "y", Name: "b", Cwd: "/gone", KilledAt: at, Model: "haiku", Problem: "cwd missing"},
	}}
	if b, err = json.Marshal(arch); err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(b), `"problem"`) != 1 || strings.Count(string(b), `"model"`) != 1 {
		t.Errorf("empty fields not omitted: %s", b)
	}
	var archBack ArchivedResult
	if err := json.Unmarshal(b, &archBack); err != nil || !reflect.DeepEqual(archBack, arch) {
		t.Errorf("round trip = %+v, %v", archBack, err)
	}
	if b, _ = json.Marshal(RestoreResult{ID: "x", Name: "a"}); string(b) != `{"id":"x","name":"a"}` {
		t.Errorf("RestoreResult = %s", b)
	}
}
