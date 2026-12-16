package contract

import (
	"errors"
	"fmt"
)

// Sentinel errors. Callers wrap these with fmt.Errorf("...: %w", ErrX, err)
// so that errors.Is works across package boundaries and the CLI can map a
// failure to an exit code without inspecting message text.
var (
	// ErrInvalidInput means a tool argument or CLI value failed validation.
	ErrInvalidInput = errors.New("invalid input")
	// ErrNotFound means no task matches the requested identifier.
	ErrNotFound = errors.New("task not found")
	// ErrConflict means a merge would conflict with the base branch.
	ErrConflict = errors.New("merge conflict")
	// ErrChecksFailed means the merge checks did not pass.
	ErrChecksFailed = errors.New("checks failed")
	// ErrNeedsConfirmation means a destructive call lacked explicit confirmation.
	ErrNeedsConfirmation = errors.New("confirmation required")
	// ErrHasChanges means the worktree has uncommitted changes or unmerged commits.
	ErrHasChanges = errors.New("uncommitted changes or unmerged commits")
	// ErrMaxTasks means the global concurrency cap or a per-session limit was reached.
	ErrMaxTasks = errors.New("task limit reached")
	// ErrAgentFailed means the agent process exited unsuccessfully.
	ErrAgentFailed = errors.New("agent failed")
	// ErrTimeout means an operation exceeded its deadline.
	ErrTimeout = errors.New("timeout")
	// ErrUnsupported means the requested mode, host or agent is not supported.
	ErrUnsupported = errors.New("unsupported operation")
	// ErrRecursion means a launched agent tried to create a nested task.
	ErrRecursion = errors.New("recursion guard triggered")
	// ErrDirtyWorktree means a worktree still holds changes that would be lost.
	ErrDirtyWorktree = errors.New("worktree has uncommitted changes or unmerged commits")
	// ErrCrossBoundary means the host and repository live in different
	// environments, such as a Windows host with a WSL repository.
	ErrCrossBoundary = errors.New("cross-boundary setup refused")
)

// ExitCodeFor maps an error to the CLI exit code that reports it. Unrecognised
// errors map to ExitError so a failure is never reported as success.
func ExitCodeFor(err error) int {
	switch {
	case err == nil:
		return ExitOK
	case errors.Is(err, ErrInvalidInput):
		return ExitUsage
	case errors.Is(err, ErrConflict):
		return ExitConflict
	case errors.Is(err, ErrChecksFailed):
		return ExitChecksFailed
	default:
		return ExitError
	}
}

// Wrap wraps err with context while keeping the sentinel reachable through
// errors.Is. It returns nil when err is nil.
func Wrap(sentinel error, format string, args ...any) error {
	if sentinel == nil {
		return nil
	}
	msg := fmt.Sprintf(format, args...)
	return fmt.Errorf("%s: %w", msg, sentinel)
}

// WrapErr is Wrap for a caller that also holds the underlying cause. Both the
// cause and the sentinel stay reachable through errors.Is.
func WrapErr(sentinel, cause error, format string, args ...any) error {
	if sentinel == nil {
		return nil
	}
	msg := fmt.Sprintf(format, args...)
	if cause == nil {
		return fmt.Errorf("%s: %w", msg, sentinel)
	}
	return fmt.Errorf("%s: %w: %w", msg, cause, sentinel)
}
