package store

import (
	"context"
	"strings"
	"testing"
)

// TestSessionActiveCountUsesSessionIndex pins the query plan: the cap check
// runs under the write lock, so it must seek idx_tasks_session instead of
// scanning tasks. Both buckets are checked, including the empty one, whose
// predicate also has to cover legacy NULL rows.
func TestSessionActiveCountUsesSessionIndex(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	for _, sessionID := range []string{"sess-a", ""} {
		query, args := sessionActiveQuery(sessionID)
		rows, err := s.db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+query, args...)
		if err != nil {
			t.Fatalf("explain session %q: %v", sessionID, err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, notUsed int
			var detail string
			if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
				rows.Close()
				t.Fatalf("scan plan row: %v", err)
			}
			plan = append(plan, detail)
		}
		if err := rows.Close(); err != nil {
			t.Fatalf("close plan rows: %v", err)
		}
		if !strings.Contains(strings.Join(plan, "\n"), "idx_tasks_session") {
			t.Fatalf("session %q plan does not use idx_tasks_session:\n%s", sessionID, strings.Join(plan, "\n"))
		}
	}
}

// TestCountActiveForSessionKeepsBuckets pins the semantics the index-friendly
// rewrite must preserve: NULL (legacy) and ” session rows share the empty
// bucket, a named session counts only itself, terminal statuses are excluded,
// and live reservations count for their session.
func TestCountActiveForSessionKeepsBuckets(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	legacy := sampleTask("t_legacy") // SessionID nil
	if err := s.Create(ctx, legacy); err != nil {
		t.Fatalf("Create legacy: %v", err)
	}
	empty := ""
	emptyTask := sampleTask("t_empty")
	emptyTask.SessionID = &empty
	if err := s.Create(ctx, emptyTask); err != nil {
		t.Fatalf("Create empty-session: %v", err)
	}
	named := sampleTask("t_named")
	named.SessionID = ptr("sess-a")
	if err := s.Create(ctx, named); err != nil {
		t.Fatalf("Create named: %v", err)
	}
	done := sampleTask("t_done")
	done.SessionID = ptr("sess-a")
	done.Status = "completed"
	if err := s.Create(ctx, done); err != nil {
		t.Fatalf("Create completed: %v", err)
	}
	if _, err := s.Reserve(ctx, ReserveOptions{ID: "r_a", SessionID: "sess-a", Mode: "launch"}); err != nil {
		t.Fatalf("Reserve: %v", err)
	}

	emptyCount, err := s.CountActiveForSession(ctx, "")
	if err != nil {
		t.Fatalf("CountActiveForSession empty: %v", err)
	}
	if emptyCount != 2 {
		t.Fatalf("empty bucket = %d, want 2 (legacy NULL + explicit '')", emptyCount)
	}
	namedCount, err := s.CountActiveForSession(ctx, "sess-a")
	if err != nil {
		t.Fatalf("CountActiveForSession sess-a: %v", err)
	}
	if namedCount != 2 {
		t.Fatalf("sess-a = %d, want 2 (running task + reservation, completed excluded)", namedCount)
	}
}
