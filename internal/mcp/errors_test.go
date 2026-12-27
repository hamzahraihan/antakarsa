package mcp

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/hamzahraihan/antakarsa/internal/contract"
)

// TestToolErrorStructuredEnvelope pins the MCP tool error shape: readable text
// content with the existing hint, isError true, and structuredContent carrying
// the same ok/error/code/details envelope the CLI writes.
func TestToolErrorStructuredEnvelope(t *testing.T) {
	base := contract.Wrap(contract.ErrNotFound, "task %s not found", "t-1")
	err := contract.WithDetails(base, map[string]any{"task_id": "t-1"})
	result := ToolError(err)

	if result["isError"] != true {
		t.Fatalf("isError = %v, want true", result["isError"])
	}
	content, ok := result["content"].([]any)
	if !ok || len(content) != 1 {
		t.Fatalf("content = %T %v, want one text block", result["content"], result["content"])
	}
	text, _ := content[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, err.Error()) {
		t.Errorf("content text = %q, want the error message", text)
	}
	if !strings.Contains(text, "Check the task ID with list_tasks.") {
		t.Errorf("content text = %q, want the existing not-found hint preserved", text)
	}

	env, ok := result["structuredContent"].(contract.Envelope)
	if !ok {
		t.Fatalf("structuredContent = %T, want contract.Envelope", result["structuredContent"])
	}
	if env.OK || env.Code != contract.CodeNotFound || env.Error != err.Error() {
		t.Fatalf("envelope = %+v, want ok false, code not_found, message %q", env, err.Error())
	}
	if env.Details == nil || env.Details["task_id"] != "t-1" {
		t.Fatalf("details = %v, want task_id t-1", env.Details)
	}

	// On the wire structuredContent is the documented envelope object.
	raw, marshalErr := json.Marshal(result)
	if marshalErr != nil {
		t.Fatalf("marshal tool error: %v", marshalErr)
	}
	var wire map[string]any
	if unmarshalErr := json.Unmarshal(raw, &wire); unmarshalErr != nil {
		t.Fatalf("unmarshal tool error: %v", unmarshalErr)
	}
	sc, ok := wire["structuredContent"].(map[string]any)
	if !ok {
		t.Fatalf("wire structuredContent = %T, want object", wire["structuredContent"])
	}
	for _, key := range []string{"ok", "error", "code", "details"} {
		if _, present := sc[key]; !present {
			t.Errorf("wire structuredContent missing %q: %v", key, sc)
		}
	}
	if sc["ok"] != false || sc["code"] != contract.CodeNotFound {
		t.Errorf("wire structuredContent = %v, want ok false code not_found", sc)
	}
}

func TestToolErrorCollisionHint(t *testing.T) {
	collision := contract.WithDetails(
		contract.Wrap(contract.ErrConflict, "worktree slug %q collides", "demo"),
		map[string]any{"collision": "path", "slug": "demo"})
	result := ToolError(collision)
	text := result["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, `on_collision: "suffix"`) {
		t.Errorf("collision hint = %q, want the on_collision suffix guidance", text)
	}
	mergeText := ToolError(contract.ErrConflict)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(mergeText, "Review the branch with get_diff") || strings.Contains(mergeText, "on_collision") {
		t.Errorf("merge conflict hint = %q, want the merge review hint", mergeText)
	}
}

func TestToolErrorMapsSentinelsToStableCodes(t *testing.T) {
	cases := []struct {
		sentinel error
		code     string
		hint     string
	}{
		{contract.ErrInvalidInput, contract.CodeInvalidInput, ""},
		{contract.ErrNotFound, contract.CodeNotFound, "Check the task ID"},
		{contract.ErrConflict, contract.CodeConflict, "Review the branch with get_diff"},
		{contract.ErrChecksFailed, contract.CodeChecksFailed, "Review the branch with get_diff"},
		{contract.ErrNeedsConfirmation, contract.CodeNeedsConfirmation, "Pass confirm:true"},
		{contract.ErrHasChanges, contract.CodeHasChanges, "Pass force:true"},
		{contract.ErrMaxTasks, contract.CodeSessionTaskLimit, ""},
		{contract.ErrAgentFailed, contract.CodeAgentFailure, ""},
		{contract.ErrTimeout, contract.CodeTimeout, ""},
		{contract.ErrUnsupported, contract.CodeUnsupported, "Use a supported mode or adapter"},
		{contract.ErrRecursion, contract.CodeRecursion, ""},
		{contract.ErrDirtyWorktree, contract.CodeDirtyWorktree, "Pass force:true"},
		{contract.ErrCrossBoundary, contract.CodeCrossBoundary, ""},
		{errors.New("unclassified"), contract.CodeInternal, ""},
	}
	for _, tc := range cases {
		result := ToolError(contract.Wrap(tc.sentinel, "wrapped failure"))
		env, ok := result["structuredContent"].(contract.Envelope)
		if !ok {
			t.Fatalf("%v: structuredContent = %T, want contract.Envelope", tc.sentinel, result["structuredContent"])
		}
		if env.Code != tc.code {
			t.Errorf("%v: code = %q, want %q", tc.sentinel, env.Code, tc.code)
		}
		if env.Error != "wrapped failure: "+tc.sentinel.Error() {
			t.Errorf("%v: error = %q, want the wrapped message", tc.sentinel, env.Error)
		}
		if env.Details != nil {
			t.Errorf("%v: details = %v, want nil when the error carries none", tc.sentinel, env.Details)
		}
		text := result["content"].([]any)[0].(map[string]any)["text"].(string)
		if tc.hint != "" && !strings.Contains(text, tc.hint) {
			t.Errorf("%v: content text = %q, want hint %q", tc.sentinel, text, tc.hint)
		}
	}
}
