package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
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

func TestOpenCreatesPrivateDirAndDBFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix permission bits are not represented on windows")
	}
	dir := filepath.Join(t.TempDir(), ".ak")
	path := filepath.Join(dir, "tasks.db")
	s, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if info, err := os.Stat(dir); err != nil {
		t.Fatalf("stat dir: %v", err)
	} else if got := info.Mode().Perm(); got != 0o700 {
		t.Errorf("db dir perm = %04o, want 0700", got)
	}
	if info, err := os.Stat(path); err != nil {
		t.Fatalf("stat db: %v", err)
	} else if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("db file perm = %04o, want 0600", got)
	}
	// A pre-existing tree/file must not be chmodded on reopen.
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s2.Close()
	if info, err := os.Stat(dir); err != nil {
		t.Fatalf("stat dir after reopen: %v", err)
	} else if got := info.Mode().Perm(); got != 0o755 {
		t.Errorf("pre-existing db dir perm = %04o, want unchanged 0755", got)
	}
	if info, err := os.Stat(path); err != nil {
		t.Fatalf("stat db after reopen: %v", err)
	} else if got := info.Mode().Perm(); got != 0o644 {
		t.Errorf("pre-existing db file perm = %04o, want unchanged 0644", got)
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

// TestGetStatusOnly pins the watchKill projection: it returns the status and
// pid of a live row, follows a status change, keeps a NULL pid nil, and
// reports a missing task as ErrNotFound like Get does.
func TestGetStatusOnly(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	if err := s.Create(ctx, sampleTask("t_watch")); err != nil {
		t.Fatalf("Create: %v", err)
	}

	st, err := s.GetStatusOnly(ctx, "t_watch")
	if err != nil {
		t.Fatalf("GetStatusOnly: %v", err)
	}
	if st.ID != "t_watch" || st.Status != "running" {
		t.Errorf("GetStatusOnly = %+v, want t_watch/running", st)
	}
	if st.PID == nil || *st.PID != 4242 {
		t.Errorf("PID = %v, want 4242", st.PID)
	}

	if err := s.MarkStatus(ctx, "t_watch", "killed"); err != nil {
		t.Fatalf("MarkStatus: %v", err)
	}
	if st, err = s.GetStatusOnly(ctx, "t_watch"); err != nil || st.Status != "killed" {
		t.Fatalf("GetStatusOnly after MarkStatus = %+v, %v; want killed", st, err)
	}

	attached := sampleTask("t_watch_attached")
	attached.Mode = "attach"
	attached.PID = nil
	if err := s.Create(ctx, attached); err != nil {
		t.Fatalf("Create attached: %v", err)
	}
	if st, err = s.GetStatusOnly(ctx, "t_watch_attached"); err != nil || st.PID != nil {
		t.Fatalf("GetStatusOnly attached = %+v, %v; want nil PID", st, err)
	}

	if _, err := s.GetStatusOnly(ctx, "t_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetStatusOnly missing error = %v, want ErrNotFound", err)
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

// TestOpenSkipsMigrationWhenCurrent is the regression test for the per-open
// migration cost: every CLI command opens the store, so reopening an
// up-to-date database must not run the DDL, column probes or version upsert.
// total_changes() counts the version upsert that the migration path always
// performs, so a zero count proves that path was not entered.
func TestOpenSkipsMigrationWhenCurrent(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "tasks.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	s2, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s2.Close()
	var changes int64
	if err := s2.db.QueryRowContext(ctx, `SELECT total_changes()`).Scan(&changes); err != nil {
		t.Fatalf("total_changes: %v", err)
	}
	if changes != 0 {
		t.Fatalf("reopening an up-to-date database made %d change(s), want 0: migration should be skipped", changes)
	}
}

// TestOpenMigratesWhenRecordedVersionIsOld pins the other side of the fast
// path: a database recorded at an older version still gets the full migration.
func TestOpenMigratesWhenRecordedVersionIsOld(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "tasks.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	// Simulate a database written by an older binary: the recorded version is
	// behind and an index added since is missing.
	if _, err := s.db.ExecContext(ctx, `UPDATE meta SET value = '8' WHERE key = 'schema_version'`); err != nil {
		t.Fatalf("downgrade version: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `DROP INDEX idx_tasks_created_id`); err != nil {
		t.Fatalf("drop index: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	s2, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s2.Close()
	var version string
	if err := s2.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'schema_version'`).Scan(&version); err != nil {
		t.Fatalf("read version: %v", err)
	}
	if version != SchemaVersion {
		t.Fatalf("schema version = %q, want %q", version, SchemaVersion)
	}
	var indexes int
	if err := s2.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_tasks_created_id'`).Scan(&indexes); err != nil {
		t.Fatalf("count index: %v", err)
	}
	if indexes != 1 {
		t.Fatal("outdated database was not migrated: idx_tasks_created_id is still missing")
	}
}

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

func TestReserveEnforcesCapsAtomically(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	if _, err := s.Reserve(ctx, ReserveOptions{Mode: "launch", MaxConcurrent: 1, MaxPerSession: 10}); err != nil {
		t.Fatalf("first Reserve: %v", err)
	}
	// The first reservation is not a task row yet, but it still holds the cap.
	if _, err := s.Reserve(ctx, ReserveOptions{Mode: "launch", MaxConcurrent: 1, MaxPerSession: 10}); !errors.Is(err, ErrConcurrencyLimit) {
		t.Fatalf("second Reserve error = %v, want ErrConcurrencyLimit", err)
	}

	// An attach reservation has no agent process, so it does not consume the
	// global cap; it is still bounded per session.
	if _, err := s.Reserve(ctx, ReserveOptions{Mode: "attach", MaxConcurrent: 1, MaxPerSession: 10}); err != nil {
		t.Fatalf("attach Reserve: %v", err)
	}
}

func TestReserveCountsRunningTasks(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	if err := s.Create(ctx, sampleTask("t_running")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := s.Reserve(ctx, ReserveOptions{Mode: "launch", MaxConcurrent: 1}); !errors.Is(err, ErrConcurrencyLimit) {
		t.Fatalf("Reserve error = %v, want ErrConcurrencyLimit", err)
	}
}

func TestReserveEmptySessionIsItsOwnBucket(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	if _, err := s.Reserve(ctx, ReserveOptions{Mode: "attach", MaxPerSession: 1}); err != nil {
		t.Fatalf("first Reserve: %v", err)
	}
	if _, err := s.Reserve(ctx, ReserveOptions{Mode: "attach", MaxPerSession: 1}); !errors.Is(err, ErrSessionLimit) {
		t.Fatalf("second Reserve error = %v, want ErrSessionLimit", err)
	}
	// A named session is a different bucket and still has room.
	if _, err := s.Reserve(ctx, ReserveOptions{SessionID: "sess_b", Mode: "attach", MaxPerSession: 1}); err != nil {
		t.Fatalf("Reserve for another session: %v", err)
	}
}

func TestFinalizeAndReleaseReservation(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	released, err := s.Reserve(ctx, ReserveOptions{Mode: "launch", MaxConcurrent: 1})
	if err != nil {
		t.Fatalf("Reserve: %v", err)
	}
	if err := s.ReleaseReservation(ctx, released.ID); err != nil {
		t.Fatalf("ReleaseReservation: %v", err)
	}
	// Releasing twice is a no-op, which makes the deferred rollback safe.
	if err := s.ReleaseReservation(ctx, released.ID); err != nil {
		t.Fatalf("second ReleaseReservation: %v", err)
	}

	held, err := s.Reserve(ctx, ReserveOptions{Mode: "launch", MaxConcurrent: 1})
	if err != nil {
		t.Fatalf("Reserve after release: %v", err)
	}
	task := sampleTask(held.ID)
	if err := s.FinalizeReservation(ctx, task); err != nil {
		t.Fatalf("FinalizeReservation: %v", err)
	}
	if n, err := s.CountRunning(ctx); err != nil || n != 1 {
		t.Fatalf("CountRunning = %d, %v; want 1, nil", n, err)
	}
	// The reservation became the task row: the cap is still held, and a second
	// finalize cannot resurrect it.
	if _, err := s.Reserve(ctx, ReserveOptions{Mode: "launch", MaxConcurrent: 1}); !errors.Is(err, ErrConcurrencyLimit) {
		t.Fatalf("Reserve after finalize error = %v, want ErrConcurrencyLimit", err)
	}
	if err := s.FinalizeReservation(ctx, task); !errors.Is(err, ErrNoReservation) {
		t.Fatalf("second FinalizeReservation error = %v, want ErrNoReservation", err)
	}
}

// TestReserveIsAtomicAcrossConnections uses two Store handles on the same file,
// which is the same isolation two Antakarsa processes have: the in-process
// connection pool cannot serialize them, only SQLite's immediate transaction
// can.
func TestReserveIsAtomicAcrossConnections(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "shared.db")
	s1, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open s1: %v", err)
	}
	defer s1.Close()
	s2, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open s2: %v", err)
	}
	defer s2.Close()

	const n = 8
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s := s1
			if i%2 == 1 {
				s = s2
			}
			_, errs[i] = s.Reserve(ctx, ReserveOptions{Mode: "launch", MaxConcurrent: 1, MaxPerSession: n})
		}(i)
	}
	wg.Wait()

	ok, limited := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrConcurrencyLimit):
			limited++
		default:
			t.Fatalf("unexpected Reserve error: %v", err)
		}
	}
	if ok != 1 || limited != n-1 {
		t.Fatalf("reserved = %d, limited = %d; want 1, %d", ok, limited, n-1)
	}
}
