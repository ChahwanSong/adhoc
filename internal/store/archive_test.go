package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// TestMigrationArchivedAt opens a v0.10.4 database (schema version 7)
// holding an archived row: migration 8 adds archived_at, zero for the old
// rows, which still list (by updated_at). Before migrating, a read-only
// open reports the schema mismatch.
func TestMigrationArchivedAt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "adhoc.db")
	ctx := context.Background()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	stmts := append([]string{`CREATE TABLE schema_version (version INTEGER NOT NULL)`}, migrations[:7]...)
	stmts = append(stmts,
		`INSERT INTO schema_version (version) VALUES (7)`,
		`INSERT INTO sessions (id, name, desired_state, updated_at) VALUES ('old', 'legacy', 'archived', 1000)`,
		`INSERT INTO sessions (id, name, desired_state, updated_at) VALUES ('live', 'live', 'running', 2000)`)
	for _, q := range stmts {
		if _, err := db.ExecContext(ctx, q); err != nil {
			db.Close()
			t.Fatalf("%s: %v", q, err)
		}
	}
	db.Close()

	if _, err := OpenReadOnly(path); !errors.Is(err, ErrSchemaMismatch) {
		t.Errorf("OpenReadOnly of a v7 database: %v, want ErrSchemaMismatch", err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatalf("open v7 database: %v", err)
	}
	defer s.Close()
	got, err := s.GetSession(ctx, "old")
	if err != nil {
		t.Fatal(err)
	}
	if !got.ArchivedAt.IsZero() {
		t.Errorf("migrated archived_at = %v, want zero", got.ArchivedAt)
	}
	list, err := s.ListArchived(ctx, 0)
	if err != nil || len(list) != 1 || list[0].ID != "old" {
		t.Errorf("ListArchived = %v, %v", ids(list), err)
	}
	// A row round-trips its archive time.
	at := time.UnixMilli(time.Now().UnixMilli())
	got.ArchivedAt = at
	if err := s.UpdateSession(ctx, got); err != nil {
		t.Fatal(err)
	}
	if back, _ := s.GetSession(ctx, "old"); !back.ArchivedAt.Equal(at) {
		t.Errorf("archived_at = %v, want %v", back.ArchivedAt, at)
	}
}

// archivedRow creates an archived session archived at ms (0: an older
// adhoc's row, sorted by updated_at = upd).
func archivedRow(t *testing.T, s *Store, id string, ms, upd int64) {
	t.Helper()
	mustCreate(t, s, &Session{ID: id, Name: id, Cwd: "/w", DesiredState: DesiredArchived, ArchivedAt: fromMS(ms)})
	if _, err := s.db.Exec("UPDATE sessions SET updated_at = ? WHERE id = ?", upd, id); err != nil {
		t.Fatal(err)
	}
}

func TestListArchived(t *testing.T) {
	s, _ := openTemp(t)
	ctx := context.Background()
	mustCreate(t, s, &Session{ID: "live", Name: "live", Cwd: "/w", DesiredState: DesiredRunning})
	mustCreate(t, s, &Session{ID: "stopped", Name: "stopped", Cwd: "/w", DesiredState: DesiredStopped})
	archivedRow(t, s, "a", 5000, 9000) // killed at 5000
	archivedRow(t, s, "b", 0, 7000)    // pre-v0.10.5: updated_at 7000
	archivedRow(t, s, "c", 8000, 1000) // newest
	archivedRow(t, s, "d", 0, 2000)    // oldest
	archivedRow(t, s, "e", 5000, 9000) // ties with a: by id
	list, err := s.ListArchived(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := ids(list), []string{"c", "b", "a", "e", "d"}; !slices.Equal(got, want) {
		t.Errorf("ListArchived = %v, want %v", got, want)
	}
	list, err = s.ListArchived(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := ids(list), []string{"c", "b"}; !slices.Equal(got, want) {
		t.Errorf("ListArchived(2) = %v, want %v", got, want)
	}
}

// TestPruneArchived: 250 archived and 3 live rows → the newest 200
// archived and every live row remain; the 50 oldest go with their events.
func TestPruneArchived(t *testing.T) {
	s, _ := openTemp(t)
	ctx := context.Background()
	for i := range 3 {
		id := fmt.Sprintf("live-%d", i)
		mustCreate(t, s, &Session{ID: id, Name: id, Cwd: "/w", DesiredState: DesiredRunning})
		if err := s.AddEvent(ctx, &Event{SessionID: id, TS: time.Now(), Kind: "k"}); err != nil {
			t.Fatal(err)
		}
	}
	var oldest []string
	for i := range 250 {
		id := fmt.Sprintf("arch-%03d", i)
		archivedRow(t, s, id, int64(1000+i), 1)
		if err := s.AddEvent(ctx, &Event{SessionID: id, TS: time.Now(), Kind: "kill"}); err != nil {
			t.Fatal(err)
		}
		if i < 50 {
			oldest = append(oldest, id)
		}
	}
	pruned, err := s.PruneArchived(ctx, MaxArchivedSessions)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(pruned)
	if !slices.Equal(pruned, oldest) {
		t.Errorf("pruned %d ids %v…, want the 50 oldest", len(pruned), pruned[:min(3, len(pruned))])
	}
	list, _ := s.ListArchived(ctx, 0)
	if len(list) != MaxArchivedSessions || list[len(list)-1].ID != "arch-050" {
		t.Errorf("archived after prune = %d (last %s)", len(list), list[len(list)-1].ID)
	}
	live, _ := s.ListSessions(ctx, false)
	if len(live) != 3 {
		t.Errorf("live rows after prune = %v", ids(live))
	}
	for _, id := range []string{"arch-000", "arch-049"} {
		if evs, _ := s.ListEvents(ctx, id, 0); len(evs) != 0 {
			t.Errorf("events of pruned %s remain: %v", id, evs)
		}
	}
	for _, id := range []string{"arch-050", "live-0"} {
		if evs, _ := s.ListEvents(ctx, id, 0); len(evs) != 1 {
			t.Errorf("events of %s = %v, want 1", id, evs)
		}
	}
	// Under the cap nothing goes.
	if again, err := s.PruneArchived(ctx, MaxArchivedSessions); err != nil || len(again) != 0 {
		t.Errorf("second prune = %v, %v", again, err)
	}
}
