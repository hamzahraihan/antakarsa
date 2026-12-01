package git

import (
	"context"
	"fmt"
	"strings"
)

// MergeResult describes a completed merge.
type MergeResult struct {
	// Commit is the merge commit that was written.
	Commit string
	// Tree is the tree object the commit points at.
	Tree string
	// Base is the base branch ref that was advanced.
	Base string
	// Branch is the task branch that was merged in.
	Branch string
	// Warning explains why a checked-out base worktree was not refreshed. It is
	// empty when the merge was clean or the base was not checked out.
	Warning string
}

// MergeNoWorktree merges branch into base. It computes the merged tree with
// `git merge-tree --write-tree` and writes a merge commit with `git commit-tree`,
// so a conflict is reported as ErrMergeConflict before any ref is touched.
//
// When base is checked out in a worktree, the checkout is fast-forwarded to the
// merge commit so its index and files do not stay behind the advanced ref. Git
// refuses the fast-forward when local changes would be overwritten; in that case
// only refs/heads/<base> is advanced with a compare-and-swap `git update-ref`,
// and Warning tells the caller that the checkout is stale.
func (c *Client) MergeNoWorktree(ctx context.Context, base, branch, message string) (MergeResult, error) {
	baseCommit, err := c.ResolveRef(ctx, "refs/heads/"+base)
	if err != nil {
		return MergeResult{}, fmt.Errorf("resolve base branch %q: %w", base, err)
	}
	branchCommit, err := c.ResolveRef(ctx, "refs/heads/"+branch)
	if err != nil {
		return MergeResult{}, fmt.Errorf("resolve task branch %q: %w", branch, err)
	}

	merged, err := c.MergeTree(ctx, base, branch)
	if err != nil {
		return MergeResult{}, err
	}
	if merged.Tree == "" {
		return MergeResult{}, fmt.Errorf("merge-tree returned no tree for %s and %s", base, branch)
	}

	commit, err := c.CommitTree(ctx, merged.Tree, []string{baseCommit, branchCommit}, message)
	if err != nil {
		return MergeResult{}, err
	}

	result := MergeResult{
		Commit: commit,
		Tree:   merged.Tree,
		Base:   base,
		Branch: branch,
	}

	// A checked-out base branch has an index and a working tree that would
	// otherwise keep pointing at the old commit. Fast-forward the checkout first
	// so the ref, index and files move together. Git preserves unrelated local
	// changes and refuses when the merge would overwrite them.
	if wt, checkedOut, err := c.worktreeForBranch(ctx, base); err != nil {
		return MergeResult{}, err
	} else if checkedOut && !wt.Bare {
		if ffErr := c.InWorktree(wt.Path).MergeFastForwardOnly(ctx, commit); ffErr == nil {
			return result, nil
		} else {
			now, resolveErr := c.ResolveRef(ctx, "refs/heads/"+base)
			if resolveErr != nil {
				return MergeResult{}, fmt.Errorf("verify base branch %q after fast-forward: %w", base, resolveErr)
			}
			switch now {
			case commit:
				// The ref moved even though git reported an error; the checkout is
				// consistent with it, so report success and keep the detail.
				result.Warning = fmt.Sprintf("base branch %q was refreshed at %s, but git reported: %v", base, wt.Path, ffErr)
				return result, nil
			case baseCommit:
				result.Warning = fmt.Sprintf("base branch %q advanced, but its checkout at %s could not be fast-forwarded (%v); that checkout still shows the previous commit. After preserving any local changes there, refresh it with `git -C %s reset --hard %s`.",
					base, wt.Path, ffErr, wt.Path, commit)
			default:
				return MergeResult{}, fmt.Errorf("base branch %q moved while merging (%s -> %s): %w", base, baseCommit, now, ffErr)
			}
		}
	}

	// Compare-and-swap: only move the base branch if it still points where we
	// think it does. This refuses to clobber a concurrent update.
	if err := c.UpdateRef(ctx, "refs/heads/"+base, commit, baseCommit); err != nil {
		return MergeResult{}, err
	}

	return result, nil
}

// worktreeForBranch returns the worktree that has branch checked out.
func (c *Client) worktreeForBranch(ctx context.Context, branch string) (Worktree, bool, error) {
	worktrees, err := c.WorktreeList(ctx)
	if err != nil {
		return Worktree{}, false, err
	}
	for _, wt := range worktrees {
		if wt.Branch == branch {
			return wt, true, nil
		}
	}
	return Worktree{}, false, nil
}

// CommitTree writes a commit object for tree with the given parents.
func (c *Client) CommitTree(ctx context.Context, tree string, parents []string, message string) (string, error) {
	args := []string{"commit-tree", tree}
	for _, parent := range parents {
		args = append(args, "-p", parent)
	}
	args = append(args, "-m", message)
	out, err := c.run(ctx, args...)
	if err != nil {
		return "", fmt.Errorf("git commit-tree: %w", err)
	}
	commit := strings.TrimSpace(out)
	if commit == "" {
		return "", fmt.Errorf("git commit-tree returned no commit")
	}
	return commit, nil
}

// UpdateRef moves ref to newValue, but only if it currently points at
// oldValue. An empty oldValue skips the check (create-only).
func (c *Client) UpdateRef(ctx context.Context, ref, newValue, oldValue string) error {
	args := []string{"update-ref", ref, newValue}
	if oldValue != "" {
		args = append(args, oldValue)
	}
	if _, err := c.run(ctx, args...); err != nil {
		return fmt.Errorf("git update-ref %s: %w", ref, err)
	}
	return nil
}

// DeleteBranch removes a local branch. It refuses to delete a branch that is
// checked out in any worktree.
func (c *Client) DeleteBranch(ctx context.Context, branch string, force bool) error {
	flag := "-d"
	if force {
		flag = "-D"
	}
	_, err := c.run(ctx, "branch", flag, "--", branch)
	return err
}

// SetIdentity configures the local commit identity used by the test harness and
// by Antakarsa's own commit step when the repository has none.
func (c *Client) SetIdentity(ctx context.Context, name, email string) error {
	if _, err := c.run(ctx, "config", "user.name", name); err != nil {
		return err
	}
	_, err := c.run(ctx, "config", "user.email", email)
	return err
}

// IsBranchCheckedOut reports whether branch is checked out in any worktree.
func (c *Client) IsBranchCheckedOut(ctx context.Context, branch string) (bool, error) {
	_, checkedOut, err := c.worktreeForBranch(ctx, branch)
	return checkedOut, err
}
