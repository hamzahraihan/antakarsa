// Package store persists task state in SQLite. The database is the source of
// truth for tasks, their mode, PIDs, session IDs, status and event log; no task
// state is kept only in memory.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // pure-Go SQLite driver, no cgo
)

// SchemaVersion is the version of the on-disk schema this package expects.
// Version 4 added the task_reservations table. Version 5 added the
// created_at/id index that serves the newest-first task listing. Version 6
// added tasks.pid_identity, the process-identity token captured with a PID
// so a reused PID is never mistaken for the original agent process.
// Version 7 added tasks.supervisor_pid and tasks.supervisor_identity: the
// process identity of the supervisor that owns a launched task, recorded
// separately from the agent child's PID (see SetSupervisorPID) so reconcile
// can tell "agent exited, supervisor is finalizing" from "nobody is left".
// Version 8 added tasks.agent_session_id: the session ID the agent adapter
// reports for its own run, kept separate from tasks.session_id, which is the
// host session that created the task (see SetSessionID/SetAgentSessionID).
// Version 9 added tasks.tokens_in, tasks.tokens_out and tasks.cost_usd:
// nullable usage totals reported by the agent adapter (see AddUsage). NULL
// means the adapter never reported usage; a zero value means it reported
// zero.
const SchemaVersion = "9"

// ErrNotFound means the requested task does not exist.
var ErrNotFound = errors.New("task not found")

// Store is a handle to the task database. It is safe for concurrent use.
type Store struct {
	db   *sql.DB
	path string
}

// Open opens (creating if needed) the database at path and applies the schema.
func Open(ctx context.Context, path string) (*Store, error) {
	if path == "" {
		return nil, errors.New("database path is required")
	}
	if path != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, fmt.Errorf("create database directory: %w", err)
		}
	}

	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve database path: %w", err)
	}
	// Permissions are set only at creation time: never chmod a pre-existing
	// database file or directory tree.
	dbExisted := false
	if path != ":memory:" {
		if _, statErr := os.Stat(abs); statErr == nil {
			dbExisted = true
		}
	}
	db, err := sql.Open("sqlite", abs)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	// One connection keeps every PRAGMA in effect and serialises writes, which
	// is what SQLite wants anyway. busy_timeout lets another process finish its
	// write instead of failing with SQLITE_BUSY.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)

	s := &Store{db: db, path: abs}
	if err := s.applyPragmas(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := s.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	if path != ":memory:" && !dbExisted {
		if err := os.Chmod(abs, 0o600); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("restrict database file permissions: %w", err)
		}
	}
	return s, nil
}

// OpenReadOnly opens an existing database without creating it or its parent
// directory, applying write pragmas, or running migrations. It is the read-only
// path for callers such as doctor: the file must already exist, the connection
// is opened in SQLite read-only mode with query_only set, and no WAL/SHM file is
// created. Close the returned Store when done.
func OpenReadOnly(ctx context.Context, path string) (*Store, error) {
	if path == "" {
		return nil, errors.New("database path is required")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve database path: %w", err)
	}
	if _, err := os.Stat(abs); err != nil {
		return nil, fmt.Errorf("open database read-only: %w", err)
	}
	// A clean database has no -wal sidecar: immutable=1 reads the main file
	// without locks and without creating -shm/-wal. While a writer has a live
	// -wal, read it through mode=ro (the writer already owns the sidecars) so
	// uncheckpointed task rows are still visible.
	dsn := "file:" + filepath.ToSlash(abs) + "?mode=ro&immutable=1&_pragma=query_only(1)"
	if _, walErr := os.Stat(abs + "-wal"); walErr == nil {
		dsn = "file:" + filepath.ToSlash(abs) + "?mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(5000)"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open database read-only: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open database read-only: %w", err)
	}
	return &Store{db: db, path: abs}, nil
}

func (s *Store) applyPragmas(ctx context.Context) error {
	pragmas := []string{
		"PRAGMA busy_timeout = 5000",
		"PRAGMA journal_mode = WAL",
		"PRAGMA foreign_keys = ON",
		"PRAGMA synchronous = NORMAL",
	}
	for _, stmt := range pragmas {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("apply %q: %w", stmt, err)
		}
	}
	return nil
}

// Close releases the database handle.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Path reports the database path.
func (s *Store) Path() string { return s.path }

// migrate brings the schema up to SchemaVersion. Every CLI command opens the
// store, so the common case is a database that is already current; it is
// detected first and the DDL, column probes and version upsert are skipped.
// A fresh database, or one recorded at another version, runs the full
// migration exactly as before.
func (s *Store) migrate(ctx context.Context) error {
	current, err := s.schemaIsCurrent(ctx)
	if err != nil {
		return err
	}
	if current {
		return nil
	}
	return s.migrateSchema(ctx)
}

// schemaIsCurrent reports whether the database records SchemaVersion in
// meta.schema_version. A fresh database (no meta table or no version row) is
// not current. It only reads, so it takes no write lock.
func (s *Store) schemaIsCurrent(ctx context.Context) (bool, error) {
	var tables int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'meta'`).Scan(&tables); err != nil {
		return false, fmt.Errorf("inspect schema: %w", err)
	}
	if tables == 0 {
		return false, nil
	}
	var version string
	err := s.db.QueryRowContext(ctx,
		`SELECT value FROM meta WHERE key = 'schema_version'`).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read schema version: %w", err)
	}
	return version == SchemaVersion, nil
}

func (s *Store) migrateSchema(ctx context.Context) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS meta (
			key   TEXT PRIMARY KEY,
			value TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS tasks (
			id              TEXT PRIMARY KEY,
			name            TEXT NOT NULL,
			title           TEXT NOT NULL DEFAULT '',
			prompt          TEXT NOT NULL DEFAULT '',
			mode            TEXT NOT NULL,
			status          TEXT NOT NULL,
			outcome         TEXT NOT NULL DEFAULT 'unknown',
			agent           TEXT NOT NULL DEFAULT '',
			agent_plugins   TEXT NOT NULL DEFAULT 'inherit',
			repo_root       TEXT NOT NULL,
			worktree_path   TEXT NOT NULL,
			branch          TEXT NOT NULL,
			base_branch     TEXT NOT NULL,
			pid             INTEGER,
			pid_identity    TEXT NOT NULL DEFAULT '',
			session_id      TEXT,
			timeout_seconds INTEGER,
			exit_code       INTEGER,
			error           TEXT,
			created_at      TEXT NOT NULL,
			updated_at      TEXT NOT NULL,
			started_at      TEXT,
			finished_at     TEXT,
			violations      TEXT NOT NULL DEFAULT '',
			supervisor_pid  INTEGER,
			supervisor_identity TEXT NOT NULL DEFAULT '',
			agent_session_id TEXT NOT NULL DEFAULT '',
			tokens_in       INTEGER,
			tokens_out      INTEGER,
			cost_usd        REAL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_tasks_status ON tasks(status)`,
		`CREATE INDEX IF NOT EXISTS idx_tasks_session ON tasks(session_id)`,
		// List returns tasks newest first, so this index serves its
		// ORDER BY created_at DESC, id DESC without a sort step.
		`CREATE INDEX IF NOT EXISTS idx_tasks_created_id ON tasks(created_at DESC, id DESC)`,
		`CREATE TABLE IF NOT EXISTS task_events (
			id      INTEGER PRIMARY KEY AUTOINCREMENT,
			task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
			seq     INTEGER NOT NULL,
			at      TEXT NOT NULL,
			kind    TEXT NOT NULL,
			message TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_events_task_seq ON task_events(task_id, seq)`,
		// A reservation holds a concurrency and per-session slot for a task
		// that is still being prepared (worktree, branch) before its task row
		// exists. It is counted with the tasks in the same short transaction
		// that inserts it, then deleted when the task row is finalized or the
		// create fails.
		`CREATE TABLE IF NOT EXISTS task_reservations (
			id         TEXT PRIMARY KEY,
			session_id TEXT NOT NULL DEFAULT '',
			mode       TEXT NOT NULL,
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_reservations_session ON task_reservations(session_id)`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("apply schema: %w", err)
		}
	}
	// agent_plugins was added after the first release. CREATE TABLE covers new
	// databases; an existing one needs the column added once.
	if err := s.ensureAgentPluginsColumn(ctx); err != nil {
		return err
	}
	// violations was added with the Agentbox runner, which can report blocked
	// actions. Older databases gain the column with an empty default.
	if err := s.ensureViolationsColumn(ctx); err != nil {
		return err
	}
	// pid_identity was added in schema v6, so rows written by older binaries
	// (and their PIDs) migrate with an empty identity: legacy behaviour.
	if err := s.ensurePIDIdentityColumn(ctx); err != nil {
		return err
	}
	// supervisor_pid/supervisor_identity were added in schema v7. Rows from
	// older binaries have no supervisor PID: reconcile treats them as legacy
	// rows (see the task package's legacy grace rule).
	if err := s.ensureSupervisorColumns(ctx); err != nil {
		return err
	}
	// agent_session_id was added in schema v8, separate from the host
	// session_id written at create time. Older rows migrate with an empty
	// agent session: no agent-reported session was ever recorded for them.
	if err := s.ensureAgentSessionIDColumn(ctx); err != nil {
		return err
	}
	// tokens_in/tokens_out/cost_usd were added in schema v9. Older rows
	// migrate with NULL usage: their adapters never reported usage to the
	// store, so "never reported" stays distinguishable from reported zero.
	if err := s.ensureUsageColumns(ctx); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO meta(key, value) VALUES('schema_version', ?)
		 ON CONFLICT(key) DO UPDATE SET value=excluded.value`, SchemaVersion)
	if err != nil {
		return fmt.Errorf("record schema version: %w", err)
	}
	return nil
}

// ensureAgentPluginsColumn adds the agent_plugins column to a database created
// before it existed. Identifiers are compile-time constants, never input.
func (s *Store) ensureAgentPluginsColumn(ctx context.Context) error {
	var n int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM pragma_table_info('tasks') WHERE name = 'agent_plugins'`).Scan(&n); err != nil {
		return fmt.Errorf("inspect tasks columns: %w", err)
	}
	if n > 0 {
		return nil
	}
	if _, err := s.db.ExecContext(ctx,
		`ALTER TABLE tasks ADD COLUMN agent_plugins TEXT NOT NULL DEFAULT 'inherit'`); err != nil {
		return fmt.Errorf("add agent_plugins column: %w", err)
	}
	return nil
}

// ensureViolationsColumn adds the violations column to a database created
// before the Agentbox runner existed. Identifiers are compile-time constants,
// never input.
func (s *Store) ensureViolationsColumn(ctx context.Context) error {
	var n int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM pragma_table_info('tasks') WHERE name = 'violations'`).Scan(&n); err != nil {
		return fmt.Errorf("inspect tasks columns: %w", err)
	}
	if n > 0 {
		return nil
	}
	if _, err := s.db.ExecContext(ctx,
		`ALTER TABLE tasks ADD COLUMN violations TEXT NOT NULL DEFAULT ''`); err != nil {
		return fmt.Errorf("add violations column: %w", err)
	}
	return nil
}

// ensurePIDIdentityColumn adds the pid_identity column to a database created
// before schema v6. Identifiers are compile-time constants, never input.
func (s *Store) ensurePIDIdentityColumn(ctx context.Context) error {
	var n int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM pragma_table_info('tasks') WHERE name = 'pid_identity'`).Scan(&n); err != nil {
		return fmt.Errorf("inspect tasks columns: %w", err)
	}
	if n > 0 {
		return nil
	}
	if _, err := s.db.ExecContext(ctx,
		`ALTER TABLE tasks ADD COLUMN pid_identity TEXT NOT NULL DEFAULT ''`); err != nil {
		return fmt.Errorf("add pid_identity column: %w", err)
	}
	return nil
}

// ensureSupervisorColumns adds the supervisor_pid and supervisor_identity
// columns to a database created before schema v7. Identifiers are
// compile-time constants, never input.
func (s *Store) ensureSupervisorColumns(ctx context.Context) error {
	for _, col := range []struct{ name, ddl string }{
		{"supervisor_pid", `ALTER TABLE tasks ADD COLUMN supervisor_pid INTEGER`},
		{"supervisor_identity", `ALTER TABLE tasks ADD COLUMN supervisor_identity TEXT NOT NULL DEFAULT ''`},
	} {
		var n int
		if err := s.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM pragma_table_info('tasks') WHERE name = ?`, col.name).Scan(&n); err != nil {
			return fmt.Errorf("inspect tasks columns: %w", err)
		}
		if n > 0 {
			continue
		}
		if _, err := s.db.ExecContext(ctx, col.ddl); err != nil {
			return fmt.Errorf("add %s column: %w", col.name, err)
		}
	}
	return nil
}

// ensureAgentSessionIDColumn adds the agent_session_id column to a database
// created before schema v8. Identifiers are compile-time constants, never input.
func (s *Store) ensureAgentSessionIDColumn(ctx context.Context) error {
	var n int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM pragma_table_info('tasks') WHERE name = 'agent_session_id'`).Scan(&n); err != nil {
		return fmt.Errorf("inspect tasks columns: %w", err)
	}
	if n > 0 {
		return nil
	}
	if _, err := s.db.ExecContext(ctx,
		`ALTER TABLE tasks ADD COLUMN agent_session_id TEXT NOT NULL DEFAULT ''`); err != nil {
		return fmt.Errorf("add agent_session_id column: %w", err)
	}
	return nil
}

// ensureUsageColumns adds the tokens_in, tokens_out and cost_usd columns to
// a database created before schema v9. Identifiers are compile-time
// constants, never input.
func (s *Store) ensureUsageColumns(ctx context.Context) error {
	for _, col := range []struct{ name, ddl string }{
		{"tokens_in", `ALTER TABLE tasks ADD COLUMN tokens_in INTEGER`},
		{"tokens_out", `ALTER TABLE tasks ADD COLUMN tokens_out INTEGER`},
		{"cost_usd", `ALTER TABLE tasks ADD COLUMN cost_usd REAL`},
	} {
		var n int
		if err := s.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM pragma_table_info('tasks') WHERE name = ?`, col.name).Scan(&n); err != nil {
			return fmt.Errorf("inspect tasks columns: %w", err)
		}
		if n > 0 {
			continue
		}
		if _, err := s.db.ExecContext(ctx, col.ddl); err != nil {
			return fmt.Errorf("add %s column: %w", col.name, err)
		}
	}
	return nil
}

// withImmediate runs fn inside a BEGIN IMMEDIATE transaction on the store's
// connection. IMMEDIATE takes the write lock up front, so a count followed by an
// insert cannot interleave with another process's reservation (a deferred
// transaction could read a stale snapshot and then fail to upgrade). Callers
// must keep fn short: the write lock is held until it returns, and other
// processes wait up to busy_timeout for it.
func (s *Store) withImmediate(ctx context.Context, fn func(*sql.Conn) error) error {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire connection: %w", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("begin immediate: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			// Roll back even when ctx is already cancelled.
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	if err := fn(conn); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	committed = true
	return nil
}

// formatTime stores a time as RFC3339 with nanoseconds in UTC.
func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func parseTime(s string) (time.Time, error) {
	return time.Parse(time.RFC3339Nano, s)
}

// stringPtr converts a nullable column to an optional string.
func stringPtr(ns sql.NullString) *string {
	if !ns.Valid {
		return nil
	}
	v := ns.String
	return &v
}

// intPtr converts a nullable integer column to an optional int.
func intPtr(ni sql.NullInt64) *int {
	if !ni.Valid {
		return nil
	}
	v := int(ni.Int64)
	return &v
}

// timePtr converts a nullable timestamp column to an optional time.
func timePtr(ns sql.NullString) (*time.Time, error) {
	if !ns.Valid || ns.String == "" {
		return nil, nil
	}
	t, err := parseTime(ns.String)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func nullableTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return formatTime(*t)
}

// int64Ptr converts a nullable integer column to an optional int64.
func int64Ptr(ni sql.NullInt64) *int64 {
	if !ni.Valid {
		return nil
	}
	v := ni.Int64
	return &v
}

// float64Ptr converts a nullable real column to an optional float64.
func float64Ptr(nf sql.NullFloat64) *float64 {
	if !nf.Valid {
		return nil
	}
	v := nf.Float64
	return &v
}

func nullableInt64(i *int64) any {
	if i == nil {
		return nil
	}
	return *i
}

func nullableFloat64(f *float64) any {
	if f == nil {
		return nil
	}
	return *f
}

func nullableInt(i *int) any {
	if i == nil {
		return nil
	}
	return *i
}

func nullableString(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

// isConstraintError reports whether err is a SQLite constraint violation.
func isConstraintError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "constraint failed") || strings.Contains(msg, "unique constraint")
}
