package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(context.Background(), filepath.Join(t.TempDir(), "tasks.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return s
}

func sampleTask(id string) Task {
	pid := 4242
	timeout := 600
	return Task{
		ID:             id,
		Name:           "demo",
		Title:          "Demo task",
		Prompt:         "do the thing",
		Mode:           "launch",
		Status:         "running",
		Outcome:        "unknown",
		Agent:          "fake",
		RepoRoot:       "/repo",
		WorktreePath:   "/repo/.ak/worktree-demo",
		Branch:         "ak/demo",
		BaseBranch:     "main",
		PID:            &pid,
		TimeoutSeconds: &timeout,
	}
}

func TestCreateAndGetRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	task := sampleTask("t_1")

	if err := s.Create(ctx, task); err != nil {
		t.Fatalf("Create: %v", err)
	}
	got, err := s.Get(ctx, "t_1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Name != task.Name || got.Mode != task.Mode || got.Status != task.Status {
		t.Errorf("round trip mismatch: %+v", got)
	}
	if got.PID == nil || *got.PID != 4242 {
		t.Errorf("PID = %v, want 4242", got.PID)
	}
	if got.TimeoutSeconds == nil || *got.TimeoutSeconds != 600 {
		t.Errorf("TimeoutSeconds = %v, want 600", got.TimeoutSeconds)
	}
	if got.SessionID != nil {
		t.Errorf("SessionID = %v, want nil", got.SessionID)
	}
	if got.StartedAt != nil || got.FinishedAt != nil {
		t.Errorf("started/finished should be nil, got %v/%v", got.StartedAt, got.FinishedAt)
	}
	if got.CreatedAt.IsZero() {
		t.Error("CreatedAt was not set")
	}
}

func TestCreateDuplicateFails(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	if err := s.Create(ctx, sampleTask("t_dup")); err != nil {
		t.Fatalf("first Create: %v", err)
	}
	err := s.Create(ctx, sampleTask("t_dup"))
	if !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("duplicate Create error = %v, want ErrAlreadyExists", err)
	}
}

func TestGetMissing(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	_, err := s.Get(ctx, "t_missing")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get missing error = %v, want ErrNotFound", err)
	}
}

func TestAttachedTaskHasNoPIDOrTimeout(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	task := sampleTask("t_attached")
	task.Mode = "attach"
	task.Status = "attached"
	task.PID = nil
	task.TimeoutSeconds = nil
	if err := s.Create(ctx, task); err != nil {
		t.Fatalf("Create: %v", err)
	}
	got, err := s.Get(ctx, "t_attached")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.PID != nil {
		t.Errorf("attached PID = %v, want nil", got.PID)
	}
	if got.TimeoutSeconds != nil {
		t.Errorf("attached TimeoutSeconds = %v, want nil", got.TimeoutSeconds)
	}
}

func TestListFiltersAndOrders(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	base := time.Now().UTC().Add(-time.Hour)
	for i := 0; i < 3; i++ {
		task := sampleTask(fmt.Sprintf("t_%d", i))
		task.CreatedAt = base.Add(time.Duration(i) * time.Minute)
		task.Status = "running"
		if i == 2 {
			task.Status = "completed"
		}
		if err := s.Create(ctx, task); err != nil {
			t.Fatalf("Create %d: %v", i, err)
		}
	}

	all, err := s.List(ctx)
	if err != nil {
		t.Fatalf("List all: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("List all = %d tasks, want 3", len(all))
	}
	if all[0].ID != "t_2" {
		t.Errorf("newest first: got %s, want t_2", all[0].ID)
	}

	running, err := s.List(ctx, "running")
	if err != nil {
		t.Fatalf("List running: %v", err)
	}
	if len(running) != 2 {
		t.Errorf("List running = %d, want 2", len(running))
	}
}

func TestUpdateAndSetStatus(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	if err := s.Create(ctx, sampleTask("t_upd")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	task, err := s.Get(ctx, "t_upd")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	task.Title = "changed"
	task.SessionID = ptr("sess_1")
	if err := s.Update(ctx, task); err != nil {
		t.Fatalf("Update: %v", err)
	}
	got, err := s.Get(ctx, "t_upd")
	if err != nil {
		t.Fatalf("Get after update: %v", err)
	}
	if got.Title != "changed" {
		t.Errorf("Title = %q, want changed", got.Title)
	}
	if got.SessionID == nil || *got.SessionID != "sess_1" {
		t.Errorf("SessionID = %v, want sess_1", got.SessionID)
	}

	exitCode := 0
	if err := s.SetStatus(ctx, "t_upd", "completed", "clean_exit", &exitCode, nil); err != nil {
		t.Fatalf("SetStatus: %v", err)
	}
	done, err := s.Get(ctx, "t_upd")
	if err != nil {
		t.Fatalf("Get after status: %v", err)
	}
	if done.Status != "completed" || done.Outcome != "clean_exit" {
		t.Errorf("status/outcome = %s/%s", done.Status, done.Outcome)
	}
	if done.FinishedAt == nil {
		t.Error("terminal status should set FinishedAt")
	}
}

func TestSetPIDAndStarted(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	task := sampleTask("t_pid")
	task.Status = "running"
	task.PID = nil
	if err := s.Create(ctx, task); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := s.SetPID(ctx, "t_pid", 777); err != nil {
		t.Fatalf("SetPID: %v", err)
	}
	if err := s.SetStarted(ctx, "t_pid"); err != nil {
		t.Fatalf("SetStarted: %v", err)
	}
	got, err := s.Get(ctx, "t_pid")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.PID == nil || *got.PID != 777 {
		t.Errorf("PID = %v, want 777", got.PID)
	}
	if got.StartedAt == nil {
		t.Error("StartedAt was not set")
	}
}

func TestCounts(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	running := sampleTask("t_run")
	running.SessionID = ptr("sess_a")
	if err := s.Create(ctx, running); err != nil {
		t.Fatalf("Create running: %v", err)
	}

	completed := sampleTask("t_done")
	completed.Status = "completed"
	completed.SessionID = ptr("sess_a")
	if err := s.Create(ctx, completed); err != nil {
		t.Fatalf("Create completed: %v", err)
	}

	n, err := s.CountRunning(ctx)
	if err != nil {
		t.Fatalf("CountRunning: %v", err)
	}
	if n != 1 {
		t.Errorf("CountRunning = %d, want 1", n)
	}

	active, err := s.CountActiveForSession(ctx, "sess_a")
	if err != nil {
		t.Fatalf("CountActiveForSession: %v", err)
	}
	if active != 1 {
		t.Errorf("CountActiveForSession = %d, want 1", active)
	}

	none, err := s.CountActiveForSession(ctx, "")
	if err != nil {
		t.Fatalf("CountActiveForSession empty: %v", err)
	}
	if none != 0 {
		t.Errorf("CountActiveForSession empty = %d, want 0", none)
	}
}

func TestEventsAreOrdered(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	if err := s.Create(ctx, sampleTask("t_ev")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	for i := 0; i < 3; i++ {
		if err := s.AppendEvent(ctx, "t_ev", "stdout", fmt.Sprintf("line %d", i)); err != nil {
			t.Fatalf("AppendEvent %d: %v", i, err)
		}
	}
	events, err := s.Events(ctx, "t_ev")
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	if len(events) != 3 {
		t.Fatalf("Events = %d, want 3", len(events))
	}
	for i, e := range events {
		if e.Seq != i+1 {
			t.Errorf("event %d seq = %d, want %d", i, e.Seq, i+1)
		}
		if e.Message != fmt.Sprintf("line %d", i) {
			t.Errorf("event %d message = %q", i, e.Message)
		}
	}
}

func TestEventsAfterResumesFromACursor(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	for _, id := range []string{"t_a", "t_b"} {
		if err := s.Create(ctx, sampleTask(id)); err != nil {
			t.Fatalf("Create %s: %v", id, err)
		}
	}
	for _, e := range []struct{ task, kind, msg string }{
		{"t_a", "lifecycle", "created a"},
		{"t_b", "lifecycle", "created b"},
		{"t_a", "stdout", "one"},
		{"t_b", "stdout", "two"},
	} {
		if err := s.AppendEvent(ctx, e.task, e.kind, e.msg); err != nil {
			t.Fatalf("AppendEvent %q: %v", e.msg, err)
		}
	}

	all, err := s.EventsAfter(ctx, 0, "", 0)
	if err != nil {
		t.Fatalf("EventsAfter: %v", err)
	}
	if len(all) != 4 {
		t.Fatalf("EventsAfter = %d events, want 4", len(all))
	}
	for i, e := range all {
		if e.ID <= 0 {
			t.Errorf("event %d ID = %d, want positive", i, e.ID)
		}
		if i > 0 && e.ID <= all[i-1].ID {
			t.Errorf("event %d ID = %d, want greater than %d", i, e.ID, all[i-1].ID)
		}
	}

	onlyA, err := s.EventsAfter(ctx, 0, "t_a", 0)
	if err != nil {
		t.Fatalf("EventsAfter task: %v", err)
	}
	if len(onlyA) != 2 || onlyA[0].Message != "created a" || onlyA[1].Message != "one" {
		t.Fatalf("task filter = %+v, want only t_a's two events in order", onlyA)
	}

	rest, err := s.EventsAfter(ctx, all[1].ID, "", 0)
	if err != nil {
		t.Fatalf("EventsAfter cursor: %v", err)
	}
	if len(rest) != 2 || rest[0].ID <= all[1].ID {
		t.Fatalf("cursor = %+v, want the two events after id %d", rest, all[1].ID)
	}

	page, err := s.EventsAfter(ctx, 0, "", 1)
	if err != nil {
		t.Fatalf("EventsAfter limit: %v", err)
	}
	if len(page) != 1 || page[0].ID != all[0].ID {
		t.Fatalf("limit = %+v, want the first event only", page)
	}
}

func TestConcurrentEventAppendsGetUniqueSeq(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	if err := s.Create(ctx, sampleTask("t_conc")); err != nil {
		t.Fatalf("Create: %v", err)
	}

	const n = 20
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := s.AppendEvent(ctx, "t_conc", "stdout", fmt.Sprintf("line %d", i)); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent AppendEvent: %v", err)
	}

	events, err := s.Events(ctx, "t_conc")
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	if len(events) != n {
		t.Fatalf("Events = %d, want %d", len(events), n)
	}
	seen := make(map[int]bool, n)
	for _, e := range events {
		if seen[e.Seq] {
			t.Fatalf("duplicate seq %d", e.Seq)
		}
		seen[e.Seq] = true
	}
}

func ptr[T any](v T) *T { return &v }

func TestMigrateAddsAgentPluginsToAnOlderDatabase(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v1.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	stmts := []string{
		`CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
		`CREATE TABLE tasks (
			id TEXT PRIMARY KEY, name TEXT NOT NULL, title TEXT NOT NULL DEFAULT '',
			prompt TEXT NOT NULL DEFAULT '', mode TEXT NOT NULL, status TEXT NOT NULL,
			outcome TEXT NOT NULL DEFAULT 'unknown', agent TEXT NOT NULL DEFAULT '',
			repo_root TEXT NOT NULL, worktree_path TEXT NOT NULL, branch TEXT NOT NULL,
			base_branch TEXT NOT NULL, pid INTEGER, session_id TEXT,
			timeout_seconds INTEGER, exit_code INTEGER, error TEXT,
			created_at TEXT NOT NULL, updated_at TEXT NOT NULL, started_at TEXT,
			finished_at TEXT)`,
		`INSERT INTO meta(key, value) VALUES('schema_version', '1')`,
	}
	for _, stmt := range stmts {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("prepare v1 database: %v", err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	task := sampleTask("t_migrated")
	task.AgentPlugins = "inherit"
	if err := s.Create(ctx, task); err != nil {
		t.Fatalf("Create after migration: %v", err)
	}
	got, err := s.Get(ctx, "t_migrated")
	if err != nil {
		t.Fatalf("Get after migration: %v", err)
	}
	if got.AgentPlugins != "inherit" {
		t.Fatalf("agent_plugins = %q, want the inherit default", got.AgentPlugins)
	}
	var version string
	if err := s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'schema_version'`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != SchemaVersion {
		t.Fatalf("schema version = %q, want %q", version, SchemaVersion)
	}
}
