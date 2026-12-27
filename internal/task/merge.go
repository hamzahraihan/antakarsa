package task

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/git"
	"github.com/hamzahraihan/antakarsa/internal/store"
)

// ErrStalePID means the PID recorded for a task no longer identifies the
// process it was captured from (the process is gone, the PID was reused, or
// its identity could not be verified). Kill refuses to signal it: the PID
// may now belong to an unrelated process.
var ErrStalePID = errors.New("stale pid")

// validatePIDForKill re-checks a stored (pid, identity) pair immediately
// before signalling. An empty stored identity keeps legacy behaviour (the
// PID is signalled as before, and killProcessGroup tolerates an already-dead
// PID). With an identity stored, anything but a verified match — gone,
// reused, or unverifiable — refuses the signal.
func validatePIDForKill(t store.Task) error {
	if t.PID == nil {
		return nil
	}
	pid := *t.PID
	if t.PIDIdentity == "" {
		return nil // legacy row: PID-only behaviour, as before schema v6
	}
	switch store.ClassifyPID(pid, t.PIDIdentity) {
	case store.PIDStatusAlive:
		return nil
	case store.PIDStatusGone:
		return fmt.Errorf("stale pid %d for task %s: process is gone; refusing to signal: %w", pid, t.ID, ErrStalePID)
	case store.PIDStatusMismatch:
		return fmt.Errorf("stale pid %d for task %s: pid was reused by a different process; refusing to signal it: %w", pid, t.ID, ErrStalePID)
	default:
		return fmt.Errorf("stale pid %d for task %s: process identity could not be verified; refusing to signal it: %w", pid, t.ID, ErrStalePID)
	}
}

// Merge runs the merge gate: it requires confirmation, checks conflicts and a
// non-empty diff, then merges. When RefreshBase is true, a checked-out base
// branch is fast-forwarded if git can do so safely; otherwise the ref advances
// and the result carries a warning about the stale checkout.
func (s *Service) Merge(ctx context.Context, args contract.MergeTaskArgs) (contract.MergeTaskResult, error) {
	if !args.Confirm {
		return contract.MergeTaskResult{}, contract.WithDetails(
			contract.Wrap(contract.ErrNeedsConfirmation, "confirm must be true"),
			map[string]any{"task_id": args.TaskID, "confirm": false})
	}
	t, err := s.getTask(ctx, args.TaskID)
	if err != nil {
		return contract.MergeTaskResult{}, err
	}
	if contract.TaskStatus(t.Status) == contract.StatusRunning {
		reason := "task is still running"
		return contract.MergeTaskResult{
			TaskID:     t.ID,
			Branch:     t.Branch,
			BaseBranch: t.BaseBranch,
			Status:     contract.StatusRunning,
			Merged:     false,
			Reason:     &reason,
		}, contract.WithDetails(
			contract.Wrap(contract.ErrInvalidInput, "task %s is still running; wait for it to finish before merging", t.ID),
			map[string]any{"task_id": t.ID, "status": string(contract.StatusRunning)})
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

	// Resolve both tips once: the empty-diff check, merge-tree and the merge
	// commit all reuse this pair instead of each re-resolving the branches.
	pair, err := s.git.ResolveRefPair(ctx, t.BaseBranch, t.Branch)
	if err != nil {
		return contract.MergeTaskResult{}, err
	}

	empty, err := s.git.DiffIsEmpty(ctx, pair)
	if err != nil {
		return contract.MergeTaskResult{}, err
	}
	if empty {
		reason := "no changes to merge"
		return contract.MergeTaskResult{
			TaskID:     t.ID,
			Branch:     t.Branch,
			BaseBranch: t.BaseBranch,
			Status:     contract.TaskStatus(t.Status),
			Merged:     false,
			Reason:     &reason,
		}, contract.WithDetails(
			contract.Wrap(contract.ErrChecksFailed, "task %s has no changes to merge", t.ID),
			map[string]any{"task_id": t.ID, "branch": t.Branch, "base_branch": t.BaseBranch})
	}

	merged, err := s.git.MergeTreeAt(ctx, pair)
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
			}, contract.WithDetails(
				contract.Wrap(contract.ErrConflict, "task %s conflicts with %s: %s", t.ID, t.BaseBranch, reason),
				map[string]any{
					"task_id":     t.ID,
					"branch":      t.Branch,
					"base_branch": t.BaseBranch,
					"conflicts":   merged.Conflicts,
				})
		}
		return contract.MergeTaskResult{}, err
	}

	result, err := s.git.MergeBaseWithTree(ctx, t.BaseBranch, t.Branch, fmt.Sprintf("merge task %s", t.ID), merged.Tree, args.RefreshBase, pair)
	if err != nil {
		return contract.MergeTaskResult{}, err
	}
	_ = s.store.SetStatus(ctx, t.ID, string(contract.StatusMerged), t.Outcome, t.ExitCode, t.Error)
	_ = s.store.AppendEvent(ctx, t.ID, "lifecycle", fmt.Sprintf("merged into %s", t.BaseBranch))
	var warning *string
	switch {
	case result.Warning != nil:
		msg := mergeWarning(t.BaseBranch, result.Warning)
		warning = &msg
	case !args.RefreshBase:
		warning = s.staleBaseWarning(ctx, t.BaseBranch)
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

// staleBaseWarning names a checkout of the base branch that a plain merge left
// behind. Without refresh_base only the base ref advances: a worktree's HEAD is
// a symbolic ref and follows it, while its index and files still show the
// previous commit, so files merged in from the task branch look deleted there.
// WorktreeList is a single git call and already carries each checkout's path and
// branch, so no extra probe is needed.
func (s *Service) staleBaseWarning(ctx context.Context, base string) *string {
	worktrees, err := s.git.WorktreeList(ctx)
	if err != nil {
		return nil
	}
	for _, wt := range worktrees {
		if wt.Bare || wt.Branch != base {
			continue
		}
		msg := fmt.Sprintf("base branch %q is checked out at %s and is now stale; run git pull there (or pass refresh_base)", base, wt.Path)
		return &msg
	}
	return nil
}

// mergeWarning turns a git refresh warning into the human-readable message
// returned by merge_task. It deliberately does not print a shell command: the
// host must decide how to reconcile a checkout with local changes.
func mergeWarning(base string, w *git.MergeWarning) string {
	if w.Stale {
		return fmt.Sprintf("base branch %q advanced, but its checkout at %s could not be fast-forwarded (%s); that checkout still shows the previous commit. Preserve any local changes there and refresh it before continuing.", base, w.Path, w.Detail)
	}
	return fmt.Sprintf("base branch %q was refreshed at %s, but git reported: %s. Verify that checkout before continuing.", base, w.Path, w.Detail)
}

// Kill terminates a launched agent and removes its worktree and branch when
// safe. The two removals are reported independently: WorktreeRemoved and
// BranchDeleted are true when the worktree directory and branch are gone after
// the call (removed by it or already absent), Removed is true only when both
// are true, and Reason explains any refusal or failure. Refusals before
// removal (missing confirmation, stale PID, dirty/unmerged/attached worktree
// without force) return an error. Once removal is allowed, a cleanup failure
// is reported in those fields with status killed rather than as an error: the
// agent is already stopped, and the result is the caller's record of what
// remains on disk.
func (s *Service) Kill(ctx context.Context, args contract.KillTaskArgs) (contract.KillTaskResult, error) {
	if !args.Confirm {
		return contract.KillTaskResult{}, contract.WithDetails(
			contract.Wrap(contract.ErrNeedsConfirmation, "confirm must be true"),
			map[string]any{"task_id": args.TaskID, "confirm": false})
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

	recorded := false
	if t.Status == string(contract.StatusRunning) && t.PID != nil {
		// Never signal a PID whose stored identity no longer matches the
		// process holding it: PIDs are reused, and the current holder may
		// be someone else's process. Force does not override this; it
		// governs worktree/branch removal below, not whom we may signal.
		if err := validatePIDForKill(t); err != nil {
			return contract.KillTaskResult{}, err
		}
		if err := terminatePID(*t.PID); err != nil {
			return contract.KillTaskResult{}, err
		}
		_ = s.store.MarkStatus(ctx, t.ID, string(contract.StatusKilled))
		_ = s.store.AppendEvent(ctx, t.ID, "lifecycle", "killed")
		recorded = true
	}

	var reasons []string
	// With force the cleanliness and unmerged-commit results only feed reasons
	// that are never acted on, so do not pay for the two git calls.
	if !args.Force {
		clean := true
		if _, statErr := os.Stat(t.WorktreePath); statErr == nil {
			clean, err = s.git.InWorktree(t.WorktreePath).IsClean(ctx)
			if err != nil {
				return contract.KillTaskResult{}, err
			}
		}
		// An already-absent branch has no unmerged commits to protect; the
		// deletion step below reports it as deleted truthfully.
		branchExists, err := s.git.BranchExists(ctx, t.Branch)
		if err != nil {
			return contract.KillTaskResult{}, err
		}
		unmerged := 0
		if branchExists {
			unmerged, err = s.git.UnmergedCommits(ctx, t.Branch, t.BaseBranch)
			if err != nil {
				return contract.KillTaskResult{}, err
			}
		}
		if !clean {
			reasons = append(reasons, "worktree has uncommitted changes")
		}
		if unmerged > 0 {
			reasons = append(reasons, fmt.Sprintf("%d unmerged commit(s)", unmerged))
		}
	}
	if t.Mode == string(contract.ModeAttach) {
		reasons = append(reasons, "an attached session may be using the worktree")
	}
	if len(reasons) > 0 && !args.Force {
		reason := strings.Join(reasons, "; ") + "; pass force=true to remove anyway"
		result.Reason = &reason
		result.Status = contract.StatusKilled
		// The refusal's result fields travel in the error details so both MCP
		// and CLI callers see the same truthful record, while the message
		// carries the human refusal reason.
		return result, contract.WithDetails(
			contract.Wrap(contract.ErrDirtyWorktree, "task %s not removed: %s", t.ID, reason),
			map[string]any{
				"task_id":          result.TaskID,
				"status":           string(result.Status),
				"worktree_path":    result.WorktreePath,
				"branch":           result.Branch,
				"removed":          result.Removed,
				"worktree_removed": result.WorktreeRemoved,
				"branch_deleted":   result.BranchDeleted,
				"reason":           reason,
				"reasons":          reasons,
			})
	}

	var problems []string
	if _, statErr := os.Stat(t.WorktreePath); statErr == nil {
		if err := s.git.WorktreeRemove(ctx, t.WorktreePath, args.Force); err != nil {
			problems = append(problems, fmt.Sprintf("remove worktree %s: %v", t.WorktreePath, err))
		} else {
			result.WorktreeRemoved = true
		}
	} else if errors.Is(statErr, os.ErrNotExist) {
		// The directory is already gone, so the worktree is removed; a stale
		// registration may remain and is cleared by the prune below.
		result.WorktreeRemoved = true
	} else {
		problems = append(problems, fmt.Sprintf("inspect worktree %s: %v", t.WorktreePath, statErr))
	}

	// Clear registrations for worktrees whose directory disappeared (including
	// a task worktree removed outside git) before deleting the branch: git
	// refuses to delete a branch checked out in any registered worktree, stale
	// or not.
	pruneErr := s.git.WorktreePrune(ctx)
	if err := s.git.DeleteBranch(ctx, t.Branch, args.Force); err != nil {
		// An already-absent branch is a successful deletion; anything else
		// leaves the branch in place and is reported.
		exists, checkErr := s.git.BranchExists(ctx, t.Branch)
		if checkErr == nil && !exists {
			result.BranchDeleted = true
		} else {
			problems = append(problems, fmt.Sprintf("delete branch %s: %v", t.Branch, err))
			if pruneErr != nil {
				problems = append(problems, fmt.Sprintf("prune worktrees: %v", pruneErr))
			}
		}
	} else {
		result.BranchDeleted = true
	}
	result.Removed = result.WorktreeRemoved && result.BranchDeleted
	if len(problems) > 0 {
		reason := strings.Join(problems, "; ")
		result.Reason = &reason
	}
	result.Status = contract.StatusKilled
	_ = s.store.SetStatus(ctx, t.ID, string(contract.StatusKilled), string(contract.OutcomeKilled), nil, nil)
	if !recorded {
		_ = s.store.AppendEvent(ctx, t.ID, "lifecycle", "killed")
	}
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
