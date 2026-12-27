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
	// PIDIdentity is the process-identity token captured atomically with PID
	// by SetPID (see pid_identity.go). Empty means legacy: the PID alone, with
	// no protection against PID reuse. It is a plain string, added at the end
	// so existing unkeyed literals elsewhere keep compiling.
	PIDIdentity string
	// SupervisorPID is the PID of the supervisor process that owns this
	// launched task (the __supervise process, or the host process when the
	// supervisor runs in-process), recorded by SetSupervisorPID at supervise
	// start. It is deliberately separate from PID (the agent child): the
	// agent exits before its supervisor finishes finalizing, so liveness of
	// the *task* is liveness of the supervisor, while PID remains the
	// kill target. Nil means a legacy row written before schema v7 (or a
	// supervisor that never got to record itself).
	SupervisorPID *int
	// SupervisorIdentity is the process-identity token for SupervisorPID,
	// captured the same way as PIDIdentity. Empty with a non-nil
	// SupervisorPID means no identity could be read: liveness-only checks.
	SupervisorIdentity string
	// AgentSessionID is the session ID the agent adapter reports for its
	// own run, recorded by SetAgentSessionID when the supervisor observes
	// it on an agent event. It is deliberately separate from SessionID,
	// which is the host session that created the task: overwriting the
	// host stamp with the agent's session made a session-scoped service
	// blind to its own launched tasks. Empty until an agent reports one
	// (or forever, for legacy rows from before schema v8).
	AgentSessionID string
	// TokensIn, TokensOut and CostUSD are the lifetime usage totals the
	// agent adapter reported for this task (see AddUsage). Nil means the
	// adapter never reported usage (NULL in the database); a non-nil zero
	// means it reported zero. Appended at the end, like the fields above,
	// so existing unkeyed literals elsewhere keep compiling.
	TokensIn  *int64   `json:"tokens_in"`
	TokensOut *int64   `json:"tokens_out"`
	CostUSD   *float64 `json:"cost_usd"`
	// CreatedAtText is created_at exactly as stored (RFC3339Nano text),
	// alongside the parsed CreatedAt. Keyset pagination compares the same
	// text the ORDER BY sorts on, so a cursor never depends on formatting
	// round-trips. The listing fills it; other paths leave it empty.
	CreatedAtText string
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
	repo_root, worktree_path, branch, base_branch, pid, pid_identity, session_id,
	timeout_seconds, exit_code, error, created_at, updated_at, started_at, finished_at,
	violations, supervisor_pid, supervisor_identity, agent_session_id,
	tokens_in, tokens_out, cost_usd`

// taskSummaryColumns is the projection the listing consumers need. It leaves
// out the large payload columns (prompt, violations, error) so a listing does
// not read them for every task ever stored. Get keeps the full-row path for
// status and diff.
const taskSummaryColumns = `id, name, mode, status, branch, worktree_path, base_branch, created_at, session_id`

// TaskState is the minimal projection of a task that a wait poll needs.
type TaskState struct {
	ID      string
	Status  string
	Outcome string
}

// execer is satisfied by *sql.DB, *sql.Conn and *sql.Tx.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// queryer is satisfied by *sql.DB, *sql.Conn and *sql.Tx.
type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// rowsQueryer is satisfied by *sql.DB, *sql.Conn and *sql.Tx.
type rowsQueryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// Create inserts a task. It sets CreatedAt and UpdatedAt when they are zero and
// fails if the ID already exists.
func (s *Store) Create(ctx context.Context, t Task) error {
	return insertTask(ctx, s.db, t)
}

// insertTask writes one task row through ex, so Create and the finalize step of
// a reservation share exactly the same columns and error handling.
func insertTask(ctx context.Context, ex execer, t Task) error {
	now := time.Now().UTC()
	if t.CreatedAt.IsZero() {
		t.CreatedAt = now
	}
	if t.UpdatedAt.IsZero() {
		t.UpdatedAt = now
	}
	_, err := ex.ExecContext(ctx, `
		INSERT INTO tasks (`+taskColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.Name, t.Title, t.Prompt, t.Mode, t.Status, t.Outcome, t.Agent, t.AgentPlugins,
		t.RepoRoot, t.WorktreePath, t.Branch, t.BaseBranch,
		nullableInt(t.PID), t.PIDIdentity, nullableString(t.SessionID), nullableInt(t.TimeoutSeconds),
		nullableInt(t.ExitCode), nullableString(t.Error),
		formatTime(t.CreatedAt), formatTime(t.UpdatedAt),
		nullableTime(t.StartedAt), nullableTime(t.FinishedAt),
		t.Violations, nullableInt(t.SupervisorPID), t.SupervisorIdentity, t.AgentSessionID,
		nullableInt64(t.TokensIn), nullableInt64(t.TokensOut), nullableFloat64(t.CostUSD),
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

// Reservation is a held slot for a task that is still being prepared. It is
// counted against the concurrency and per-session caps in the same transaction
// that inserts it, so two creates can never both pass a check and then both
// proceed. It is deleted when the task row is finalized or when the create
// fails.
type Reservation struct {
	ID        string
	SessionID string
	Mode      string
	CreatedAt time.Time
}

// ReserveOptions are the caps a reservation is checked against. A zero or
// negative MaxConcurrent or MaxPerSession skips that check. Mode is the task
// mode: only launch reservations count toward the global concurrency cap,
// because attach tasks have no supervised agent process.
type ReserveOptions struct {
	ID            string
	SessionID     string
	Mode          string
	MaxConcurrent int
	MaxPerSession int
}

var (
	// ErrConcurrencyLimit means the global running-agent cap is full.
	ErrConcurrencyLimit = errors.New("concurrency limit reached")
	// ErrSessionLimit means the per-session active-task cap is full.
	ErrSessionLimit = errors.New("session limit reached")
	// ErrNoReservation means the reservation was already finalized or released.
	ErrNoReservation = errors.New("reservation not found")
)

// Kinds of session occupants, matching the kind field of session_status.
const (
	ActiveKindTask        = "task"
	ActiveKindReservation = "reservation"
)

// SessionActive is one slot a session holds: a non-terminal task or a live
// reservation waiting to become a task. CreatedAt is UTC. For a reservation
// Name and RepoRoot are empty (the row does not carry them yet) and Status is
// "reserved".
type SessionActive struct {
	ID        string
	Kind      string
	Name      string
	RepoRoot  string
	Mode      string
	Status    string
	CreatedAt time.Time
}

// SessionLimitError is returned by Reserve and TryResume when the per-session
// active-task cap is full. Occupants is listed in the same transaction and with
// the same predicate as the cap count, so len(Occupants) is the active count
// that caused the refusal. It unwraps to ErrSessionLimit for existing callers.
type SessionLimitError struct {
	SessionID string
	Limit     int
	Occupants []SessionActive
}

func (e *SessionLimitError) Error() string {
	return fmt.Sprintf("session %q has %d active tasks (limit %d): %v",
		e.SessionID, len(e.Occupants), e.Limit, ErrSessionLimit)
}

func (e *SessionLimitError) Unwrap() error { return ErrSessionLimit }

// launchMode mirrors contract.ModeLaunch. The store keeps its own constant so
// it does not depend on the contract package for a persisted string value.
const launchMode = "launch"

// Reserve atomically takes a slot for a task that is about to be created. The
// count and the insert run in one short BEGIN IMMEDIATE transaction, so the
// check is serialized across goroutines and processes. An empty session ID is
// its own bucket and is bounded by MaxPerSession like any other session.
func (s *Store) Reserve(ctx context.Context, opts ReserveOptions) (Reservation, error) {
	id := opts.ID
	if id == "" {
		id = NewID()
	}
	r := Reservation{
		ID:        id,
		SessionID: opts.SessionID,
		Mode:      opts.Mode,
		CreatedAt: time.Now().UTC(),
	}
	err := s.withImmediate(ctx, func(conn *sql.Conn) error {
		if opts.MaxPerSession > 0 {
			n, err := countSessionActive(ctx, conn, opts.SessionID)
			if err != nil {
				return err
			}
			if n >= opts.MaxPerSession {
				occupants, err := listSessionActive(ctx, conn, opts.SessionID)
				if err != nil {
					return err
				}
				return &SessionLimitError{SessionID: opts.SessionID, Limit: opts.MaxPerSession, Occupants: occupants}
			}
		}
		if opts.MaxConcurrent > 0 && opts.Mode == launchMode {
			n, err := countGlobalBusy(ctx, conn)
			if err != nil {
				return err
			}
			if n >= opts.MaxConcurrent {
				return fmt.Errorf("concurrency cap of %d reached with %d running agents: %w",
					opts.MaxConcurrent, n, ErrConcurrencyLimit)
			}
		}
		if _, err := conn.ExecContext(ctx, `
			INSERT INTO task_reservations (id, session_id, mode, created_at)
			VALUES (?, ?, ?, ?)`,
			r.ID, r.SessionID, r.Mode, formatTime(r.CreatedAt)); err != nil {
			return fmt.Errorf("insert reservation %s: %w", r.ID, err)
		}
		return nil
	})
	if err != nil {
		return Reservation{}, err
	}
	return r, nil
}

// FinalizeReservation turns a reservation into its task row in one short
// transaction. Either the reservation is gone and the task exists, or neither
// changed, so a failed finalize can be released without risking a leak.
func (s *Store) FinalizeReservation(ctx context.Context, t Task) error {
	return s.withImmediate(ctx, func(conn *sql.Conn) error {
		res, err := conn.ExecContext(ctx, `DELETE FROM task_reservations WHERE id = ?`, t.ID)
		if err != nil {
			return fmt.Errorf("finalize task %s: %w", t.ID, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("finalize task %s: %w", t.ID, err)
		}
		if n == 0 {
			return fmt.Errorf("finalize task %s: %w", t.ID, ErrNoReservation)
		}
		return insertTask(ctx, conn, t)
	})
}

// ReleaseReservation gives a slot back after a create failed. It is
// idempotent, so a deferred call is safe even when the reservation was already
// finalized.
func (s *Store) ReleaseReservation(ctx context.Context, id string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM task_reservations WHERE id = ?`, id); err != nil {
		return fmt.Errorf("release reservation %s: %w", id, err)
	}
	return nil
}

// resumableStatuses are the statuses a task may be resumed from. Killed,
// running, attached and merged tasks are not resumable in v1.
var resumableStatuses = []string{"failed", "timed_out", "completed", "conflicted"}

// TryResume atomically moves one resumable task back to running with a new
// prompt and timeout, in a single BEGIN IMMEDIATE transaction following the
// Reserve pattern: it re-checks the status, counts the global busy slots and
// the task session's active tasks against the caps, then updates the row and
// appends the resume lifecycle event. AgentSessionID is deliberately left
// untouched so the supervisor can thread it into the resumed run. It reports
// whether the row moved; a task that is no longer in a resumable status
// (for example a concurrent resume already won) reports false with no error.
func (s *Store) TryResume(ctx context.Context, id, prompt string, timeoutSeconds *int, maxConcurrent, maxPerSession int) (bool, error) {
	var resumed bool
	err := s.withImmediate(ctx, func(conn *sql.Conn) error {
		var status, sessionID string
		err := conn.QueryRowContext(ctx,
			`SELECT status, COALESCE(session_id, '') FROM tasks WHERE id = ?`, id).Scan(&status, &sessionID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("%w: %s", ErrNotFound, id)
			}
			return fmt.Errorf("read task %s for resume: %w", id, err)
		}
		resumable := false
		for _, s := range resumableStatuses {
			if status == s {
				resumable = true
				break
			}
		}
		if !resumable {
			return nil
		}
		if maxPerSession > 0 {
			n, err := countSessionActive(ctx, conn, sessionID)
			if err != nil {
				return err
			}
			// A conflicted task still counts as active for its session
			// (countSessionActive excludes only terminal statuses), and
			// resuming it reuses that same slot rather than taking a new
			// one, so it must not count against itself.
			if status == "conflicted" {
				n--
			}
			if n >= maxPerSession {
				occupants, err := listSessionActive(ctx, conn, sessionID)
				if err != nil {
					return err
				}
				// The active list matches the count that refused: a conflicted
				// task being resumed reuses its own slot, so it is left out.
				if status == "conflicted" {
					occupants = withoutOccupant(occupants, id)
				}
				return &SessionLimitError{SessionID: sessionID, Limit: maxPerSession, Occupants: occupants}
			}
		}
		if maxConcurrent > 0 {
			n, err := countGlobalBusy(ctx, conn)
			if err != nil {
				return err
			}
			if n >= maxConcurrent {
				return fmt.Errorf("concurrency cap of %d reached with %d running agents: %w",
					maxConcurrent, n, ErrConcurrencyLimit)
			}
		}
		now := time.Now().UTC()
		res, err := conn.ExecContext(ctx, `
			UPDATE tasks
			SET status = 'running', prompt = ?, timeout_seconds = ?,
				pid = NULL, pid_identity = '',
				supervisor_pid = NULL, supervisor_identity = '',
				outcome = 'unknown', exit_code = NULL, error = NULL,
				finished_at = NULL, updated_at = ?
			WHERE id = ? AND status IN ('failed', 'timed_out', 'completed', 'conflicted')`,
			prompt, nullableInt(timeoutSeconds), formatTime(now), id)
		if err != nil {
			return fmt.Errorf("resume task %s: %w", id, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("resume task %s: %w", id, err)
		}
		if n != 1 {
			return nil
		}
		if _, err := conn.ExecContext(ctx, `
			INSERT INTO task_events (task_id, seq, at, kind, message)
			SELECT ?, COALESCE(MAX(seq), 0) + 1, ?, 'lifecycle', 'task resumed'
			FROM task_events WHERE task_id = ?`,
			id, formatTime(now), id); err != nil {
			return fmt.Errorf("append resume event for %s: %w", id, err)
		}
		resumed = true
		return nil
	})
	if err != nil {
		return false, err
	}
	return resumed, nil
}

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

// TaskStatus is the minimal projection a status poll needs: the status it
// checks and the PID, for diagnostics. It deliberately leaves out the large
// payload columns (prompt, violations, error) that Get decodes.
type TaskStatus struct {
	ID     string
	Status string
	PID    *int
}

// GetStatusOnly returns only the status and pid of a task. It is the read a
// poll loop does thousands of times over a task's lifetime (a 30-minute task
// polled every 200 ms is ~9,000 reads), so it must not pay for the full row.
func (s *Store) GetStatusOnly(ctx context.Context, id string) (TaskStatus, error) {
	var (
		st  TaskStatus
		pid sql.NullInt64
	)
	err := s.db.QueryRowContext(ctx, `SELECT status, pid FROM tasks WHERE id = ?`, id).
		Scan(&st.Status, &pid)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return TaskStatus{}, fmt.Errorf("%w: %s", ErrNotFound, id)
		}
		return TaskStatus{}, fmt.Errorf("read status of %s: %w", id, err)
	}
	st.ID = id
	st.PID = intPtr(pid)
	return st, nil
}

// List returns task summaries newest first. When statuses is non-empty only
// those statuses are returned. Only the columns a listing consumes are read;
// use Get when the full record of a task is needed.
func (s *Store) List(ctx context.Context, statuses ...string) ([]Task, error) {
	return s.querySummaries(ctx, statuses, "", "", 0)
}

// ListOptions bounds one page of a newest-first listing. The zero value is
// List's historical behaviour: every row, no cursor.
type ListOptions struct {
	// Status, when non-empty, restricts the page to that one status.
	Status string
	// AfterCreatedAt and AfterID resume strictly after that keyset position
	// in the ORDER BY created_at DESC, id DESC order the listing index
	// already serves. AfterID empty means no cursor: the page starts at the
	// newest row. AfterCreatedAt is the stored created_at text
	// (Task.CreatedAtText), so the predicate compares exactly what the
	// ORDER BY sorts on.
	AfterCreatedAt string
	AfterID        string
	// Limit caps the rows read by the statement itself, so the database
	// never materialises more than one page. Zero or negative reads every
	// matching row.
	Limit int
}

// ListPage returns one bounded page of task summaries in the same
// newest-first order List uses. The status filter, the keyset resume
// predicate and the limit all live in the SQL, so the read is bounded even
// when the caller filters the page further afterwards.
func (s *Store) ListPage(ctx context.Context, opts ListOptions) ([]Task, error) {
	var statuses []string
	if opts.Status != "" {
		statuses = []string{opts.Status}
	}
	return s.querySummaries(ctx, statuses, opts.AfterCreatedAt, opts.AfterID, opts.Limit)
}

// querySummaries is the one listing query behind List and ListPage, so the
// projection and the newest-first order cannot drift between them. limit
// <= 0 adds no LIMIT clause.
func (s *Store) querySummaries(ctx context.Context, statuses []string, afterCreatedAt, afterID string, limit int) ([]Task, error) {
	query := `SELECT ` + taskSummaryColumns + ` FROM tasks`
	var conds []string
	var args []any
	if len(statuses) > 0 {
		placeholders := make([]string, len(statuses))
		for i, status := range statuses {
			placeholders[i] = "?"
			args = append(args, status)
		}
		conds = append(conds, `status IN (`+strings.Join(placeholders, ",")+`)`)
	}
	if afterID != "" {
		// Keyset resume: rows strictly after (afterCreatedAt, afterID) in
		// created_at DESC, id DESC order. The predicate mirrors the ORDER BY
		// exactly, so pages neither skip nor repeat rows.
		conds = append(conds, `(created_at < ? OR (created_at = ? AND id < ?))`)
		args = append(args, afterCreatedAt, afterCreatedAt, afterID)
	}
	if len(conds) > 0 {
		query += ` WHERE ` + strings.Join(conds, ` AND `)
	}
	query += ` ORDER BY created_at DESC, id DESC`
	if limit > 0 {
		query += ` LIMIT ?`
		args = append(args, limit)
	}

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list tasks: %w", err)
	}
	defer rows.Close()

	var out []Task
	for rows.Next() {
		t, err := scanTaskSummary(rows)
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

// stateChunk bounds the IDs in one IN (...) lookup. SQLite guarantees at least
// 999 host parameters per statement, so this stays under the limit in every
// build while a normal wait pass (a few hundred IDs) is one statement.
const stateChunk = 500

// States returns the id, status and outcome of the given tasks. The result has
// no guaranteed order and an ID that does not exist is simply omitted; the
// caller decides whether a missing task is an error.
func (s *Store) States(ctx context.Context, ids []string) ([]TaskState, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	out := make([]TaskState, 0, len(ids))
	for start := 0; start < len(ids); start += stateChunk {
		end := start + stateChunk
		if end > len(ids) {
			end = len(ids)
		}
		chunk := ids[start:end]
		placeholders := make([]string, len(chunk))
		args := make([]any, len(chunk))
		for i, id := range chunk {
			placeholders[i] = "?"
			args[i] = id
		}
		states, err := s.queryStates(ctx,
			`SELECT id, status, outcome FROM tasks WHERE id IN (`+strings.Join(placeholders, ",")+`)`,
			args...)
		if err != nil {
			return nil, err
		}
		out = append(out, states...)
	}
	return out, nil
}

// queryStates runs one state projection statement and reads every row.
func (s *Store) queryStates(ctx context.Context, query string, args ...any) ([]TaskState, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read task states: %w", err)
	}
	defer rows.Close()

	var out []TaskState
	for rows.Next() {
		var st TaskState
		if err := rows.Scan(&st.ID, &st.Status, &st.Outcome); err != nil {
			return nil, fmt.Errorf("read task states: %w", err)
		}
		out = append(out, st)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read task states: %w", err)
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
			pid = ?, pid_identity = ?, session_id = ?, timeout_seconds = ?, exit_code = ?, error = ?,
			updated_at = ?, started_at = ?, finished_at = ?, violations = ?,
			supervisor_pid = ?, supervisor_identity = ?, agent_session_id = ?,
			tokens_in = ?, tokens_out = ?, cost_usd = ?
		WHERE id = ?`,
		t.Name, t.Title, t.Prompt, t.Mode, t.Status, t.Outcome,
		t.Agent, t.AgentPlugins, t.RepoRoot, t.WorktreePath, t.Branch, t.BaseBranch,
		nullableInt(t.PID), t.PIDIdentity, nullableString(t.SessionID), nullableInt(t.TimeoutSeconds),
		nullableInt(t.ExitCode), nullableString(t.Error),
		formatTime(t.UpdatedAt), nullableTime(t.StartedAt), nullableTime(t.FinishedAt),
		t.Violations, nullableInt(t.SupervisorPID), t.SupervisorIdentity, t.AgentSessionID,
		nullableInt64(t.TokensIn), nullableInt64(t.TokensOut), nullableFloat64(t.CostUSD),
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

// SetSessionID records the host session ID that created the task. It is
// stamped at create time and is the identity session scoping matches on;
// the agent's own reported session goes in SetAgentSessionID instead, so a
// scoped service never loses sight of its own launched tasks.
func (s *Store) SetSessionID(ctx context.Context, id, sessionID string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE tasks SET session_id = ?, updated_at = ? WHERE id = ?`,
		sessionID, formatTime(time.Now()), id)
	if err != nil {
		return fmt.Errorf("set session id of %s: %w", id, err)
	}
	return nil
}

// SetAgentSessionID records the agent session ID reported by the adapter,
// leaving the host session_id untouched.
func (s *Store) SetAgentSessionID(ctx context.Context, id, sessionID string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE tasks SET agent_session_id = ?, updated_at = ? WHERE id = ?`,
		sessionID, formatTime(time.Now()), id)
	if err != nil {
		return fmt.Errorf("set agent session id of %s: %w", id, err)
	}
	return nil
}

// AddUsage adds one run's reported usage snapshot to the task's lifetime
// totals. Each column accumulates independently from COALESCE(col, 0), so a
// NULL (never reported) becomes the reported value on first use and later
// runs (including resumed runs) add to it. The caller passes the latest
// snapshot for the run, not per-line increments: adapters such as claude
// report whole-invocation cumulative usage on their result event.
func (s *Store) AddUsage(ctx context.Context, id string, in, out int64, cost float64) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET
			tokens_in = COALESCE(tokens_in, 0) + ?,
			tokens_out = COALESCE(tokens_out, 0) + ?,
			cost_usd = COALESCE(cost_usd, 0) + ?,
			updated_at = ?
		WHERE id = ?`,
		in, out, cost, formatTime(time.Now()), id)
	if err != nil {
		return fmt.Errorf("add usage to %s: %w", id, err)
	}
	return nil
}

// SetPID records the process ID of a launched agent together with the
// process identity captured for that PID at set time, in one UPDATE, so a
// later kill or reconcile can tell the original process from a stranger
// that reused the PID. When no identity can be read (process already gone,
// or a platform without one) the identity is stored empty and the row
// keeps legacy PID-only behaviour.
func (s *Store) SetPID(ctx context.Context, id string, pid int) error {
	identity, err := LookupPIDIdentity(pid)
	if err != nil {
		identity = ""
	}
	_, err = s.db.ExecContext(ctx,
		`UPDATE tasks SET pid = ?, pid_identity = ?, updated_at = ? WHERE id = ?`,
		pid, identity, formatTime(time.Now()), id)
	if err != nil {
		return fmt.Errorf("set pid of %s: %w", id, err)
	}
	return nil
}

// SetSupervisorPID records the process ID of the supervisor that owns a
// launched task, together with its process identity, in one UPDATE. The
// supervisor calls it for itself (os.Getpid()) at supervise start, before
// the agent child is spawned, so from that moment reconcile can judge the
// task by the supervisor's liveness rather than the agent child's: the
// child normally exits first, while the supervisor is still finalizing
// (reading the result, committing the task's changes). Like SetPID, a PID
// whose identity cannot be read is stored with an empty identity
// (liveness-only). See PIDIdentity/SupervisorPID on Task.
func (s *Store) SetSupervisorPID(ctx context.Context, id string, pid int) error {
	identity, err := LookupPIDIdentity(pid)
	if err != nil {
		identity = ""
	}
	_, err = s.db.ExecContext(ctx,
		`UPDATE tasks SET supervisor_pid = ?, supervisor_identity = ?, updated_at = ? WHERE id = ?`,
		pid, identity, formatTime(time.Now()), id)
	if err != nil {
		return fmt.Errorf("set supervisor pid of %s: %w", id, err)
	}
	return nil
}

// RunningPID is the minimal projection reconcile needs for one running
// task: both PIDs with their identities, plus UpdatedAt, which the legacy
// grace rule (rows with no supervisor PID) judges age by. PID and
// SupervisorPID are nil when the corresponding column is NULL; a row is
// only returned when at least one of them is set.
type RunningPID struct {
	ID                 string
	PID                *int
	PIDIdentity        string
	SupervisorPID      *int
	SupervisorIdentity string
	UpdatedAt          time.Time
}

// ListRunningPIDs returns running tasks that carry at least one PID (the
// agent child's or the supervisor's). It is served by idx_tasks_status
// (status = 'running') and never scans the whole tasks table, so reconcile
// stays cheap on a long-lived database. A running task with neither PID
// (created but supervisor not yet recorded, attach rows excluded by
// status) has nothing reconcile can judge and is not returned.
func (s *Store) ListRunningPIDs(ctx context.Context) ([]RunningPID, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, pid, pid_identity, supervisor_pid, supervisor_identity, updated_at
		 FROM tasks
		 WHERE status = 'running' AND (pid IS NOT NULL OR supervisor_pid IS NOT NULL)`)
	if err != nil {
		return nil, fmt.Errorf("list running pids: %w", err)
	}
	defer rows.Close()

	var out []RunningPID
	for rows.Next() {
		var (
			r   RunningPID
			pid sql.NullInt64
			sup sql.NullInt64
			upd string
		)
		if err := rows.Scan(&r.ID, &pid, &r.PIDIdentity, &sup, &r.SupervisorIdentity, &upd); err != nil {
			return nil, fmt.Errorf("list running pids: %w", err)
		}
		r.PID = intPtr(pid)
		r.SupervisorPID = intPtr(sup)
		at, err := parseTime(upd)
		if err != nil {
			return nil, fmt.Errorf("list running pids: parse updated_at: %w", err)
		}
		r.UpdatedAt = at
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list running pids: %w", err)
	}
	return out, nil
}

// DeleteOrphanReservationsOlderThan deletes reservations that no task row
// claims and whose created_at is before cutoff, returning how many were
// deleted. A reservation whose created_at does not parse is left alone: an
// unrecognised timestamp is never evidence of age. Rows with a matching
// task are never touched here; FinalizeReservation owns those transitions.
func (s *Store) DeleteOrphanReservationsOlderThan(ctx context.Context, cutoff time.Time) (int, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.id, r.created_at FROM task_reservations r
		LEFT JOIN tasks t ON t.id = r.id
		WHERE t.id IS NULL`)
	if err != nil {
		return 0, fmt.Errorf("list orphan reservations: %w", err)
	}
	defer rows.Close()

	var stale []string
	for rows.Next() {
		var id, created string
		if err := rows.Scan(&id, &created); err != nil {
			return 0, fmt.Errorf("list orphan reservations: %w", err)
		}
		at, err := parseTime(created)
		if err != nil {
			continue // unparseable: leave it (see doc comment)
		}
		if at.Before(cutoff) {
			stale = append(stale, id)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("list orphan reservations: %w", err)
	}
	if err := rows.Close(); err != nil {
		return 0, fmt.Errorf("list orphan reservations: %w", err)
	}

	deleted := 0
	for _, id := range stale {
		res, err := s.db.ExecContext(ctx, `DELETE FROM task_reservations WHERE id = ?`, id)
		if err != nil {
			return deleted, fmt.Errorf("delete orphan reservation %s: %w", id, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return deleted, fmt.Errorf("delete orphan reservation %s: %w", id, err)
		}
		deleted += int(n)
	}
	return deleted, nil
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
// Reservations are not tasks and are not counted here; Reserve is the cap
// check, and it counts them together with running tasks.
func (s *Store) CountRunning(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM tasks WHERE status = 'running'`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count running tasks: %w", err)
	}
	return n, nil
}

// CountActiveForSession reports non-terminal tasks plus live reservations for a
// session. An empty session ID is its own bucket, not an exemption.
func (s *Store) CountActiveForSession(ctx context.Context, sessionID string) (int, error) {
	return countSessionActive(ctx, s.db, sessionID)
}

// activeTaskStatusPredicate is the SQL predicate that defines "active" for the
// session cap and session_status: every status except the terminal ones
// (completed, failed, timed_out, killed, merged). Attached, running and
// conflicted tasks count. Both the count and the list use this one predicate
// and the bucket filter from sessionBucketFilter, so they cannot disagree.
const activeTaskStatusPredicate = "status NOT IN ('completed','failed','timed_out','killed','merged')"

// sessionBucketFilter returns the task-table condition and arguments for one
// session bucket. The empty session keeps matching NULL rows (legacy tasks with
// no session), as the old COALESCE predicate did; every other session matches
// only its own value. The task predicate is spelled per bucket instead of
// wrapping session_id in COALESCE, which cannot use idx_tasks_session.
func sessionBucketFilter(sessionID string) (string, []any) {
	if sessionID == "" {
		return "(session_id = ? OR session_id IS NULL)", []any{sessionID}
	}
	return "session_id = ?", []any{sessionID}
}

// countSessionActive counts the slots a session holds: non-terminal task rows
// and reservations that have not been finalized yet, using the one predicate
// and bucket filter shared with the active listing.
func countSessionActive(ctx context.Context, q queryer, sessionID string) (int, error) {
	query, args := sessionActiveQuery(sessionID)
	var n int
	if err := q.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("count active tasks for session: %w", err)
	}
	return n, nil
}

// sessionActiveQuery builds the countSessionActive statement.
func sessionActiveQuery(sessionID string) (string, []any) {
	taskFilter, args := sessionBucketFilter(sessionID)
	args = append(args, sessionID)
	return `
		SELECT
			(SELECT COUNT(*) FROM tasks
			 WHERE ` + taskFilter + `
			   AND ` + activeTaskStatusPredicate + `) +
			(SELECT COUNT(*) FROM task_reservations WHERE session_id = ?)`, args
}

// sessionActiveListQuery builds the listing statement behind
// Store.SessionActive and the refusal occupants: the same task predicate and
// bucket filter as sessionActiveQuery, plus the live reservations for the
// bucket. Tasks and reservations are unioned newest first (created_at DESC,
// id DESC), matching list_tasks order.
func sessionActiveListQuery(sessionID string) (string, []any) {
	taskFilter, args := sessionBucketFilter(sessionID)
	args = append(args, sessionID)
	return `
		SELECT '` + ActiveKindTask + `' AS kind, id, name, repo_root, mode, status, created_at
		FROM tasks
		WHERE ` + taskFilter + ` AND ` + activeTaskStatusPredicate + `
		UNION ALL
		SELECT '` + ActiveKindReservation + `', id, NULL, NULL, mode, 'reserved', created_at
		FROM task_reservations
		WHERE session_id = ?
		ORDER BY created_at DESC, id DESC`, args
}

// listSessionActive lists a session bucket's active tasks and live
// reservations, newest first. It uses the same predicate and bucket filter as
// countSessionActive, so the list always has one entry per counted slot.
func listSessionActive(ctx context.Context, q rowsQueryer, sessionID string) ([]SessionActive, error) {
	query, args := sessionActiveListQuery(sessionID)
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list active tasks for session: %w", err)
	}
	defer rows.Close()
	var out []SessionActive
	for rows.Next() {
		var (
			a        SessionActive
			name     sql.NullString
			repoRoot sql.NullString
			created  string
		)
		if err := rows.Scan(&a.Kind, &a.ID, &name, &repoRoot, &a.Mode, &a.Status, &created); err != nil {
			return nil, fmt.Errorf("list active tasks for session: %w", err)
		}
		a.Name = name.String
		a.RepoRoot = repoRoot.String
		at, err := parseTime(created)
		if err != nil {
			return nil, fmt.Errorf("parse active task created_at: %w", err)
		}
		a.CreatedAt = at
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list active tasks for session: %w", err)
	}
	return out, nil
}

// withoutOccupant removes one occupant by id, used when a conflicted task
// being resumed reuses its own slot and so is not part of the refusal count.
func withoutOccupant(occupants []SessionActive, id string) []SessionActive {
	out := occupants[:0]
	for _, a := range occupants {
		if a.ID != id {
			out = append(out, a)
		}
	}
	return out
}

// SessionActive returns the active tasks and live reservations for a session
// bucket, using the same query as the limit check. An empty session ID is the
// default bucket and includes legacy tasks whose session_id is NULL.
func (s *Store) SessionActive(ctx context.Context, sessionID string) ([]SessionActive, error) {
	return listSessionActive(ctx, s.db, sessionID)
}

// countGlobalBusy counts everything that holds the global concurrency cap:
// running agent tasks and launch reservations still being prepared.
func countGlobalBusy(ctx context.Context, q queryer) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, `
		SELECT
			(SELECT COUNT(*) FROM tasks WHERE status = 'running') +
			(SELECT COUNT(*) FROM task_reservations WHERE mode = ?)`, launchMode).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count busy slots: %w", err)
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
		supPID   sql.NullInt64
		tokIn    sql.NullInt64
		tokOut   sql.NullInt64
		cost     sql.NullFloat64
	)
	err := sc.Scan(
		&t.ID, &t.Name, &t.Title, &t.Prompt, &t.Mode, &t.Status, &t.Outcome, &t.Agent, &t.AgentPlugins,
		&t.RepoRoot, &t.WorktreePath, &t.Branch, &t.BaseBranch,
		&pid, &t.PIDIdentity, &session, &timeout, &exitCode, &errMsg,
		&created, &updated, &started, &finished, &t.Violations,
		&supPID, &t.SupervisorIdentity, &t.AgentSessionID,
		&tokIn, &tokOut, &cost,
	)
	if err != nil {
		return Task{}, err
	}
	t.TokensIn = int64Ptr(tokIn)
	t.TokensOut = int64Ptr(tokOut)
	t.CostUSD = float64Ptr(cost)
	t.SupervisorPID = intPtr(supPID)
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

// scanTaskSummary reads one task row in taskSummaryColumns order. The
// trailing session_id is the host session, carried so a listing can be
// session-filtered on the projection itself; it is not part of the
// serialized summary output (contract.TaskSummary has no such field).
func scanTaskSummary(sc rowScanner) (Task, error) {
	var (
		t       Task
		created string
		session sql.NullString
	)
	if err := sc.Scan(
		&t.ID, &t.Name, &t.Mode, &t.Status, &t.Branch, &t.WorktreePath, &t.BaseBranch, &created, &session,
	); err != nil {
		return Task{}, err
	}
	t.SessionID = stringPtr(session)
	t.CreatedAtText = created
	var err error
	if t.CreatedAt, err = parseTime(created); err != nil {
		return Task{}, fmt.Errorf("parse created_at: %w", err)
	}
	return t, nil
}
