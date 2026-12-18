package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// seedPageTasks inserts n tasks whose created_at strictly increases with i,
// so the newest-first listing is t_(n-1) ... t_000.
func seedPageTasks(t *testing.T, s *Store, n int) {
	t.Helper()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < n; i++ {
		task := sampleTask(fmt.Sprintf("t_%03d", i))
		task.CreatedAt = base.Add(time.Duration(i) * time.Second)
		if err := s.Create(context.Background(), task); err != nil {
			t.Fatalf("Create %d: %v", i, err)
		}
	}
}

func pageIDs(tasks []Task) string {
	ids := make([]string, len(tasks))
	for i, task := range tasks {
		ids[i] = task.ID
	}
	return strings.Join(ids, ",")
}

// TestListPageBoundsAndResumes pins the keyset contract: the zero options read
// every row like List, a Limit bounds the statement's own result, and the
// (created_at, id) cursor resumes exactly after the last row without gaps or
// repeats.
func TestListPageBoundsAndResumes(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	seedPageTasks(t, s, 5)

	all, err := s.ListPage(ctx, ListOptions{})
	if err != nil {
		t.Fatalf("ListPage(all): %v", err)
	}
	if got := pageIDs(all); got != "t_004,t_003,t_002,t_001,t_000" {
		t.Fatalf("all = %s", got)
	}

	first, err := s.ListPage(ctx, ListOptions{Limit: 2})
	if err != nil {
		t.Fatalf("ListPage(limit): %v", err)
	}
	if len(first) != 2 || pageIDs(first) != "t_004,t_003" {
		t.Fatalf("first page = %v, want two newest", pageIDs(first))
	}

	// The resume predicate is in the SQL: the statement returns only the rows
	// after the cursor, and its own LIMIT caps them.
	last := first[len(first)-1]
	second, err := s.ListPage(ctx, ListOptions{AfterCreatedAt: last.CreatedAtText, AfterID: last.ID, Limit: 2})
	if err != nil {
		t.Fatalf("ListPage(resume): %v", err)
	}
	if got := pageIDs(second); got != "t_002,t_001" {
		t.Fatalf("second page = %s, want t_002,t_001", got)
	}

	// Status filtering composes with the page bound.
	tasks, err := s.ListPage(ctx, ListOptions{Status: "running", Limit: 1})
	if err != nil {
		t.Fatalf("ListPage(status): %v", err)
	}
	if len(tasks) != 1 {
		t.Fatalf("status page = %d rows, want 1", len(tasks))
	}
	other, err := s.ListPage(ctx, ListOptions{Status: "merged", Limit: 1})
	if err != nil {
		t.Fatalf("ListPage(other status): %v", err)
	}
	if len(other) != 0 {
		t.Fatalf("merged page = %d rows, want 0", len(other))
	}
}

// TestListPageCursorUsesStoredText is the regression test for the exact-text
// cursor: a stored created_at that does not round-trip through
// parse-and-format (trailing fraction zeros are trimmed by RFC3339Nano) must
// still page exactly once, because the cursor carries the stored text rather
// than a reformatted time.
func TestListPageCursorUsesStoredText(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	seedPageTasks(t, s, 3)

	// Make t_001's stored text one that a parse/format round trip would
	// shorten to "...01.5Z".
	const raw = "2026-01-01T00:00:01.500000000Z"
	if _, err := s.db.ExecContext(ctx, `UPDATE tasks SET created_at = ? WHERE id = ?`, raw, "t_001"); err != nil {
		t.Fatalf("rewrite created_at: %v", err)
	}

	var walked []string
	opts := ListOptions{Limit: 1}
	for {
		page, err := s.ListPage(ctx, opts)
		if err != nil {
			t.Fatalf("page: %v", err)
		}
		if len(page) == 0 {
			break
		}
		if page[0].ID == "t_001" && page[0].CreatedAtText != raw {
			t.Fatalf("CreatedAtText = %q, want the stored text %q", page[0].CreatedAtText, raw)
		}
		walked = append(walked, pageIDs(page))
		last := page[len(page)-1]
		opts.AfterCreatedAt, opts.AfterID = last.CreatedAtText, last.ID
	}
	if got := strings.Join(walked, ","); got != "t_002,t_001,t_000" {
		t.Fatalf("walk = %s, want each row exactly once", got)
	}
}
