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
