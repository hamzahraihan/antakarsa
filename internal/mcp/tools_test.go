package mcp

import "testing"

// ListTools answers tools/list without a task service, so a host can
// discover the tools before the core is wired. It must still carry every
// advertised tool, in ToolNames order, with both schema halves.
func TestListToolsNeedsNoService(t *testing.T) {
	res := ListTools()
	tools, ok := res["tools"].([]any)
	if !ok {
		t.Fatalf("tools = %T, want a list", res["tools"])
	}
	if len(tools) != len(ToolNames) {
		t.Fatalf("tools = %d, want %d: one per ToolNames entry", len(tools), len(ToolNames))
	}
	for i, name := range ToolNames {
		tool, ok := tools[i].(map[string]any)
		if !ok {
			t.Fatalf("tool %d = %T, want an object", i, tools[i])
		}
		if tool["name"] != name {
			t.Errorf("tool %d name = %v, want %s (list order)", i, tool["name"], name)
		}
		if _, ok := tool["description"]; !ok {
			t.Errorf("%s: missing description", name)
		}
		input, ok := tool["inputSchema"].(map[string]any)
		if !ok {
			t.Fatalf("%s: inputSchema = %T, want an object", name, tool["inputSchema"])
		}
		if input["type"] != "object" {
			t.Errorf("%s: inputSchema.type = %v, want object", name, input["type"])
		}
		if _, ok := tool["outputSchema"].(map[string]any); !ok {
			t.Errorf("%s: outputSchema = %T, want an object", name, tool["outputSchema"])
		}
	}
}

// The handler's tools/list is the same static result, so serving it before or
// after wiring cannot change what a host sees.
func TestHandleToolsListMatchesListTools(t *testing.T) {
	res, rpcErr := (&Handler{}).Handle(t.Context(), "tools/list", nil)
	if rpcErr != nil {
		t.Fatalf("tools/list: %+v", rpcErr)
	}
	got, _ := res.(map[string]any)
	want := ListTools()
	gotTools, _ := got["tools"].([]any)
	wantTools, _ := want["tools"].([]any)
	if len(gotTools) != len(wantTools) {
		t.Fatalf("tools/list = %d tools, want %d", len(gotTools), len(wantTools))
	}
	for i := range wantTools {
		g, _ := gotTools[i].(map[string]any)
		w, _ := wantTools[i].(map[string]any)
		if g["name"] != w["name"] {
			t.Errorf("tool %d = %v, want %v", i, g["name"], w["name"])
		}
	}
}
