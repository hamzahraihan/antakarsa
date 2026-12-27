package task

import (
	"context"
	"math"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/store"
)

// ListTasks adapts contract arguments to the listing implementation it
// shares with List, so filtering and paging cannot diverge between the CLI
// and the MCP layer.
func (s *Service) ListTasks(ctx context.Context, args contract.ListTasksArgs) (contract.ListTasksResult, error) {
	return s.list(ctx, args)
}

// GetStatus adapts contract arguments to the existing Status method.
func (s *Service) GetStatus(ctx context.Context, args contract.GetStatusArgs) (contract.GetStatusResult, error) {
	return s.Status(ctx, args.TaskID)
}

// secondsToDuration converts a timeout in seconds to a time.Duration,
// rejecting values that would overflow int64 nanoseconds (and wrap to a
// negative duration) instead of converting them. Non-positive values pass
// through unchanged so callers keep their existing default/rejection
// behaviour; NaN is rejected outright.
func secondsToDuration(seconds float64) (time.Duration, error) {
	if math.IsNaN(seconds) || seconds > float64(math.MaxInt64)/float64(time.Second) {
		return 0, contract.Wrap(contract.ErrInvalidInput,
			"timeout %v seconds is too large", seconds)
	}
	return time.Duration(seconds * float64(time.Second)), nil
}

// WaitArgs adapts contract arguments to the existing Wait method. Timeout is
// expressed in seconds at the boundary; the service works in time.Duration.
func (s *Service) WaitArgs(ctx context.Context, args contract.WaitArgs) (contract.WaitResult, error) {
	timeout, err := secondsToDuration(args.Timeout)
	if err != nil {
		return contract.WaitResult{}, err
	}
	return s.Wait(ctx, args.TaskIDs, timeout)
}

// CheckConflictsArgs adapts contract arguments to the existing CheckConflicts method.
func (s *Service) CheckConflictsArgs(ctx context.Context, args contract.CheckConflictsArgs) (contract.CheckConflictsResult, error) {
	return s.CheckConflicts(ctx, args.TaskID)
}

// authorizeTaskRead gates event reads for a scoped service through getTask so
// another session's log reports NotFound instead of leaking events. Unscoped
// services keep the historical direct-store behaviour (including for IDs with
// no task row).
func (s *Service) authorizeTaskRead(ctx context.Context, taskID string) error {
	if s.sessionScope() == "" {
		return nil
	}
	_, err := s.getTask(ctx, taskID)
	return err
}

// Events returns the persisted log of a task for the task-log MCP resource.
func (s *Service) Events(ctx context.Context, taskID string) ([]contract.LogEvent, error) {
	if err := s.authorizeTaskRead(ctx, taskID); err != nil {
		return nil, err
	}
	stored, err := s.store.Events(ctx, taskID)
	if err != nil {
		return nil, err
	}
	return logEvents(stored), nil
}

// EventsAfter returns one bounded page of a task's persisted log, in sequence
// order, plus the cursor (the last event ID) to resume from. It is what the MCP
// resource read uses to page a long log without loading all of it.
func (s *Service) EventsAfter(ctx context.Context, taskID string, afterID int64, limit int) ([]contract.LogEvent, int64, error) {
	// Same session gate as Events: this is the MCP resources/read path.
	if err := s.authorizeTaskRead(ctx, taskID); err != nil {
		return nil, afterID, err
	}
	stored, err := s.store.EventsAfter(ctx, afterID, taskID, limit)
	if err != nil {
		return nil, afterID, err
	}
	next := afterID
	for _, e := range stored {
		if e.ID > next {
			next = e.ID
		}
	}
	return logEvents(stored), next, nil
}

func logEvents(stored []store.Event) []contract.LogEvent {
	out := make([]contract.LogEvent, 0, len(stored))
	for _, e := range stored {
		out = append(out, contract.LogEvent{
			TaskID:  e.TaskID,
			Seq:     e.Seq,
			At:      e.At,
			Kind:    e.Kind,
			Message: e.Message,
		})
	}
	return out
}
