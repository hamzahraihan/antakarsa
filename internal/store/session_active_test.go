package store

import (
	"context"
	"errors"
	"testing"
)

// TestSessionActiveMatchesCountAndKeepsBuckets pins that the active listing and
// the session-limit count are the same set: non-terminal tasks (attached,
// running, conflicted) plus live reservations, terminal rows excluded, the
// empty bucket covering both explicit "" and legacy NULL session rows, newest
// first.
func TestSessionActiveMatchesCountAndKeepsBuckets(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	legacy := sampleTask("t_legacy") // SessionID nil -> empty bucket
	legacy.Status = "attached"
	if err := s.Create(ctx, legacy); err != nil {
		t.Fatalf("Create legacy: %v", err)
	}
	empty := sampleTask("t_empty")
	empty.SessionID = ptr("")
	empty.Status = "conflicted"
	if err := s.Create(ctx, empty); err != nil {
		t.Fatalf("Create empty-session: %v", err)
	}
	named := sampleTask("t_named")
	named.SessionID = ptr("sess-a")
	named.Status = "running"
	if err := s.Create(ctx, named); err != nil {
		t.Fatalf("Create named: %v", err)
	}
	done := sampleTask("t_done")
	done.SessionID = ptr("sess-a")
	done.Status = "completed"
	if err := s.Create(ctx, done); err != nil {
		t.Fatalf("Create completed: %v", err)
	}
	if _, err := s.Reserve(ctx, ReserveOptions{ID: "r_a", SessionID: "sess-a", Mode: "attach"}); err != nil {
		t.Fatalf("Reserve named: %v", err)
	}
	if _, err := s.Reserve(ctx, ReserveOptions{ID: "r_empty", SessionID: "", Mode: "attach"}); err != nil {
		t.Fatalf("Reserve empty: %v", err)
	}

	cases := []struct {
		sessionID string
		wantIDs   map[string]string // id -> kind
	}{
		{"", map[string]string{"t_legacy": ActiveKindTask, "t_empty": ActiveKindTask, "r_empty": ActiveKindReservation}},
		{"sess-a", map[string]string{"t_named": ActiveKindTask, "r_a": ActiveKindReservation}},
	}
	for _, tc := range cases {
		active, err := s.SessionActive(ctx, tc.sessionID)
		if err != nil {
			t.Fatalf("SessionActive(%q): %v", tc.sessionID, err)
		}
		count, err := s.CountActiveForSession(ctx, tc.sessionID)
		if err != nil {
			t.Fatalf("CountActiveForSession(%q): %v", tc.sessionID, err)
		}
		if count != len(active) {
			t.Fatalf("session %q: count %d != active list %d", tc.sessionID, count, len(active))
		}
		if len(active) != len(tc.wantIDs) {
			t.Fatalf("session %q active = %+v, want %d entries", tc.sessionID, active, len(tc.wantIDs))
		}
		for _, a := range active {
			kind, ok := tc.wantIDs[a.ID]
			if !ok {
				t.Errorf("session %q: unexpected occupant %+v", tc.sessionID, a)
				continue
			}
			if a.Kind != kind {
				t.Errorf("session %q: %s kind = %q, want %q", tc.sessionID, a.ID, a.Kind, kind)
			}
			if a.CreatedAt.IsZero() {
				t.Errorf("session %q: %s has zero created_at", tc.sessionID, a.ID)
			}
			switch a.Kind {
			case ActiveKindTask:
				if a.Name == "" || a.RepoRoot == "" || a.Status == "" || a.Mode == "" {
					t.Errorf("session %q: task occupant incomplete: %+v", tc.sessionID, a)
				}
			case ActiveKindReservation:
				if a.Status != "reserved" {
					t.Errorf("session %q: reservation %s status = %q, want reserved", tc.sessionID, a.ID, a.Status)
				}
			}
		}
		// Newest first: CreatedAt never increases as the list is walked.
		for i := 1; i < len(active); i++ {
			if active[i].CreatedAt.After(active[i-1].CreatedAt) {
				t.Errorf("session %q active order = %+v, want newest first", tc.sessionID, active)
			}
		}
	}
}

// TestSessionLimitErrorCarriesOccupants pins that a refused Reserve returns a
// SessionLimitError whose occupant list matches the count and the active
// listing, and still unwraps to ErrSessionLimit.
func TestSessionLimitErrorCarriesOccupants(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	task := sampleTask("t_occupant")
	task.SessionID = ptr("sess-full")
	task.Status = "running"
	if err := s.Create(ctx, task); err != nil {
		t.Fatalf("Create: %v", err)
	}
	res, err := s.Reserve(ctx, ReserveOptions{ID: "r_occupant", SessionID: "sess-full", Mode: "attach", MaxPerSession: 2})
	if err != nil {
		t.Fatalf("Reserve within limit: %v", err)
	}
	held := res.ID

	_, err = s.Reserve(ctx, ReserveOptions{SessionID: "sess-full", Mode: "attach", MaxPerSession: 2})
	if !errors.Is(err, ErrSessionLimit) {
		t.Fatalf("Reserve over limit error = %v, want ErrSessionLimit", err)
	}
	var limitErr *SessionLimitError
	if !errors.As(err, &limitErr) {
		t.Fatalf("Reserve error %T is not *SessionLimitError", err)
	}
	if limitErr.SessionID != "sess-full" || limitErr.Limit != 2 {
		t.Fatalf("limit error = %+v, want sess-full limit 2", limitErr)
	}
	if len(limitErr.Occupants) != 2 {
		t.Fatalf("occupants = %+v, want 2 entries (task + live reservation)", limitErr.Occupants)
	}
	seen := map[string]string{}
	for _, a := range limitErr.Occupants {
		seen[a.ID] = a.Kind
	}
	if seen["t_occupant"] != ActiveKindTask || seen[held] != ActiveKindReservation {
		t.Fatalf("occupants = %+v, want task t_occupant and reservation %s", limitErr.Occupants, held)
	}

	// After the reservation is released, the same cap has room and the active
	// listing shrinks with the count.
	if err := s.ReleaseReservation(ctx, held); err != nil {
		t.Fatalf("ReleaseReservation: %v", err)
	}
	active, err := s.SessionActive(ctx, "sess-full")
	if err != nil {
		t.Fatalf("SessionActive: %v", err)
	}
	if len(active) != 1 || active[0].ID != "t_occupant" {
		t.Fatalf("active after release = %+v, want only t_occupant", active)
	}
	if count, err := s.CountActiveForSession(ctx, "sess-full"); err != nil || count != 1 {
		t.Fatalf("count after release = %d, %v; want 1, nil", count, err)
	}
}

// TestTryResumeRefusalExcludesConflictedSelf pins the conflicted-task nuance:
// TryResume counts a conflicted task as reusing its own slot, so the refusal
// occupants exclude the task being resumed and still have one entry per
// counted slot.
func TestTryResumeRefusalExcludesConflictedSelf(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	conflicted := sampleTask("t_conflicted")
	conflicted.SessionID = ptr("sess-resume")
	conflicted.Status = "conflicted"
	if err := s.Create(ctx, conflicted); err != nil {
		t.Fatalf("Create conflicted: %v", err)
	}
	blocker := sampleTask("t_blocker")
	blocker.SessionID = ptr("sess-resume")
	blocker.Status = "running"
	if err := s.Create(ctx, blocker); err != nil {
		t.Fatalf("Create blocker: %v", err)
	}

	timeout := 30
	ok, err := s.TryResume(ctx, "t_conflicted", "again", &timeout, 0, 1)
	if ok {
		t.Fatal("TryResume over the session cap succeeded")
	}
	if !errors.Is(err, ErrSessionLimit) {
		t.Fatalf("TryResume error = %v, want ErrSessionLimit", err)
	}
	var limitErr *SessionLimitError
	if !errors.As(err, &limitErr) {
		t.Fatalf("TryResume error %T is not *SessionLimitError", err)
	}
	if len(limitErr.Occupants) != 1 || limitErr.Occupants[0].ID != "t_blocker" {
		t.Fatalf("refusal occupants = %+v, want only t_blocker (the conflicted self reuses its slot)", limitErr.Occupants)
	}
	if limitErr.Limit != 1 || limitErr.SessionID != "sess-resume" {
		t.Fatalf("limit error = %+v, want sess-resume limit 1", limitErr)
	}
	// A cap of 2 leaves room for the resumed task next to the blocker.
	ok, err = s.TryResume(ctx, "t_conflicted", "again", &timeout, 0, 2)
	if err != nil || !ok {
		t.Fatalf("TryResume with headroom = %v, %v; want true, nil", ok, err)
	}
}
