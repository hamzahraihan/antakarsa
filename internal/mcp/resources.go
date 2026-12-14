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

const (
	// logPageSize is the page size used when reading a task log resource.
	logPageSize = 200
	// maxLogResourceBytes bounds the text of one resources/read response.
	maxLogResourceBytes = 1 << 20
	// logMarkerReserve keeps room for the truncation marker inside the bound.
	logMarkerReserve = 256
)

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
	// Page the log instead of loading all of it: a long-running task can have
	// thousands of events, and the response is capped at maxLogResourceBytes.
	var text strings.Builder
	afterID := int64(0)
	shown := 0
	nextSeq := 0
	truncated := false
	for !truncated {
		page, lastID, err := h.svc.EventsAfter(ctx, id, afterID, logPageSize)
		if err != nil {
			return nil, &Error{Code: CodeInvalidParams, Message: fmt.Sprintf("read task log %s: %v", id, err)}
		}
		if len(page) == 0 {
			break
		}
		for _, event := range page {
			line := formatLogEvent(event)
			if text.Len()+len(line) > maxLogResourceBytes-logMarkerReserve {
				truncated = true
				nextSeq = event.Seq
				break
			}
			text.WriteString(line)
			shown++
		}
		afterID = lastID
	}
	if truncated {
		fmt.Fprintf(&text, "\n[log truncated after %d events: next seq %d]\n", shown, nextSeq)
	}
	return map[string]any{
		"contents": []any{map[string]any{
			"uri":      request.URI,
			"mimeType": "text/plain",
			"text":     text.String(),
		}},
	}, nil
}

// formatLogEvent renders one event as a log line.
func formatLogEvent(event contract.LogEvent) string {
	var b strings.Builder
	b.WriteString(event.At.Format(time.RFC3339Nano))
	b.WriteByte(' ')
	b.WriteString(event.Kind)
	b.WriteByte(' ')
	b.WriteString(event.Message)
	b.WriteByte('\n')
	return b.String()
}
