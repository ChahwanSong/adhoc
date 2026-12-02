// Package store persists adhoc sessions and small key/value state in SQLite
// (modernc.org/sqlite, pure Go). The daemon writes sessions, events and kv;
// a flow runner process writes its own flow journal rows (flows.go).
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

// ErrNotFound is returned when a session or key does not exist.
var ErrNotFound = errors.New("store: not found")

// Session.DesiredState values.
const (
	DesiredRunning  = "running"
	DesiredStopped  = "stopped"
	DesiredArchived = "archived"
)

// Session is one adhoc-managed claude session.
//
// ID is adhoc's own session id (a UUIDv4 string, exported to the pane as
// ADHOC_SID). ClaudeSessionID is the claude conversation id passed to
// --session-id/--resume; at creation the daemon uses the same UUID for both,
// and ClaudeSessionID may diverge later (/clear, v0.2).
// Status holds a status.State string; Status/StatusDetail/Unread persist the
// last known status so it survives daemon restarts.
// Times are stored with millisecond precision.
type Session struct {
	ID              string
	ClaudeSessionID string
	Name            string
	Cwd             string
	Profile         string
	Model           string
	PermissionMode  string
	Orchestrate     bool
	DesiredState    string // DesiredRunning | DesiredStopped | DesiredArchived
	Status          string
	StatusDetail    string
	Unread          bool
	Pinned          bool
	SortOrder       int
	PaneID          string // tmux pane id "%N"; may be stale after a server restart
	WindowID        string // tmux home window id "@N"
	ClaudePID       int
	TranscriptPath  string
	LaunchCount     int
	CreatedAt       time.Time
	UpdatedAt       time.Time
	LastActiveAt    time.Time

	// MaxSubagents is the CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS value the
	// session's claude runs with (v0.5, from the profile at creation):
	// > 0 sets it, < 0 leaves claude's own default, 0 (a row from before
	// v0.5) means "ask the current profile".
	MaxSubagents int

	// Worktree is the isolated git worktree adhoc created for the session
	// (v0.6: <repo>/.adhoc/worktrees/<slug>; v0.10 by default
	// <worktree root>/<repo>-<hash>/<slug>; Cwd is inside it), and Branch
	// its adhoc/<slug> branch; both "" for an ordinary session.
	Worktree string
	Branch   string

	// Kind is "" for an ordinary claude session and KindBG for one that
	// attaches to a Claude Code background session (v0.9): its pane runs
	// `claude attach <AttachID>` instead of starting a conversation, and
	// stopping it only detaches (the background session keeps running).
	Kind     string
	AttachID string

	// ArchivedAt is when the session was killed (v0.10.5; zero for a live
	// row, and for a row archived by an older adhoc, which ListArchived
	// sorts by UpdatedAt instead).
	ArchivedAt time.Time
}

// MaxArchivedSessions is how many archived (killed) sessions the store
// keeps for `adhoc restore` (v0.10.5): PruneArchived deletes older rows
// with their events. Claude's transcripts are never touched.
const MaxArchivedSessions = 200

// KindBG is Session.Kind of a session attached to a Claude Code background
// session (`claude attach <id>`).
const KindBG = "bg"

// Store is a handle on the adhoc database. It is safe for concurrent use;
// several Stores may open the same file (WAL + busy_timeout).
type Store struct {
	db *sql.DB
}

// migrations[i] upgrades the schema from version i to i+1. Append only.
var migrations = []string{
	`CREATE TABLE sessions (
		id                TEXT PRIMARY KEY,
		claude_session_id TEXT NOT NULL DEFAULT '',
		name              TEXT NOT NULL DEFAULT '',
		cwd               TEXT NOT NULL DEFAULT '',
		profile           TEXT NOT NULL DEFAULT '',
		model             TEXT NOT NULL DEFAULT '',
		permission_mode   TEXT NOT NULL DEFAULT '',
		orchestrate       INTEGER NOT NULL DEFAULT 0,
		desired_state     TEXT NOT NULL DEFAULT 'running',
		status            TEXT NOT NULL DEFAULT '',
		status_detail     TEXT NOT NULL DEFAULT '',
		unread            INTEGER NOT NULL DEFAULT 0,
		pinned            INTEGER NOT NULL DEFAULT 0,
		sort_order        INTEGER NOT NULL DEFAULT 0,
		pane_id           TEXT NOT NULL DEFAULT '',
		window_id         TEXT NOT NULL DEFAULT '',
		claude_pid        INTEGER NOT NULL DEFAULT 0,
		transcript_path   TEXT NOT NULL DEFAULT '',
		launch_count      INTEGER NOT NULL DEFAULT 0,
		created_at        INTEGER NOT NULL DEFAULT 0, -- Unix ms
		updated_at        INTEGER NOT NULL DEFAULT 0,
		last_active_at    INTEGER NOT NULL DEFAULT 0
	);
	CREATE INDEX sessions_order ON sessions (pinned DESC, sort_order, created_at);
	CREATE TABLE kv (
		k TEXT PRIMARY KEY,
		v TEXT NOT NULL
	);`,
	// v0.2: per-session event log (hook events, state changes).
	`CREATE TABLE events (
		id         INTEGER PRIMARY KEY,
		session_id TEXT NOT NULL REFERENCES sessions (id) ON DELETE CASCADE,
		ts         INTEGER NOT NULL, -- Unix ms
		kind       TEXT NOT NULL,
		detail     TEXT NOT NULL DEFAULT ''
	);
	CREATE INDEX events_session_ts ON events (session_id, ts, id);`,
	// v0.5: per-session concurrent subagent cap (profile max_subagents).
	`ALTER TABLE sessions ADD COLUMN max_subagents INTEGER NOT NULL DEFAULT 0;`,
	// v0.6: the session's isolated git worktree and its branch.
	`ALTER TABLE sessions ADD COLUMN worktree TEXT NOT NULL DEFAULT '';
	ALTER TABLE sessions ADD COLUMN branch TEXT NOT NULL DEFAULT '';`,
	// v0.8: flow engine journal (see flows.go).
	`CREATE TABLE flows (
		id           TEXT PRIMARY KEY,
		goal         TEXT NOT NULL DEFAULT '',
		cwd          TEXT NOT NULL DEFAULT '',
		base_branch  TEXT NOT NULL DEFAULT '',
		state        TEXT NOT NULL DEFAULT 'pending',
		created_at   INTEGER NOT NULL DEFAULT 0, -- Unix ms
		updated_at   INTEGER NOT NULL DEFAULT 0,
		options_json TEXT NOT NULL DEFAULT '{}',
		notes        TEXT NOT NULL DEFAULT '',
		summary      TEXT NOT NULL DEFAULT '',
		error        TEXT NOT NULL DEFAULT '',
		base_commit  TEXT NOT NULL DEFAULT '',
		branch       TEXT NOT NULL DEFAULT '',
		worktree     TEXT NOT NULL DEFAULT ''
	);
	CREATE TABLE flow_tasks (
		flow_id      TEXT NOT NULL REFERENCES flows (id) ON DELETE CASCADE,
		id           TEXT NOT NULL,
		seq          INTEGER NOT NULL DEFAULT 0,
		title        TEXT NOT NULL DEFAULT '',
		role         TEXT NOT NULL DEFAULT '',
		kind         TEXT NOT NULL DEFAULT '',
		deps_json    TEXT NOT NULL DEFAULT '[]',
		brief        TEXT NOT NULL DEFAULT '',
		acceptance   TEXT NOT NULL DEFAULT '',
		files_json   TEXT NOT NULL DEFAULT '[]',
		state        TEXT NOT NULL DEFAULT 'pending',
		attempt      INTEGER NOT NULL DEFAULT 0,
		session_uuid TEXT NOT NULL DEFAULT '',
		worktree     TEXT NOT NULL DEFAULT '',
		branch       TEXT NOT NULL DEFAULT '',
		started_at   INTEGER NOT NULL DEFAULT 0,
		ended_at     INTEGER NOT NULL DEFAULT 0,
		result_json  TEXT NOT NULL DEFAULT '',
		PRIMARY KEY (flow_id, id)
	);`,
	// v0.8: what a flow's claude calls spent, and its liveness events
	// (the flow package's Spend as JSON).
	`ALTER TABLE flows ADD COLUMN spend_json TEXT NOT NULL DEFAULT '';`,
	// v0.9: sessions attached to a Claude Code background session.
	`ALTER TABLE sessions ADD COLUMN kind TEXT NOT NULL DEFAULT '';
	ALTER TABLE sessions ADD COLUMN attach_id TEXT NOT NULL DEFAULT '';`,
	// v0.10.5: when a session was killed (archived), for the restore list
	// and the bound on archived rows.
	`ALTER TABLE sessions ADD COLUMN archived_at INTEGER NOT NULL DEFAULT 0;
	CREATE INDEX sessions_archived ON sessions (desired_state, archived_at);`,
}

// sessionCols is the column order shared by insert, update and scan.
var sessionCols = []string{
	"id", "claude_session_id", "name", "cwd", "profile", "model",
	"permission_mode", "orchestrate", "desired_state", "status",
	"status_detail", "unread", "pinned", "sort_order", "pane_id", "window_id",
	"claude_pid", "transcript_path", "launch_count", "created_at",
	"updated_at", "last_active_at", "max_subagents", "worktree", "branch",
	"kind", "attach_id", "archived_at",
}

var (
	selectSessions = "SELECT " + strings.Join(sessionCols, ", ") + " FROM sessions"
	insertSession  = "INSERT INTO sessions (" + strings.Join(sessionCols, ", ") +
		") VALUES (?" + strings.Repeat(", ?", len(sessionCols)-1) + ")"
	updateSession = "UPDATE sessions SET " + strings.Join(sessionCols[1:], " = ?, ") + " = ? WHERE id = ?"
)

// Open opens (creating if needed) the database at path and applies pending
// migrations (tracked in table schema_version). The connection uses WAL,
// busy_timeout 5000 and foreign keys.
func Open(path string) (*Store, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	// A file: URI keeps '?' or '#' in the path from being read as a query.
	// _txlock=immediate makes transactions take the write lock up front, so two
	// processes migrating at once wait on busy_timeout instead of deadlocking.
	// synchronous(NORMAL) is safe with WAL (a power cut can lose only the
	// last commits, never corrupt the file) and drops the per-commit fsync
	// that made every hook event cost ~16 ms under the daemon lock.
	dsn := (&url.URL{Scheme: "file", Path: abs}).String() +
		"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open %s: %w", abs, err)
	}
	s := &Store{db: db}
	if err := s.migrate(context.Background()); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: migrate %s: %w", abs, err)
	}
	return s, nil
}

// ErrSchemaMismatch is returned by OpenReadOnly for a database written by
// another schema version (an older one needs migrating, which only Open
// does).
var ErrSchemaMismatch = errors.New("store: database schema differs from this adhoc")

// OpenReadOnly opens the existing database at path without writing to it:
// no migration, no journal mode change and no write lock (for read-only
// tools such as doctor). It fails with ErrSchemaMismatch when the database's
// schema version is not this binary's.
func OpenReadOnly(path string) (*Store, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	dsn := (&url.URL{Scheme: "file", Path: abs}).String() + "?mode=ro&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open %s: %w", abs, err)
	}
	var cur int
	if err := db.QueryRowContext(context.Background(), `SELECT COALESCE(MAX(version), 0) FROM schema_version`).Scan(&cur); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: open %s read-only: %w", abs, err)
	}
	if cur != len(migrations) {
		db.Close()
		return nil, fmt.Errorf("%w (database version %d, this adhoc %d)", ErrSchemaMismatch, cur, len(migrations))
	}
	return &Store{db: db}, nil
}

func (s *Store) migrate(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_version (version INTEGER NOT NULL)`); err != nil {
		return err
	}
	var cur int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_version`).Scan(&cur); err != nil {
		return err
	}
	if cur > len(migrations) {
		return fmt.Errorf("schema version %d is newer than this adhoc (%d)", cur, len(migrations))
	}
	if cur == len(migrations) {
		return nil
	}
	for v := cur; v < len(migrations); v++ {
		if _, err := tx.ExecContext(ctx, migrations[v]); err != nil {
			return fmt.Errorf("migration %d: %w", v+1, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM schema_version`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_version (version) VALUES (?)`, len(migrations)); err != nil {
		return err
	}
	return tx.Commit()
}

// Close closes the database.
func (s *Store) Close() error {
	return s.db.Close()
}

// CreateSession inserts a new session. Zero CreatedAt/UpdatedAt are set to
// now. Inserting an existing ID is an error.
func (s *Store) CreateSession(ctx context.Context, sess *Session) error {
	if sess.ID == "" {
		return errors.New("store: create session: empty id")
	}
	now := now()
	if sess.CreatedAt.IsZero() {
		sess.CreatedAt = now
	}
	if sess.UpdatedAt.IsZero() {
		sess.UpdatedAt = now
	}
	args := append([]any{sess.ID}, sessionArgs(sess)...)
	if _, err := s.db.ExecContext(ctx, insertSession, args...); err != nil {
		return fmt.Errorf("store: create session %s: %w", sess.ID, err)
	}
	return nil
}

// UpdateSession overwrites every column of the session with sess.ID and sets
// sess.UpdatedAt to now. It returns ErrNotFound if the row does not exist.
func (s *Store) UpdateSession(ctx context.Context, sess *Session) error {
	prev := sess.UpdatedAt
	sess.UpdatedAt = now()
	args := append(sessionArgs(sess), sess.ID)
	res, err := s.db.ExecContext(ctx, updateSession, args...)
	if err == nil {
		err = rowAffected(res)
	}
	if err != nil {
		sess.UpdatedAt = prev
		return fmt.Errorf("store: update session %s: %w", sess.ID, err)
	}
	return nil
}

// GetSession returns the session with id, or ErrNotFound.
func (s *Store) GetSession(ctx context.Context, id string) (*Session, error) {
	sess, err := scanSession(s.db.QueryRowContext(ctx, selectSessions+" WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get session %s: %w", id, err)
	}
	return sess, nil
}

// ListSessions returns sessions ordered by pinned desc, sort_order asc,
// created_at asc. Archived sessions are included only when includeArchived.
func (s *Store) ListSessions(ctx context.Context, includeArchived bool) ([]*Session, error) {
	q := selectSessions
	var args []any
	if !includeArchived {
		q += " WHERE desired_state != ?"
		args = append(args, DesiredArchived)
	}
	q += " ORDER BY pinned DESC, sort_order ASC, created_at ASC, id ASC"
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list sessions: %w", err)
	}
	defer rows.Close()
	var out []*Session
	for rows.Next() {
		sess, err := scanSession(rows)
		if err != nil {
			return nil, fmt.Errorf("store: list sessions: %w", err)
		}
		out = append(out, sess)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list sessions: %w", err)
	}
	return out, nil
}

// archivedOrder sorts archived rows newest first: by archived_at, or
// updated_at for a row archived before v0.10.5 (kill stamped it last).
const archivedOrder = " ORDER BY CASE archived_at WHEN 0 THEN updated_at ELSE archived_at END DESC, id ASC"

// ListArchived returns the archived (killed) sessions, newest first, at
// most limit of them (limit <= 0: all).
func (s *Store) ListArchived(ctx context.Context, limit int) ([]*Session, error) {
	q := selectSessions + " WHERE desired_state = ?" + archivedOrder
	args := []any{DesiredArchived}
	if limit > 0 {
		q += " LIMIT ?"
		args = append(args, limit)
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list archived sessions: %w", err)
	}
	defer rows.Close()
	var out []*Session
	for rows.Next() {
		sess, err := scanSession(rows)
		if err != nil {
			return nil, fmt.Errorf("store: list archived sessions: %w", err)
		}
		out = append(out, sess)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list archived sessions: %w", err)
	}
	return out, nil
}

// PruneArchived deletes the archived sessions beyond the newest keep (in
// ListArchived order) in one transaction and returns their ids; their
// events go with them (ON DELETE CASCADE). Live rows are never touched.
func (s *Store) PruneArchived(ctx context.Context, keep int) ([]string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("store: prune archived sessions: %w", err)
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, "SELECT id FROM sessions WHERE desired_state = ?"+archivedOrder+" LIMIT -1 OFFSET ?",
		DesiredArchived, max(keep, 0))
	if err != nil {
		return nil, fmt.Errorf("store: prune archived sessions: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, fmt.Errorf("store: prune archived sessions: %w", err)
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, fmt.Errorf("store: prune archived sessions: %w", err)
	}
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE id = ? AND desired_state = ?", id, DesiredArchived); err != nil {
			return nil, fmt.Errorf("store: prune archived session %s: %w", id, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("store: prune archived sessions: %w", err)
	}
	return ids, nil
}

// DeleteSession removes the session with id; it returns ErrNotFound if absent.
func (s *Store) DeleteSession(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE id = ?", id)
	if err == nil {
		err = rowAffected(res)
	}
	if err != nil {
		return fmt.Errorf("store: delete session %s: %w", id, err)
	}
	return nil
}

// NextSortOrder returns max(sort_order)+1 over all sessions (1 when empty).
func (s *Store) NextSortOrder(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, "SELECT COALESCE(MAX(sort_order), 0) + 1 FROM sessions").Scan(&n); err != nil {
		return 0, fmt.Errorf("store: next sort order: %w", err)
	}
	return n, nil
}

// SetSortOrders sets the sort_order of several sessions (id -> order) in
// one transaction, so a reorder is never half applied. UpdatedAt is left
// alone. It returns ErrNotFound (and changes nothing) if any id is absent.
func (s *Store) SetSortOrders(ctx context.Context, orders map[string]int) error {
	if len(orders) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: set sort orders: %w", err)
	}
	defer tx.Rollback()
	for id, order := range orders {
		res, err := tx.ExecContext(ctx, "UPDATE sessions SET sort_order = ? WHERE id = ?", order, id)
		if err == nil {
			err = rowAffected(res)
		}
		if err != nil {
			return fmt.Errorf("store: set sort order of %s: %w", id, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: set sort orders: %w", err)
	}
	return nil
}

// SetKV stores v under k, replacing any previous value.
func (s *Store) SetKV(ctx context.Context, k, v string) error {
	_, err := s.db.ExecContext(ctx,
		"INSERT INTO kv (k, v) VALUES (?, ?) ON CONFLICT (k) DO UPDATE SET v = excluded.v", k, v)
	if err != nil {
		return fmt.Errorf("store: set %q: %w", k, err)
	}
	return nil
}

// GetKV returns the value stored under k, or ErrNotFound.
func (s *Store) GetKV(ctx context.Context, k string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, "SELECT v FROM kv WHERE k = ?", k).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("store: get %q: %w", k, err)
	}
	return v, nil
}

// DeleteKV removes k. Removing an absent key is not an error.
func (s *Store) DeleteKV(ctx context.Context, k string) error {
	if _, err := s.db.ExecContext(ctx, "DELETE FROM kv WHERE k = ?", k); err != nil {
		return fmt.Errorf("store: delete %q: %w", k, err)
	}
	return nil
}

// sessionArgs returns the values of sessionCols[1:] (everything but id).
func sessionArgs(s *Session) []any {
	return []any{
		s.ClaudeSessionID, s.Name, s.Cwd, s.Profile, s.Model,
		s.PermissionMode, s.Orchestrate, s.DesiredState, s.Status,
		s.StatusDetail, s.Unread, s.Pinned, s.SortOrder, s.PaneID, s.WindowID,
		s.ClaudePID, s.TranscriptPath, s.LaunchCount, toMS(s.CreatedAt),
		toMS(s.UpdatedAt), toMS(s.LastActiveAt), s.MaxSubagents, s.Worktree, s.Branch,
		s.Kind, s.AttachID, toMS(s.ArchivedAt),
	}
}

type scanner interface {
	Scan(dest ...any) error
}

func scanSession(r scanner) (*Session, error) {
	var s Session
	var created, updated, lastActive, archived int64
	err := r.Scan(
		&s.ID, &s.ClaudeSessionID, &s.Name, &s.Cwd, &s.Profile, &s.Model,
		&s.PermissionMode, &s.Orchestrate, &s.DesiredState, &s.Status,
		&s.StatusDetail, &s.Unread, &s.Pinned, &s.SortOrder, &s.PaneID, &s.WindowID,
		&s.ClaudePID, &s.TranscriptPath, &s.LaunchCount, &created,
		&updated, &lastActive, &s.MaxSubagents, &s.Worktree, &s.Branch,
		&s.Kind, &s.AttachID, &archived,
	)
	if err != nil {
		return nil, err
	}
	s.CreatedAt, s.UpdatedAt, s.LastActiveAt = fromMS(created), fromMS(updated), fromMS(lastActive)
	s.ArchivedAt = fromMS(archived)
	return &s, nil
}

func rowAffected(res sql.Result) error {
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// now returns the current time already truncated to the stored precision, so
// a struct stamped by the store compares Equal to what a later read returns.
func now() time.Time {
	return fromMS(time.Now().UnixMilli())
}

// toMS maps the zero time to 0 so it round-trips as the zero time.
func toMS(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func fromMS(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}
