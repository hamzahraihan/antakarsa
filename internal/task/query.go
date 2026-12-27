package task

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/git"
	"github.com/hamzahraihan/antakarsa/internal/store"
)

// List returns tasks, optionally filtered to one status. It is the unpaged
// form kept for existing callers: every matching row, newest first. Paged
// callers use ListTasks, which shares this implementation.
func (s *Service) List(ctx context.Context, status string) (contract.ListTasksResult, error) {
	return s.list(ctx, contract.ListTasksArgs{Status: status})
}

// list is the one listing implementation behind List and ListTasks. Paging is
// keyset-based on the newest-first (created_at DESC, id DESC) order: the
// store statement carries the status filter, the resume predicate and a
// LIMIT of limit+1, so the database read is bounded by the page size plus one
// probe row, and only that probe row decides whether next_cursor is issued.
// Omitting both limit and cursor keeps the historical all-rows behaviour.
func (s *Service) list(ctx context.Context, args contract.ListTasksArgs) (contract.ListTasksResult, error) {
	if args.Status != "" && !validStatus(args.Status) {
		return contract.ListTasksResult{}, contract.Wrap(contract.ErrInvalidInput, "invalid status %q", args.Status)
	}
	if args.Limit < 0 {
		return contract.ListTasksResult{}, contract.Wrap(contract.ErrInvalidInput, "limit must be positive, got %d", args.Limit)
	}
	limit := args.Limit
	var afterCreatedAt, afterID string
	if args.Cursor != "" {
		c, err := decodeListCursor(args.Cursor)
		if err != nil {
			return contract.ListTasksResult{}, err
		}
		afterCreatedAt, afterID = c.CreatedAt, c.ID
		if limit == 0 {
			limit = defaultListLimit
		}
	}

	opts := store.ListOptions{Status: args.Status, AfterCreatedAt: afterCreatedAt, AfterID: afterID}
	if limit > 0 {
		opts.Limit = limit + 1 // one probe row past the page: more rows remain
	}
	tasks, err := s.store.ListPage(ctx, opts)
	if err != nil {
		return contract.ListTasksResult{}, err
	}

	out := contract.ListTasksResult{Tasks: make([]contract.TaskSummary, 0, len(tasks))}
	if limit > 0 && len(tasks) > limit {
		last := tasks[limit-1]
		out.NextCursor = encodeListCursor(last.CreatedAtText, last.ID)
		tasks = tasks[:limit]
	}

	// Session scoping: the store's summary projection now carries the
	// host session_id, so visibility is decided on the projection itself
	// with no per-row Get hydration. Scoping still filters after the
	// bounded store read (a scoped page can come back short); pushing the
	// scope into the page query is a separate follow-up. The cursor above
	// is computed from the pre-filter rows, so it stays a correct position
	// in the store order either way.
	if s.sessionScope() != "" {
		scoped := tasks[:0]
		for _, t := range tasks {
			if s.inSessionScope(t) {
				scoped = append(scoped, t)
			}
		}
		tasks = scoped
	}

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
		TokensIn:     t.TokensIn,
		TokensOut:    t.TokensOut,
		CostUSD:      t.CostUSD,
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

	// Session scoping: the batch States projection carries no session_id,
	// so a scoped service validates each ID once, up front, through the
	// same getTask gate as Status/Diff — another session's task reports
	// NotFound here exactly as in the poll loop below. Validating once
	// (rather than per poll pass) keeps the poll a single batch lookup.
	if s.sessionScope() != "" {
		for _, id := range ids {
			if _, err := s.getTask(ctx, id); err != nil {
				return contract.WaitResult{}, err
			}
		}
	}

	deadline := time.Now().Add(timeout)
	for {
		out := contract.WaitResult{
			Finished: []string{},
			Pending:  []string{},
			Tasks:    make([]contract.TaskState, 0, len(ids)),
		}
		// One bounded IN (...) lookup per poll pass instead of a full-row read
		// per ID. States returns id, status and outcome only, and omits IDs
		// that do not exist, which the ordered walk below turns back into the
		// same not-found error the per-ID path returned.
		states, err := s.store.States(ctx, ids)
		if err != nil {
			return contract.WaitResult{}, err
		}
		byID := make(map[string]store.TaskState, len(states))
		for _, st := range states {
			byID[st.ID] = st
		}
		for _, id := range ids {
			st, ok := byID[id]
			if !ok {
				return contract.WaitResult{}, contract.WithDetails(
					contract.Wrap(contract.ErrNotFound, "task %s not found", id),
					map[string]any{"task_id": id})
			}
			status := contract.TaskStatus(st.Status)
			out.Tasks = append(out.Tasks, contract.TaskState{
				TaskID:  st.ID,
				Status:  status,
				Outcome: contract.Outcome(st.Outcome),
			})
			if waitDone(status) {
				out.Finished = append(out.Finished, st.ID)
			} else {
				out.Pending = append(out.Pending, st.ID)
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
	diff, truncated, err := s.git.DiffCapped(ctx, t.BaseBranch, t.Branch)
	if err != nil {
		return contract.GetDiffResult{}, err
	}
	if truncated {
		diff += fmt.Sprintf("\n\n[antakarsa] diff truncated at %d bytes; run git diff in the task worktree for the full change\n", git.DiffCapBytes)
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
