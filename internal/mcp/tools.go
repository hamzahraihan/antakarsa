package mcp

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/task"
)

// ToolNames is the exact, ordered list of tools exposed over MCP.
var ToolNames = []string{
	"create_task",
	"list_tasks",
	"session_status",
	"get_status",
	"wait",
	"get_diff",
	"check_conflicts",
	"merge_task",
	"kill_task",
	"resume_task",
}

// Handler adapts JSON-RPC tool and resource methods to task.Service. It holds
// no business logic: arguments are decoded into contract types and results are
// returned unchanged.
type Handler struct {
	svc *task.Service
}

// NewHandler returns a Handler bound to a task service.
func NewHandler(svc *task.Service) *Handler {
	return &Handler{svc: svc}
}

// Handle implements MethodHandler for the ten tools and task-log resources.
func (h *Handler) Handle(ctx context.Context, method string, params json.RawMessage) (any, *Error) {
	switch method {
	case "tools/list":
		return ListTools(), nil
	case "tools/call":
		return h.callTool(ctx, params)
	case "resources/list":
		return h.listResources(ctx), nil
	case "resources/read":
		return h.readResource(ctx, params)
	default:
		return nil, &Error{Code: CodeMethodNotFound, Message: "method not found: " + method}
	}
}

// ListTools renders tools/list from the static tool names and schemas. It
// needs no task service, so a host can discover the tools before the core is
// wired: no database or git work happens for a discovery call.
func ListTools() map[string]any {
	tools := make([]any, 0, len(ToolNames))
	for _, name := range ToolNames {
		schema, err := contract.LoadSchema(name)
		if err != nil {
			continue
		}
		tools = append(tools, map[string]any{
			"name":         name,
			"description":  schema["description"],
			"inputSchema":  subset(schema, false),
			"outputSchema": subset(schema, true),
		})
	}
	return map[string]any{"tools": tools}
}

func subset(schema map[string]any, result bool) map[string]any {
	if result {
		defs, _ := schema["$defs"].(map[string]any)
		sub, _ := defs["result"].(map[string]any)
		return pick(sub)
	}
	return pick(schema)
}

func pick(schema map[string]any) map[string]any {
	out := map[string]any{}
	for _, key := range []string{"type", "properties", "required", "additionalProperties", "description"} {
		if value, ok := schema[key]; ok {
			out[key] = value
		}
	}
	if _, ok := out["type"]; !ok {
		out["type"] = "object"
	}
	return out
}

func (h *Handler) callTool(ctx context.Context, params json.RawMessage) (any, *Error) {
	var request struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(params, &request); err != nil {
		return nil, &Error{Code: CodeInvalidParams, Message: "invalid tools/call params: " + err.Error()}
	}
	known := false
	for _, name := range ToolNames {
		if name == request.Name {
			known = true
			break
		}
	}
	if !known {
		return nil, &Error{Code: CodeInvalidParams, Message: "unknown tool: " + request.Name}
	}
	if len(request.Arguments) == 0 {
		request.Arguments = json.RawMessage(`{}`)
	}
	if err := contract.ValidateArgs(request.Name, request.Arguments); err != nil {
		return ToolError(err), nil
	}

	switch request.Name {
	case "create_task":
		var args contract.CreateTaskArgs
		if err := decode(&args, request.Arguments); err != nil {
			return ToolError(err), nil
		}
		result, err := h.svc.Create(ctx, args)
		return toolResult(result, err)
	case "list_tasks":
		var args contract.ListTasksArgs
		if err := decode(&args, request.Arguments); err != nil {
			return ToolError(err), nil
		}
		result, err := h.svc.ListTasks(ctx, args)
		return toolResult(result, err)
	case "session_status":
		var args contract.SessionStatusArgs
		if err := decode(&args, request.Arguments); err != nil {
			return ToolError(err), nil
		}
		result, err := h.svc.SessionStatus(ctx, args)
		return toolResult(result, err)
	case "get_status":
		var args contract.GetStatusArgs
		if err := decode(&args, request.Arguments); err != nil {
			return ToolError(err), nil
		}
		result, err := h.svc.GetStatus(ctx, args)
		return toolResult(result, err)
	case "wait":
		var args contract.WaitArgs
		if err := decode(&args, request.Arguments); err != nil {
			return ToolError(err), nil
		}
		result, err := h.svc.WaitArgs(ctx, args)
		return toolResult(result, err)
	case "get_diff":
		var args contract.GetDiffArgs
		if err := decode(&args, request.Arguments); err != nil {
			return ToolError(err), nil
		}
		result, err := h.svc.Diff(ctx, args)
		return toolResult(result, err)
	case "check_conflicts":
		var args contract.CheckConflictsArgs
		if err := decode(&args, request.Arguments); err != nil {
			return ToolError(err), nil
		}
		result, err := h.svc.CheckConflictsArgs(ctx, args)
		return toolResult(result, err)
	case "merge_task":
		var args contract.MergeTaskArgs
		if err := decode(&args, request.Arguments); err != nil {
			return ToolError(err), nil
		}
		result, err := h.svc.Merge(ctx, args)
		return toolResult(result, err)
	case "kill_task":
		var args contract.KillTaskArgs
		if err := decode(&args, request.Arguments); err != nil {
			return ToolError(err), nil
		}
		result, err := h.svc.Kill(ctx, args)
		return toolResult(result, err)
	case "resume_task":
		var args contract.ResumeTaskArgs
		if err := decode(&args, request.Arguments); err != nil {
			return ToolError(err), nil
		}
		result, err := h.svc.ResumeTask(ctx, args)
		return toolResult(result, err)
	}
	return nil, &Error{Code: CodeInternalError, Message: "tool not implemented: " + request.Name}
}

func decode(dst any, raw json.RawMessage) error {
	return json.Unmarshal(raw, dst)
}

func toolResult(result any, err error) (any, *Error) {
	if err != nil {
		return ToolError(err), nil
	}
	encoded, marshalErr := json.Marshal(result)
	if marshalErr != nil {
		return ToolError(marshalErr), nil
	}
	return map[string]any{
		"content":           []any{map[string]any{"type": "text", "text": encodedText(encoded)}},
		"structuredContent": result,
		"isError":           false,
	}, nil
}

// encodedText is the payload of content[0].text, already JSON-encoded once.
// Its distinct type marks the bytes as the canonical encoding of the result, so
// the transport can reuse them for structuredContent instead of marshalling the
// payload a second time.
type encodedText string

// singleEncoded returns a copy of a tool result whose structuredContent is the
// bytes already encoded into content[0].text. The response encoder then embeds
// those raw bytes rather than re-encoding the payload, which matters for large
// results such as a 2 MiB get_diff. The handler's own return value is left
// untouched, so in-process callers still see the typed result.
func singleEncoded(result any) any {
	m, ok := result.(map[string]any)
	if !ok {
		return result
	}
	content, ok := m["content"].([]any)
	if !ok || len(content) != 1 {
		return result
	}
	item, ok := content[0].(map[string]any)
	if !ok || item["type"] != "text" {
		return result
	}
	text, ok := item["text"].(encodedText)
	if !ok {
		return result
	}
	if _, ok := m["structuredContent"]; !ok {
		return result
	}
	clone := make(map[string]any, len(m))
	for k, v := range m {
		clone[k] = v
	}
	clone["structuredContent"] = json.RawMessage(text)
	return clone
}

func toolURIs(result contract.ListTasksResult) []any {
	uris := make([]any, 0, len(result.Tasks))
	for _, t := range result.Tasks {
		uris = append(uris, map[string]any{
			"uri":         "antakarsa://task/" + string(t.TaskID) + "/log",
			"name":        fmt.Sprintf("Task %s log", t.TaskID),
			"description": "Persisted task events in sequence order",
			"mimeType":    "text/plain",
		})
	}
	return uris
}
