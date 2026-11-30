// Package worktree owns where a task's worktree lives, how its name is turned
// into a safe path, how path containment is enforced, and how .ak/ is added to
// the repository's .gitignore. It never uses the raw task name as a path.
package worktree

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"unicode"
)

// ErrInvalidName means a task name cannot be turned into a safe worktree slug.
var ErrInvalidName = errors.New("invalid task name")

// maxSlugLen bounds the readable part of a slug. Longer names keep a hash
// suffix so two long names cannot collapse to the same directory.
const maxSlugLen = 64

// Slug converts a task name into a path-safe slug. Path separators, "." and
// "..", a leading dash and control characters are rejected outright. Every
// other character is folded to lowercase and any run outside [a-z0-9] becomes a
// single dash. A very long name is truncated and given a hash suffix so it stays
// unique and within filesystem limits.
func Slug(name string) (string, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "", fmt.Errorf("%w: name is empty", ErrInvalidName)
	}
	if trimmed == "." || trimmed == ".." {
		return "", fmt.Errorf("%w: name %q is a path component", ErrInvalidName, name)
	}
	if strings.HasPrefix(trimmed, "-") {
		return "", fmt.Errorf("%w: name %q starts with a dash", ErrInvalidName, name)
	}
	if strings.ContainsAny(trimmed, `/\`) {
		return "", fmt.Errorf("%w: name %q contains a path separator", ErrInvalidName, name)
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) || r == 0 {
			return "", fmt.Errorf("%w: name %q contains a control character", ErrInvalidName, name)
		}
	}

	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(trimmed) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastDash = false
			continue
		}
		if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	slug := strings.Trim(b.String(), "-")
	if slug == "" {
		return "", fmt.Errorf("%w: name %q has no usable characters", ErrInvalidName, name)
	}
	if len(slug) > maxSlugLen {
		sum := sha256.Sum256([]byte(trimmed))
		slug = slug[:maxSlugLen] + "-" + hex.EncodeToString(sum[:4])
	}
	return slug, nil
}
