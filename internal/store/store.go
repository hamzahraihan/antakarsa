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
const SchemaVersion = "3"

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
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, fmt.Errorf("create database directory: %w", err)
		}
	}

	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve database path: %w", err)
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
	return s, nil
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

func (s *Store) migrate(ctx context.Context) error {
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
			session_id      TEXT,
			timeout_seconds INTEGER,
			exit_code       INTEGER,
			error           TEXT,
			created_at      TEXT NOT NULL,
			updated_at      TEXT NOT NULL,
			started_at      TEXT,
			finished_at     TEXT,
			violations      TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_tasks_status ON tasks(status)`,
		`CREATE INDEX IF NOT EXISTS idx_tasks_session ON tasks(session_id)`,
		`CREATE TABLE IF NOT EXISTS task_events (
			id      INTEGER PRIMARY KEY AUTOINCREMENT,
			task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
			seq     INTEGER NOT NULL,
			at      TEXT NOT NULL,
			kind    TEXT NOT NULL,
			message TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_events_task_seq ON task_events(task_id, seq)`,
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
