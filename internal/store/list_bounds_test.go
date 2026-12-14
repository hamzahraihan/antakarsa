package store

import (
	"context"
	"strings"
	"testing"
	"time"
)

// TestListProjectsOnlySummaryColumns pins the listing projection: List must
// return the fields a listing consumer uses and must not read the large payload
// columns, while Get keeps returning the full row.
func TestListProjectsOnlySummaryColumns(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	task := sampleTask("t_summary")
	task.Prompt = strings.Repeat("p", 8<<10)
	task.Violations = `[{"op":"write","path":"/repo/x"}]`
	task.Error = ptr("boom")
	if err := s.Create(ctx, task); err != nil {
		t.Fatalf("Create: %v", err)
	}

	listed, err := s.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(listed) != 1 {
		t.Fatalf("List returned %d tasks, want 1", len(listed))
	}
	got := listed[0]
	if got.ID != task.ID || got.Name != task.Name || got.Mode != task.Mode ||
		got.Status != task.Status || got.Branch != task.Branch ||
		got.WorktreePath != task.WorktreePath || got.BaseBranch != task.BaseBranch ||
		got.CreatedAt.IsZero() {
		t.Errorf("List summary = %+v, want the summary fields of %+v", got, task)
	}
	if got.Prompt != "" || got.Violations != "" || got.Error != nil {
		t.Errorf("List read non-summary columns: prompt=%d bytes violations=%q error=%v",
			len(got.Prompt), got.Violations, got.Error)
	}

	full, err := s.Get(ctx, task.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if full.Prompt != task.Prompt || full.Violations != task.Violations ||
		full.Error == nil || *full.Error != *task.Error {
		t.Errorf("Get did not return the full row: %+v", full)
	}
}

// TestListOrdersByCreatedAtThenIDDescending covers the tie-break the listing
// index is built for: equal timestamps fall back to id DESC.
func TestListOrdersByCreatedAtThenIDDescending(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, id := range []string{"t_a", "t_c", "t_b"} {
		task := sampleTask(id)
		task.CreatedAt = at
		if err := s.Create(ctx, task); err != nil {
			t.Fatalf("Create %s: %v", id, err)
		}
	}

	got, err := s.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	want := []string{"t_c", "t_b", "t_a"}
	if len(got) != len(want) {
		t.Fatalf("List returned %d tasks, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i].ID != want[i] {
			t.Fatalf("List order = %v, want %v", taskIDs(got), want)
		}
	}
}

// TestListIndexIsMigrated checks the newest-first index exists after Open, so
// both new and existing databases get it from the migration statements.
func TestListIndexIsMigrated(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	var n int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_tasks_created_id'`).Scan(&n); err != nil {
		t.Fatalf("inspect indexes: %v", err)
	}
	if n != 1 {
		t.Fatalf("idx_tasks_created_id count = %d, want 1", n)
	}

	var version string
	if err := s.db.QueryRowContext(ctx,
		`SELECT value FROM meta WHERE key = 'schema_version'`).Scan(&version); err != nil {
		t.Fatalf("read schema version: %v", err)
	}
	if version != SchemaVersion {
		t.Fatalf("schema version = %q, want %q", version, SchemaVersion)
	}
}

// TestStatesProjectsIDStatusOutcome covers the wait lookup: only the three
// needed columns come back, unknown IDs are omitted and a long ID list is
// chunked without losing or duplicating rows.
func TestStatesProjectsIDStatusOutcome(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	const total = stateChunk*2 + 7
	ids := make([]string, 0, total)
	for i := 0; i < total; i++ {
		id := "t_" + strings.Repeat("x", 3) + time.Duration(i).String()
		task := sampleTask(id)
		task.Status = "completed"
		task.Outcome = "succeeded"
		if err := s.Create(ctx, task); err != nil {
			t.Fatalf("Create %d: %v", i, err)
		}
		ids = append(ids, id)
	}

	states, err := s.States(ctx, append(ids, "t_missing"))
	if err != nil {
		t.Fatalf("States: %v", err)
	}
	if len(states) != total {
		t.Fatalf("States returned %d rows, want %d", len(states), total)
	}
	seen := make(map[string]bool, total)
	for _, st := range states {
		if st.Status != "completed" || st.Outcome != "succeeded" {
			t.Errorf("state %s = %s/%s, want completed/succeeded", st.ID, st.Status, st.Outcome)
		}
		if seen[st.ID] {
			t.Errorf("state %s returned twice", st.ID)
		}
		seen[st.ID] = true
	}
	if len(seen) != total {
		t.Errorf("States covered %d distinct IDs, want %d", len(seen), total)
	}

	empty, err := s.States(ctx, nil)
	if err != nil || empty != nil {
		t.Fatalf("States(nil) = %v, %v, want nil, nil", empty, err)
	}
}

func taskIDs(tasks []Task) []string {
	ids := make([]string, len(tasks))
	for i, task := range tasks {
		ids[i] = task.ID
	}
	return ids
}
