// Package prune safely reclaims what the health scan reports: orphan worktree
// directories, stale git worktree registrations and attached tasks whose
// worktree is gone. Dry-run is the default; Apply performs the removals.
package prune

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/git"
	"github.com/hamzahraihan/antakarsa/internal/health"
	"github.com/hamzahraihan/antakarsa/internal/store"
)

// Options configure one prune run.
type Options struct {
	// RepoRoot is the repository to prune. Relative paths resolve against the
	// process working directory.
	RepoRoot string
	// WorktreeRoot is the configured fallback worktree root
	// (ANTAKARSA_WORKTREE_ROOT or the config file's worktree_root), if any;
	// the same selection doctor uses.
	WorktreeRoot string
	// DBPath overrides the task database location; empty means
	// health.DefaultDBPath(RepoRoot).
	DBPath string
	// Now overrides the clock for age calculations; zero means time.Now().
	Now time.Time
	// Apply performs the removals. False is dry-run: nothing on disk, in git
	// or in the task store is changed.
	Apply bool
	// Force allows removing dirty or unmerged orphan worktrees.
	Force bool
	// OlderThan, when positive, restricts stale attached-task reclamation to
	// tasks at least this old. Zero (the default) means no age limit.
	OlderThan time.Duration
}

// Action values reported per candidate, mirrored by schemas/prune.json.
const (
	ActionWouldRemove  = "would_remove"
	ActionWouldRefuse  = "would_refuse"
	ActionRemoved      = "removed"
	ActionRefused      = "refused"
	ActionFailed       = "failed"
	ActionWouldPrune   = "would_prune"
	ActionPruned       = "pruned"
	ActionWouldReclaim = "would_reclaim"
	ActionReclaimed    = "reclaimed"
	ActionSkipped      = "skipped"
)

// Run selects candidates with the same health.Collect scan doctor uses and,
// when Apply is set, performs each safe action. It returns a truthful per-item
// result; per-item refusals and failures are recorded in the result actions,
// while validation and unsafe-to-start conditions (unreadable store warnings,
// invalid options) are returned as errors.
func Run(ctx context.Context, opts Options) (contract.PruneResult, error) {
	if strings.TrimSpace(opts.RepoRoot) == "" {
		return contract.PruneResult{}, contract.Wrap(contract.ErrInvalidInput, "repo root is required")
	}
	if opts.OlderThan < 0 {
		return contract.PruneResult{}, contract.Wrap(contract.ErrInvalidInput, "older-than must not be negative")
	}
	repoRoot, err := filepath.Abs(opts.RepoRoot)
	if err != nil {
		return contract.PruneResult{}, contract.Wrap(contract.ErrInvalidInput, "resolve repo root: %v", err)
	}
	repoRoot = filepath.Clean(repoRoot)
	if info, statErr := os.Stat(repoRoot); statErr != nil {
		return contract.PruneResult{}, contract.Wrap(contract.ErrInvalidInput, "repository %s: %v", repoRoot, statErr)
	} else if !info.IsDir() {
		return contract.PruneResult{}, contract.Wrap(contract.ErrInvalidInput, "repository %s is not a directory", repoRoot)
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	result := contract.PruneResult{
		DryRun:             !opts.Apply,
		Applied:            opts.Apply,
		Force:              opts.Force,
		OrphanWorktrees:    []contract.PruneOrphanWorktree{},
		StaleRegistrations: []contract.PruneStaleRegistration{},
		StaleAttachedTasks: []contract.PruneStaleAttachedTask{},
	}
	if opts.OlderThan > 0 {
		seconds := int64((opts.OlderThan + time.Second - 1) / time.Second)
		result.OlderThanSeconds = &seconds
	}

	scan := health.Collect(ctx, health.Options{
		RepoRoot:     repoRoot,
		WorktreeRoot: opts.WorktreeRoot,
		DBPath:       opts.DBPath,
		Now:          now,
	})
	result.Warnings = scan.Warnings
	if opts.Apply && len(scan.Warnings) > 0 {
		// Never delete based on a partial scan: for example an unreadable
		// store would make every recorded worktree look unreferenced.
		return result, fmt.Errorf("prune refused: health scan reported warnings: %s", strings.Join(scan.Warnings, "; "))
	}

	gitClient := git.New(repoRoot)
	worktrees, _ := gitClient.WorktreeList(ctx)
	registered := make(map[string]git.Worktree, len(worktrees))
	for _, wt := range worktrees {
		registered[pathKey(wt.Path)] = wt
	}
	base := resolveBaseBranch(ctx, gitClient)

	pruneOrphans(ctx, repoRoot, scan.OrphanWorktrees, registered, base, gitClient, opts, &result)
	pruneRegistrations(ctx, scan.StaleRegistrations, gitClient, opts, &result)
	if err := pruneAttached(ctx, repoRoot, scan.StaleAttachedTasks, opts, now, &result); err != nil {
		return result, err
	}
	return result, nil
}

// resolveBaseBranch picks the branch unmerged-orphan checks compare against:
// the repository's checked-out branch, else main, else master. Empty means no
// base could be resolved; checks requiring it refuse safely.
func resolveBaseBranch(ctx context.Context, gc *git.Client) string {
	if branch, err := gc.CurrentBranch(ctx); err == nil && branch != "" {
		return branch
	}
	for _, candidate := range []string{"main", "master"} {
		if exists, err := gc.BranchExists(ctx, candidate); err == nil && exists {
			return candidate
		}
	}
	return ""
}

func pruneOrphans(ctx context.Context, repoRoot string, candidates []health.OrphanWorktree, registered map[string]git.Worktree, base string, gc *git.Client, opts Options, result *contract.PruneResult) {
	for _, candidate := range candidates {
		entry := contract.PruneOrphanWorktree{
			Path: candidate.Path,
			Name: candidate.Name,
			Root: candidate.Root,
		}
		key := pathKey(candidate.Path)
		wt, isRegistered := registered[key]
		hasGit := false
		if _, err := os.Lstat(filepath.Join(candidate.Path, ".git")); err == nil {
			hasGit = true
		}
		isWorktree := isRegistered || hasGit
		var reasons []string
		if !opts.Force {
			if isWorktree {
				clean, err := gc.InWorktree(candidate.Path).IsCleanReadOnly(ctx)
				if err != nil {
					reasons = append(reasons, fmt.Sprintf("cannot check worktree status: %v", err))
				} else if !clean {
					reasons = append(reasons, "worktree has uncommitted changes")
				}
				if isRegistered && wt.Branch != "" {
					if exists, err := gc.BranchExists(ctx, wt.Branch); err != nil {
						reasons = append(reasons, fmt.Sprintf("cannot check branch %s: %v", wt.Branch, err))
					} else if exists {
						if base == "" {
							reasons = append(reasons, "cannot determine base branch for unmerged check")
						} else if unmerged, err := gc.UnmergedCommits(ctx, wt.Branch, base); err != nil {
							reasons = append(reasons, fmt.Sprintf("cannot check unmerged commits for %s: %v", wt.Branch, err))
						} else if unmerged > 0 {
							reasons = append(reasons, fmt.Sprintf("%d unmerged commit(s)", unmerged))
						}
					}
				}
			} else {
				// A plain directory under a known root (no git worktree): only
				// remove it without force when it is empty.
				if entries, err := os.ReadDir(candidate.Path); err != nil {
					reasons = append(reasons, fmt.Sprintf("cannot read directory: %v", err))
				} else if len(entries) > 0 {
					reasons = append(reasons, "directory is not an empty worktree")
				}
			}
		}
		if len(reasons) > 0 && !opts.Force {
			reason := strings.Join(reasons, "; ") + "; pass --force to remove"
			entry.Reason = &reason
			if opts.Apply {
				entry.Action = ActionRefused
			} else {
				entry.Action = ActionWouldRefuse
			}
			result.OrphanWorktrees = append(result.OrphanWorktrees, entry)
			continue
		}
		if !opts.Apply {
			entry.Action = ActionWouldRemove
			result.OrphanWorktrees = append(result.OrphanWorktrees, entry)
			continue
		}
		var removeErr error
		if isRegistered || hasGit {
			removeErr = gc.WorktreeRemove(ctx, candidate.Path, opts.Force)
		} else {
			removeErr = os.RemoveAll(candidate.Path)
		}
		if removeErr != nil {
			reason := removeErr.Error()
			entry.Action = ActionFailed
			entry.Reason = &reason
		} else {
			entry.Action = ActionRemoved
		}
		result.OrphanWorktrees = append(result.OrphanWorktrees, entry)
	}
}

func pruneRegistrations(ctx context.Context, candidates []health.StaleRegistration, gc *git.Client, opts Options, result *contract.PruneResult) {
	if len(candidates) == 0 {
		return
	}
	var pruneErr error
	if opts.Apply {
		pruneErr = gc.WorktreePrune(ctx)
	}
	for _, candidate := range candidates {
		entry := contract.PruneStaleRegistration{
			Path:   candidate.Path,
			Branch: candidate.Branch,
		}
		if !opts.Apply {
			entry.Action = ActionWouldPrune
		} else if pruneErr != nil {
			reason := pruneErr.Error()
			entry.Action = ActionFailed
			entry.Reason = &reason
		} else {
			entry.Action = ActionPruned
		}
		result.StaleRegistrations = append(result.StaleRegistrations, entry)
	}
}

func pruneAttached(ctx context.Context, repoRoot string, candidates []health.StaleAttachedTask, opts Options, now time.Time, result *contract.PruneResult) error {
	if len(candidates) == 0 {
		return nil
	}
	var st *store.Store
	defer func() {
		if st != nil {
			_ = st.Close()
		}
	}()
	dbPath := opts.DBPath
	if strings.TrimSpace(dbPath) == "" {
		dbPath = health.DefaultDBPath(repoRoot)
	} else if !filepath.IsAbs(dbPath) {
		dbPath = filepath.Join(repoRoot, dbPath)
	}
	openStore := func() error {
		if st != nil {
			return nil
		}
		if _, err := os.Stat(dbPath); err != nil {
			return fmt.Errorf("task store %s: %w", dbPath, err)
		}
		opened, err := store.Open(ctx, dbPath)
		if err != nil {
			return err
		}
		st = opened
		return nil
	}

	for _, candidate := range candidates {
		entry := contract.PruneStaleAttachedTask{
			TaskID:         candidate.TaskID,
			Name:           candidate.Name,
			WorktreePath:   candidate.WorktreePath,
			WorktreeExists: candidate.WorktreeExists,
			Branch:         candidate.Branch,
			BranchExists:   candidate.BranchExists,
			BranchMerged:   candidate.BranchMerged,
			AgeSeconds:     candidate.AgeSeconds,
			CreatedAt:      candidate.CreatedAt,
		}
		if candidate.WorktreeExists {
			reason := "worktree still exists; prune never expires an attached task whose worktree is present"
			entry.Action = ActionSkipped
			entry.Reason = &reason
			result.StaleAttachedTasks = append(result.StaleAttachedTasks, entry)
			continue
		}
		if opts.OlderThan > 0 && time.Duration(candidate.AgeSeconds)*time.Second < opts.OlderThan {
			reason := fmt.Sprintf("age %ds is below the older-than threshold %s", candidate.AgeSeconds, opts.OlderThan)
			entry.Action = ActionSkipped
			entry.Reason = &reason
			result.StaleAttachedTasks = append(result.StaleAttachedTasks, entry)
			continue
		}
		if !opts.Apply {
			entry.Action = ActionWouldReclaim
			result.StaleAttachedTasks = append(result.StaleAttachedTasks, entry)
			continue
		}
		if err := openStore(); err != nil {
			reason := err.Error()
			entry.Action = ActionFailed
			entry.Reason = &reason
			result.StaleAttachedTasks = append(result.StaleAttachedTasks, entry)
			continue
		}
		// Re-check immediately before mutating: the task must still be
		// attached and its worktree must still be missing.
		current, err := st.Get(ctx, candidate.TaskID)
		if err != nil {
			reason := err.Error()
			entry.Action = ActionFailed
			entry.Reason = &reason
			result.StaleAttachedTasks = append(result.StaleAttachedTasks, entry)
			continue
		}
		if current.Status != string(contract.StatusAttached) {
			reason := fmt.Sprintf("task status changed to %s", current.Status)
			entry.Action = ActionSkipped
			entry.Reason = &reason
			result.StaleAttachedTasks = append(result.StaleAttachedTasks, entry)
			continue
		}
		if info, statErr := os.Stat(current.WorktreePath); statErr == nil && info.IsDir() {
			reason := "worktree exists now; leaving the attached task untouched"
			entry.Action = ActionSkipped
			entry.Reason = &reason
			result.StaleAttachedTasks = append(result.StaleAttachedTasks, entry)
			continue
		}
		if err := st.SetStatus(ctx, current.ID, string(contract.StatusKilled), string(contract.OutcomeKilled), nil, nil); err != nil {
			reason := err.Error()
			entry.Action = ActionFailed
			entry.Reason = &reason
			result.StaleAttachedTasks = append(result.StaleAttachedTasks, entry)
			continue
		}
		if err := st.AppendEvent(ctx, current.ID, "lifecycle", "killed"); err != nil {
			reason := "status set to killed but appending the lifecycle event failed: " + err.Error()
			entry.Action = ActionFailed
			entry.Reason = &reason
			result.StaleAttachedTasks = append(result.StaleAttachedTasks, entry)
			continue
		}
		entry.Action = ActionReclaimed
		result.StaleAttachedTasks = append(result.StaleAttachedTasks, entry)
	}
	return nil
}

// Problems lists the refusals and failures in a result (for the CLI's non-zero
// exit on apply and its stderr summary). Empty means everything succeeded or
// dry-run reported cleanly.
func Problems(result contract.PruneResult) []string {
	var problems []string
	for _, o := range result.OrphanWorktrees {
		if o.Action == ActionRefused || o.Action == ActionFailed {
			problems = append(problems, fmt.Sprintf("orphan %s: %s%s", o.Path, o.Action, reasonSuffix(o.Reason)))
		}
	}
	for _, s := range result.StaleRegistrations {
		if s.Action == ActionFailed {
			problems = append(problems, fmt.Sprintf("stale registration %s: failed%s", s.Path, reasonSuffix(s.Reason)))
		}
	}
	for _, t := range result.StaleAttachedTasks {
		if t.Action == ActionFailed {
			problems = append(problems, fmt.Sprintf("attached task %s: failed%s", t.TaskID, reasonSuffix(t.Reason)))
		}
	}
	return problems
}

func reasonSuffix(reason *string) string {
	if reason == nil || *reason == "" {
		return ""
	}
	return ": " + *reason
}

// Text renders a prune result as stable key=value lines for humans.
func Text(result contract.PruneResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "dry_run=%t applied=%t force=%t\n", result.DryRun, result.Applied, result.Force)
	if result.OlderThanSeconds == nil {
		b.WriteString("older_than_seconds=none\n")
	} else {
		fmt.Fprintf(&b, "older_than_seconds=%d\n", *result.OlderThanSeconds)
	}
	fmt.Fprintf(&b, "orphan_worktrees=%d\n", len(result.OrphanWorktrees))
	for _, o := range result.OrphanWorktrees {
		fmt.Fprintf(&b, "orphan_worktree path=%s root=%s action=%s", o.Path, o.Root, o.Action)
		if o.Reason != nil {
			fmt.Fprintf(&b, " reason=%q", *o.Reason)
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "stale_registrations=%d\n", len(result.StaleRegistrations))
	for _, s := range result.StaleRegistrations {
		fmt.Fprintf(&b, "stale_registration path=%s branch=%s action=%s", s.Path, s.Branch, s.Action)
		if s.Reason != nil {
			fmt.Fprintf(&b, " reason=%q", *s.Reason)
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "stale_attached_tasks=%d\n", len(result.StaleAttachedTasks))
	for _, t := range result.StaleAttachedTasks {
		fmt.Fprintf(&b, "stale_attached_task task_id=%s name=%s age_seconds=%d worktree_exists=%t branch_exists=%t branch_merged=%t action=%s",
			t.TaskID, t.Name, t.AgeSeconds, t.WorktreeExists, t.BranchExists, t.BranchMerged, t.Action)
		if t.Reason != nil {
			fmt.Fprintf(&b, " reason=%q", *t.Reason)
		}
		b.WriteString("\n")
	}
	for _, warning := range result.Warnings {
		fmt.Fprintf(&b, "warning=%q\n", warning)
	}
	return b.String()
}

// pathKey mirrors the health package's path identity normalisation.
func pathKey(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	abs = filepath.Clean(abs)
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved)
	}
	return abs
}
