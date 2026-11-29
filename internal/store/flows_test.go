package store

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestFlowCRUD(t *testing.T) {
	s, _ := openTemp(t)
	ctx := context.Background()

	f := &Flow{ID: "f1", Goal: "add usage", Cwd: "/repo", BaseBranch: "main", State: "pending"}
	if err := s.CreateFlow(ctx, f); err != nil {
		t.Fatal(err)
	}
	if f.OptionsJSON != "{}" || f.CreatedAt.IsZero() {
		t.Errorf("defaults not applied: %+v", f)
	}
	if err := s.CreateFlow(ctx, &Flow{ID: "f1"}); err == nil {
		t.Error("duplicate flow id accepted")
	}
	if err := s.CreateFlow(ctx, &Flow{}); err == nil {
		t.Error("empty flow id accepted")
	}

	f.State, f.Summary, f.Branch, f.Worktree, f.BaseCommit = "done", "ok", "adhoc/flow-f1", "/repo/.adhoc/worktrees/flow-f1", "abc"
	if err := s.UpdateFlow(ctx, f); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetFlow(ctx, "f1")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, f) {
		t.Errorf("GetFlow = %+v\nwant %+v", got, f)
	}
	if err := s.UpdateFlow(ctx, &Flow{ID: "nope"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("UpdateFlow(missing) = %v", err)
	}
	if _, err := s.GetFlow(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetFlow(missing) = %v", err)
	}

	later := &Flow{ID: "f2", CreatedAt: f.CreatedAt.Add(time.Second)}
	if err := s.CreateFlow(ctx, later); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListFlows(ctx)
	if err != nil || len(list) != 2 || list[0].ID != "f2" || list[1].ID != "f1" {
		t.Fatalf("ListFlows = %v, %v", list, err)
	}

	tasks := []FlowTask{
		{ID: "b", Seq: 1, Title: "B", Role: "implementer", Kind: "write", Deps: []string{"a"}, Files: []string{"x.go"}, State: "pending"},
		{ID: "a", Seq: 0, Title: "A", Role: "explorer", Kind: "read", State: "pending"},
	}
	if err := s.ReplaceFlowTasks(ctx, "f1", tasks); err != nil {
		t.Fatal(err)
	}
	ts, err := s.ListFlowTasks(ctx, "f1")
	if err != nil || len(ts) != 2 || ts[0].ID != "a" || ts[1].ID != "b" {
		t.Fatalf("ListFlowTasks = %v, %v", ts, err)
	}
	if ts[0].Deps == nil || len(ts[0].Deps) != 0 || !reflect.DeepEqual(ts[1].Deps, []string{"a"}) || !reflect.DeepEqual(ts[1].Files, []string{"x.go"}) {
		t.Errorf("lists = %#v %#v %#v", ts[0].Deps, ts[1].Deps, ts[1].Files)
	}

	b := ts[1]
	b.State, b.Attempt, b.SessionUUID, b.ResultJSON = "done", 2, "uuid", `{"ok":true}`
	b.StartedAt, b.EndedAt = time.UnixMilli(1000), time.UnixMilli(2000)
	if err := s.PutFlowTask(ctx, b); err != nil {
		t.Fatal(err)
	}
	gb, err := s.GetFlowTask(ctx, "f1", "b")
	if err != nil || !reflect.DeepEqual(gb, b) {
		t.Errorf("GetFlowTask = %+v, %v\nwant %+v", gb, err, b)
	}
	if _, err := s.GetFlowTask(ctx, "f1", "zz"); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetFlowTask(missing) = %v", err)
	}
	if err := s.PutFlowTask(ctx, &FlowTask{FlowID: "missing", ID: "x"}); err == nil {
		t.Error("task of a missing flow accepted (foreign key)")
	}

	// Replacing drops tasks no longer in the plan.
	if err := s.ReplaceFlowTasks(ctx, "f1", tasks[1:]); err != nil {
		t.Fatal(err)
	}
	if ts, _ := s.ListFlowTasks(ctx, "f1"); len(ts) != 1 {
		t.Errorf("after replace: %d tasks", len(ts))
	}

	if err := s.DeleteFlow(ctx, "f1"); err != nil {
		t.Fatal(err)
	}
	if ts, _ := s.ListFlowTasks(ctx, "f1"); len(ts) != 0 {
		t.Errorf("tasks survive their flow: %v", ts)
	}
	if err := s.DeleteFlow(ctx, "f1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("DeleteFlow twice = %v", err)
	}
}

func TestFlowPartialUpdates(t *testing.T) {
	s, _ := openTemp(t)
	ctx := context.Background()
	f := &Flow{ID: "f1", Goal: "g", Cwd: "/repo", State: "pending", OptionsJSON: `{"maxPar":2}`}
	if err := s.CreateFlow(ctx, f); err != nil {
		t.Fatal(err)
	}
	// An approval changes the options while the runner holds an old copy.
	if err := s.SetFlowOptions(ctx, "f1", `{"allow":["Bash(make *)"]}`); err != nil {
		t.Fatal(err)
	}
	stale := *f
	stale.State, stale.Summary, stale.Branch = "running", "s", "adhoc/flow-f1"
	stale.Goal, stale.Cwd = "changed", "/elsewhere"
	if err := s.UpdateFlowProgress(ctx, &stale); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetFlow(ctx, "f1")
	if err != nil {
		t.Fatal(err)
	}
	if got.OptionsJSON != `{"allow":["Bash(make *)"]}` || got.Goal != "g" || got.Cwd != "/repo" {
		t.Errorf("UpdateFlowProgress overwrote goal/cwd/options: %+v", got)
	}
	if got.State != "running" || got.Summary != "s" || got.Branch != "adhoc/flow-f1" || !got.UpdatedAt.Equal(stale.UpdatedAt) {
		t.Errorf("UpdateFlowProgress = %+v", got)
	}
	if err := s.SetFlowState(ctx, "f1", "cancelled", "by user"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetFlow(ctx, "f1"); got.State != "cancelled" || got.Error != "by user" || got.Summary != "s" {
		t.Errorf("SetFlowState = %+v", got)
	}
	for name, err := range map[string]error{
		"progress": s.UpdateFlowProgress(ctx, &Flow{ID: "nope"}),
		"options":  s.SetFlowOptions(ctx, "nope", "{}"),
		"state":    s.SetFlowState(ctx, "nope", "x", ""),
	} {
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("%s(missing) = %v", name, err)
		}
	}
}
