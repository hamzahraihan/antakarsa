package mcp

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/hamzahraihan/antakarsa/internal/contract"
)

// BenchmarkListTools measures rendering the static tools/list catalog. The
// first call is warmed out so the measurement is the cached-schema cost.
func BenchmarkListTools(b *testing.B) {
	_ = ListTools()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = ListTools()
	}
}

// BenchmarkHandleToolsList measures the handler path a host's tools/list
// request takes. It needs no task service, so a zero Handler is the real path.
func BenchmarkHandleToolsList(b *testing.B) {
	ctx := context.Background()
	h := &Handler{}
	if _, rpcErr := h.Handle(ctx, "tools/list", nil); rpcErr != nil {
		b.Fatalf("warm-up tools/list: %+v", rpcErr)
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, rpcErr := h.Handle(ctx, "tools/list", nil); rpcErr != nil {
			b.Fatalf("tools/list: %+v", rpcErr)
		}
	}
}

// BenchmarkEncodeLargeToolResult measures encoding a multi-MiB get_diff-style
// response. double-encoded is the old shape, where structuredContent held the
// live object and was marshalled again with the response; single-encoded is
// what the server writes now, reusing content[0].text's bytes as raw JSON.
func BenchmarkEncodeLargeToolResult(b *testing.B) {
	diff := strings.Repeat("+ changed line with \"quotes\" and <html> & more\n", 1<<16)
	result, rpcErr := toolResult(contract.GetDiffResult{TaskID: "t-1", Branch: "b", Diff: diff}, nil)
	if rpcErr != nil {
		b.Fatalf("toolResult: %+v", rpcErr)
	}

	cases := []struct {
		name    string
		payload any
	}{
		{"double-encoded", result},
		{"single-encoded", singleEncoded(result)},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			resp := Response{JSONRPC: "2.0", ID: json.RawMessage(`1`), Result: tc.payload}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if err := Encode(io.Discard, resp); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
