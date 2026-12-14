package store

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestAppendEventCapsAMessage(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	if err := s.Create(ctx, sampleTask("t_cap")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	long := strings.Repeat("z", MaxEventMessageBytes*2)
	if err := s.AppendEvent(ctx, "t_cap", "stdout", long); err != nil {
		t.Fatalf("AppendEvent: %v", err)
	}
	events, err := s.Events(ctx, "t_cap")
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	got := events[0].Message
	if len(got) > MaxEventMessageBytes+64 {
		t.Fatalf("stored message = %d bytes, want about %d", len(got), MaxEventMessageBytes)
	}
	if !strings.Contains(got, "[truncated") {
		t.Fatalf("stored message has no truncation marker: %q", got[len(got)-60:])
	}
}

func TestAppendEventsBatchKeepsOrderAndCaps(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	if err := s.Create(ctx, sampleTask("t_batch")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	long := strings.Repeat("y", MaxEventMessageBytes*2)
	records := []EventRecord{
		{Kind: "stdout", Message: "one"},
		{Kind: "stderr", Message: "two"},
		{Kind: "stdout", Message: long},
	}
	if err := s.AppendEvents(ctx, "t_batch", records); err != nil {
		t.Fatalf("AppendEvents: %v", err)
	}
	events, err := s.Events(ctx, "t_batch")
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	if len(events) != len(records) {
		t.Fatalf("events = %d, want %d", len(events), len(records))
	}
	for i, event := range events {
		if event.Seq != i+1 {
			t.Errorf("event %d seq = %d, want %d", i, event.Seq, i+1)
		}
		if event.Kind != records[i].Kind {
			t.Errorf("event %d kind = %q, want %q", i, event.Kind, records[i].Kind)
		}
	}
	if events[0].Message != "one" || events[1].Message != "two" {
		t.Errorf("batch order lost: %q, %q", events[0].Message, events[1].Message)
	}
	if len(events[2].Message) > MaxEventMessageBytes+64 {
		t.Errorf("batched message = %d bytes, want about %d", len(events[2].Message), MaxEventMessageBytes)
	}
}

// TestAppendEventsThenAppendEventKeepsSeqContiguous covers the two append paths
// sharing one sequence space: a batch, a single append, then another batch must
// number 1..n with no gap or repeat.
func TestAppendEventsThenAppendEventKeepsSeqContiguous(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	if err := s.Create(ctx, sampleTask("t_mix")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := s.AppendEvents(ctx, "t_mix", []EventRecord{
		{Kind: "stdout", Message: "one"},
		{Kind: "stdout", Message: "two"},
		{Kind: "stdout", Message: "three"},
	}); err != nil {
		t.Fatalf("AppendEvents: %v", err)
	}
	if err := s.AppendEvent(ctx, "t_mix", "stdout", "four"); err != nil {
		t.Fatalf("AppendEvent: %v", err)
	}
	if err := s.AppendEvents(ctx, "t_mix", []EventRecord{
		{Kind: "stdout", Message: "five"},
		{Kind: "stdout", Message: "six"},
	}); err != nil {
		t.Fatalf("second AppendEvents: %v", err)
	}

	events, err := s.Events(ctx, "t_mix")
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	want := []string{"one", "two", "three", "four", "five", "six"}
	if len(events) != len(want) {
		t.Fatalf("events = %d, want %d", len(events), len(want))
	}
	for i, event := range events {
		if event.Seq != i+1 {
			t.Errorf("event %d seq = %d, want %d", i, event.Seq, i+1)
		}
		if event.Message != want[i] {
			t.Errorf("event %d message = %q, want %q", i, event.Message, want[i])
		}
	}
}

// TestAppendEventsIsAtomicAcrossConnections uses two Store handles on the same
// file, which is the isolation two Antakarsa processes have: only SQLite's
// immediate transaction can serialize their sequence allocation. Every seq must
// be handed out exactly once, with no gap and no duplicate.
func TestAppendEventsIsAtomicAcrossConnections(t *testing.T) {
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
	const taskID = "t_batch_conc"
	if err := s1.Create(ctx, sampleTask(taskID)); err != nil {
		t.Fatalf("Create: %v", err)
	}

	const (
		writers  = 2
		batches  = 5
		perBatch = 20
	)
	var wg sync.WaitGroup
	errs := make(chan error, writers*batches)
	for w := 0; w < writers; w++ {
		s := s1
		if w == 1 {
			s = s2
		}
		for b := 0; b < batches; b++ {
			wg.Add(1)
			go func(s *Store, w, b int) {
				defer wg.Done()
				records := make([]EventRecord, perBatch)
				for i := range records {
					records[i] = EventRecord{Kind: "stdout", Message: fmt.Sprintf("w%d b%d i%d", w, b, i)}
				}
				if err := s.AppendEvents(ctx, taskID, records); err != nil {
					errs <- err
				}
			}(s, w, b)
		}
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent AppendEvents: %v", err)
	}

	events, err := s1.Events(ctx, taskID)
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	total := writers * batches * perBatch
	if len(events) != total {
		t.Fatalf("events = %d, want %d", len(events), total)
	}
	seen := make(map[int]bool, total)
	for _, event := range events {
		if seen[event.Seq] {
			t.Fatalf("duplicate seq %d", event.Seq)
		}
		seen[event.Seq] = true
	}
	for seq := 1; seq <= total; seq++ {
		if !seen[seq] {
			t.Fatalf("missing seq %d", seq)
		}
	}
}
