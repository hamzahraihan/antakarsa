package worktree

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrEscapesRoot means a resolved path is not inside the root it must stay in.
var ErrEscapesRoot = errors.New("path escapes the chosen root")

// DefaultRoot is the directory, relative to the repository root, that holds
// task worktrees by default.
const DefaultRoot = ".ak"

// PathFor returns the worktree path for a slug under root.
func PathFor(root, slug string) string {
	return filepath.Join(root, "worktree-"+slug)
}

// Allocate picks the first free worktree path for slug under root, adding a
// numeric suffix when the name is taken. It never reuses an existing directory.
func Allocate(root, slug string) (string, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resolve worktree root: %w", err)
	}
	for i := 1; i <= 1000; i++ {
		candidateSlug := slug
		if i > 1 {
			candidateSlug = fmt.Sprintf("%s-%d", slug, i)
		}
		candidate := PathFor(absRoot, candidateSlug)
		_, statErr := os.Lstat(candidate)
		if errors.Is(statErr, os.ErrNotExist) {
			if err := EnsureInside(absRoot, candidate); err != nil {
				return "", err
			}
			return candidate, nil
		}
		if statErr != nil {
			return "", fmt.Errorf("stat %s: %w", candidate, statErr)
		}
	}
	return "", fmt.Errorf("no free worktree name for slug %q under %s", slug, absRoot)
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
