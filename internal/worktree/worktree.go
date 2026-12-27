package worktree

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

// Options describe where a task worktree should be created.
type Options struct {
	// RepoRoot is the repository working tree. It is required.
	RepoRoot string
	// Name is the caller-supplied task name. It is slugged, never used raw.
	Name string
	// RootOverride replaces the default root. A path outside the repository is
	// allowed only through this field.
	RootOverride string
	// HostRoot is a host-specific root requested by a binding. It takes effect
	// only when RootOverride is empty.
	HostRoot string
	// DefaultRoot is the configured fallback root (ANTAKARSA_WORKTREE_ROOT).
	// It takes effect only when RootOverride and HostRoot are both empty, and
	// may point outside the repository; an outside root is never added to
	// .gitignore. Relative values resolve against the repository root.
	DefaultRoot string
}

// Result is the resolved location of a task worktree.
type Result struct {
	// Path is the absolute worktree path.
	Path string
	// Slug is the validated, path-safe form of the task name.
	Slug string
	// Root is the absolute directory the worktree lives under.
	Root string
	// GitignoreWarning is non-empty when .gitignore could not be updated. The
	// task still proceeds.
	GitignoreWarning string
}

// Prepare resolves a worktree path for a task and makes sure its root is
// ignored by the repository. It creates no worktree and does not touch the main
// working tree apart from an append to .gitignore, which it never stages.
func Prepare(ctx context.Context, checker IgnoreChecker, opts Options) (Result, error) {
	if opts.RepoRoot == "" {
		return Result{}, fmt.Errorf("repo root is required")
	}
	repoRoot, err := filepath.Abs(opts.RepoRoot)
	if err != nil {
		return Result{}, fmt.Errorf("resolve repo root: %w", err)
	}

	slug, err := Slug(opts.Name)
	if err != nil {
		return Result{}, err
	}

	root, err := resolveRoot(repoRoot, opts.RootOverride, opts.HostRoot, opts.DefaultRoot)
	if err != nil {
		return Result{}, err
	}

	path, err := Allocate(root, slug)
	if err != nil {
		return Result{}, err
	}

	warning, err := EnsureGitignore(ctx, checker, repoRoot, root)
	if err != nil {
		return Result{}, err
	}

	return Result{
		Path:             path,
		Slug:             slug,
		Root:             root,
		GitignoreWarning: warning,
	}, nil
}

// ResolveRoot resolves the worktree root for a create call with the same
// precedence Prepare uses: per-call override, host root, configured default,
// then <repoRoot>/.ak. Relative roots resolve against the repository root.
// It is read-only and exists so callers can check for collisions before
// Prepare touches .gitignore.
func ResolveRoot(repoRoot, override, hostRoot, defaultRoot string) (string, error) {
	absRepo, err := filepath.Abs(repoRoot)
	if err != nil {
		return "", fmt.Errorf("resolve repo root: %w", err)
	}
	return resolveRoot(absRepo, override, hostRoot, defaultRoot)
}

// resolveRoot picks the directory worktrees are created under. Precedence:
// per-call override, then host root, then the configured default, then the
// in-repo .ak root. Relative roots resolve against the repository root.
func resolveRoot(repoRoot, override, hostRoot, defaultRoot string) (string, error) {
	for _, root := range []string{override, hostRoot, defaultRoot} {
		if root == "" {
			continue
		}
		if !filepath.IsAbs(root) {
			root = filepath.Join(repoRoot, root)
		}
		return filepath.Abs(root)
	}
	return filepath.Join(repoRoot, DefaultRoot), nil
}

// EnsureRoot creates the directory worktrees live under, if it is missing.
func EnsureRoot(root string) error {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return fmt.Errorf("create worktree root %s: %w", root, err)
	}
	return nil
}
