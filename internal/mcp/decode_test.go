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
	env, ok := m["structuredContent"].(contract.Envelope)
	if !ok {
		t.Fatalf("structuredContent = %T, want contract.Envelope", m["structuredContent"])
	}
	if env.OK || env.Code != contract.CodeInvalidInput || env.Error == "" {
		t.Fatalf("envelope = %+v, want ok false, code invalid_input and a message", env)
	}
	if env.Details != nil {
		t.Fatalf("details = %v, want nil for an argument validation error", env.Details)
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal tool error: %v", err)
	}
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatalf("unmarshal tool error: %v", err)
	}
	sc, ok := wire["structuredContent"].(map[string]any)
	if !ok {
		t.Fatalf("wire structuredContent = %T, want object", wire["structuredContent"])
	}
	if sc["code"] != contract.CodeInvalidInput || sc["ok"] != false {
		t.Fatalf("wire structuredContent = %v, want invalid_input envelope", sc)
	}
	if _, present := sc["details"]; !present || sc["details"] != nil {
		t.Fatalf("wire details = %v (present=%t), want explicit null", sc["details"], present)
	}
	text, _ := wire["content"].([]any)[0].(map[string]any)["text"].(string)
	if text == "" {
		t.Fatal("content text is empty")
	}
}
