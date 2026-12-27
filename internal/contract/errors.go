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
	// ErrConflict means a merge would conflict with the base branch, or a
	// create_task with on_collision fail found the requested worktree path or
	// branch already taken.
	ErrConflict = errors.New("merge conflict")
	// ErrChecksFailed means the merge checks did not pass.
	ErrChecksFailed = errors.New("checks failed")
	// ErrNeedsConfirmation means a destructive call lacked explicit confirmation.
	ErrNeedsConfirmation = errors.New("confirmation required")
	// ErrHasChanges means the worktree has uncommitted changes or unmerged
	// commits. It is the historical synonym of ErrDirtyWorktree: both codes
	// stay stable in the schema, and both map to the same force hint.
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
	// ErrDirtyWorktree means a worktree still holds changes that would be
	// lost, including an attached worktree that needs force to remove.
	ErrDirtyWorktree = errors.New("worktree has uncommitted changes or unmerged commits")
	// ErrCrossBoundary means the host and repository live in different
	// environments, such as a Windows host with a WSL repository.
	ErrCrossBoundary = errors.New("cross-boundary setup refused")
)

// Stable machine-readable error codes. Each code is documented in
// docs/mcp-tools.md and pinned by schemas/common.json; callers branch on the
// code, never on message text.
const (
	// CodeInvalidInput means an argument or flag failed validation.
	CodeInvalidInput = "invalid_input"
	// CodeNotFound means no task matches the requested identifier.
	CodeNotFound = "not_found"
	// CodeConflict means a merge conflicts with the base branch or a
	// create_task collision hit on_collision fail.
	CodeConflict = "conflict"
	// CodeChecksFailed means the merge gate checks did not pass.
	CodeChecksFailed = "checks_failed"
	// CodeNeedsConfirmation means a destructive call lacked explicit confirmation.
	CodeNeedsConfirmation = "needs_confirmation"
	// CodeHasChanges is the historical synonym of CodeDirtyWorktree, kept so
	// callers that branch on has_changes keep working.
	CodeHasChanges = "has_changes"
	// CodeSessionTaskLimit means the global concurrency cap or per-session limit was reached.
	CodeSessionTaskLimit = "session_task_limit"
	// CodeAgentFailure means the agent process exited unsuccessfully.
	CodeAgentFailure = "agent_failure"
	// CodeTimeout means an operation exceeded its deadline.
	CodeTimeout = "timeout"
	// CodeUnsupported means the requested mode, host or agent is not supported.
	CodeUnsupported = "unsupported"
	// CodeRecursion means a launched agent tried to create a nested task.
	CodeRecursion = "recursion"
	// CodeDirtyWorktree means a worktree still holds changes that would be
	// lost, including an attached worktree that needs force to remove.
	CodeDirtyWorktree = "dirty_worktree"
	// CodeCrossBoundary means the host and repository live in different environments.
	CodeCrossBoundary = "cross_boundary"
	// CodeInternal is the fallback for errors that match no sentinel below.
	CodeInternal = "internal"
)

// ErrorCodeFor maps an error to its stable machine-readable code by matching
// the contract's sentinel errors through errors.Is, so wrapped errors map the
// same as the sentinel itself and unknown errors fall back to CodeInternal.
func ErrorCodeFor(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrInvalidInput):
		return CodeInvalidInput
	case errors.Is(err, ErrNotFound):
		return CodeNotFound
	case errors.Is(err, ErrConflict):
		return CodeConflict
	case errors.Is(err, ErrChecksFailed):
		return CodeChecksFailed
	case errors.Is(err, ErrNeedsConfirmation):
		return CodeNeedsConfirmation
	case errors.Is(err, ErrHasChanges):
		return CodeHasChanges
	case errors.Is(err, ErrMaxTasks):
		return CodeSessionTaskLimit
	case errors.Is(err, ErrAgentFailed):
		return CodeAgentFailure
	case errors.Is(err, ErrTimeout):
		return CodeTimeout
	case errors.Is(err, ErrUnsupported):
		return CodeUnsupported
	case errors.Is(err, ErrRecursion):
		return CodeRecursion
	case errors.Is(err, ErrDirtyWorktree):
		return CodeDirtyWorktree
	case errors.Is(err, ErrCrossBoundary):
		return CodeCrossBoundary
	default:
		return CodeInternal
	}
}

// detailer is implemented by errors that carry structured error details.
type detailer interface {
	Details() map[string]any
}

// detailedError attaches structured context to an error without changing its
// message or its wrapping chain.
type detailedError struct {
	err     error
	details map[string]any
}

func (e *detailedError) Error() string           { return e.err.Error() }
func (e *detailedError) Unwrap() error           { return e.err }
func (e *detailedError) Details() map[string]any { return e.details }

// WithDetails attaches structured details to err while keeping its message and
// its errors.Is/errors.As chain intact. Nil errors and empty details are
// returned unchanged.
func WithDetails(err error, details map[string]any) error {
	if err == nil || len(details) == 0 {
		return err
	}
	return &detailedError{err: err, details: details}
}

// DetailsFor returns the structured details attached to err, if any.
func DetailsFor(err error) map[string]any {
	var d detailer
	if errors.As(err, &d) {
		return d.Details()
	}
	return nil
}

// ErrorEnvelopeFor builds the machine-readable error envelope for err. Details
// is nil (marshalled as null) when the error carries none.
func ErrorEnvelopeFor(err error) Envelope {
	if err == nil {
		return Envelope{OK: true}
	}
	return Envelope{
		OK:      false,
		Error:   err.Error(),
		Code:    ErrorCodeFor(err),
		Details: DetailsFor(err),
	}
}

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
