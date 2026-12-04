package task

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/git"
	"github.com/hamzahraihan/antakarsa/internal/store"
)

// List returns tasks, optionally filtered to one status.
func (s *Service) List(ctx context.Context, status string) (contract.ListTasksResult, error) {
	var (
		tasks []store.Task
		err   error
	)
	if status != "" {
		if !validStatus(status) {
			return contract.ListTasksResult{}, contract.Wrap(contract.ErrInvalidInput, "invalid status %q", status)
		}
		tasks, err = s.store.List(ctx, status)
	} else {
		tasks, err = s.store.List(ctx)
	}
	if err != nil {
		return contract.ListTasksResult{}, err
	}

	out := contract.ListTasksResult{Tasks: make([]contract.TaskSummary, 0, len(tasks))}
	for _, t := range tasks {
		out.Tasks = append(out.Tasks, contract.TaskSummary{
			TaskID:       t.ID,
			Name:         t.Name,
			Mode:         contract.Mode(t.Mode),
			Status:       contract.TaskStatus(t.Status),
			Branch:       t.Branch,
			WorktreePath: t.WorktreePath,
			BaseBranch:   t.BaseBranch,
			CreatedAt:    t.CreatedAt.Format(time.RFC3339Nano),
		})
	}
	return out, nil
}

// Status returns the full state of one task.
func (s *Service) Status(ctx context.Context, id string) (contract.GetStatusResult, error) {
	t, err := s.getTask(ctx, id)
	if err != nil {
		return contract.GetStatusResult{}, err
	}
	var session string
	if t.SessionID != nil {
		session = *t.SessionID
	}
	violations := parseViolations(t.Violations)
	return contract.GetStatusResult{
		TaskID:       t.ID,
		Name:         t.Name,
		Mode:         contract.Mode(t.Mode),
		Status:       contract.TaskStatus(t.Status),
		Outcome:      contract.Outcome(t.Outcome),
		PID:          t.PID,
		SessionID:    session,
		Branch:       t.Branch,
		BaseBranch:   t.BaseBranch,
		WorktreePath: t.WorktreePath,
		RepoRoot:     t.RepoRoot,
		ExitCode:     t.ExitCode,
		Reason:       t.Error,
		Violations:   violations,
		CreatedAt:    t.CreatedAt.Format(time.RFC3339Nano),
		UpdatedAt:    t.UpdatedAt.Format(time.RFC3339Nano),
	}, nil
}

// parseViolations decodes the JSON array the runner persisted. It never returns
// nil, so the result always carries a JSON array, and an empty or malformed
// stored value degrades to an empty list rather than an error.
func parseViolations(raw string) []contract.Violation {
	violations := []contract.Violation{}
	if strings.TrimSpace(raw) == "" {
		return violations
	}
	if err := json.Unmarshal([]byte(raw), &violations); err != nil {
		return []contract.Violation{}
	}
	return violations
}

// Wait blocks until any listed task reaches a state with no further work, or
// the timeout expires.
func (s *Service) Wait(ctx context.Context, ids []string, timeout time.Duration) (contract.WaitResult, error) {
	if len(ids) == 0 {
		return contract.WaitResult{}, contract.Wrap(contract.ErrInvalidInput, "task_ids is required")
	}
	if timeout <= 0 {
		return contract.WaitResult{}, contract.Wrap(contract.ErrInvalidInput, "timeout must be positive")
	}

	deadline := time.Now().Add(timeout)
	for {
		out := contract.WaitResult{
			Finished: []string{},
			Pending:  []string{},
			Tasks:    make([]contract.TaskState, 0, len(ids)),
		}
		for _, id := range ids {
			t, err := s.getTask(ctx, id)
			if err != nil {
				return contract.WaitResult{}, err
			}
			status := contract.TaskStatus(t.Status)
			out.Tasks = append(out.Tasks, contract.TaskState{
				TaskID:  t.ID,
				Status:  status,
				Outcome: contract.Outcome(t.Outcome),
			})
			if waitDone(status) {
				out.Finished = append(out.Finished, t.ID)
			} else {
				out.Pending = append(out.Pending, t.ID)
			}
		}
		if len(out.Finished) > 0 {
			out.Outcome = "finished"
			return out, nil
		}
		if !time.Now().Before(deadline) {
			out.Outcome = "timeout"
			return out, nil
		}
		select {
		case <-ctx.Done():
			return contract.WaitResult{}, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func waitDone(status contract.TaskStatus) bool {
	return status.Terminal() || status == contract.StatusAttached || status == contract.StatusConflicted
}

// Diff returns the reviewable change of a task branch against its base.
func (s *Service) Diff(ctx context.Context, args contract.GetDiffArgs) (contract.GetDiffResult, error) {
	t, err := s.getTask(ctx, args.TaskID)
	if err != nil {
		return contract.GetDiffResult{}, err
	}
	diff, err := s.git.Diff(ctx, t.BaseBranch, t.Branch, false)
	if err != nil {
		return contract.GetDiffResult{}, err
	}
	stat := ""
	if args.Stat {
		if stat, err = s.git.Diff(ctx, t.BaseBranch, t.Branch, true); err != nil {
			return contract.GetDiffResult{}, err
		}
	}
	return contract.GetDiffResult{
		TaskID:     t.ID,
		Branch:     t.Branch,
		BaseBranch: t.BaseBranch,
		Diff:       diff,
		Stat:       stat,
	}, nil
}

// CheckConflicts reports whether a task branch merges cleanly into its base.
func (s *Service) CheckConflicts(ctx context.Context, id string) (contract.CheckConflictsResult, error) {
	t, err := s.getTask(ctx, id)
	if err != nil {
		return contract.CheckConflictsResult{}, err
	}
	merged, err := s.git.MergeTree(ctx, t.BaseBranch, t.Branch)
	if errors.Is(err, git.ErrMergeConflict) {
		return contract.CheckConflictsResult{
			TaskID:     t.ID,
			Branch:     t.Branch,
			BaseBranch: t.BaseBranch,
			Conflicted: true,
			Conflicts:  merged.Conflicts,
		}, nil
	}
	if err != nil {
		return contract.CheckConflictsResult{}, err
	}
	return contract.CheckConflictsResult{
		TaskID:     t.ID,
		Branch:     t.Branch,
		BaseBranch: t.BaseBranch,
		Conflicted: false,
		Conflicts:  []string{},
	}, nil
}
