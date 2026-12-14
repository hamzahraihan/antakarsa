package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// TestMigrateV7ToV8PreservesRows builds a schema-v7 database by hand (the v7
// shape: supervisor columns present, no agent_session_id), seeds a task
// stamped with a host session, then opens it through the real migration
// path, which must add agent_session_id (v8) with an empty default and
// leave the host session_id untouched.
func TestMigrateV7ToV8PreservesRows(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v7.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	stmts := []string{
		`CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
		`INSERT INTO meta(key, value) VALUES('schema_version', '7')`,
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
			supervisor_pid INTEGER, supervisor_identity TEXT NOT NULL DEFAULT '')`,
		`CREATE TABLE task_reservations (
			id TEXT PRIMARY KEY, session_id TEXT NOT NULL DEFAULT '',
			mode TEXT NOT NULL, created_at TEXT NOT NULL)`,
		`INSERT INTO tasks (id, name, mode, status, repo_root, worktree_path, branch, base_branch, session_id, created_at, updated_at)
			VALUES ('t_v7', 'demo', 'launch', 'completed', '/repo', '/repo/.ak/worktree-demo', 'ak/demo', 'main', 'host-1',
			'2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
	}
	for _, stmt := range stmts {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("prepare v7 database: %v (%s)", err, stmt)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open after v7: %v", err)
	}
	defer s.Close()

	got, err := s.Get(ctx, "t_v7")
	if err != nil {
		t.Fatalf("Get migrated row: %v", err)
	}
	if got.SessionID == nil || *got.SessionID != "host-1" {
		t.Fatalf("SessionID = %v, want host-1 preserved", got.SessionID)
	}
	if got.AgentSessionID != "" {
		t.Fatalf("AgentSessionID = %q, want empty legacy default after migration", got.AgentSessionID)
	}
	var version string
	if err := s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'schema_version'`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != SchemaVersion || SchemaVersion != "8" {
		t.Fatalf("schema version = %q, want %q (8)", version, SchemaVersion)
	}
}

// TestSetAgentSessionIDLeavesHostSession pins the separation: recording the
// agent-reported session must not overwrite the host session stamped at
// create time, and Update must round-trip both independently.
func TestSetAgentSessionIDLeavesHostSession(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	host := "host-sess"
	task := sampleTask("t_agentsess")
	task.SessionID = &host
	if err := s.Create(ctx, task); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := s.SetAgentSessionID(ctx, "t_agentsess", "agent-sess"); err != nil {
		t.Fatalf("SetAgentSessionID: %v", err)
	}
	got, err := s.Get(ctx, "t_agentsess")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.SessionID == nil || *got.SessionID != "host-sess" {
		t.Fatalf("SessionID = %v, want host-sess untouched", got.SessionID)
	}
	if got.AgentSessionID != "agent-sess" {
		t.Fatalf("AgentSessionID = %q, want agent-sess", got.AgentSessionID)
	}
	// The summary projection carries the host session for scoped listings,
	// and not the agent session.
	list, err := s.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 || list[0].SessionID == nil || *list[0].SessionID != "host-sess" {
		t.Fatalf("List projection = %+v, want host session_id present", list)
	}
	if list[0].AgentSessionID != "" {
		t.Fatalf("List projection AgentSessionID = %q, want empty (not projected)", list[0].AgentSessionID)
	}
	// Update round-trips AgentSessionID too.
	got.AgentSessionID = "agent-sess-2"
	if err := s.Update(ctx, got); err != nil {
		t.Fatalf("Update: %v", err)
	}
	again, err := s.Get(ctx, "t_agentsess")
	if err != nil {
		t.Fatalf("Get after Update: %v", err)
	}
	if again.AgentSessionID != "agent-sess-2" {
		t.Fatalf("AgentSessionID after Update = %q, want agent-sess-2", again.AgentSessionID)
	}
	if again.SessionID == nil || *again.SessionID != "host-sess" {
		t.Fatalf("SessionID after Update = %v, want host-sess", again.SessionID)
	}
}

// TestEventsAfterForSessionFiltersByHostSession covers the session-filtered
// events read: a non-empty session sees only that session's tasks' events,
// an empty session is the legacy see-all read, and EventsAfter is unchanged.
func TestEventsAfterForSessionFiltersByHostSession(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	for _, tc := range []struct{ id, session string }{
		{"t_ev_a", "sess-a"},
		{"t_ev_b", "sess-b"},
	} {
		task := sampleTask(tc.id)
		task.SessionID = &tc.session
		if err := s.Create(ctx, task); err != nil {
			t.Fatalf("Create %s: %v", tc.id, err)
		}
		if err := s.AppendEvent(ctx, tc.id, "log", "event-"+tc.id); err != nil {
			t.Fatalf("AppendEvent %s: %v", tc.id, err)
		}
	}
	// A session-less task's events are visible only unfiltered.
	none := sampleTask("t_ev_none")
	if err := s.Create(ctx, none); err != nil {
		t.Fatalf("Create t_ev_none: %v", err)
	}
	if err := s.AppendEvent(ctx, "t_ev_none", "log", "event-t_ev_none"); err != nil {
		t.Fatalf("AppendEvent t_ev_none: %v", err)
	}

	filtered, err := s.EventsAfterForSession(ctx, 0, "", "sess-a", 0)
	if err != nil {
		t.Fatalf("EventsAfterForSession(sess-a): %v", err)
	}
	if len(filtered) != 1 || filtered[0].TaskID != "t_ev_a" {
		t.Fatalf("filtered = %+v, want only t_ev_a's event", filtered)
	}
	// task_id still narrows within the session.
	within, err := s.EventsAfterForSession(ctx, 0, "t_ev_b", "sess-a", 0)
	if err != nil {
		t.Fatalf("EventsAfterForSession(task=t_ev_b, sess-a): %v", err)
	}
	if len(within) != 0 {
		t.Fatalf("cross-session task filter = %+v, want empty", within)
	}
	// Empty session: legacy see-all, identical to EventsAfter.
	all, err := s.EventsAfterForSession(ctx, 0, "", "", 0)
	if err != nil {
		t.Fatalf("EventsAfterForSession(empty): %v", err)
	}
	plain, err := s.EventsAfter(ctx, 0, "", 0)
	if err != nil {
		t.Fatalf("EventsAfter: %v", err)
	}
	if len(all) != 3 || len(plain) != 3 {
		t.Fatalf("unfiltered = %d (session method) / %d (EventsAfter), want 3 each", len(all), len(plain))
	}
}
