package task

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/agent"
	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/store"
)

// resumable reports whether a task status may be resumed in v1. Killed,
// running, attached and merged tasks are excluded.
func resumable(status string) bool {
	switch contract.TaskStatus(status) {
	case contract.StatusFailed, contract.StatusTimedOut, contract.StatusCompleted, contract.StatusConflicted:
		return true
	default:
		return false
	}
}

// ResumeTask adapts contract arguments to Resume.
func (s *Service) ResumeTask(ctx context.Context, args contract.ResumeTaskArgs) (contract.ResumeTaskResult, error) {
	return s.Resume(ctx, args.TaskID, args.Prompt, args.Timeout)
}

// Resume starts a new agent run for an existing launch task, continuing the
// agent session recorded on its first run. The supplied prompt overwrites
// the stored prompt verbatim. A timeout argument above zero is validated
// before anything is mutated and replaces the stored timeout; an omitted or
// zero timeout reuses the task's stored timeout. The transition back to
// running (with the concurrency and per-session caps applied) is a single
// store transaction, so two concurrent resumes cannot both win.
func (s *Service) Resume(ctx context.Context, taskID, prompt string, timeoutSeconds float64) (contract.ResumeTaskResult, error) {
	t, err := s.getTask(ctx, taskID)
	if err != nil {
		return contract.ResumeTaskResult{}, err
	}
	if t.Mode != string(contract.ModeLaunch) {
		return contract.ResumeTaskResult{}, contract.Wrap(contract.ErrUnsupported,
			"task %s is in %s mode; only launch tasks can be resumed", taskID, t.Mode)
	}
	if !resumable(t.Status) {
		return contract.ResumeTaskResult{}, contract.Wrap(contract.ErrInvalidInput,
			"task %s in status %s cannot be resumed", taskID, t.Status)
	}
	if t.AgentSessionID == "" {
		return contract.ResumeTaskResult{}, contract.Wrap(contract.ErrInvalidInput,
			"task %s has no agent session to resume", taskID)
	}
	a, err := s.agentFor(t.Agent)
	if err != nil {
		return contract.ResumeTaskResult{}, err
	}
	if _, ok := a.Resume(t.AgentSessionID); !ok {
		return contract.ResumeTaskResult{}, contract.WrapErr(contract.ErrUnsupported,
			agent.ResumeUnsupportedError(a.Name(), t.AgentSessionID),
			"task %s cannot be resumed", taskID)
	}
	if _, err := os.Stat(t.WorktreePath); err != nil {
		return contract.ResumeTaskResult{}, contract.Wrap(contract.ErrInvalidInput,
			"task %s worktree %s is missing: %v", taskID, t.WorktreePath, err)
	}
	exists, err := s.git.BranchExists(ctx, t.Branch)
	if err != nil {
		return contract.ResumeTaskResult{}, err
	}
	if !exists {
		return contract.ResumeTaskResult{}, contract.Wrap(contract.ErrInvalidInput,
			"task %s branch %s does not exist", taskID, t.Branch)
	}
	if err := recursionGuard(); err != nil {
		return contract.ResumeTaskResult{}, err
	}

	// Resolve the effective timeout before any mutation: a provided value is
	// validated (and rejected rather than overflowing into a negative
	// duration); an omitted or zero value reuses the stored timeout.
	timeout := s.config.DefaultTimeout
	if t.TimeoutSeconds != nil {
		timeout = time.Duration(*t.TimeoutSeconds) * time.Second
	}
	if timeoutSeconds > 0 || math.IsNaN(timeoutSeconds) {
		d, err := secondsToDuration(timeoutSeconds)
		if err != nil {
			return contract.ResumeTaskResult{}, err
		}
		timeout = d
	}
	seconds := int(timeout / time.Second)

	ok, err := s.store.TryResume(ctx, taskID, prompt, &seconds, s.config.MaxConcurrent, s.config.MaxTasksPerSession)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrSessionLimit):
			return contract.ResumeTaskResult{}, contract.Wrap(contract.ErrMaxTasks,
				"session %s reached its limit of %d active tasks", s.sessionLabel(), s.config.MaxTasksPerSession)
		case errors.Is(err, store.ErrConcurrencyLimit):
			return contract.ResumeTaskResult{}, contract.Wrap(contract.ErrMaxTasks,
				"concurrency cap of %d running agents reached", s.config.MaxConcurrent)
		case errors.Is(err, store.ErrNotFound):
			return contract.ResumeTaskResult{}, contract.WithDetails(
				contract.Wrap(contract.ErrNotFound, "task %s not found", taskID),
				map[string]any{"task_id": taskID})
		}
		return contract.ResumeTaskResult{}, err
	}
	if !ok {
		return contract.ResumeTaskResult{}, contract.Wrap(contract.ErrInvalidInput,
			"task %s cannot be resumed from its current status", taskID)
	}

	if s.config.LaunchSupervisor != nil {
		if err := s.config.LaunchSupervisor(taskID); err != nil {
			s.finish(taskID, contract.StatusFailed, contract.OutcomeCrashed, nil, "could not start supervisor: "+err.Error())
			return contract.ResumeTaskResult{}, fmt.Errorf("start supervisor: %w", err)
		}
	} else {
		s.wg.Add(1)
		go func(id string) {
			defer s.wg.Done()
			_ = s.Supervise(context.Background(), id)
		}(taskID)
	}

	stored, err := s.store.Get(ctx, taskID)
	if err != nil {
		return contract.ResumeTaskResult{}, err
	}
	effective := timeout.Seconds()
	return contract.ResumeTaskResult{
		TaskID:       taskID,
		WorktreePath: t.WorktreePath,
		Branch:       t.Branch,
		RepoRoot:     t.RepoRoot,
		Mode:         contract.ModeLaunch,
		Status:       contract.TaskStatus(stored.Status),
		PID:          stored.PID,
		Timeout:      &effective,
	}, nil
}
