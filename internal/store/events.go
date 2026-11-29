package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
)

// MaxEventsPerSession is how many events PruneEvents keeps per session by
// default (plan v0.2: prune to 500/session).
const MaxEventsPerSession = 500

// Event is one row of a session's event log. Kind is a hook event name
// (e.g. "PermissionRequest") or a daemon-side kind; Detail is a short
// human-readable text. TS is stored with millisecond precision.
type Event struct {
	ID        int64
	SessionID string
	TS        time.Time
	Kind      string
	Detail    string
}

// AddEvent inserts ev and sets ev.ID. A zero TS is set to now; TS is
// truncated to milliseconds so ev compares equal to what ListEvents
// returns. The session must exist (events are deleted with their session).
func (s *Store) AddEvent(ctx context.Context, ev *Event) error {
	if ev.SessionID == "" {
		return errors.New("store: add event: empty session id")
	}
	if ev.TS.IsZero() {
		ev.TS = now()
	} else {
		ev.TS = time.UnixMilli(ev.TS.UnixMilli())
	}
	res, err := s.db.ExecContext(ctx,
		"INSERT INTO events (session_id, ts, kind, detail) VALUES (?, ?, ?, ?)",
		ev.SessionID, ev.TS.UnixMilli(), ev.Kind, ev.Detail)
	if err != nil {
		return fmt.Errorf("store: add event for %s: %w", ev.SessionID, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return fmt.Errorf("store: add event for %s: %w", ev.SessionID, err)
	}
	ev.ID = id
	return nil
}

// ListEvents returns the newest limit events of sessionID, oldest first
// (ordered by TS, then insertion). limit <= 0 returns every event.
func (s *Store) ListEvents(ctx context.Context, sessionID string, limit int) ([]Event, error) {
	if limit <= 0 {
		limit = -1 // SQLite: no limit
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, session_id, ts, kind, detail FROM events
		 WHERE session_id = ? ORDER BY ts DESC, id DESC LIMIT ?`, sessionID, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list events for %s: %w", sessionID, err)
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var ev Event
		var ts int64
		if err := rows.Scan(&ev.ID, &ev.SessionID, &ts, &ev.Kind, &ev.Detail); err != nil {
			return nil, fmt.Errorf("store: list events for %s: %w", sessionID, err)
		}
		ev.TS = time.UnixMilli(ts)
		out = append(out, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list events for %s: %w", sessionID, err)
	}
	slices.Reverse(out)
	return out, nil
}

// AddEvents inserts evs in one transaction (one WAL commit instead of one
// per row: the daemon buffers its event log and flushes it here, v0.9) and
// sets each ID. TS defaults and truncation are those of AddEvent. A row
// that cannot be inserted (its session was deleted meanwhile, an empty
// session id) is skipped and the others are kept; the returned count is
// the rows inserted and err the first row error, or why the transaction
// failed (then nothing was inserted).
func (s *Store) AddEvents(ctx context.Context, evs []*Event) (int, error) {
	if len(evs) == 0 {
		return 0, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: add events: %w", err)
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, "INSERT INTO events (session_id, ts, kind, detail) VALUES (?, ?, ?, ?)")
	if err != nil {
		return 0, fmt.Errorf("store: add events: %w", err)
	}
	defer stmt.Close()
	n := 0
	var first error
	for _, ev := range evs {
		if ev.SessionID == "" {
			first = cmp.Or(first, errors.New("store: add event: empty session id"))
			continue
		}
		if ev.TS.IsZero() {
			ev.TS = now()
		} else {
			ev.TS = time.UnixMilli(ev.TS.UnixMilli())
		}
		res, err := stmt.ExecContext(ctx, ev.SessionID, ev.TS.UnixMilli(), ev.Kind, ev.Detail)
		if err != nil {
			first = cmp.Or(first, fmt.Errorf("store: add event for %s: %w", ev.SessionID, err))
			continue
		}
		if ev.ID, err = res.LastInsertId(); err != nil {
			return 0, fmt.Errorf("store: add events: %w", err)
		}
		n++
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: add events: %w", err)
	}
	return n, first
}

// PruneSessionEvents is PruneEvents for the given sessions only: each
// delete walks one session's rows through the (session_id, ts, id) index
// instead of ranking the whole table, which is what the daemon runs while
// hook events stream in.
func (s *Store) PruneSessionEvents(ctx context.Context, sessionIDs []string, keep int) (int64, error) {
	var total int64
	for _, id := range sessionIDs {
		res, err := s.db.ExecContext(ctx,
			`DELETE FROM events WHERE session_id = ? AND id IN (
				SELECT id FROM events WHERE session_id = ?
				ORDER BY ts DESC, id DESC LIMIT -1 OFFSET ?)`, id, id, max(keep, 0))
		if err != nil {
			return total, fmt.Errorf("store: prune events of %s: %w", id, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return total, fmt.Errorf("store: prune events of %s: %w", id, err)
		}
		total += n
	}
	return total, nil
}

// PruneEvents keeps only the newest keep events of every session (by TS,
// then insertion) and returns how many rows it deleted. keep <= 0 deletes
// every event.
func (s *Store) PruneEvents(ctx context.Context, keep int) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM events WHERE id IN (
			SELECT id FROM (
				SELECT id, ROW_NUMBER() OVER (
					PARTITION BY session_id ORDER BY ts DESC, id DESC) AS rn
				FROM events)
			WHERE rn > ?)`, max(keep, 0))
	if err != nil {
		return 0, fmt.Errorf("store: prune events: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: prune events: %w", err)
	}
	return n, nil
}
