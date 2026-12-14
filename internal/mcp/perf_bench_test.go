package mcp

import (
	"context"
	"testing"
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
