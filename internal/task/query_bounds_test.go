package task

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/store"
)

// newWaitService builds a Service over a real store. Wait never touches git, so
// no repository is needed.
func newWaitService(t *testing.T) (*Service, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(context.Background(), filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return testService(dir, st, Config{}), st
}

func createWaitTask(t *testing.T, st *store.Store, id, status, outcome string) {
	t.Helper()
	if err := st.Create(context.Background(), store.Task{
		ID:         id,
		Name:       "wait-test",
		Mode:       "attach",
		Status:     status,
		Outcome:    outcome,
		Branch:     "ak/wait",
		BaseBranch: "main",
	}); err != nil {
		t.Fatalf("Create %s: %v", id, err)
	}
}

// TestWaitReadsManyIDsInOnePass covers the chunked IN (...) lookup: a list
// longer than one chunk still returns every task, in the caller's ID order.
func TestWaitReadsManyIDsInOnePass(t *testing.T) {
	svc, st := newWaitService(t)
	const total = 1201 // more than one 500-ID chunk
	ids := make([]string, total)
	for i := range ids {
		ids[i] = fmt.Sprintf("t_%04d", i)
		createWaitTask(t, st, ids[i], "completed", "succeeded")
	}

	res, err := svc.Wait(context.Background(), ids, time.Minute)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if res.Outcome != "finished" || len(res.Finished) != total || len(res.Tasks) != total {
		t.Fatalf("Wait outcome=%q finished=%d tasks=%d, want finished/%d/%d",
			res.Outcome, len(res.Finished), len(res.Tasks), total, total)
	}
	for i, state := range res.Tasks {
		if state.TaskID != ids[i] {
			t.Fatalf("task %d = %s, want %s (IDs must keep their order)", i, state.TaskID, ids[i])
		}
		if state.Status != contract.StatusCompleted || state.Outcome != contract.Outcome("succeeded") {
			t.Fatalf("task %d state = %s/%s, want completed/succeeded", i, state.Status, state.Outcome)
		}
	}
}

// TestWaitKeepsMixedAndDuplicateIDs pins the per-ID semantics of the old loop:
// duplicates appear twice, and a finished task ends the wait while the running
// one stays pending.
func TestWaitKeepsMixedAndDuplicateIDs(t *testing.T) {
	svc, st := newWaitService(t)
	createWaitTask(t, st, "t_done", "completed", "succeeded")
	createWaitTask(t, st, "t_run", "running", "unknown")

	res, err := svc.Wait(context.Background(), []string{"t_run", "t_done", "t_done"}, time.Minute)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if res.Outcome != "finished" {
		t.Fatalf("Wait outcome = %q, want finished", res.Outcome)
	}
	if len(res.Tasks) != 3 {
		t.Fatalf("Wait returned %d states, want 3", len(res.Tasks))
	}
	if len(res.Finished) != 2 || res.Finished[0] != "t_done" || res.Finished[1] != "t_done" {
		t.Fatalf("Finished = %v, want [t_done t_done]", res.Finished)
	}
	if len(res.Pending) != 1 || res.Pending[0] != "t_run" {
		t.Fatalf("Pending = %v, want [t_run]", res.Pending)
	}
}

// TestWaitMissingIDIsNotFound keeps the error the per-ID Get produced.
func TestWaitMissingIDIsNotFound(t *testing.T) {
	svc, st := newWaitService(t)
	createWaitTask(t, st, "t_present", "completed", "succeeded")

	_, err := svc.Wait(context.Background(), []string{"t_missing", "t_present"}, time.Minute)
	if !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("Wait with a missing ID error = %v, want ErrNotFound", err)
	}
}

// TestWaitTimesOutOnPendingTask covers the deadline path.
func TestWaitTimesOutOnPendingTask(t *testing.T) {
	svc, st := newWaitService(t)
	createWaitTask(t, st, "t_run", "running", "unknown")

	res, err := svc.Wait(context.Background(), []string{"t_run"}, 10*time.Millisecond)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if res.Outcome != "timeout" {
		t.Fatalf("Wait outcome = %q, want timeout", res.Outcome)
	}
	if len(res.Pending) != 1 || res.Pending[0] != "t_run" {
		t.Fatalf("Pending = %v, want [t_run]", res.Pending)
	}
}

// TestWaitHonoursContextCancellation covers the select path between polls.
func TestWaitHonoursContextCancellation(t *testing.T) {
	svc, st := newWaitService(t)
	createWaitTask(t, st, "t_run", "running", "unknown")

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(10 * time.Millisecond)
		cancel()
	}()
	_, err := svc.Wait(ctx, []string{"t_run"}, time.Minute)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Wait with a cancelled context error = %v, want context.Canceled", err)
	}
}
