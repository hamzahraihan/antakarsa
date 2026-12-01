package task

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/git"
)

// Merge runs the merge gate: it requires confirmation, checks conflicts and a
// non-empty diff, then merges. A checked-out base branch is fast-forwarded when
// git can do so safely; otherwise the ref advances and the result carries a
// warning about the stale checkout.
func (s *Service) Merge(ctx context.Context, args contract.MergeTaskArgs) (contract.MergeTaskResult, error) {
	if !args.Confirm {
		return contract.MergeTaskResult{}, contract.Wrap(contract.ErrNeedsConfirmation, "confirm must be true")
	}
	t, err := s.getTask(ctx, args.TaskID)
	if err != nil {
		return contract.MergeTaskResult{}, err
	}
	if contract.TaskStatus(t.Status) == contract.StatusMerged {
		return contract.MergeTaskResult{
			TaskID:     t.ID,
			Branch:     t.Branch,
			BaseBranch: t.BaseBranch,
			Status:     contract.StatusMerged,
			Merged:     true,
		}, nil
	}

	names, err := s.git.DiffNameOnly(ctx, t.BaseBranch, t.Branch)
	if err != nil {
		return contract.MergeTaskResult{}, err
	}
	if len(names) == 0 {
		reason := "no changes to merge"
		return contract.MergeTaskResult{
			TaskID:     t.ID,
			Branch:     t.Branch,
			BaseBranch: t.BaseBranch,
			Status:     contract.TaskStatus(t.Status),
			Merged:     false,
			Reason:     &reason,
		}, contract.Wrap(contract.ErrChecksFailed, "task %s has no changes to merge", t.ID)
	}

	merged, err := s.git.MergeTree(ctx, t.BaseBranch, t.Branch)
	if err != nil {
		if errors.Is(err, git.ErrMergeConflict) {
			_ = s.store.MarkStatus(ctx, t.ID, string(contract.StatusConflicted))
			reason := "merge conflicts: " + joinStrings(merged.Conflicts, ", ")
			return contract.MergeTaskResult{
				TaskID:     t.ID,
				Branch:     t.Branch,
				BaseBranch: t.BaseBranch,
				Status:     contract.StatusConflicted,
				Merged:     false,
				Reason:     &reason,
			}, contract.Wrap(contract.ErrConflict, "task %s conflicts with %s: %s", t.ID, t.BaseBranch, reason)
		}
		return contract.MergeTaskResult{}, err
	}

	result, err := s.git.MergeNoWorktree(ctx, t.BaseBranch, t.Branch, fmt.Sprintf("merge task %s", t.ID))
	if err != nil {
		return contract.MergeTaskResult{}, err
	}
	_ = s.store.SetStatus(ctx, t.ID, string(contract.StatusMerged), t.Outcome, t.ExitCode, t.Error)
	var warning *string
	if result.Warning != "" {
		warning = &result.Warning
	}
	return contract.MergeTaskResult{
		TaskID:     t.ID,
		Branch:     t.Branch,
		BaseBranch: t.BaseBranch,
		Status:     contract.StatusMerged,
		Merged:     true,
		Commit:     result.Commit,
		Warning:    warning,
	}, nil
}

// Kill terminates a launched agent and removes its worktree when safe.
func (s *Service) Kill(ctx context.Context, args contract.KillTaskArgs) (contract.KillTaskResult, error) {
	if !args.Confirm {
		return contract.KillTaskResult{}, contract.Wrap(contract.ErrNeedsConfirmation, "confirm must be true")
	}
	t, err := s.getTask(ctx, args.TaskID)
	if err != nil {
		return contract.KillTaskResult{}, err
	}

	result := contract.KillTaskResult{
		TaskID:       t.ID,
		Status:       contract.TaskStatus(t.Status),
		WorktreePath: t.WorktreePath,
		Branch:       t.Branch,
		Removed:      false,
	}

	if t.Status == string(contract.StatusRunning) && t.PID != nil {
		if err := terminatePID(*t.PID); err != nil {
			return contract.KillTaskResult{}, err
		}
		_ = s.store.MarkStatus(ctx, t.ID, string(contract.StatusKilled))
	}

	clean := true
	if _, statErr := os.Stat(t.WorktreePath); statErr == nil {
		clean, err = s.git.InWorktree(t.WorktreePath).IsClean(ctx)
		if err != nil {
			return contract.KillTaskResult{}, err
		}
	}
	unmerged, err := s.git.UnmergedCommits(ctx, t.Branch, t.BaseBranch)
	if err != nil {
		return contract.KillTaskResult{}, err
	}

	var reasons []string
	if !clean {
		reasons = append(reasons, "worktree has uncommitted changes")
	}
	if unmerged > 0 {
		reasons = append(reasons, fmt.Sprintf("%d unmerged commit(s)", unmerged))
	}
	if t.Mode == string(contract.ModeAttach) {
		reasons = append(reasons, "an attached session may be using the worktree")
	}
	if len(reasons) > 0 && !args.Force {
		reason := strings.Join(reasons, "; ") + "; pass force=true to remove anyway"
		result.Reason = &reason
		result.Status = contract.StatusKilled
		return result, contract.Wrap(contract.ErrDirtyWorktree, "task %s not removed: %s", t.ID, reason)
	}

	if _, statErr := os.Stat(t.WorktreePath); statErr == nil {
		if err := s.git.WorktreeRemove(ctx, t.WorktreePath, args.Force); err != nil {
			return contract.KillTaskResult{}, err
		}
	}
	_ = s.git.DeleteBranch(ctx, t.Branch, args.Force)
	_ = s.git.WorktreePrune(ctx)
	result.Removed = true
	result.Status = contract.StatusKilled
	_ = s.store.SetStatus(ctx, t.ID, string(contract.StatusKilled), string(contract.OutcomeKilled), nil, nil)
	return result, nil
}

func joinStrings(items []string, sep string) string {
	out := ""
	for i, item := range items {
		if i > 0 {
			out += sep
		}
		out += item
	}
	return out
}

func terminatePID(pid int) error {
	// Kill the process group so a launched agent cannot outlive its task.
	// Platform-specific details live in the runner package; here we use a
	// minimal best-effort kill and let the supervisor observe the exit.
	return killProcessGroup(pid)
}
