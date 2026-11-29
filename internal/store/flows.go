package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Flow is one flow engine run (plan v0.8): a goal, the checkout it works
// on and its journal state. The flow runner (`adhoc flow run`, a separate
// process) writes these rows next to the daemon; WAL and busy_timeout make
// that safe.
//
// BaseBranch is the branch (or commit, when HEAD was detached) the flow
// started from and BaseCommit its commit at that time; Branch and
// Worktree are the flow branch (adhoc/flow-<id>) and its worktree, set
// once the first write task needs them. OptionsJSON is the flow package's
// Options as JSON. Times have millisecond precision.
type Flow struct {
	ID          string
	Goal        string
	Cwd         string
	BaseBranch  string
	State       string
	CreatedAt   time.Time
	UpdatedAt   time.Time
	OptionsJSON string
	Notes       string // the planner's notes
	Summary     string // the synthesize stage's summary
	Error       string // why the flow failed or stopped
	BaseCommit  string
	Branch      string
	Worktree    string
	// SpendJSON is what the flow's claude calls spent and its liveness
	// events (the flow package's Spend as JSON, "" before the first call);
	// only the runner writes it.
	SpendJSON string
}

// FlowTask is one task of a flow's plan with its journal state. Seq is the
// task's position in the plan. ResultJSON is the last worker result (the
// flow package's Result as JSON, "" before the first run).
type FlowTask struct {
	FlowID      string
	ID          string
	Seq         int
	Title       string
	Role        string
	Kind        string
	Deps        []string
	Brief       string
	Acceptance  string
	Files       []string
	State       string
	Attempt     int
	SessionUUID string
	Worktree    string
	Branch      string
	StartedAt   time.Time
	EndedAt     time.Time
	ResultJSON  string
}

var flowCols = []string{
	"id", "goal", "cwd", "base_branch", "state", "created_at", "updated_at",
	"options_json", "notes", "summary", "error", "base_commit", "branch", "worktree", "spend_json",
}

var flowTaskCols = []string{
	"flow_id", "id", "seq", "title", "role", "kind", "deps_json", "brief",
	"acceptance", "files_json", "state", "attempt", "session_uuid", "worktree",
	"branch", "started_at", "ended_at", "result_json",
}

var (
	selectFlows = "SELECT " + strings.Join(flowCols, ", ") + " FROM flows"
	insertFlow  = "INSERT INTO flows (" + strings.Join(flowCols, ", ") +
		") VALUES (?" + strings.Repeat(", ?", len(flowCols)-1) + ")"
	updateFlow = "UPDATE flows SET " + strings.Join(flowCols[1:], " = ?, ") + " = ? WHERE id = ?"
	// progressCols are the columns the flow runner owns (UpdateFlowProgress).
	progressCols = []string{"base_branch", "state", "updated_at", "notes", "summary", "error",
		"base_commit", "branch", "worktree", "spend_json"}
	updateFlowProgress = "UPDATE flows SET " + strings.Join(progressCols, " = ?, ") + " = ? WHERE id = ?"

	selectFlowTasks = "SELECT " + strings.Join(flowTaskCols, ", ") + " FROM flow_tasks"
	upsertFlowTask  = "INSERT INTO flow_tasks (" + strings.Join(flowTaskCols, ", ") +
		") VALUES (?" + strings.Repeat(", ?", len(flowTaskCols)-1) + ")" +
		" ON CONFLICT (flow_id, id) DO UPDATE SET " + upsertSet(flowTaskCols[2:])
)

func upsertSet(cols []string) string {
	parts := make([]string, len(cols))
	for i, c := range cols {
		parts[i] = c + " = excluded." + c
	}
	return strings.Join(parts, ", ")
}

// CreateFlow inserts a new flow. Zero CreatedAt/UpdatedAt are set to now
// and an empty OptionsJSON to "{}".
func (s *Store) CreateFlow(ctx context.Context, f *Flow) error {
	if f.ID == "" {
		return errors.New("store: create flow: empty id")
	}
	now := now()
	if f.CreatedAt.IsZero() {
		f.CreatedAt = now
	}
	if f.UpdatedAt.IsZero() {
		f.UpdatedAt = now
	}
	if f.OptionsJSON == "" {
		f.OptionsJSON = "{}"
	}
	if _, err := s.db.ExecContext(ctx, insertFlow, flowArgs(f)...); err != nil {
		return fmt.Errorf("store: create flow %s: %w", f.ID, err)
	}
	return nil
}

// UpdateFlow overwrites every column of the flow with f.ID and sets
// f.UpdatedAt to now. It returns ErrNotFound if the row does not exist.
func (s *Store) UpdateFlow(ctx context.Context, f *Flow) error {
	prev := f.UpdatedAt
	f.UpdatedAt = now()
	args := append(flowArgs(f)[1:], f.ID)
	res, err := s.db.ExecContext(ctx, updateFlow, args...)
	if err == nil {
		err = rowAffected(res)
	}
	if err != nil {
		f.UpdatedAt = prev
		return fmt.Errorf("store: update flow %s: %w", f.ID, err)
	}
	return nil
}

// UpdateFlowProgress writes the columns the flow runner owns (state,
// error, summary, notes and the git layout) and sets f.UpdatedAt to now,
// leaving goal, cwd and options_json alone: an approval may add a
// permission rule to the options while a runner saves its progress. It
// returns ErrNotFound if the row does not exist.
func (s *Store) UpdateFlowProgress(ctx context.Context, f *Flow) error {
	prev := f.UpdatedAt
	f.UpdatedAt = now()
	res, err := s.db.ExecContext(ctx, updateFlowProgress, f.BaseBranch, f.State, toMS(f.UpdatedAt),
		f.Notes, f.Summary, f.Error, f.BaseCommit, f.Branch, f.Worktree, f.SpendJSON, f.ID)
	if err == nil {
		err = rowAffected(res)
	}
	if err != nil {
		f.UpdatedAt = prev
		return fmt.Errorf("store: update flow %s: %w", f.ID, err)
	}
	return nil
}

// SetFlowOptions replaces a flow's options_json.
func (s *Store) SetFlowOptions(ctx context.Context, id, optionsJSON string) error {
	res, err := s.db.ExecContext(ctx, "UPDATE flows SET options_json = ?, updated_at = ? WHERE id = ?",
		optionsJSON, toMS(now()), id)
	if err == nil {
		err = rowAffected(res)
	}
	if err != nil {
		return fmt.Errorf("store: set flow options %s: %w", id, err)
	}
	return nil
}

// SetFlowState sets a flow's state and error text (the CLI's cancel,
// resume and approve), leaving every other column alone.
func (s *Store) SetFlowState(ctx context.Context, id, state, errText string) error {
	res, err := s.db.ExecContext(ctx, "UPDATE flows SET state = ?, error = ?, updated_at = ? WHERE id = ?",
		state, errText, toMS(now()), id)
	if err == nil {
		err = rowAffected(res)
	}
	if err != nil {
		return fmt.Errorf("store: set flow state %s: %w", id, err)
	}
	return nil
}

// GetFlow returns the flow with id, or ErrNotFound.
func (s *Store) GetFlow(ctx context.Context, id string) (*Flow, error) {
	f, err := scanFlow(s.db.QueryRowContext(ctx, selectFlows+" WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get flow %s: %w", id, err)
	}
	return f, nil
}

// ListFlows returns every flow, newest first.
func (s *Store) ListFlows(ctx context.Context) ([]*Flow, error) {
	rows, err := s.db.QueryContext(ctx, selectFlows+" ORDER BY created_at DESC, id DESC")
	if err != nil {
		return nil, fmt.Errorf("store: list flows: %w", err)
	}
	defer rows.Close()
	var out []*Flow
	for rows.Next() {
		f, err := scanFlow(rows)
		if err != nil {
			return nil, fmt.Errorf("store: list flows: %w", err)
		}
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list flows: %w", err)
	}
	return out, nil
}

// DeleteFlow removes a flow and its tasks. Removing an absent flow
// returns ErrNotFound.
func (s *Store) DeleteFlow(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, "DELETE FROM flows WHERE id = ?", id)
	if err == nil {
		err = rowAffected(res)
	}
	if err != nil {
		return fmt.Errorf("store: delete flow %s: %w", id, err)
	}
	return nil
}

// ReplaceFlowTasks makes tasks the whole task list of flowID (the plan
// stage writes the validated plan this way), in one transaction. Each
// task's FlowID is set to flowID.
func (s *Store) ReplaceFlowTasks(ctx context.Context, flowID string, tasks []FlowTask) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: replace flow tasks %s: %w", flowID, err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	if _, err := tx.ExecContext(ctx, "DELETE FROM flow_tasks WHERE flow_id = ?", flowID); err != nil {
		return fmt.Errorf("store: replace flow tasks %s: %w", flowID, err)
	}
	for i := range tasks {
		tasks[i].FlowID = flowID
		args, err := flowTaskArgs(&tasks[i])
		if err != nil {
			return fmt.Errorf("store: replace flow tasks %s: %w", flowID, err)
		}
		if _, err := tx.ExecContext(ctx, upsertFlowTask, args...); err != nil {
			return fmt.Errorf("store: replace flow tasks %s: task %s: %w", flowID, tasks[i].ID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: replace flow tasks %s: %w", flowID, err)
	}
	return nil
}

// PutFlowTask inserts the task or overwrites the existing row with the
// same (FlowID, ID). The flow must exist.
func (s *Store) PutFlowTask(ctx context.Context, t *FlowTask) error {
	args, err := flowTaskArgs(t)
	if err != nil {
		return fmt.Errorf("store: put flow task %s/%s: %w", t.FlowID, t.ID, err)
	}
	if _, err := s.db.ExecContext(ctx, upsertFlowTask, args...); err != nil {
		return fmt.Errorf("store: put flow task %s/%s: %w", t.FlowID, t.ID, err)
	}
	return nil
}

// GetFlowTask returns one task of a flow, or ErrNotFound.
func (s *Store) GetFlowTask(ctx context.Context, flowID, id string) (*FlowTask, error) {
	t, err := scanFlowTask(s.db.QueryRowContext(ctx, selectFlowTasks+" WHERE flow_id = ? AND id = ?", flowID, id))
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get flow task %s/%s: %w", flowID, id, err)
	}
	return t, nil
}

// ListFlowTasks returns the tasks of a flow in plan order.
func (s *Store) ListFlowTasks(ctx context.Context, flowID string) ([]*FlowTask, error) {
	rows, err := s.db.QueryContext(ctx, selectFlowTasks+" WHERE flow_id = ? ORDER BY seq, id", flowID)
	if err != nil {
		return nil, fmt.Errorf("store: list flow tasks %s: %w", flowID, err)
	}
	defer rows.Close()
	var out []*FlowTask
	for rows.Next() {
		t, err := scanFlowTask(rows)
		if err != nil {
			return nil, fmt.Errorf("store: list flow tasks %s: %w", flowID, err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list flow tasks %s: %w", flowID, err)
	}
	return out, nil
}

func flowArgs(f *Flow) []any {
	return []any{
		f.ID, f.Goal, f.Cwd, f.BaseBranch, f.State, toMS(f.CreatedAt), toMS(f.UpdatedAt),
		f.OptionsJSON, f.Notes, f.Summary, f.Error, f.BaseCommit, f.Branch, f.Worktree, f.SpendJSON,
	}
}

func scanFlow(r scanner) (*Flow, error) {
	var f Flow
	var created, updated int64
	err := r.Scan(&f.ID, &f.Goal, &f.Cwd, &f.BaseBranch, &f.State, &created, &updated,
		&f.OptionsJSON, &f.Notes, &f.Summary, &f.Error, &f.BaseCommit, &f.Branch, &f.Worktree, &f.SpendJSON)
	if err != nil {
		return nil, err
	}
	f.CreatedAt, f.UpdatedAt = fromMS(created), fromMS(updated)
	return &f, nil
}

func flowTaskArgs(t *FlowTask) ([]any, error) {
	if t.FlowID == "" || t.ID == "" {
		return nil, errors.New("empty flow or task id")
	}
	deps, err := jsonList(t.Deps)
	if err != nil {
		return nil, err
	}
	files, err := jsonList(t.Files)
	if err != nil {
		return nil, err
	}
	return []any{
		t.FlowID, t.ID, t.Seq, t.Title, t.Role, t.Kind, deps, t.Brief,
		t.Acceptance, files, t.State, t.Attempt, t.SessionUUID, t.Worktree,
		t.Branch, toMS(t.StartedAt), toMS(t.EndedAt), t.ResultJSON,
	}, nil
}

func scanFlowTask(r scanner) (*FlowTask, error) {
	var t FlowTask
	var deps, files string
	var started, ended int64
	err := r.Scan(&t.FlowID, &t.ID, &t.Seq, &t.Title, &t.Role, &t.Kind, &deps, &t.Brief,
		&t.Acceptance, &files, &t.State, &t.Attempt, &t.SessionUUID, &t.Worktree,
		&t.Branch, &started, &ended, &t.ResultJSON)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(deps), &t.Deps); err != nil {
		return nil, fmt.Errorf("task %s deps: %w", t.ID, err)
	}
	if err := json.Unmarshal([]byte(files), &t.Files); err != nil {
		return nil, fmt.Errorf("task %s files: %w", t.ID, err)
	}
	t.StartedAt, t.EndedAt = fromMS(started), fromMS(ended)
	return &t, nil
}

// jsonList encodes a string list, nil as [].
func jsonList(l []string) (string, error) {
	if l == nil {
		l = []string{}
	}
	b, err := json.Marshal(l)
	return string(b), err
}
