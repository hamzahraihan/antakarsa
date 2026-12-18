package git

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// MergeWarning describes a problem refreshing the checked-out base branch.
// It is returned only when the caller asked to refresh and the checkout could
// not be left in a clean state.
type MergeWarning struct {
	// Path is the resolved base checkout.
	Path string
	// Stale reports that only the base ref advanced; the checkout still shows
	// the previous commit.
	Stale bool
	// Detail is git's report, when it produced one.
	Detail string
}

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
	// Warning is set only when RefreshBase was requested and the base checkout
	// could not be refreshed cleanly.
	Warning *MergeWarning
}

// RefPair is one resolved base/task-branch pair: the commit hashes the two
// branch names pointed at when they were resolved together. Threading it
// through the merge gate keeps one resolution per merge instead of one per
// step, so the diff, merge-tree and commit all see the same tips.
type RefPair struct {
	Base   string
	Branch string
}

// ResolveRefPair resolves base and branch in a single rev-parse process. Both
// names are fully qualified, so an unrelated ref with the same short name can
// never be picked. A missing branch fails the whole call and the partial output
// rev-parse may have printed is discarded.
func (c *Client) ResolveRefPair(ctx context.Context, base, branch string) (RefPair, error) {
	out, err := c.run(ctx, "rev-parse",
		"refs/heads/"+base+"^{commit}", "refs/heads/"+branch+"^{commit}")
	if err != nil {
		return RefPair{}, err
	}
	lines := splitLines(out)
	if len(lines) != 2 {
		return RefPair{}, fmt.Errorf("git rev-parse returned %d commits for %q and %q, want 2", len(lines), base, branch)
	}
	return RefPair{Base: lines[0], Branch: lines[1]}, nil
}

// MergeBase merges branch into base. It computes the merged tree with
// `git merge-tree --write-tree` and writes a merge commit with `git commit-tree`,
// so a conflict is reported as ErrMergeConflict before any ref is touched.
//
// With refresh false it advances refs/heads/<base> with a compare-and-swap
// `git update-ref` and never touches a working tree. With refresh true it first
// fast-forwards the worktree that has base checked out, so the ref, index and
// files move together. Git refuses that fast-forward when local changes would
// be overwritten; in that case only the base ref is advanced and Warning tells
// the caller that the checkout is stale.
func (c *Client) MergeBase(ctx context.Context, base, branch, message string, refresh bool) (MergeResult, error) {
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
	return c.mergeBase(ctx, base, branch, message, refresh, baseCommit, branchCommit, merged.Tree)
}

// MergeBaseWithTree is MergeBase with the merged tree supplied by the caller,
// so a caller that already ran MergeTree (the merge gate) does not pay for a
// second merge-tree run. tree must be MergeTreeResult.Tree for the current
// tips of base and branch; it is not recomputed or revalidated here.
//
// pair, when set, carries tips the caller already resolved (ResolveRefPair or
// MergeTreeAt), so this merge does not spawn two more rev-parse processes. The
// zero value resolves them here. The base tip is still used as the
// compare-and-swap old value of update-ref, so a base that moved since pair was
// resolved makes the merge fail rather than overwrite it.
func (c *Client) MergeBaseWithTree(ctx context.Context, base, branch, message, tree string, refresh bool, pair RefPair) (MergeResult, error) {
	if pair.Base == "" || pair.Branch == "" {
		resolved, err := c.ResolveRefPair(ctx, base, branch)
		if err != nil {
			return MergeResult{}, fmt.Errorf("resolve %q and %q: %w", base, branch, err)
		}
		pair = resolved
	}
	return c.mergeBase(ctx, base, branch, message, refresh, pair.Base, pair.Branch, tree)
}

func (c *Client) mergeBase(ctx context.Context, base, branch, message string, refresh bool, baseCommit, branchCommit, tree string) (MergeResult, error) {
	if tree == "" {
		return MergeResult{}, fmt.Errorf("merge-tree returned no tree for %s and %s", base, branch)
	}

	commit, err := c.CommitTree(ctx, tree, []string{baseCommit, branchCommit}, message)
	if err != nil {
		return MergeResult{}, err
	}

	result := MergeResult{
		Commit: commit,
		Tree:   tree,
		Base:   base,
		Branch: branch,
	}
	if !refresh {
		if err := c.UpdateRef(ctx, "refs/heads/"+base, commit, baseCommit); err != nil {
			return MergeResult{}, err
		}
		return result, nil
	}

	warning, err := c.refreshCheckedOutBase(ctx, base, baseCommit, commit)
	if err != nil {
		return MergeResult{}, err
	}
	result.Warning = warning
	return result, nil
}

// refreshCheckedOutBase fast-forwards the worktree that has base checked out.
// It returns a warning when git refused the fast-forward, and nil when the base
// is not checked out. The base ref is advanced with a compare-and-swap when the
// checkout cannot be refreshed, so a concurrent move is still refused.
func (c *Client) refreshCheckedOutBase(ctx context.Context, base, baseCommit, commit string) (*MergeWarning, error) {
	wt, checkedOut, err := c.worktreeForBranch(ctx, base)
	if err != nil {
		return nil, err
	}
	if !checkedOut || wt.Bare {
		if err := c.UpdateRef(ctx, "refs/heads/"+base, commit, baseCommit); err != nil {
			return nil, err
		}
		return nil, nil
	}

	path, err := resolveWorktreeDir(wt.Path)
	if err != nil {
		return nil, err
	}
	if err := c.requireRef(ctx, base, baseCommit); err != nil {
		return nil, err
	}

	now, ffErr, resolveErr := c.InWorktree(path).MergeFastForwardOnlyWithRef(ctx, commit)
	if resolveErr != nil {
		return nil, fmt.Errorf("verify base branch %q after fast-forward: %w", base, resolveErr)
	}
	switch {
	case ffErr == nil && now == commit:
		return nil, nil
	case ffErr == nil:
		return nil, fmt.Errorf("base branch %q is at %s after fast-forward, want %s", base, now, commit)
	case now == commit:
		// Git moved the ref but reported an error. The checkout is consistent
		// with the ref, so keep the detail without calling it stale.
		return &MergeWarning{Path: path, Detail: ffErr.Error()}, nil
	case now == baseCommit:
		// Git refused to touch the checkout. Advance the ref and tell the caller
		// that the checkout still shows the previous commit.
		if err := c.UpdateRef(ctx, "refs/heads/"+base, commit, baseCommit); err != nil {
			return nil, err
		}
		return &MergeWarning{Path: path, Stale: true, Detail: ffErr.Error()}, nil
	default:
		return nil, fmt.Errorf("base branch %q moved while merging (%s -> %s): %w", base, baseCommit, now, ffErr)
	}
}

// requireRef verifies that branch still points at want before a merge writes
// into the worktree that has it checked out.
func (c *Client) requireRef(ctx context.Context, branch, want string) error {
	now, err := c.ResolveRef(ctx, "refs/heads/"+branch)
	if err != nil {
		return fmt.Errorf("resolve base branch %q: %w", branch, err)
	}
	if now != want {
		return fmt.Errorf("base branch %q moved from %s to %s while merging", branch, want, now)
	}
	return nil
}

// resolveWorktreeDir resolves the checkout path with symlinks evaluated and
// verifies that it is an existing directory before git writes into it. The
// path comes from git worktree list, and the checkout itself is the root that
// must contain the write.
func resolveWorktreeDir(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve worktree path %s: %w", path, err)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("resolve worktree path %s: %w", path, err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("stat worktree %s: %w", resolved, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("worktree path %s is not a directory", resolved)
	}
	// git worktree list is the source of this path. Verify the root itself
	// before writing into it: a worktree has a .git file or directory, and the
	// merge must not run in an arbitrary directory.
	if _, err := os.Stat(filepath.Join(resolved, ".git")); err != nil {
		return "", fmt.Errorf("worktree %s has no .git entry: %w", resolved, err)
	}
	return resolved, nil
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
