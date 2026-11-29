package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// TestMigrateAddsKind opens a v0.8 database (schema version 7): the v0.9
// migration adds kind and attach_id, empty for existing rows, and a
// background-session row round-trips.
func TestMigrateAddsKind(t *testing.T) {
	path := filepath.Join(t.TempDir(), "adhoc.db")
	ctx := context.Background()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	stmts := append([]string{`CREATE TABLE schema_version (version INTEGER NOT NULL)`}, migrations[:7]...)
	stmts = append(stmts,
		`INSERT INTO schema_version (version) VALUES (7)`,
		`INSERT INTO sessions (id, name, desired_state) VALUES ('old', 'legacy', 'running')`)
	for _, q := range stmts {
		if _, err := db.ExecContext(ctx, q); err != nil {
			db.Close()
			t.Fatalf("%s: %v", q, err)
		}
	}
	db.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatalf("open v0.8 database: %v", err)
	}
	defer s.Close()
	got, err := s.GetSession(ctx, "old")
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != "" || got.AttachID != "" {
		t.Errorf("migrated row = %+v", got)
	}
	mustCreate(t, s, &Session{ID: "bg1", Name: "bg", Kind: KindBG, AttachID: "agent-1"})
	if back, _ := s.GetSession(ctx, "bg1"); back.Kind != KindBG || back.AttachID != "agent-1" {
		t.Errorf("bg row = %+v", back)
	}
}
