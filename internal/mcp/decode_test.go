package mcp

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/hamzahraihan/antakarsa/internal/contract"
)

func TestDecodePropagatesUnmarshalErrors(t *testing.T) {
	var args contract.WaitArgs
	err := decode(&args, json.RawMessage(`{"task_ids":[],"timeout":"soon"}`))
	if err == nil {
		t.Fatal("decode with a string timeout = nil error, want the unmarshal error propagated")
	}

	if err := decode(&args, json.RawMessage(`{"task_ids":["t_1"],"timeout":5}`)); err != nil {
		t.Fatalf("decode with valid args: %v", err)
	}
	if args.Timeout != 5 || len(args.TaskIDs) != 1 || args.TaskIDs[0] != "t_1" {
		t.Fatalf("decoded args = %+v, want timeout 5 and task t_1", args)
	}
}

func TestCallToolReturnsToolErrorForBadArguments(t *testing.T) {
	// A nil service proves the bad arguments are rejected before any tool
	// runs: the result must be a tool error, not a panic or a silent success.
	h := NewHandler(nil)
	params := json.RawMessage(`{"name":"wait","arguments":{"task_ids":["t_1"],"timeout":"soon"}}`)
	result, rpcErr := h.callTool(context.Background(), params)
	if rpcErr != nil {
		t.Fatalf("callTool rpc error = %+v, want a tool error result", rpcErr)
	}
	m, ok := result.(map[string]any)
	if !ok {
		t.Fatalf("callTool result = %T, want map[string]any", result)
	}
	if m["isError"] != true {
		t.Fatalf("callTool result isError = %v, want true: %+v", m["isError"], m)
	}
}
