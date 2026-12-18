package store

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// benchStore opens a store in the benchmark's temporary directory. It mirrors
// openTestStore, which takes a *testing.T and so cannot be reused here.
func benchStore(b *testing.B) *Store {
	b.Helper()
	s, err := Open(context.Background(), filepath.Join(b.TempDir(), "tasks.db"))
	if err != nil {
		b.Fatalf("Open: %v", err)
	}
	b.Cleanup(func() {
		if err := s.Close(); err != nil {
			b.Errorf("Close: %v", err)
		}
	})
	return s
}

// seedTasks fills the store with n tasks, each carrying an 8 KiB prompt, so the
// List benchmark measures decoding a realistic full-table result set.
func seedTasks(b *testing.B, s *Store, n int) {
	b.Helper()
	ctx := context.Background()
	prompt := strings.Repeat("p", 8<<10)
	for i := 0; i < n; i++ {
		t := sampleTask(fmt.Sprintf("t_%05d", i))
		t.Prompt = prompt
		if err := s.Create(ctx, t); err != nil {
			b.Fatalf("Create: %v", err)
		}
	}
}

// BenchmarkList10kTasks measures a full List over 10k tasks with 8 KiB prompts,
// the shape a busy state database reaches.
func BenchmarkList10kTasks(b *testing.B) {
	ctx := context.Background()
	s := benchStore(b)
	seedTasks(b, s, 10000)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		tasks, err := s.List(ctx)
		if err != nil {
			b.Fatalf("List: %v", err)
		}
		if len(tasks) != 10000 {
			b.Fatalf("List returned %d tasks, want 10000", len(tasks))
		}
	}
}

// BenchmarkEventsAfter measures a paged log read at the two limits a stream
// reader asks for, over a task with 50k events.
func BenchmarkEventsAfter(b *testing.B) {
	ctx := context.Background()
	s := benchStore(b)
	const taskID = "t_events"
	if err := s.Create(ctx, sampleTask(taskID)); err != nil {
		b.Fatalf("Create: %v", err)
	}
	records := make([]EventRecord, 100)
	for i := range records {
		records[i] = EventRecord{Kind: "stdout", Message: fmt.Sprintf("line %d", i)}
	}
	// 500 batches of 100 is 50k events.
	for i := 0; i < 500; i++ {
		if err := s.AppendEvents(ctx, taskID, records); err != nil {
			b.Fatalf("AppendEvents: %v", err)
		}
	}

	for _, limit := range []int{200, 1000} {
		b.Run(fmt.Sprintf("limit=%d", limit), func(b *testing.B) {
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				events, err := s.EventsAfter(ctx, 0, taskID, limit)
				if err != nil {
					b.Fatalf("EventsAfter: %v", err)
				}
				if len(events) != limit {
					b.Fatalf("EventsAfter returned %d events, want %d", len(events), limit)
				}
			}
		})
	}
}

// BenchmarkCountSessionActive10k measures the per-session cap check over 10k
// tasks: the empty bucket legacy rows fall into, and a named session with a
// handful of rows that idx_tasks_session can seek. It runs under the write lock
// in create/resume, so it stays a cheap point lookup as the table grows.
func BenchmarkCountSessionActive10k(b *testing.B) {
	ctx := context.Background()
	s := benchStore(b)
	seedTasks(b, s, 10000)
	for i := 0; i < 10; i++ {
		if err := s.SetSessionID(ctx, fmt.Sprintf("t_%05d", i), "sess-hot"); err != nil {
			b.Fatalf("SetSessionID: %v", err)
		}
	}
	for _, tc := range []struct{ name, session string }{
		{"empty", ""},
		{"named", "sess-hot"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, err := countSessionActive(ctx, s.db, tc.session); err != nil {
					b.Fatalf("countSessionActive: %v", err)
				}
			}
		})
	}
}

// BenchmarkWatchPollRead compares the two reads watchKill's 200 ms poll can do
// on a task with an 8 KiB prompt and a 2 KiB violations payload: the full row
// Get decodes and the two-column status projection. A wait-minute is 300
// polls, so the per-op bytes and time are multiplied by 300 per minute of wait.
func BenchmarkWatchPollRead(b *testing.B) {
	ctx := context.Background()
	s := benchStore(b)
	errMsg := strings.Repeat("e", 1<<10)
	task := sampleTask("t_watch")
	task.Prompt = strings.Repeat("p", 8<<10)
	task.Violations = strings.Repeat("v", 2<<10)
	task.Error = &errMsg
	if err := s.Create(ctx, task); err != nil {
		b.Fatalf("Create: %v", err)
	}
	for _, tc := range []struct {
		name string
		read func() error
	}{
		{"full", func() error { _, err := s.Get(ctx, "t_watch"); return err }},
		{"status-only", func() error { _, err := s.GetStatusOnly(ctx, "t_watch"); return err }},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if err := tc.read(); err != nil {
					b.Fatalf("%s: %v", tc.name, err)
				}
			}
		})
	}
}

// BenchmarkAppendEventsBatch100 measures one 100-event batch append, the unit a
// log flusher writes.
func BenchmarkAppendEventsBatch100(b *testing.B) {
	ctx := context.Background()
	s := benchStore(b)
	const taskID = "t_append"
	if err := s.Create(ctx, sampleTask(taskID)); err != nil {
		b.Fatalf("Create: %v", err)
	}
	records := make([]EventRecord, 100)
	for i := range records {
		records[i] = EventRecord{Kind: "stdout", Message: strings.Repeat("x", 64)}
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := s.AppendEvents(ctx, taskID, records); err != nil {
			b.Fatalf("AppendEvents: %v", err)
		}
	}
}
