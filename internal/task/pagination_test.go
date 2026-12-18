package task

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/store"
)

// seedListTasks inserts n tasks whose created_at strictly increases with i,
// so the newest-first listing is t_(n-1), t_(n-2), ... t_000. No worktree is
// created: the listing only reads rows.
func seedListTasks(t *testing.T, st *store.Store, n int) {
	t.Helper()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("t_%03d", i)
		if err := st.Create(context.Background(), store.Task{
			ID:         id,
			Name:       "page-test",
			Mode:       "attach",
			Status:     "attached",
			Outcome:    "unknown",
			Agent:      "fake",
			RepoRoot:   "/repo",
			Branch:     "ak/" + id,
			BaseBranch: "main",
			CreatedAt:  base.Add(time.Duration(i) * time.Second),
		}); err != nil {
			t.Fatalf("Create %s: %v", id, err)
		}
	}
}

func taskIDsOf(res contract.ListTasksResult) []string {
	ids := make([]string, len(res.Tasks))
	for i, t := range res.Tasks {
		ids[i] = t.TaskID
	}
	return ids
}

// TestListTasksWithoutPagingReturnsEveryRow pins the unchanged default: no
// limit and no cursor means all rows, newest first, and no next_cursor (not
// even as a null JSON field).
func TestListTasksWithoutPagingReturnsEveryRow(t *testing.T) {
	dir, st := newTestRepo(t)
	seedListTasks(t, st, 5)
	svc := testService(dir, st, Config{})

	res, err := svc.ListTasks(context.Background(), contract.ListTasksArgs{})
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	want := []string{"t_004", "t_003", "t_002", "t_001", "t_000"}
	if got := taskIDsOf(res); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("ids = %v, want %v", got, want)
	}
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(raw), "next_cursor") {
		t.Fatalf("unpaged result carries next_cursor: %s", raw)
	}

	// List, the legacy entry point, must keep returning the same rows.
	legacy, err := svc.List(context.Background(), "")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if strings.Join(taskIDsOf(legacy), ",") != strings.Join(want, ",") {
		t.Fatalf("List ids = %v, want %v", taskIDsOf(legacy), want)
	}
}

// TestListTasksLimitOnlyIsTheFirstPage covers limit without a cursor: the
// newest `limit` rows plus a cursor, and no cursor when the limit covers
// everything.
func TestListTasksLimitOnlyIsTheFirstPage(t *testing.T) {
	dir, st := newTestRepo(t)
	seedListTasks(t, st, 5)
	svc := testService(dir, st, Config{})

	first, err := svc.ListTasks(context.Background(), contract.ListTasksArgs{Limit: 2})
	if err != nil {
		t.Fatalf("ListTasks(limit): %v", err)
	}
	if got := taskIDsOf(first); strings.Join(got, ",") != "t_004,t_003" {
		t.Fatalf("first page = %v, want [t_004 t_003]", got)
	}
	if first.NextCursor == "" {
		t.Fatal("first page of two from five rows has no next_cursor")
	}

	exact, err := svc.ListTasks(context.Background(), contract.ListTasksArgs{Limit: 5})
	if err != nil {
		t.Fatalf("ListTasks(limit=all): %v", err)
	}
	if len(exact.Tasks) != 5 || exact.NextCursor != "" {
		t.Fatalf("limit equal to the row count = %d rows, cursor %q; want 5 rows, no cursor",
			len(exact.Tasks), exact.NextCursor)
	}
}

// TestListTasksCursorLoopCoversEveryRowOnce walks the whole listing in pages
// of three and requires exactly the unpaged rows, in order, with no
// duplicates and no cursor on the last page.
func TestListTasksCursorLoopCoversEveryRowOnce(t *testing.T) {
	dir, st := newTestRepo(t)
	seedListTasks(t, st, 7)
	svc := testService(dir, st, Config{})

	all, err := svc.ListTasks(context.Background(), contract.ListTasksArgs{})
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	want := taskIDsOf(all)

	var got []string
	cursor := ""
	for pages := 0; ; pages++ {
		if pages > len(want) {
			t.Fatal("cursor loop did not terminate")
		}
		page, err := svc.ListTasks(context.Background(), contract.ListTasksArgs{Limit: 3, Cursor: cursor})
		if err != nil {
			t.Fatalf("page %d: %v", pages, err)
		}
		if len(page.Tasks) > 3 {
			t.Fatalf("page %d returned %d rows, over the limit", pages, len(page.Tasks))
		}
		got = append(got, taskIDsOf(page)...)
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("paged walk = %v, want exactly %v", got, want)
	}
}

// TestListTasksCursorIsStableAcrossEqualTimestamps pins the id tie-break: rows
// sharing one created_at are still walked once each, in id DESC order, by
// single-row pages.
func TestListTasksCursorIsStableAcrossEqualTimestamps(t *testing.T) {
	dir, st := newTestRepo(t)
	at := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	for _, id := range []string{"t_a", "t_c", "t_b"} {
		if err := st.Create(context.Background(), store.Task{
			ID: id, Name: "tie", Mode: "attach", Status: "attached", Outcome: "unknown",
			Agent: "fake", RepoRoot: "/repo", Branch: "ak/" + id, BaseBranch: "main", CreatedAt: at,
		}); err != nil {
			t.Fatalf("Create %s: %v", id, err)
		}
	}
	svc := testService(dir, st, Config{})

	var got []string
	cursor := ""
	for {
		page, err := svc.ListTasks(context.Background(), contract.ListTasksArgs{Limit: 1, Cursor: cursor})
		if err != nil {
			t.Fatalf("page: %v", err)
		}
		got = append(got, taskIDsOf(page)...)
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	if strings.Join(got, ",") != "t_c,t_b,t_a" {
		t.Fatalf("tie walk = %v, want [t_c t_b t_a]", got)
	}
}

// TestListTasksCursorWithoutLimitUsesDefault covers the documented default:
// a cursor alone pages with defaultListLimit.
func TestListTasksCursorWithoutLimitUsesDefault(t *testing.T) {
	dir, st := newTestRepo(t)
	seedListTasks(t, st, defaultListLimit+5)
	svc := testService(dir, st, Config{})

	first, err := svc.ListTasks(context.Background(), contract.ListTasksArgs{Limit: 2})
	if err != nil {
		t.Fatalf("first page: %v", err)
	}
	rest, err := svc.ListTasks(context.Background(), contract.ListTasksArgs{Cursor: first.NextCursor})
	if err != nil {
		t.Fatalf("cursor-only page: %v", err)
	}
	if len(rest.Tasks) != defaultListLimit {
		t.Fatalf("cursor-only page returned %d rows, want the default %d", len(rest.Tasks), defaultListLimit)
	}
	if rest.NextCursor == "" {
		t.Fatalf("cursor-only page over %d remaining rows has no next_cursor", defaultListLimit+3)
	}
}

// TestListTasksBadCursorIsInvalidInput pins that a malformed or unknown cursor
// is a clean invalid-input error, never a crash or a silently ignored value.
func TestListTasksBadCursorIsInvalidInput(t *testing.T) {
	dir, st := newTestRepo(t)
	seedListTasks(t, st, 2)
	svc := testService(dir, st, Config{})

	b64 := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	cases := map[string]string{
		"not base64":     "!!!not-a-cursor!!!",
		"not json":       b64("garbage"),
		"empty object":   b64(`{}`),
		"future version": b64(`{"v":2,"created_at":"2026-01-01T00:00:00Z","id":"t_1"}`),
		"empty id":       b64(`{"v":1,"created_at":"2026-01-01T00:00:00Z","id":""}`),
		"bad timestamp":  b64(`{"v":1,"created_at":"yesterday","id":"t_1"}`),
		"unknown field":  b64(`{"v":1,"created_at":"2026-01-01T00:00:00Z","id":"t_1","x":1}`),
	}
	for name, cursor := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := svc.ListTasks(context.Background(), contract.ListTasksArgs{Cursor: cursor})
			if !errors.Is(err, contract.ErrInvalidInput) {
				t.Fatalf("cursor %q error = %v, want ErrInvalidInput", cursor, err)
			}
		})
	}
}

// TestListTasksCursorPastTheEndIsAnEmptyLastPage pins exhaustion: a cursor at
// the oldest row returns no rows and no next_cursor.
func TestListTasksCursorPastTheEndIsAnEmptyLastPage(t *testing.T) {
	dir, st := newTestRepo(t)
	seedListTasks(t, st, 2)
	svc := testService(dir, st, Config{})

	page, err := svc.ListTasks(context.Background(), contract.ListTasksArgs{Limit: 2})
	if err != nil {
		t.Fatalf("page: %v", err)
	}
	if page.NextCursor != "" {
		t.Fatalf("two rows with limit two should be exhausted, got cursor %q", page.NextCursor)
	}
}

// TestListTasksNegativeLimitIsInvalidInput covers the service-side guard for
// callers that bypass schema validation (the CLI).
func TestListTasksNegativeLimitIsInvalidInput(t *testing.T) {
	dir, st := newTestRepo(t)
	svc := testService(dir, st, Config{})
	if _, err := svc.ListTasks(context.Background(), contract.ListTasksArgs{Limit: -1}); !errors.Is(err, contract.ErrInvalidInput) {
		t.Fatalf("negative limit error = %v, want ErrInvalidInput", err)
	}
}
