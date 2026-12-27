package mcp

import (
	"errors"

	"github.com/hamzahraihan/antakarsa/internal/contract"
)

const (
	hintReviewBranch = " Review the branch with get_diff before merging."
	hintPassForce    = " Pass force:true only after reviewing what will be discarded."
)

// ToolError converts an expected failure into a tool result with isError set.
// Protocol errors are the only failures that use a JSON-RPC error object. The
// readable content keeps the actionable hint, while structuredContent carries
// the same machine-readable envelope the CLI writes: ok, error, code and
// details (null when the service attached none).
func ToolError(err error) map[string]any {
	envelope := contract.ErrorEnvelopeFor(err)
	message := envelope.Error
	hint := ""
	switch {
	case errors.Is(err, contract.ErrNeedsConfirmation):
		hint = " Pass confirm:true after reviewing the change."
	case errors.Is(err, contract.ErrNotFound):
		hint = " Check the task ID with list_tasks."
	case errors.Is(err, contract.ErrConflict):
		if details := contract.DetailsFor(err); details != nil {
			if _, collision := details["collision"]; collision {
				hint = " Choose another name, or pass on_collision: \"suffix\" to get a numeric suffix."
				break
			}
		}
		hint = hintReviewBranch
	case errors.Is(err, contract.ErrChecksFailed):
		hint = hintReviewBranch
	case errors.Is(err, contract.ErrHasChanges), errors.Is(err, contract.ErrDirtyWorktree):
		hint = hintPassForce
	case errors.Is(err, contract.ErrMaxTasks):
		hint = " Finish, merge or kill an active task, or check session_status."
	case errors.Is(err, contract.ErrUnsupported):
		hint = " Use a supported mode or adapter."
	}
	return map[string]any{
		"content":           []any{map[string]any{"type": "text", "text": message + hint}},
		"structuredContent": envelope,
		"isError":           true,
	}
}
