package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// deadPID is far above any plausible live PID on the supported platforms,
// so no identity can be read for it: SetPID must store an empty identity.
const deadPID = 2147483647

func TestSetPIDRecordsProcessIdentity(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	task := sampleTask("t_pidid")
	task.PID = nil
	if err := s.Create(ctx, task); err != nil {
		t.Fatalf("Create: %v", err)
	}
	self := os.Getpid()
	if err := s.SetPID(ctx, "t_pidid", self); err != nil {
		t.Fatalf("SetPID: %v", err)
	}
	got, err := s.Get(ctx, "t_pidid")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.PID == nil || *got.PID != self {
		t.Fatalf("PID = %v, want %d", got.PID, self)
	}
	want, lookupErr := LookupPIDIdentity(self)
	if lookupErr != nil {
		// Platform without a readable identity: empty is the contract.
		if got.PIDIdentity != "" {
			t.Fatalf("PIDIdentity = %q, want empty when identity is unavailable (%v)", got.PIDIdentity, lookupErr)
		}
		t.Skipf("no process identity available on this platform: %v", lookupErr)
	}
	if got.PIDIdentity != want {
		t.Fatalf("PIDIdentity = %q, want captured %q", got.PIDIdentity, want)
	}
	if ClassifyPID(self, got.PIDIdentity) != PIDStatusAlive {
		t.Fatalf("ClassifyPID(self, stored) != alive for %q", got.PIDIdentity)
	}
	if ClassifyPID(self, "bogus-identity") != PIDStatusMismatch {
		t.Fatalf("ClassifyPID(self, bogus) != mismatch")
	}
}

func TestSetPIDForDeadProcessStoresEmptyIdentity(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	task := sampleTask("t_piddead")
	task.PID = nil
	if err := s.Create(ctx, task); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := s.SetPID(ctx, "t_piddead", deadPID); err != nil {
		t.Fatalf("SetPID: %v", err)
	}
	got, err := s.Get(ctx, "t_piddead")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.PIDIdentity != "" {
		t.Fatalf("PIDIdentity = %q, want empty for a dead pid", got.PIDIdentity)
	}
	if st := ClassifyPID(deadPID, got.PIDIdentity); st != PIDStatusGone && st != PIDStatusUnknown {
		// On platforms without identity/liveness probes this is honestly
		// unknown rather than gone; both must never classify alive or
		// mismatched, which is what callers act on.
		t.Fatalf("ClassifyPID(dead) = %v, want gone or unknown", st)
	}
}

func TestSetSupervisorPIDRecordsProcessIdentity(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	task := sampleTask("t_suppid")
	task.PID = nil
	if err := s.Create(ctx, task); err != nil {
		t.Fatalf("Create: %v", err)
	}
	self := os.Getpid()
	if err := s.SetSupervisorPID(ctx, "t_suppid", self); err != nil {
		t.Fatalf("SetSupervisorPID: %v", err)
	}
	got, err := s.Get(ctx, "t_suppid")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.SupervisorPID == nil || *got.SupervisorPID != self {
		t.Fatalf("SupervisorPID = %v, want %d", got.SupervisorPID, self)
	}
	// The agent PID must be untouched: the two are recorded independently.
	if got.PID != nil {
		t.Fatalf("PID = %v, want nil (SetSupervisorPID must not write it)", got.PID)
	}
	want, lookupErr := LookupPIDIdentity(self)
	if lookupErr != nil {
		if got.SupervisorIdentity != "" {
			t.Fatalf("SupervisorIdentity = %q, want empty when identity is unavailable (%v)", got.SupervisorIdentity, lookupErr)
		}
		t.Skipf("no process identity available on this platform: %v", lookupErr)
	}
	if got.SupervisorIdentity != want {
		t.Fatalf("SupervisorIdentity = %q, want captured %q", got.SupervisorIdentity, want)
	}
	if ClassifyPID(self, got.SupervisorIdentity) != PIDStatusAlive {
		t.Fatalf("ClassifyPID(self, stored supervisor identity) != alive for %q", got.SupervisorIdentity)
	}
}

// TestMigrateV5ToV7PreservesRows builds a schema-v5 database by hand (the
// shape v5 shipped: agent_plugins and violations present, task_reservations
// present, no pid_identity, no supervisor columns), seeds a task and a
// reservation, then opens it through the real migration path, which must
// add both pid_identity (v6) and the supervisor columns (v7) with legacy
// defaults.
func TestMigrateV5ToV7PreservesRows(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v5.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	stmts := []string{
		`CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
		`INSERT INTO meta(key, value) VALUES('schema_version', '5')`,
		`CREATE TABLE tasks (
			id TEXT PRIMARY KEY, name TEXT NOT NULL, title TEXT NOT NULL DEFAULT '',
			prompt TEXT NOT NULL DEFAULT '', mode TEXT NOT NULL, status TEXT NOT NULL,
			outcome TEXT NOT NULL DEFAULT 'unknown', agent TEXT NOT NULL DEFAULT '',
			agent_plugins TEXT NOT NULL DEFAULT 'inherit',
			repo_root TEXT NOT NULL, worktree_path TEXT NOT NULL, branch TEXT NOT NULL,
			base_branch TEXT NOT NULL, pid INTEGER, session_id TEXT,
			timeout_seconds INTEGER, exit_code INTEGER, error TEXT,
			created_at TEXT NOT NULL, updated_at TEXT NOT NULL, started_at TEXT,
			finished_at TEXT, violations TEXT NOT NULL DEFAULT '')`,
		`CREATE TABLE task_reservations (
			id TEXT PRIMARY KEY, session_id TEXT NOT NULL DEFAULT '',
			mode TEXT NOT NULL, created_at TEXT NOT NULL)`,
		`INSERT INTO tasks (id, name, mode, status, repo_root, worktree_path, branch, base_branch, pid, created_at, updated_at)
			VALUES ('t_v5', 'demo', 'launch', 'running', '/repo', '/repo/.ak/worktree-demo', 'ak/demo', 'main', 4242,
			'2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		`INSERT INTO task_reservations (id, session_id, mode, created_at)
			VALUES ('t_res', '', 'launch', '2026-01-01T00:00:00Z')`,
	}
	for _, stmt := range stmts {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("prepare v5 database: %v (%s)", err, stmt)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open after v5: %v", err)
	}
	defer s.Close()

	got, err := s.Get(ctx, "t_v5")
	if err != nil {
		t.Fatalf("Get migrated row: %v", err)
	}
	if got.PID == nil || *got.PID != 4242 || got.Status != "running" {
		t.Fatalf("migrated row = %+v, want pid 4242 still running", got)
	}
	if got.PIDIdentity != "" {
		t.Fatalf("PIDIdentity = %q, want empty legacy default after migration", got.PIDIdentity)
	}
	if got.SupervisorPID != nil || got.SupervisorIdentity != "" {
		t.Fatalf("supervisor = %v/%q, want nil/empty legacy default after migration", got.SupervisorPID, got.SupervisorIdentity)
	}
	var version string
	if err := s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'schema_version'`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != SchemaVersion || SchemaVersion != "8" {
		t.Fatalf("schema version = %q, want %q (8)", version, SchemaVersion)
	}
	// The v5 reservation survives migration and is finalizable.
	task := sampleTask("t_res")
	if err := s.FinalizeReservation(ctx, task); err != nil {
		t.Fatalf("FinalizeReservation after migration: %v", err)
	}
}

func TestDeleteOrphanReservationsOlderThanCutoff(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	now := time.Now().UTC()
	cutoff := now.Add(-time.Hour)

	// A real task row: its reservation id colliding with a task is owned by
	// FinalizeReservation, never by the orphan sweep, however old.
	if err := s.Create(ctx, sampleTask("t_kept-task")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	rows := []struct{ id, created string }{
		{"t_orphan-old", formatTime(now.Add(-2 * time.Hour))}, // delete
		{"t_orphan-young", formatTime(now.Add(-time.Minute))}, // keep: too young
		{"t_orphan-boundary", formatTime(cutoff)},             // keep: not before cutoff
		{"t_orphan-badtime", "not-a-timestamp"},               // keep: unparseable
		{"t_kept-task", formatTime(now.Add(-2 * time.Hour))},  // keep: has a task row
	}
	for _, r := range rows {
		if _, err := s.db.ExecContext(ctx,
			`INSERT INTO task_reservations (id, session_id, mode, created_at) VALUES (?, '', 'launch', ?)`,
			r.id, r.created); err != nil {
			t.Fatalf("insert reservation %s: %v", r.id, err)
		}
	}

	n, err := s.DeleteOrphanReservationsOlderThan(ctx, cutoff)
	if err != nil {
		t.Fatalf("DeleteOrphanReservationsOlderThan: %v", err)
	}
	if n != 1 {
		t.Fatalf("deleted = %d, want 1 (only t_orphan-old)", n)
	}
	for _, id := range []string{"t_orphan-young", "t_orphan-boundary", "t_orphan-badtime", "t_kept-task"} {
		var count int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_reservations WHERE id = ?`, id).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Errorf("reservation %s count = %d, want kept (1)", id, count)
		}
	}
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_reservations WHERE id = 't_orphan-old'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Errorf("t_orphan-old count = %d, want deleted (0)", count)
	}
}

func TestListRunningPIDsOnlyRunningWithPID(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	if err := s.Create(ctx, sampleTask("t_lr-running")); err != nil {
		t.Fatalf("Create running: %v", err)
	}
	done := sampleTask("t_lr-done")
	done.Status = "completed"
	if err := s.Create(ctx, done); err != nil {
		t.Fatalf("Create completed: %v", err)
	}
	noPID := sampleTask("t_lr-nopid")
	noPID.PID = nil
	if err := s.Create(ctx, noPID); err != nil {
		t.Fatalf("Create no-pid: %v", err)
	}
	// A running task with only a supervisor PID (agent not started yet, or
	// already exited) is exactly what reconcile must see: it is included.
	supPID := 5150
	supOnly := sampleTask("t_lr-suponly")
	supOnly.PID = nil
	supOnly.SupervisorPID = &supPID
	supOnly.SupervisorIdentity = "windows:123"
	if err := s.Create(ctx, supOnly); err != nil {
		t.Fatalf("Create supervisor-only: %v", err)
	}

	rows, err := s.ListRunningPIDs(ctx)
	if err != nil {
		t.Fatalf("ListRunningPIDs: %v", err)
	}
	byID := map[string]RunningPID{}
	for _, r := range rows {
		byID[r.ID] = r
	}
	if len(rows) != 2 || byID["t_lr-running"].PID == nil || *byID["t_lr-running"].PID != 4242 {
		t.Fatalf("ListRunningPIDs = %+v, want t_lr-running (agent pid) and t_lr-suponly", rows)
	}
	sup, ok := byID["t_lr-suponly"]
	if !ok || sup.PID != nil || sup.SupervisorPID == nil || *sup.SupervisorPID != supPID || sup.SupervisorIdentity != "windows:123" {
		t.Fatalf("supervisor-only row = %+v (present=%v), want supervisor pid 5150 with identity and no agent pid", sup, ok)
	}
	if sup.UpdatedAt.IsZero() {
		t.Fatal("supervisor-only row UpdatedAt is zero, want parsed updated_at (the legacy grace judges by it)")
	}
}
