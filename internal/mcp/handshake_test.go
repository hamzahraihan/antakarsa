package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/hamzahraihan/antakarsa/internal/contract"
)

type stubHandler struct {
	handle func(ctx context.Context, method string, params json.RawMessage) (any, *Error)
}

func (h *stubHandler) Handle(ctx context.Context, method string, params json.RawMessage) (any, *Error) {
	if h.handle != nil {
		return h.handle(ctx, method, params)
	}
	return map[string]any{"method": method}, nil
}

func serveLines(t *testing.T, h MethodHandler, lines ...string) ([]Response, string) {
	t.Helper()
	var in bytes.Buffer
	for _, line := range lines {
		in.WriteString(line + "\n")
	}
	var out, errOut bytes.Buffer
	if err := New(h, &errOut).Serve(context.Background(), &in, &out); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	var resps []Response
	raw := strings.TrimSuffix(out.String(), "\n")
	if raw == "" {
		return nil, errOut.String()
	}
	for _, line := range strings.Split(raw, "\n") {
		var resp Response
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			t.Fatalf("decode response %q: %v", line, err)
		}
		resps = append(resps, resp)
	}
	return resps, errOut.String()
}

func requireResponses(t *testing.T, resps []Response, n int) {
	t.Helper()
	if len(resps) != n {
		t.Fatalf("got %d responses, want %d: %+v", len(resps), n, resps)
	}
}

func errorCode(resp Response) int {
	if resp.Error == nil {
		return 0
	}
	return resp.Error.Code
}

// responseByID finds a response by its JSON-RPC id. Requests run
// concurrently, so responses may legitimately arrive out of request order.
func responseByID(t *testing.T, resps []Response, id string) Response {
	t.Helper()
	for _, resp := range resps {
		if string(resp.ID) == id {
			return resp
		}
	}
	t.Fatalf("no response with id %s in %+v", id, resps)
	return Response{}
}

func resultMap(t *testing.T, resp Response) map[string]any {
	t.Helper()
	m, ok := resp.Result.(map[string]any)
	if !ok {
		t.Fatalf("result = %T, want map[string]any", resp.Result)
	}
	return m
}

func nested(t *testing.T, m map[string]any, key string) map[string]any {
	t.Helper()
	v, ok := m[key].(map[string]any)
	if !ok {
		t.Fatalf("%s = %T, want map[string]any", key, m[key])
	}
	return v
}

const (
	initLine = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`
	pingLine = `{"jsonrpc":"2.0","id":2,"method":"ping"}`
)

func TestServerRequests(t *testing.T) {
	tests := []struct {
		name    string
		lines   []string
		handler MethodHandler
		check   func(t *testing.T, resps []Response, errOut string)
	}{
		{
			name:  "initialize echoes client version and reports capabilities",
			lines: []string{initLine},
			check: func(t *testing.T, resps []Response, _ string) {
				requireResponses(t, resps, 1)
				if resps[0].Error != nil {
					t.Fatalf("unexpected error: %+v", resps[0].Error)
				}
				m := resultMap(t, resps[0])
				if got := m["protocolVersion"]; got != "2024-11-05" {
					t.Errorf("protocolVersion = %v, want 2024-11-05", got)
				}
				info := nested(t, m, "serverInfo")
				if got := info["name"]; got != "antakarsa" {
					t.Errorf("serverInfo.name = %v, want antakarsa", got)
				}
				if got := info["version"]; got != contract.BinaryVersion {
					t.Errorf("serverInfo.version = %v, want %s", got, contract.BinaryVersion)
				}
				caps := nested(t, m, "capabilities")
				if got := nested(t, caps, "tools")["listChanged"]; got != false {
					t.Errorf("tools.listChanged = %v, want false", got)
				}
				res := nested(t, caps, "resources")
				if got := res["subscribe"]; got != false {
					t.Errorf("resources.subscribe = %v, want false", got)
				}
				if got := res["listChanged"]; got != false {
					t.Errorf("resources.listChanged = %v, want false", got)
				}
				instr, ok := m["instructions"].(string)
				if !ok || !strings.Contains(instr, "worktree") || !strings.Contains(instr, "wait") {
					t.Errorf("instructions = %v, want worktree and wait guidance", m["instructions"])
				}
			},
		},
		{
			name:  "initialize defaults protocol version",
			lines: []string{`{"jsonrpc":"2.0","id":1,"method":"initialize"}`},
			check: func(t *testing.T, resps []Response, _ string) {
				requireResponses(t, resps, 1)
				if got := resultMap(t, resps[0])["protocolVersion"]; got != DefaultProtocolVersion {
					t.Errorf("protocolVersion = %v, want %s", got, DefaultProtocolVersion)
				}
			},
		},
		{
			name:  "ping before initialize",
			lines: []string{pingLine},
			check: func(t *testing.T, resps []Response, _ string) {
				requireResponses(t, resps, 1)
				if resps[0].Error != nil {
					t.Fatalf("unexpected error: %+v", resps[0].Error)
				}
				if got := len(resultMap(t, resps[0])); got != 0 {
					t.Errorf("ping result has %d fields, want 0", got)
				}
			},
		},
		{
			name: "notifications produce no stdout bytes",
			lines: []string{
				`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
				`{"jsonrpc":"2.0","method":"notifications/cancelled"}`,
				`{"jsonrpc":"2.0","method":"tools/list"}`,
				pingLine,
			},
			check: func(t *testing.T, resps []Response, _ string) {
				requireResponses(t, resps, 1)
				if got := string(resps[0].ID); got != "2" {
					t.Errorf("only response id = %s, want 2", got)
				}
			},
		},
		{
			name:  "method not found",
			lines: []string{initLine, `{"jsonrpc":"2.0","id":3,"method":"does/not/exist"}`},
			handler: &stubHandler{handle: func(_ context.Context, method string, _ json.RawMessage) (any, *Error) {
				if method == "does/not/exist" {
					return nil, &Error{Code: CodeMethodNotFound, Message: "method not found"}
				}
				return map[string]any{"method": method}, nil
			}},
			check: func(t *testing.T, resps []Response, _ string) {
				requireResponses(t, resps, 2)
				if got := errorCode(resps[1]); got != CodeMethodNotFound {
					t.Errorf("error code = %d, want %d", got, CodeMethodNotFound)
				}
			},
		},
		{
			name:  "invalid JSON yields parse error and keeps serving",
			lines: []string{`{not json}`, pingLine},
			check: func(t *testing.T, resps []Response, _ string) {
				requireResponses(t, resps, 2)
				if got := errorCode(resps[0]); got != CodeParseError {
					t.Errorf("error code = %d, want %d", got, CodeParseError)
				}
				if got := string(resps[0].ID); got != "null" {
					t.Errorf("parse error id = %s, want null", got)
				}
				if resps[1].Error != nil {
					t.Errorf("ping after parse error failed: %+v", resps[1].Error)
				}
			},
		},
		{
			// OpenCode probes with initialize and then sends the real
			// initialize; rejecting the second call hides all our tools.
			name:  "repeated initialize is idempotent",
			lines: []string{initLine, initLine},
			check: func(t *testing.T, resps []Response, _ string) {
				requireResponses(t, resps, 2)
				for i, resp := range resps {
					if resp.Error != nil {
						t.Errorf("response %d error: %+v", i, resp.Error)
						continue
					}
					if got := resultMap(t, resp)["protocolVersion"]; got != "2024-11-05" {
						t.Errorf("response %d protocolVersion = %v, want 2024-11-05", i, got)
					}
				}
			},
		},
		{
			name: "discover then initialize allows host tools",
			lines: []string{
				`{"jsonrpc":"2.0","id":1,"method":"server/discover"}`,
				initLine,
				`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
			},
			handler: &stubHandler{},
			check: func(t *testing.T, resps []Response, _ string) {
				requireResponses(t, resps, 3)
				for i, resp := range resps {
					if resp.Error != nil {
						t.Errorf("response %d error: %+v", i, resp.Error)
					}
				}
			},
		},
		{
			name:  "handler panic yields internal error and keeps serving",
			lines: []string{initLine, `{"jsonrpc":"2.0","id":4,"method":"boom"}`, pingLine},
			handler: &stubHandler{handle: func(_ context.Context, method string, _ json.RawMessage) (any, *Error) {
				if method == "boom" {
					panic("boom")
				}
				return map[string]any{"method": method}, nil
			}},
			check: func(t *testing.T, resps []Response, errOut string) {
				requireResponses(t, resps, 3)
				if got := errorCode(responseByID(t, resps, "4")); got != CodeInternalError {
					t.Errorf("error code = %d, want %d", got, CodeInternalError)
				}
				if resp := responseByID(t, resps, "2"); resp.Error != nil {
					t.Errorf("ping after panic failed: %+v", resp.Error)
				}
				if !strings.Contains(errOut, "panic") {
					t.Errorf("panic was not logged to errOut: %q", errOut)
				}
			},
		},
		{
			name:  "method before handshake requires initialize",
			lines: []string{`{"jsonrpc":"2.0","id":5,"method":"tools/list"}`},
			check: func(t *testing.T, resps []Response, _ string) {
				requireResponses(t, resps, 1)
				if got := errorCode(resps[0]); got != CodeInvalidParams {
					t.Errorf("error code = %d, want %d", got, CodeInvalidParams)
				}
				if got := resps[0].Error.Message; got != "initialize required" {
					t.Errorf("error message = %q, want %q", got, "initialize required")
				}
			},
		},
		{
			name:  "invalid jsonrpc version",
			lines: []string{`{"jsonrpc":"1.0","id":6,"method":"ping"}`},
			check: func(t *testing.T, resps []Response, _ string) {
				requireResponses(t, resps, 1)
				if got := errorCode(resps[0]); got != CodeInvalidRequest {
					t.Errorf("error code = %d, want %d", got, CodeInvalidRequest)
				}
			},
		},
		{
			name:  "empty method",
			lines: []string{`{"jsonrpc":"2.0","id":7,"method":""}`},
			check: func(t *testing.T, resps []Response, _ string) {
				requireResponses(t, resps, 1)
				if got := errorCode(resps[0]); got != CodeInvalidRequest {
					t.Errorf("error code = %d, want %d", got, CodeInvalidRequest)
				}
			},
		},
		{
			name:  "server discover completes the handshake",
			lines: []string{`{"jsonrpc":"2.0","id":8,"method":"server/discover"}`},
			check: func(t *testing.T, resps []Response, _ string) {
				requireResponses(t, resps, 1)
				m := resultMap(t, resps[0])
				if got := m["resultType"]; got != "complete" {
					t.Errorf("resultType = %v, want complete", got)
				}
				versions, ok := m["supportedVersions"].([]any)
				if !ok || len(versions) != 1 || versions[0] != DefaultProtocolVersion {
					t.Errorf("supportedVersions = %v, want [%s]", m["supportedVersions"], DefaultProtocolVersion)
				}
				info := nested(t, nested(t, m, "_meta"), "io.modelcontextprotocol/serverInfo")
				if got := info["name"]; got != "antakarsa" {
					t.Errorf("serverInfo.name = %v, want antakarsa", got)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resps, errOut := serveLines(t, tt.handler, tt.lines...)
			tt.check(t, resps, errOut)
		})
	}
}

// blockingReader withholds the newline that terminates the initialize frame so
// the test can observe stdout while the message is still being decoded.
type blockingReader struct {
	chunks [][]byte
	idx    int
	onRead func()
}

func (r *blockingReader) Read(p []byte) (int, error) {
	if r.idx >= len(r.chunks) {
		return 0, io.EOF
	}
	chunk := r.chunks[r.idx]
	r.idx++
	n := copy(p, chunk)
	if r.onRead != nil {
		r.onRead()
	}
	return n, nil
}

func TestHandshakeFirst(t *testing.T) {
	frame := `{"jsonrpc":"2.0","id":1,"method":"initialize"}`
	cut := len(frame) / 2
	r := &blockingReader{chunks: [][]byte{
		[]byte(frame[:cut]),
		[]byte(frame[cut:] + "\n"),
	}}
	var out, errOut bytes.Buffer
	var writtenBeforeDecode []int
	r.onRead = func() { writtenBeforeDecode = append(writtenBeforeDecode, out.Len()) }

	if err := New(nil, &errOut).Serve(context.Background(), r, &out); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if len(writtenBeforeDecode) < 2 {
		t.Fatalf("expected the frame in two reads, got %d", len(writtenBeforeDecode))
	}
	for _, n := range writtenBeforeDecode {
		if n != 0 {
			t.Fatalf("stdout held %d bytes before initialize was decoded", n)
		}
	}
	if out.Len() == 0 {
		t.Fatal("no response written after initialize")
	}
	var resp Response
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Error != nil {
		t.Fatalf("unexpected error: %+v", resp.Error)
	}
	if got := resultMap(t, resp)["protocolVersion"]; got != DefaultProtocolVersion {
		t.Errorf("protocolVersion = %v, want %s", got, DefaultProtocolVersion)
	}
}
