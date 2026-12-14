package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// IgnoreChecker reports whether a path is already matched by an ignore rule.
// *git.Client satisfies it.
type IgnoreChecker interface {
	IsIgnored(ctx context.Context, path string) (bool, error)
}

// EnsureGitignore makes sure the worktree root is ignored by the repository.
// It checks existing rules first; when the root is already ignored it changes
// nothing. Otherwise it appends one rule to .gitignore, creating the file if
// needed, without rewriting, reordering or changing the line endings of the
// existing content. The file is never staged or committed.
//
// It returns a non-empty warning when the rule could not be written. That is a
// warning, not an error: task creation still succeeds.
func EnsureGitignore(ctx context.Context, checker IgnoreChecker, repoRoot, worktreeRoot string) (warning string, err error) {
	rootInsideRepo, err := IsInside(repoRoot, worktreeRoot)
	if err != nil {
		return "", err
	}
	if !rootInsideRepo {
		// An external override is never added to .gitignore.
		return "", nil
	}

	rel, err := filepath.Rel(repoRoot, worktreeRoot)
	if err != nil {
		return "", fmt.Errorf("relative worktree root: %w", err)
	}
	rule := filepath.ToSlash(rel)
	if !strings.HasSuffix(rule, "/") {
		rule += "/"
	}

	ignored, err := checker.IsIgnored(ctx, rule)
	if err != nil {
		return "", fmt.Errorf("check ignore rule %q: %w", rule, err)
	}
	if ignored {
		return "", nil
	}

	gitignorePath := filepath.Join(repoRoot, ".gitignore")
	if info, lstatErr := os.Lstat(gitignorePath); lstatErr == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Sprintf("could not add %s to %s: %s is a symlink", rule, gitignorePath, gitignorePath), nil
		}
	} else if !errors.Is(lstatErr, os.ErrNotExist) {
		return fmt.Sprintf("could not read %s: %v", gitignorePath, lstatErr), nil
	}
	existing, readErr := os.ReadFile(gitignorePath)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return fmt.Sprintf("could not read %s: %v", gitignorePath, readErr), nil
	}

	lineEnding := detectLineEnding(existing)
	updated := appendRule(existing, rule, lineEnding)
	if writeErr := os.WriteFile(gitignorePath, updated, 0o644); writeErr != nil {
		return fmt.Sprintf("could not add %s to %s: %v", rule, gitignorePath, writeErr), nil
	}
	return "", nil
}

// IsInside reports whether target is inside root after resolving symlinks.
func IsInside(root, target string) (bool, error) {
	if err := EnsureInside(root, target); err != nil {
		if errors.Is(err, ErrEscapesRoot) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// detectLineEnding returns the line ending the file already uses, defaulting to
// LF for a new file.
func detectLineEnding(data []byte) string {
	if bytes.Contains(data, []byte("\r\n")) {
		return "\r\n"
	}
	return "\n"
}

// appendRule adds rule on its own line, adding a leading line ending only when
// the existing content does not already end with one.
func appendRule(existing []byte, rule, lineEnding string) []byte {
	out := make([]byte, 0, len(existing)+len(rule)+2)
	out = append(out, existing...)
	if len(existing) > 0 && !bytes.HasSuffix(existing, []byte("\n")) {
		out = append(out, []byte(lineEnding)...)
	}
	out = append(out, []byte(rule)...)
	out = append(out, []byte(lineEnding)...)
	return out
}
