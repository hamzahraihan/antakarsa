package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Task is the persisted record of one task. Nullable columns use pointers so a
// launched task has a PID and an attached task does not.
type Task struct {
	ID             string
	Name           string
	Title          string
	Prompt         string
	Mode           string
	Status         string
	Outcome        string
	Agent          string
	AgentPlugins   string
	RepoRoot       string
	WorktreePath   string
	Branch         string
	BaseBranch     string
	PID            *int
	SessionID      *string
	TimeoutSeconds *int
	ExitCode       *int
	Error          *string
	CreatedAt      time.Time
	UpdatedAt      time.Time
	StartedAt      *time.Time
	FinishedAt     *time.Time
	// Violations is the JSON array of blocked actions a sandbox reported, as
	// written by the runner. Empty means no sandbox ran or nothing was blocked.
	Violations string
}

// NewID returns a random task identifier with a stable prefix.
func NewID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand failing is a programmer-level environment failure; fall
		// back to a time-based identifier rather than returning an empty ID.
		return fmt.Sprintf("t_%d", time.Now().UnixNano())
	}
	return "t_" + hex.EncodeToString(b[:])
}

const taskColumns = `id, name, title, prompt, mode, status, outcome, agent, agent_plugins,
	repo_root, worktree_path, branch, base_branch, pid, session_id,
	timeout_seconds, exit_code, error, created_at, updated_at, started_at, finished_at,
	violations`

// Create inserts a task. It sets CreatedAt and UpdatedAt when they are zero and
// fails if the ID already exists.
func (s *Store) Create(ctx context.Context, t Task) error {
	now := time.Now().UTC()
	if t.CreatedAt.IsZero() {
		t.CreatedAt = now
	}
	if t.UpdatedAt.IsZero() {
		t.UpdatedAt = now
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO tasks (`+taskColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.Name, t.Title, t.Prompt, t.Mode, t.Status, t.Outcome, t.Agent, t.AgentPlugins,
		t.RepoRoot, t.WorktreePath, t.Branch, t.BaseBranch,
		nullableInt(t.PID), nullableString(t.SessionID), nullableInt(t.TimeoutSeconds),
		nullableInt(t.ExitCode), nullableString(t.Error),
		formatTime(t.CreatedAt), formatTime(t.UpdatedAt),
		nullableTime(t.StartedAt), nullableTime(t.FinishedAt),
		t.Violations,
	)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("create task %s: %w", t.ID, ErrAlreadyExists)
		}
		return fmt.Errorf("create task %s: %w", t.ID, err)
	}
	return nil
}

// ErrAlreadyExists means a task with that ID is already stored.
var ErrAlreadyExists = errors.New("task already exists")

// Get returns one task by ID.
func (s *Store) Get(ctx context.Context, id string) (Task, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+taskColumns+` FROM tasks WHERE id = ?`, id)
	t, err := scanTask(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Task{}, fmt.Errorf("%w: %s", ErrNotFound, id)
		}
		return Task{}, err
	}
	return t, nil
}

// List returns tasks newest first. When statuses is non-empty only those
// statuses are returned.
func (s *Store) List(ctx context.Context, statuses ...string) ([]Task, error) {
	query := `SELECT ` + taskColumns + ` FROM tasks`
	var args []any
	if len(statuses) > 0 {
		placeholders := make([]string, len(statuses))
		for i, status := range statuses {
			placeholders[i] = "?"
			args = append(args, status)
		}
		query += ` WHERE status IN (` + strings.Join(placeholders, ",") + `)`
	}
	query += ` ORDER BY created_at DESC, id DESC`

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list tasks: %w", err)
	}
	defer rows.Close()

	var out []Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list tasks: %w", err)
	}
	return out, nil
}

// Update writes every mutable field of the task and bumps UpdatedAt.
func (s *Store) Update(ctx context.Context, t Task) error {
	t.UpdatedAt = time.Now().UTC()
	res, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET
			name = ?, title = ?, prompt = ?, mode = ?, status = ?, outcome = ?,
			agent = ?, agent_plugins = ?, repo_root = ?, worktree_path = ?, branch = ?, base_branch = ?,
			pid = ?, session_id = ?, timeout_seconds = ?, exit_code = ?, error = ?,
			updated_at = ?, started_at = ?, finished_at = ?, violations = ?
		WHERE id = ?`,
		t.Name, t.Title, t.Prompt, t.Mode, t.Status, t.Outcome,
		t.Agent, t.AgentPlugins, t.RepoRoot, t.WorktreePath, t.Branch, t.BaseBranch,
		nullableInt(t.PID), nullableString(t.SessionID), nullableInt(t.TimeoutSeconds),
		nullableInt(t.ExitCode), nullableString(t.Error),
		formatTime(t.UpdatedAt), nullableTime(t.StartedAt), nullableTime(t.FinishedAt),
		t.Violations,
		t.ID,
	)
	if err != nil {
		return fmt.Errorf("update task %s: %w", t.ID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("update task %s: %w", t.ID, err)
	}
	if n == 0 {
		return fmt.Errorf("%w: %s", ErrNotFound, t.ID)
	}
	return nil
}

// SetStatus updates only the status-related columns, which is what the runner
// does when a process exits.
func (s *Store) SetStatus(ctx context.Context, id, status, outcome string, exitCode *int, errMsg *string) error {
	now := time.Now().UTC()
	var finished any
	if terminalStatus(status) {
		finished = formatTime(now)
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE tasks
		SET status = ?, outcome = ?, exit_code = ?, error = ?, updated_at = ?, finished_at = COALESCE(?, finished_at)
		WHERE id = ?`,
		status, outcome, nullableInt(exitCode), nullableString(errMsg), formatTime(now), finished, id,
	)
	if err != nil {
		return fmt.Errorf("set status of %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("set status of %s: %w", id, err)
	}
	if n == 0 {
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	return nil
}

// FinishIfRunning records a final status only while the task is still running,
// so a kill that already happened is never overwritten by the supervisor's exit
// handler. It reports whether the row moved.
func (s *Store) FinishIfRunning(ctx context.Context, id, status, outcome string, exitCode *int, errMsg *string) (bool, error) {
	return s.FinishIfRunningWithEvent(ctx, id, status, outcome, exitCode, errMsg, "", "")
}

// FinishIfRunningWithEvent does what FinishIfRunning does and appends the
// terminal lifecycle event in the same transaction. A reader that sees the
// terminal status is therefore guaranteed to see the event, with no window
// where a wait returns and a caller can remove the database before the event
// is written. An empty kind skips the event.
func (s *Store) FinishIfRunningWithEvent(ctx context.Context, id, status, outcome string, exitCode *int, errMsg *string, kind, message string) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("finish task %s: %w", id, err)
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().UTC()
	res, err := tx.ExecContext(ctx, `
		UPDATE tasks
		SET status = ?, outcome = ?, exit_code = ?, error = ?, updated_at = ?, finished_at = ?
		WHERE id = ? AND status = 'running'`,
		status, outcome, nullableInt(exitCode), nullableString(errMsg), formatTime(now), formatTime(now), id)
	if err != nil {
		return false, fmt.Errorf("finish task %s: %w", id, err)
	}
	changed, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("finish task %s: %w", id, err)
	}
	if changed == 0 {
		return false, tx.Commit()
	}

	if kind != "" {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO task_events (task_id, seq, at, kind, message)
			SELECT ?, COALESCE(MAX(seq), 0) + 1, ?, ?, ?
			FROM task_events WHERE task_id = ?`,
			id, formatTime(now), kind, message, id); err != nil {
			return false, fmt.Errorf("append terminal event for %s: %w", id, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("finish task %s: %w", id, err)
	}
	return true, nil
}

// MarkStatus changes only the status column, leaving outcome and exit code for
// the supervisor to fill in when the process actually ends.
func (s *Store) MarkStatus(ctx context.Context, id, status string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE tasks SET status = ?, updated_at = ? WHERE id = ?`,
		status, formatTime(time.Now()), id)
	if err != nil {
		return fmt.Errorf("mark status of %s: %w", id, err)
	}
	return nil
}

// SetSessionID records the agent session ID reported by the adapter.
func (s *Store) SetSessionID(ctx context.Context, id, sessionID string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE tasks SET session_id = ?, updated_at = ? WHERE id = ?`,
		sessionID, formatTime(time.Now()), id)
	if err != nil {
		return fmt.Errorf("set session id of %s: %w", id, err)
	}
	return nil
}

// SetPID records the process ID of a launched agent.
func (s *Store) SetPID(ctx context.Context, id string, pid int) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE tasks SET pid = ?, updated_at = ? WHERE id = ?`,
		pid, formatTime(time.Now()), id)
	if err != nil {
		return fmt.Errorf("set pid of %s: %w", id, err)
	}
	return nil
}

// SetViolations records the JSON array of blocked actions a sandbox reported.
func (s *Store) SetViolations(ctx context.Context, id, violations string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE tasks SET violations = ?, updated_at = ? WHERE id = ?`,
		violations, formatTime(time.Now()), id)
	if err != nil {
		return fmt.Errorf("set violations of %s: %w", id, err)
	}
	return nil
}

// SetStarted marks the task as started and running.
func (s *Store) SetStarted(ctx context.Context, id string) error {
	now := time.Now().UTC()
	_, err := s.db.ExecContext(ctx,
		`UPDATE tasks SET status = 'running', started_at = COALESCE(started_at, ?), updated_at = ? WHERE id = ?`,
		formatTime(now), formatTime(now), id)
	if err != nil {
		return fmt.Errorf("set started of %s: %w", id, err)
	}
	return nil
}

// CountRunning reports how many tasks currently have a running agent process.
// It is the number the global concurrency cap is checked against.
func (s *Store) CountRunning(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM tasks WHERE status = 'running'`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count running tasks: %w", err)
	}
	return n, nil
}

// CountActiveForSession reports non-terminal tasks created by a session. It is
// the number the per-session limit is checked against.
func (s *Store) CountActiveForSession(ctx context.Context, sessionID string) (int, error) {
	if sessionID == "" {
		return 0, nil
	}
	var n int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM tasks
		WHERE session_id = ? AND status NOT IN ('completed','failed','timed_out','killed','merged')`,
		sessionID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count active tasks for session: %w", err)
	}
	return n, nil
}

// terminalStatus reports whether a status is final.
func terminalStatus(status string) bool {
	switch status {
	case "completed", "failed", "timed_out", "killed", "merged":
		return true
	default:
		return false
	}
}

// rowScanner is satisfied by *sql.Row and *sql.Rows.
type rowScanner interface {
	Scan(dest ...any) error
}

// scanTask reads one task row in taskColumns order.
func scanTask(sc rowScanner) (Task, error) {
	var (
		t        Task
		pid      sql.NullInt64
		session  sql.NullString
		timeout  sql.NullInt64
		exitCode sql.NullInt64
		errMsg   sql.NullString
		created  string
		updated  string
		started  sql.NullString
		finished sql.NullString
	)
	err := sc.Scan(
		&t.ID, &t.Name, &t.Title, &t.Prompt, &t.Mode, &t.Status, &t.Outcome, &t.Agent, &t.AgentPlugins,
		&t.RepoRoot, &t.WorktreePath, &t.Branch, &t.BaseBranch,
		&pid, &session, &timeout, &exitCode, &errMsg,
		&created, &updated, &started, &finished, &t.Violations,
	)
	if err != nil {
		return Task{}, err
	}
	t.PID = intPtr(pid)
	t.SessionID = stringPtr(session)
	t.TimeoutSeconds = intPtr(timeout)
	t.ExitCode = intPtr(exitCode)
	t.Error = stringPtr(errMsg)
	if t.CreatedAt, err = parseTime(created); err != nil {
		return Task{}, fmt.Errorf("parse created_at: %w", err)
	}
	if t.UpdatedAt, err = parseTime(updated); err != nil {
		return Task{}, fmt.Errorf("parse updated_at: %w", err)
	}
	if t.StartedAt, err = timePtr(started); err != nil {
		return Task{}, fmt.Errorf("parse started_at: %w", err)
	}
	if t.FinishedAt, err = timePtr(finished); err != nil {
		return Task{}, fmt.Errorf("parse finished_at: %w", err)
	}
	return t, nil
}
