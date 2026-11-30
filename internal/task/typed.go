package task

import (
	"context"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/contract"
)

// ListTasks adapts contract arguments to the existing List method. Both the
// CLI and the MCP layer call this wrapper, so filtering cannot diverge.
func (s *Service) ListTasks(ctx context.Context, args contract.ListTasksArgs) (contract.ListTasksResult, error) {
	return s.List(ctx, args.Status)
}

// GetStatus adapts contract arguments to the existing Status method.
func (s *Service) GetStatus(ctx context.Context, args contract.GetStatusArgs) (contract.GetStatusResult, error) {
	return s.Status(ctx, args.TaskID)
}

// WaitArgs adapts contract arguments to the existing Wait method. Timeout is
// expressed in seconds at the boundary; the service works in time.Duration.
func (s *Service) WaitArgs(ctx context.Context, args contract.WaitArgs) (contract.WaitResult, error) {
	return s.Wait(ctx, args.TaskIDs, time.Duration(args.Timeout*float64(time.Second)))
}

// CheckConflictsArgs adapts contract arguments to the existing CheckConflicts method.
func (s *Service) CheckConflictsArgs(ctx context.Context, args contract.CheckConflictsArgs) (contract.CheckConflictsResult, error) {
	return s.CheckConflicts(ctx, args.TaskID)
}

// Events returns the persisted log of a task for the task-log MCP resource.
func (s *Service) Events(ctx context.Context, taskID string) ([]contract.LogEvent, error) {
	stored, err := s.store.Events(ctx, taskID)
	if err != nil {
		return nil, err
	}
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
	return out, nil
}
