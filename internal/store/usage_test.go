package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// TestMigrateV8ToV9PreservesRows builds a schema-v8 database by hand (the v8
// shape: agent_session_id present, no usage columns), seeds a task, then
// opens it through the real migration path, which must add the usage
// columns (v9) as NULL and leave the row untouched.
func TestMigrateV8ToV9PreservesRows(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v8.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	stmts := []string{
		`CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
		`INSERT INTO meta(key, value) VALUES('schema_version', '8')`,
		`CREATE TABLE tasks (
			id TEXT PRIMARY KEY, name TEXT NOT NULL, title TEXT NOT NULL DEFAULT '',
			prompt TEXT NOT NULL DEFAULT '', mode TEXT NOT NULL, status TEXT NOT NULL,
			outcome TEXT NOT NULL DEFAULT 'unknown', agent TEXT NOT NULL DEFAULT '',
			agent_plugins TEXT NOT NULL DEFAULT 'inherit',
			repo_root TEXT NOT NULL, worktree_path TEXT NOT NULL, branch TEXT NOT NULL,
			base_branch TEXT NOT NULL, pid INTEGER, pid_identity TEXT NOT NULL DEFAULT '',
			session_id TEXT,
			timeout_seconds INTEGER, exit_code INTEGER, error TEXT,
			created_at TEXT NOT NULL, updated_at TEXT NOT NULL, started_at TEXT,
			finished_at TEXT, violations TEXT NOT NULL DEFAULT '',
			supervisor_pid INTEGER, supervisor_identity TEXT NOT NULL DEFAULT '',
			agent_session_id TEXT NOT NULL DEFAULT '')`,
		`CREATE TABLE task_reservations (
			id TEXT PRIMARY KEY, session_id TEXT NOT NULL DEFAULT '',
			mode TEXT NOT NULL, created_at TEXT NOT NULL)`,
		`INSERT INTO tasks (id, name, mode, status, repo_root, worktree_path, branch, base_branch, session_id, agent_session_id, created_at, updated_at)
			VALUES ('t_v8', 'demo', 'launch', 'completed', '/repo', '/repo/.ak/worktree-demo', 'ak/demo', 'main', 'host-1', 'sess-1',
			'2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
	}
	for _, stmt := range stmts {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("prepare v8 database: %v (%s)", err, stmt)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open after v8: %v", err)
	}
	defer s.Close()

	got, err := s.Get(ctx, "t_v8")
	if err != nil {
		t.Fatalf("Get migrated row: %v", err)
	}
	if got.SessionID == nil || *got.SessionID != "host-1" || got.AgentSessionID != "sess-1" {
		t.Fatalf("sessions = %v/%q, want host-1/sess-1 preserved", got.SessionID, got.AgentSessionID)
	}
	if got.TokensIn != nil || got.TokensOut != nil || got.CostUSD != nil {
		t.Fatalf("usage = %v/%v/%v, want all NULL (never reported) after migration", got.TokensIn, got.TokensOut, got.CostUSD)
	}
	var version string
	if err := s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'schema_version'`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != SchemaVersion || SchemaVersion != "9" {
		t.Fatalf("schema version = %q, want %q (9)", version, SchemaVersion)
	}
	// The migrated row accepts usage accumulation from its NULL start.
	if err := s.AddUsage(ctx, "t_v8", 7, 3, 0.5); err != nil {
		t.Fatalf("AddUsage on migrated row: %v", err)
	}
	got, err = s.Get(ctx, "t_v8")
	if err != nil {
		t.Fatalf("Get after AddUsage: %v", err)
	}
	if got.TokensIn == nil || *got.TokensIn != 7 || got.TokensOut == nil || *got.TokensOut != 3 || got.CostUSD == nil || *got.CostUSD != 0.5 {
		t.Fatalf("usage after AddUsage = %v/%v/%v, want 7/3/0.5", got.TokensIn, got.TokensOut, got.CostUSD)
	}
}

// TestAddUsageAccumulatesFromNull pins the NULL -> values -> adds progression:
// the first snapshot turns NULL into the reported values, later snapshots
// add to them, and a reported zero snapshot yields non-nil zeros.
func TestAddUsageAccumulatesFromNull(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	if err := s.Create(ctx, sampleTask("t_usage")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	got, err := s.Get(ctx, "t_usage")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.TokensIn != nil || got.TokensOut != nil || got.CostUSD != nil {
		t.Fatalf("fresh usage = %v/%v/%v, want all nil", got.TokensIn, got.TokensOut, got.CostUSD)
	}

	if err := s.AddUsage(ctx, "t_usage", 10, 5, 0.5); err != nil {
		t.Fatalf("AddUsage first: %v", err)
	}
	if err := s.AddUsage(ctx, "t_usage", 3, 2, 0.25); err != nil {
		t.Fatalf("AddUsage second: %v", err)
	}
	got, err = s.Get(ctx, "t_usage")
	if err != nil {
		t.Fatalf("Get after AddUsage: %v", err)
	}
	if got.TokensIn == nil || *got.TokensIn != 13 {
		t.Fatalf("TokensIn = %v, want 13", got.TokensIn)
	}
	if got.TokensOut == nil || *got.TokensOut != 7 {
		t.Fatalf("TokensOut = %v, want 7", got.TokensOut)
	}
	if got.CostUSD == nil || *got.CostUSD != 0.75 {
		t.Fatalf("CostUSD = %v, want 0.75", got.CostUSD)
	}

	// A reported zero is stored as a real zero, not left NULL.
	if err := s.Create(ctx, sampleTask("t_usage_zero")); err != nil {
		t.Fatalf("Create zero task: %v", err)
	}
	if err := s.AddUsage(ctx, "t_usage_zero", 0, 0, 0); err != nil {
		t.Fatalf("AddUsage zero: %v", err)
	}
	got, err = s.Get(ctx, "t_usage_zero")
	if err != nil {
		t.Fatalf("Get zero task: %v", err)
	}
	if got.TokensIn == nil || *got.TokensIn != 0 || got.TokensOut == nil || *got.TokensOut != 0 || got.CostUSD == nil || *got.CostUSD != 0 {
		t.Fatalf("zero usage = %v/%v/%v, want non-nil zeros", got.TokensIn, got.TokensOut, got.CostUSD)
	}
}

// TestUsageUpdateRoundTrip checks that Update writes and scanTask reads the
// usage columns, including clearing them back to NULL.
func TestUsageUpdateRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	if err := s.Create(ctx, sampleTask("t_usage_update")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	got, err := s.Get(ctx, "t_usage_update")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	tokensIn, tokensOut, cost := int64(42), int64(9), 1.5
	got.TokensIn, got.TokensOut, got.CostUSD = &tokensIn, &tokensOut, &cost
	if err := s.Update(ctx, got); err != nil {
		t.Fatalf("Update: %v", err)
	}
	again, err := s.Get(ctx, "t_usage_update")
	if err != nil {
		t.Fatalf("Get after Update: %v", err)
	}
	if again.TokensIn == nil || *again.TokensIn != 42 || again.TokensOut == nil || *again.TokensOut != 9 || again.CostUSD == nil || *again.CostUSD != 1.5 {
		t.Fatalf("usage after Update = %v/%v/%v, want 42/9/1.5", again.TokensIn, again.TokensOut, again.CostUSD)
	}

	again.TokensIn, again.TokensOut, again.CostUSD = nil, nil, nil
	if err := s.Update(ctx, again); err != nil {
		t.Fatalf("Update clear: %v", err)
	}
	cleared, err := s.Get(ctx, "t_usage_update")
	if err != nil {
		t.Fatalf("Get after clear: %v", err)
	}
	if cleared.TokensIn != nil || cleared.TokensOut != nil || cleared.CostUSD != nil {
		t.Fatalf("cleared usage = %v/%v/%v, want all nil", cleared.TokensIn, cleared.TokensOut, cleared.CostUSD)
	}
}
