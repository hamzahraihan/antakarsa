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
}

// MergeNoWorktree merges branch into base without checking out, resetting or
// cleaning any working tree. It computes the merged tree with
// `git merge-tree --write-tree`, writes a merge commit with `git commit-tree`
// and advances refs/heads/<base> with a compare-and-swap `git update-ref`.
//
// This is the only merge path Antakarsa uses, so a task operation can never
// disturb the user's main working tree. A conflict is reported as
// ErrMergeConflict before any ref is touched.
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

	// Compare-and-swap: only move the base branch if it still points where we
	// think it does. This refuses to clobber a concurrent update.
	if err := c.UpdateRef(ctx, "refs/heads/"+base, commit, baseCommit); err != nil {
		return MergeResult{}, err
	}

	return MergeResult{
		Commit: commit,
		Tree:   merged.Tree,
		Base:   base,
		Branch: branch,
	}, nil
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
	worktrees, err := c.WorktreeList(ctx)
	if err != nil {
		return false, err
	}
	for _, wt := range worktrees {
		if wt.Branch == branch {
			return true, nil
		}
	}
	return false, nil
}
