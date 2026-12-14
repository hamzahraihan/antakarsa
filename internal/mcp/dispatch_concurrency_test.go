package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// encodeResponses splits stdout into decoded responses.
func encodeResponses(t *testing.T, out string) []Response {
	t.Helper()
	var resps []Response
	for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		if line == "" {
			continue
		}
		var resp Response
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			t.Fatalf("decode response %q: %v", line, err)
		}
		resps = append(resps, resp)
	}
	return resps
}

// TestServeDispatchesRequestsConcurrently proves a long-running request does
// not block a later one: the wait handler only returns once tools/list has run.
func TestServeDispatchesRequestsConcurrently(t *testing.T) {
	fastSeen := make(chan struct{})
	handler := &stubHandler{handle: func(_ context.Context, method string, _ json.RawMessage) (any, *Error) {
		switch method {
		case "wait":
			select {
			case <-fastSeen:
				return map[string]any{"method": "wait"}, nil
			case <-time.After(10 * time.Second):
				return nil, &Error{Code: CodeInternalError, Message: "tools/list never ran"}
			}
		case "tools/list":
			close(fastSeen)
			return map[string]any{"tools": []any{}}, nil
		}
		return map[string]any{"method": method}, nil
	}}

	var in bytes.Buffer
	for _, line := range []string{
		initLine,
		`{"jsonrpc":"2.0","id":2,"method":"wait"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
	} {
		in.WriteString(line + "\n")
	}
	var out, errOut bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- New(handler, &errOut).Serve(context.Background(), &in, &out) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve blocked: a long request stopped tools/list from running")
	}

	resps := encodeResponses(t, out.String())
	if resp := responseByID(t, resps, "2"); resp.Error != nil {
		t.Errorf("wait error: %+v", resp.Error)
	}
	if resp := responseByID(t, resps, "3"); resp.Error != nil {
		t.Errorf("tools/list error: %+v", resp.Error)
	}
}

// TestServeCancelsInflightRequest proves notifications/cancelled stops the
// matching in-flight request through its per-request context.
func TestServeCancelsInflightRequest(t *testing.T) {
	handler := &stubHandler{handle: func(ctx context.Context, method string, _ json.RawMessage) (any, *Error) {
		if method != "wait" {
			return Ping(), nil
		}
		<-ctx.Done()
		return nil, &Error{Code: CodeInternalError, Message: "cancelled"}
	}}

	var in bytes.Buffer
	for _, line := range []string{
		initLine,
		`{"jsonrpc":"2.0","id":2,"method":"wait"}`,
		`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":2}}`,
	} {
		in.WriteString(line + "\n")
	}
	var out, errOut bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- New(handler, &errOut).Serve(context.Background(), &in, &out) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return: the cancelled request was not stopped")
	}

	resps := encodeResponses(t, out.String())
	if resp := responseByID(t, resps, "2"); resp.Error == nil {
		t.Fatal("cancelled wait response has no error")
	}
}
