package store

import (
	"context"
	"errors"
	"testing"
)

// TestOpenReadOnly: a read-only store lists sessions, refuses writes and
// never migrates; a database of another schema version is refused.
func TestOpenReadOnly(t *testing.T) {
	s, path := openTemp(t)
	mustCreate(t, s, &Session{ID: "a", Name: "a", Cwd: "/w", DesiredState: DesiredRunning})
	ctx := context.Background()

	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	list, err := ro.ListSessions(ctx, false)
	if err != nil || len(list) != 1 || list[0].ID != "a" {
		t.Fatalf("ListSessions = %v, %v", ids(list), err)
	}
	if err := ro.CreateSession(ctx, &Session{ID: "b", Name: "b", Cwd: "/w", DesiredState: DesiredRunning}); err == nil {
		t.Error("read-only store accepted a write")
	}
	ro.Close()

	// A newer schema (or an older one awaiting migration) is not opened.
	if _, err := s.db.ExecContext(ctx, `INSERT INTO schema_version (version) VALUES (?)`, len(migrations)+1); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenReadOnly(path); !errors.Is(err, ErrSchemaMismatch) {
		t.Errorf("OpenReadOnly of a newer schema: %v, want ErrSchemaMismatch", err)
	}
}
