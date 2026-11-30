package mcp

import (
	"errors"

	"github.com/hamzahraihan/antakarsa/internal/contract"
)

// ToolError converts an expected failure into a tool result with isError set.
// Protocol errors are the only failures that use a JSON-RPC error object.
func ToolError(err error) map[string]any {
	message := err.Error()
	hint := ""
	switch {
	case errors.Is(err, contract.ErrNeedsConfirmation):
		hint = " Pass confirm:true after reviewing the change."
	case errors.Is(err, contract.ErrNotFound):
		hint = " Check the task ID with list_tasks."
	case errors.Is(err, contract.ErrConflict), errors.Is(err, contract.ErrChecksFailed):
		hint = " Review the branch with get_diff before merging."
	case errors.Is(err, contract.ErrHasChanges), errors.Is(err, contract.ErrDirtyWorktree):
		hint = " Pass force:true only after reviewing what will be discarded."
	case errors.Is(err, contract.ErrUnsupported):
		hint = " Use a supported mode or adapter."
	}
	return map[string]any{
		"content": []any{map[string]any{"type": "text", "text": message + hint}},
		"isError": true,
	}
}
