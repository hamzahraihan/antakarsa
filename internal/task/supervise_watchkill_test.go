package task

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/store"
)

// pollRecorder stands in for the kill watcher's status read: it records the
// context of every poll and holds each poll until the test releases it, so a
// cancel can land in the middle of a poll deterministically.
type pollRecorder struct {
	mu      sync.Mutex
	ctxs    []context.Context
	entered chan struct{}
	release chan struct{}
}

func (p *pollRecorder) poll(ctx context.Context, taskID string) (store.TaskStatus, error) {
	p.mu.Lock()
	p.ctxs = append(p.ctxs, ctx)
	p.mu.Unlock()
	select {
	case p.entered <- struct{}{}:
	default:
	}
	<-p.release
	return store.TaskStatus{ID: taskID, Status: "running"}, nil
}

func (p *pollRecorder) recorded() []context.Context {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]context.Context(nil), p.ctxs...)
}

// TestWatchKillPollNotInterruptedByRunContext is the regression test for the
// zombie SQLite connection: when the run deadline expires during a status
// poll, the poll must not be interrupted. An interrupted poll leaves the
// database connection open past the store close (the file handle survives
// until process exit, which on Windows makes t.TempDir cleanup fail). The fix
// polls with context.WithoutCancel and stops the ticker case once the run
// context is done.
func TestWatchKillPollNotInterruptedByRunContext(t *testing.T) {
	rec := &pollRecorder{entered: make(chan struct{}, 1), release: make(chan struct{})}
	svc := &Service{pollStatus: rec.poll}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		svc.watchKill(ctx, "t_watch", func() {}, done)
		close(finished)
	}()

	select {
	case <-rec.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("watchKill never polled the task status")
	}
	// Cancel the run context while the poll is in flight, then let it return.
	cancel()
	close(rec.release)

	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("watchKill did not stop after the run context ended")
	}

	ctxs := rec.recorded()
	if len(ctxs) == 0 {
		t.Fatal("no status poll was recorded")
	}
	for i, c := range ctxs {
		if err := c.Err(); err != nil {
			t.Fatalf("poll %d ran with a cancelled run context (%v); SQLite is interrupted mid-statement and the connection outlives the store close", i, err)
		}
	}
}
