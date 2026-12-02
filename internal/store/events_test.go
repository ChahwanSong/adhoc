package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestEventsAddListOrder(t *testing.T) {
	s, _ := openTemp(t)
	ctx := context.Background()
	mustCreate(t, s, &Session{ID: "s1"})
	mustCreate(t, s, &Session{ID: "s2"})

	base := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	add := func(sid string, at time.Duration, kind string) Event {
		t.Helper()
		ev := Event{SessionID: sid, TS: base.Add(at), Kind: kind, Detail: "상세 " + kind}
		if err := s.AddEvent(ctx, &ev); err != nil {
			t.Fatalf("AddEvent: %v", err)
		}
		if ev.ID == 0 {
			t.Fatal("AddEvent left ID zero")
		}
		return ev
	}
	// Inserted out of TS order (async hooks): listing orders by TS.
	e2 := add("s1", 2*time.Second, "PostToolUse")
	e1 := add("s1", time.Second+123456789, "PreToolUse") // sub-ms part dropped
	e3 := add("s1", 3*time.Second, "Stop")
	add("s2", time.Second, "SessionStart")

	if !e1.TS.Equal(base.Add(time.Second + 123*time.Millisecond)) {
		t.Errorf("AddEvent TS = %v, want ms precision", e1.TS)
	}

	got, err := s.ListEvents(ctx, "s1", 0)
	if err != nil {
		t.Fatal(err)
	}
	want := []Event{e1, e2, e3}
	if len(got) != len(want) {
		t.Fatalf("ListEvents = %d events, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.ID != w.ID || g.SessionID != w.SessionID || !g.TS.Equal(w.TS) || g.Kind != w.Kind || g.Detail != w.Detail {
			t.Errorf("event %d = %+v, want %+v", i, g, w)
		}
	}

	// limit returns the newest events, still oldest first.
	got, err = s.ListEvents(ctx, "s1", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Kind != "PostToolUse" || got[1].Kind != "Stop" {
		t.Errorf("ListEvents limit 2 = %+v, want PostToolUse, Stop", got)
	}

	if got, err := s.ListEvents(ctx, "nobody", 10); err != nil || len(got) != 0 {
		t.Errorf("ListEvents(unknown) = %v, %v; want empty", got, err)
	}
}

func TestAddEventDefaultsAndErrors(t *testing.T) {
	s, _ := openTemp(t)
	ctx := context.Background()
	mustCreate(t, s, &Session{ID: "s1"})

	before := time.Now().Add(-time.Second)
	ev := Event{SessionID: "s1", Kind: "state"}
	if err := s.AddEvent(ctx, &ev); err != nil {
		t.Fatal(err)
	}
	if ev.TS.Before(before) || ev.TS.After(time.Now().Add(time.Second)) {
		t.Errorf("zero TS set to %v, want about now", ev.TS)
	}
	if err := s.AddEvent(ctx, &Event{Kind: "x"}); err == nil {
		t.Error("AddEvent with empty session id succeeded")
	}
	if err := s.AddEvent(ctx, &Event{SessionID: "missing", Kind: "x"}); err == nil {
		t.Error("AddEvent for a missing session succeeded")
	}
}

func TestPruneEventsPerSession(t *testing.T) {
	s, _ := openTemp(t)
	ctx := context.Background()
	mustCreate(t, s, &Session{ID: "s1"})
	mustCreate(t, s, &Session{ID: "s2"})
	base := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	for i := range 10 {
		if err := s.AddEvent(ctx, &Event{SessionID: "s1", TS: base.Add(time.Duration(i) * time.Second), Kind: fmt.Sprint(i)}); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 2 {
		if err := s.AddEvent(ctx, &Event{SessionID: "s2", TS: base, Kind: fmt.Sprint(i)}); err != nil {
			t.Fatal(err)
		}
	}

	n, err := s.PruneEvents(ctx, 3)
	if err != nil {
		t.Fatal(err)
	}
	if n != 7 {
		t.Errorf("PruneEvents deleted %d, want 7", n)
	}
	got, err := s.ListEvents(ctx, "s1", 0)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, ev := range got {
		kinds = append(kinds, ev.Kind)
	}
	if fmt.Sprint(kinds) != "[7 8 9]" {
		t.Errorf("s1 after prune = %v, want [7 8 9]", kinds)
	}
	if got, _ := s.ListEvents(ctx, "s2", 0); len(got) != 2 {
		t.Errorf("s2 after prune has %d events, want 2 (under the limit)", len(got))
	}

	if n, err := s.PruneEvents(ctx, 3); err != nil || n != 0 {
		t.Errorf("second PruneEvents = %d, %v; want 0, nil", n, err)
	}
}

// TestPruneSessionEvents: only the named sessions are pruned, keeping the
// newest rows by TS then insertion, like PruneEvents.
func TestPruneSessionEvents(t *testing.T) {
	s, _ := openTemp(t)
	ctx := context.Background()
	mustCreate(t, s, &Session{ID: "s1"})
	mustCreate(t, s, &Session{ID: "s2"})
	base := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	var evs []*Event
	for i := range 10 {
		// Two rows per timestamp: insertion order breaks the tie.
		evs = append(evs, &Event{SessionID: "s1", TS: base.Add(time.Duration(i/2) * time.Second), Kind: fmt.Sprint(i)},
			&Event{SessionID: "s2", TS: base, Kind: fmt.Sprint(i)})
	}
	if _, err := s.AddEvents(ctx, evs); err != nil {
		t.Fatal(err)
	}
	n, err := s.PruneSessionEvents(ctx, []string{"s1", "nosuch"}, 3)
	if err != nil || n != 7 {
		t.Fatalf("PruneSessionEvents = %d, %v; want 7", n, err)
	}
	got, _ := s.ListEvents(ctx, "s1", 0)
	var kinds []string
	for _, ev := range got {
		kinds = append(kinds, ev.Kind)
	}
	if fmt.Sprint(kinds) != "[7 8 9]" {
		t.Errorf("s1 after prune = %v, want [7 8 9]", kinds)
	}
	if got, _ := s.ListEvents(ctx, "s2", 0); len(got) != 10 {
		t.Errorf("s2 (not named) has %d events, want 10", len(got))
	}
}

func TestEventsDeletedWithSession(t *testing.T) {
	s, _ := openTemp(t)
	ctx := context.Background()
	mustCreate(t, s, &Session{ID: "s1"})
	if err := s.AddEvent(ctx, &Event{SessionID: "s1", Kind: "Stop"}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteSession(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ListEvents(ctx, "s1", 0); err != nil || len(got) != 0 {
		t.Errorf("events after DeleteSession = %v, %v; want none", got, err)
	}
	if _, err := s.GetSession(ctx, "s1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetSession after delete: %v", err)
	}
}

// TestMigrateFromV1 opens a database created by v0.1 (schema version 1)
// and checks the events table is added without touching sessions.
func TestMigrateFromV1(t *testing.T) {
	s, path := openTemp(t)
	ctx := context.Background()
	mustCreate(t, s, &Session{ID: "old", Name: "v0.1 row"})
	// Roll the schema back to v0.1.
	for _, q := range []string{
		"ALTER TABLE sessions DROP COLUMN max_subagents",
		"ALTER TABLE sessions DROP COLUMN worktree",
		"ALTER TABLE sessions DROP COLUMN branch",
		"ALTER TABLE sessions DROP COLUMN kind",
		"ALTER TABLE sessions DROP COLUMN attach_id",
		"DROP INDEX sessions_archived",
		"ALTER TABLE sessions DROP COLUMN archived_at",
		"DROP TABLE events",
		"DROP TABLE flow_tasks",
		"DROP TABLE flows",
		"UPDATE schema_version SET version = 1",
	} {
		if _, err := s.db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()

	s2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s2.Close()
	if got, err := s2.GetSession(ctx, "old"); err != nil || got.Name != "v0.1 row" {
		t.Fatalf("v0.1 session after migration = %+v, %v", got, err)
	}
	if err := s2.AddEvent(ctx, &Event{SessionID: "old", Kind: "SessionStart"}); err != nil {
		t.Fatalf("AddEvent after migration: %v", err)
	}
}

// TestAddEventsBatch: one transaction for many rows; a row whose session
// is gone (deleted while the daemon buffered it) or has no session id is
// skipped without losing the others.
func TestAddEventsBatch(t *testing.T) {
	s, _ := openTemp(t)
	ctx := context.Background()
	mustCreate(t, s, &Session{ID: "s1"})
	base := time.Date(2026, 11, 30, 9, 0, 0, 123456789, time.UTC)
	evs := []*Event{
		{SessionID: "s1", TS: base, Kind: "PreToolUse", Detail: "Bash"},
		{SessionID: "gone", TS: base.Add(time.Millisecond), Kind: "Stop"},
		{SessionID: "", Kind: "Stop"},
		{SessionID: "s1", TS: base.Add(2 * time.Millisecond), Kind: "PostToolUse", Detail: "Bash"},
		{SessionID: "s1", TS: base.Add(3 * time.Millisecond), Kind: "status"},
	}
	n, err := s.AddEvents(ctx, evs)
	if n != 3 || err == nil {
		t.Fatalf("AddEvents = %d, %v; want 3 and the first row error", n, err)
	}
	got, err := s.ListEvents(ctx, "s1", 0)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, ev := range got {
		kinds = append(kinds, ev.Kind)
	}
	if fmt.Sprint(kinds) != "[PreToolUse PostToolUse status]" {
		t.Errorf("kinds = %v", kinds)
	}
	if !got[0].TS.Equal(time.UnixMilli(base.UnixMilli())) || evs[0].ID == 0 || evs[1].ID != 0 {
		t.Errorf("TS/ID not set like AddEvent: %+v / %+v", got[0], evs)
	}
	if n, err := s.AddEvents(ctx, nil); n != 0 || err != nil {
		t.Errorf("AddEvents(nil) = %d, %v", n, err)
	}
}
