package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/contract"
)

const taskLogPrefix = "antakarsa://task/"

var taskIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

func (h *Handler) listResources(ctx context.Context) any {
	result, err := h.svc.ListTasks(ctx, contract.ListTasksArgs{})
	if err != nil {
		return ToolError(err)
	}
	return map[string]any{"resources": toolURIs(result)}
}

func (h *Handler) readResource(ctx context.Context, params json.RawMessage) (any, *Error) {
	var request struct {
		URI string `json:"uri"`
	}
	if err := json.Unmarshal(params, &request); err != nil {
		return nil, &Error{Code: CodeInvalidParams, Message: "invalid resources/read params: " + err.Error()}
	}
	if !strings.HasPrefix(request.URI, taskLogPrefix) || !strings.HasSuffix(request.URI, "/log") {
		return nil, &Error{Code: CodeInvalidParams, Message: "unsupported resource URI: " + request.URI}
	}
	id := strings.TrimSuffix(strings.TrimPrefix(request.URI, taskLogPrefix), "/log")
	if !taskIDPattern.MatchString(id) {
		return nil, &Error{Code: CodeInvalidParams, Message: "invalid task ID in resource URI"}
	}
	events, err := h.svc.Events(ctx, id)
	if err != nil {
		return nil, &Error{Code: CodeInvalidParams, Message: fmt.Sprintf("read task log %s: %v", id, err)}
	}
	var text strings.Builder
	for _, event := range events {
		text.WriteString(event.At.Format(time.RFC3339Nano))
		text.WriteByte(' ')
		text.WriteString(event.Kind)
		text.WriteByte(' ')
		text.WriteString(event.Message)
		text.WriteByte('\n')
	}
	return map[string]any{
		"contents": []any{map[string]any{
			"uri":      request.URI,
			"mimeType": "text/plain",
			"text":     text.String(),
		}},
	}, nil
}
