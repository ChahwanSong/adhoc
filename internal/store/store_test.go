package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"
)

func openTemp(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "adhoc.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s, path
}

func mustCreate(t *testing.T, s *Store, sess *Session) {
	t.Helper()
	if err := s.CreateSession(context.Background(), sess); err != nil {
		t.Fatalf("CreateSession(%s): %v", sess.ID, err)
	}
}

func ids(list []*Session) []string {
	out := make([]string, len(list))
	for i, s := range list {
		out[i] = s.ID
	}
	return out
}

// sameSession compares field by field, using time.Equal for the times.
func sameSession(t *testing.T, got, want *Session) {
	t.Helper()
	g, w := *got, *want
	for _, p := range []struct {
		name string
		a, b *time.Time
	}{
		{"CreatedAt", &g.CreatedAt, &w.CreatedAt},
		{"UpdatedAt", &g.UpdatedAt, &w.UpdatedAt},
		{"LastActiveAt", &g.LastActiveAt, &w.LastActiveAt},
	} {
		if !p.a.Equal(*p.b) {
			t.Errorf("%s = %v, want %v", p.name, *p.a, *p.b)
		}
		*p.a, *p.b = time.Time{}, time.Time{}
	}
	if !reflect.DeepEqual(g, w) {
		t.Errorf("session mismatch:\n got %+v\nwant %+v", g, w)
	}
}

func TestCreateGetRoundTrip(t *testing.T) {
	s, _ := openTemp(t)
	ctx := context.Background()
	base := time.Date(2026, 11, 29, 10, 20, 30, 123456789, time.UTC)
	in := &Session{
		ID:              "11111111-2222-4333-8444-555555555555",
		ClaudeSessionID: "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee",
		Name:            "api 리팩터",
		Cwd:             "/home/u/work/with space?#",
		Profile:         "orchestrator",
		Model:           "haiku",
		PermissionMode:  "acceptEdits",
		Orchestrate:     true,
		MaxSubagents:    4,
		DesiredState:    DesiredStopped,
		Status:          "needs_input",
		StatusDetail:    "exit 1",
		Unread:          true,
		Pinned:          true,
		SortOrder:       7,
		PaneID:          "%12",
		WindowID:        "@5",
		ClaudePID:       4242,
		TranscriptPath:  "/home/u/.claude/projects/x/y.jsonl",
		LaunchCount:     3,
		CreatedAt:       base,
		UpdatedAt:       base.Add(time.Minute),
		LastActiveAt:    base.Add(2 * time.Minute),
	}
	mustCreate(t, s, in)

	got, err := s.GetSession(ctx, in.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	want := *in
	want.CreatedAt = base.Truncate(time.Millisecond)
	want.UpdatedAt = base.Add(time.Minute).Truncate(time.Millisecond)
	want.LastActiveAt = base.Add(2 * time.Minute).Truncate(time.Millisecond)
	sameSession(t, got, &want)

	if _, err := s.GetSession(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetSession(missing) err = %v, want ErrNotFound", err)
	}
	if err := s.CreateSession(ctx, &Session{ID: in.ID}); err == nil {
		t.Error("CreateSession with duplicate ID succeeded")
	}
}

func TestCreateFillsTimesAndZeroRoundTrips(t *testing.T) {
	s, _ := openTemp(t)
	ctx := context.Background()
	before := time.Now().Add(-time.Second)
	in := &Session{ID: "a", DesiredState: DesiredRunning}
	mustCreate(t, s, in)
	if in.CreatedAt.Before(before) || in.UpdatedAt.Before(before) {
		t.Fatalf("times not filled: created %v updated %v", in.CreatedAt, in.UpdatedAt)
	}
	got, err := s.GetSession(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	if !got.LastActiveAt.IsZero() {
		t.Errorf("LastActiveAt = %v, want zero", got.LastActiveAt)
	}
	sameSession(t, got, in)
}

func TestUpdateAndDelete(t *testing.T) {
	s, _ := openTemp(t)
	ctx := context.Background()
	in := &Session{ID: "a", Name: "one", DesiredState: DesiredRunning, CreatedAt: time.UnixMilli(1000), UpdatedAt: time.UnixMilli(1000)}
	mustCreate(t, s, in)

	in.Name = "two"
	in.Status = "working"
	in.LaunchCount = 2
	if err := s.UpdateSession(ctx, in); err != nil {
		t.Fatalf("UpdateSession: %v", err)
	}
	if !in.UpdatedAt.After(time.UnixMilli(1000)) {
		t.Errorf("UpdatedAt not bumped: %v", in.UpdatedAt)
	}
	got, err := s.GetSession(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	sameSession(t, got, in)

	if err := s.DeleteSession(ctx, "a"); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if err := s.DeleteSession(ctx, "a"); !errors.Is(err, ErrNotFound) {
		t.Errorf("second DeleteSession err = %v, want ErrNotFound", err)
	}
}

func TestUpdateMissingReturnsNotFound(t *testing.T) {
	s, _ := openTemp(t)
	err := s.UpdateSession(context.Background(), &Session{ID: "nope"})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestListOrder(t *testing.T) {
	s, _ := openTemp(t)
	ctx := context.Background()
	if n, err := s.NextSortOrder(ctx); err != nil || n != 1 {
		t.Fatalf("NextSortOrder on empty = %d, %v; want 1", n, err)
	}
	t0 := time.UnixMilli(1_700_000_000_000)
	for _, sess := range []*Session{
		{ID: "c", SortOrder: 3, CreatedAt: t0},
		{ID: "a", SortOrder: 1, CreatedAt: t0},
		{ID: "p2", SortOrder: 5, Pinned: true, CreatedAt: t0},
		{ID: "b2", SortOrder: 2, CreatedAt: t0.Add(time.Second)},
		{ID: "b1", SortOrder: 2, CreatedAt: t0},
		{ID: "p1", SortOrder: 4, Pinned: true, CreatedAt: t0},
	} {
		sess.DesiredState = DesiredRunning
		mustCreate(t, s, sess)
	}
	list, err := s.ListSessions(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"p1", "p2", "a", "b1", "b2", "c"}
	if got := ids(list); !reflect.DeepEqual(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
	if n, err := s.NextSortOrder(ctx); err != nil || n != 6 {
		t.Errorf("NextSortOrder = %d, %v; want 6", n, err)
	}
}

func TestListExcludesArchived(t *testing.T) {
	s, _ := openTemp(t)
	ctx := context.Background()
	mustCreate(t, s, &Session{ID: "run", SortOrder: 1, DesiredState: DesiredRunning})
	mustCreate(t, s, &Session{ID: "arch", SortOrder: 2, DesiredState: DesiredArchived})
	mustCreate(t, s, &Session{ID: "stop", SortOrder: 3, DesiredState: DesiredStopped})

	list, err := s.ListSessions(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := ids(list), []string{"run", "stop"}; !reflect.DeepEqual(got, want) {
		t.Errorf("without archived = %v, want %v", got, want)
	}
	list, err = s.ListSessions(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := ids(list), []string{"run", "arch", "stop"}; !reflect.DeepEqual(got, want) {
		t.Errorf("with archived = %v, want %v", got, want)
	}
}

func TestKV(t *testing.T) {
	s, _ := openTemp(t)
	ctx := context.Background()
	if _, err := s.GetKV(ctx, "shown"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetKV(missing) err = %v, want ErrNotFound", err)
	}
	for _, v := range []string{"one", "two", ""} {
		if err := s.SetKV(ctx, "shown", v); err != nil {
			t.Fatalf("SetKV(%q): %v", v, err)
		}
		got, err := s.GetKV(ctx, "shown")
		if err != nil || got != v {
			t.Fatalf("GetKV = %q, %v; want %q", got, err, v)
		}
	}
	for range 2 { // deleting an absent key is not an error
		if err := s.DeleteKV(ctx, "shown"); err != nil {
			t.Fatalf("DeleteKV: %v", err)
		}
		if _, err := s.GetKV(ctx, "shown"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("GetKV after DeleteKV err = %v, want ErrNotFound", err)
		}
	}
}

func TestReopenKeepsData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub dir?#", "adhoc.db")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	in := &Session{ID: "keep", Name: "kept", DesiredState: DesiredRunning, SortOrder: 1}
	if err := s.CreateSession(ctx, in); err != nil {
		t.Fatal(err)
	}
	if err := s.SetKV(ctx, "k", "v"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s, err = Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s.Close()
	got, err := s.GetSession(ctx, "keep")
	if err != nil {
		t.Fatal(err)
	}
	sameSession(t, got, in)
	if v, err := s.GetKV(ctx, "k"); err != nil || v != "v" {
		t.Errorf("GetKV after reopen = %q, %v", v, err)
	}
	var version int
	if err := s.db.QueryRowContext(ctx, "SELECT version FROM schema_version").Scan(&version); err != nil || version != len(migrations) {
		t.Errorf("schema_version = %d, %v; want %d", version, err, len(migrations))
	}
	var mode string
	if err := s.db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Errorf("journal_mode = %q, %v; want wal", mode, err)
	}
	var sync int
	if err := s.db.QueryRowContext(ctx, "PRAGMA synchronous").Scan(&sync); err != nil || sync != 1 {
		t.Errorf("synchronous = %d, %v; want 1 (NORMAL)", sync, err)
	}
}

func TestConcurrentWriters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "adhoc.db")
	ctx := context.Background()
	var stores [2]*Store
	for i := range stores {
		s, err := Open(path)
		if err != nil {
			t.Fatalf("Open #%d: %v", i, err)
		}
		t.Cleanup(func() { s.Close() })
		stores[i] = s
	}
	for i := range stores {
		mustCreate(t, stores[0], &Session{ID: fmt.Sprint("s", i), SortOrder: i + 1, DesiredState: DesiredRunning})
	}

	const n = 100
	var wg sync.WaitGroup
	errs := make(chan error, 2*n)
	for i, s := range stores {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id := fmt.Sprint("s", i)
			for j := 1; j <= n; j++ {
				sess, err := s.GetSession(ctx, id)
				if err != nil {
					errs <- err
					return
				}
				sess.LaunchCount = j
				if err := s.UpdateSession(ctx, sess); err != nil {
					errs <- err
					return
				}
				if err := s.SetKV(ctx, "last", id); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	for i := range stores {
		sess, err := stores[1-i].GetSession(ctx, fmt.Sprint("s", i))
		if err != nil {
			t.Fatal(err)
		}
		if sess.LaunchCount != n {
			t.Errorf("s%d LaunchCount = %d, want %d", i, sess.LaunchCount, n)
		}
	}
}

func TestSetSortOrders(t *testing.T) {
	s, _ := openTemp(t)
	ctx := context.Background()
	for i, id := range []string{"a", "b", "c"} {
		mustCreate(t, s, &Session{ID: id, SortOrder: i + 1})
	}
	if err := s.SetSortOrders(ctx, map[string]int{"a": 3, "c": 1}); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListSessions(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(ids(list)); got != "[c b a]" {
		t.Errorf("order after swap = %s, want [c b a]", got)
	}
	// One unknown id rolls the whole change back.
	err = s.SetSortOrders(ctx, map[string]int{"a": 1, "zz": 9})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown id: err = %v, want ErrNotFound", err)
	}
	if a, _ := s.GetSession(ctx, "a"); a.SortOrder != 3 {
		t.Errorf("failed batch changed a's order to %d", a.SortOrder)
	}
	if err := s.SetSortOrders(ctx, nil); err != nil {
		t.Errorf("empty batch: %v", err)
	}
}

// TestMigrateAddsMaxSubagents opens a v0.4 database (schema version 2): the
// v0.5 migration adds max_subagents with 0 ("ask the profile") for existing
// rows and keeps everything else.
func TestMigrateAddsMaxSubagents(t *testing.T) {
	path := filepath.Join(t.TempDir(), "adhoc.db")
	ctx := context.Background()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	stmts := append([]string{`CREATE TABLE schema_version (version INTEGER NOT NULL)`}, migrations[:2]...)
	stmts = append(stmts,
		`INSERT INTO schema_version (version) VALUES (2)`,
		`INSERT INTO sessions (id, name, orchestrate, desired_state) VALUES ('old', 'legacy', 1, 'running')`)
	for _, q := range stmts {
		if _, err := db.ExecContext(ctx, q); err != nil {
			db.Close()
			t.Fatalf("%s: %v", q, err)
		}
	}
	db.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatalf("open v0.4 database: %v", err)
	}
	defer s.Close()
	got, err := s.GetSession(ctx, "old")
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "legacy" || !got.Orchestrate || got.MaxSubagents != 0 {
		t.Errorf("migrated row = %+v", got)
	}
	got.MaxSubagents = -1
	if err := s.UpdateSession(ctx, got); err != nil {
		t.Fatal(err)
	}
	if back, _ := s.GetSession(ctx, "old"); back.MaxSubagents != -1 {
		t.Errorf("MaxSubagents after update = %d, want -1", back.MaxSubagents)
	}
}

// TestMigrateAddsWorktree opens a v0.5 database (schema version 3): the
// v0.6 migration adds worktree and branch, empty for existing rows.
func TestMigrateAddsWorktree(t *testing.T) {
	path := filepath.Join(t.TempDir(), "adhoc.db")
	ctx := context.Background()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	stmts := append([]string{`CREATE TABLE schema_version (version INTEGER NOT NULL)`}, migrations[:3]...)
	stmts = append(stmts,
		`INSERT INTO schema_version (version) VALUES (3)`,
		`INSERT INTO sessions (id, name, max_subagents, desired_state) VALUES ('old', 'legacy', 4, 'running')`)
	for _, q := range stmts {
		if _, err := db.ExecContext(ctx, q); err != nil {
			db.Close()
			t.Fatalf("%s: %v", q, err)
		}
	}
	db.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatalf("open v0.5 database: %v", err)
	}
	defer s.Close()
	got, err := s.GetSession(ctx, "old")
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "legacy" || got.MaxSubagents != 4 || got.Worktree != "" || got.Branch != "" {
		t.Errorf("migrated row = %+v", got)
	}
	got.Worktree, got.Branch = "/r/.adhoc/worktrees/x", "adhoc/x"
	if err := s.UpdateSession(ctx, got); err != nil {
		t.Fatal(err)
	}
	if back, _ := s.GetSession(ctx, "old"); back.Worktree != got.Worktree || back.Branch != got.Branch {
		t.Errorf("after update = %+v", back)
	}
}
