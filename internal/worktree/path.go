package worktree

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrEscapesRoot means a resolved path is not inside the root it must stay in.
var ErrEscapesRoot = errors.New("path escapes the chosen root")

// ErrNoFreeName means every numeric suffix up to the allocation bound is
// already taken.
var ErrNoFreeName = errors.New("no free worktree name")

// DefaultRoot is the directory, relative to the repository root, that holds
// task worktrees by default.
const DefaultRoot = ".ak"

// BranchPrefix is the branch-name prefix used for task branches.
const BranchPrefix = "ak/"

// BranchChecker reports whether a local branch exists. *git.Client satisfies
// it.
type BranchChecker interface {
	BranchExists(ctx context.Context, branch string) (bool, error)
}

// Candidate is one considered worktree slug: the path and branch it would
// use and whether either is already taken.
type Candidate struct {
	Slug         string
	Path         string
	Branch       string
	PathExists   bool
	BranchExists bool
}

// Taken reports whether the candidate's path or branch already exists.
func (c Candidate) Taken() bool { return c.PathExists || c.BranchExists }

// PathFor returns the worktree path for a slug under root.
func PathFor(root, slug string) string {
	return filepath.Join(root, "worktree-"+slug)
}

// Inspect resolves slug under root and checks whether its worktree path or
// branch is already taken. Nothing is created.
func Inspect(ctx context.Context, root, slug string, branches BranchChecker) (Candidate, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return Candidate{}, fmt.Errorf("resolve worktree root: %w", err)
	}
	return inspect(ctx, absRoot, slug, branches)
}

func inspect(ctx context.Context, absRoot, slug string, branches BranchChecker) (Candidate, error) {
	path := PathFor(absRoot, slug)
	if err := EnsureInside(absRoot, path); err != nil {
		return Candidate{}, err
	}
	pathExists := false
	if _, statErr := os.Lstat(path); statErr == nil {
		pathExists = true
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return Candidate{}, fmt.Errorf("stat %s: %w", path, statErr)
	}
	branch := BranchPrefix + slug
	branchExists := false
	if branches != nil {
		exists, err := branches.BranchExists(ctx, branch)
		if err != nil {
			return Candidate{}, err
		}
		branchExists = exists
	}
	return Candidate{
		Slug:         slug,
		Path:         path,
		Branch:       branch,
		PathExists:   pathExists,
		BranchExists: branchExists,
	}, nil
}

// AllocateSuffix picks the first free worktree candidate for slug under root,
// adding a numeric suffix (slug-2, slug-3, ...) until both the path and branch
// are free. It never reuses an existing directory or branch.
func AllocateSuffix(ctx context.Context, root, slug string, branches BranchChecker) (Candidate, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return Candidate{}, fmt.Errorf("resolve worktree root: %w", err)
	}
	for i := 1; i <= 1000; i++ {
		candidateSlug := slug
		if i > 1 {
			candidateSlug = fmt.Sprintf("%s-%d", slug, i)
		}
		candidate, err := inspect(ctx, absRoot, candidateSlug, branches)
		if err != nil {
			return Candidate{}, err
		}
		if !candidate.Taken() {
			return candidate, nil
		}
	}
	return Candidate{}, fmt.Errorf("%w for slug %q under %s", ErrNoFreeName, slug, absRoot)
}

// EnsureInside verifies that target resolves to a path inside root. Both sides
// are resolved with symlinks evaluated, so a symlinked component cannot be used
// to escape. The target need not exist yet: the longest existing ancestor is
// resolved and the remaining components are appended.
func EnsureInside(root, target string) error {
	resolvedRoot, err := resolvePath(root)
	if err != nil {
		return fmt.Errorf("resolve root %s: %w", root, err)
	}
	resolvedTarget, err := resolvePath(target)
	if err != nil {
		return fmt.Errorf("resolve target %s: %w", target, err)
	}
	rel, err := filepath.Rel(resolvedRoot, resolvedTarget)
	if err != nil {
		return fmt.Errorf("%w: %s is not relative to %s", ErrEscapesRoot, resolvedTarget, resolvedRoot)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("%w: %s is outside %s", ErrEscapesRoot, resolvedTarget, resolvedRoot)
	}
	return nil
}

// resolvePath resolves symlinks in the longest existing prefix of path and
// appends the still-missing components unchanged. It lets containment be
// checked before a directory is created.
func resolvePath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)

	var missing []string
	current := abs
	for {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return filepath.Clean(resolved), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return abs, nil
		}
		missing = append(missing, filepath.Base(current))
		current = parent
	}
}
