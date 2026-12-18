package cli

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/agent"
	"github.com/hamzahraihan/antakarsa/internal/git"
	"github.com/hamzahraihan/antakarsa/internal/mcp"
	"github.com/hamzahraihan/antakarsa/internal/runner"
	"github.com/hamzahraihan/antakarsa/internal/store"
	"github.com/hamzahraihan/antakarsa/internal/task"
)

// TestLazyMCPHandlerWiresOnce is the regression test for the lazy handler's
// unchecked check-and-set: mcp.Server dispatches requests in their own
// goroutines, so two first calls (resources/list and tools/call) could both
// observe inner == nil and both run wire() - two stores, one leaked, and a
// data race on the fields. The assertions pin the observable half: exactly one
// wiring run and one shared store. Run under -race, the test also fails on any
// unsynchronised access to the handler's fields.
func TestLazyMCPHandlerWiresOnce(t *testing.T) {
	root := t.TempDir()
	dbPath := filepath.Join(root, "lazy.db")

	var calls atomic.Int32
	var mu sync.Mutex
	var opened []*store.Store

	h := &lazyMCPHandler{
		repo: root,
		wireFn: func(repoRoot, sessionID, agentName string, sandbox bool) (*wired, error) {
			calls.Add(1)
			// Keep the window open so the unfixed check-and-set has time to
			// let the second caller into wire() as well.
			time.Sleep(20 * time.Millisecond)
			st, err := store.Open(context.Background(), dbPath)
			if err != nil {
				return nil, err
			}
			mu.Lock()
			opened = append(opened, st)
			mu.Unlock()
			g := git.New(root)
			return &wired{
				repoRoot: root,
				store:    st,
				git:      g,
				service:  task.New(root, st, g, &agent.Fake{}, runner.Direct{}, task.Config{}),
				dbPath:   dbPath,
			}, nil
		},
	}

	type call struct {
		method string
		params json.RawMessage
	}
	firstCalls := []call{
		{method: "resources/list"},
		{method: "tools/call", params: json.RawMessage(`{"name":"list_tasks","arguments":{}}`)},
	}

	// Both calls wait on start, so they really are concurrent first calls.
	start := make(chan struct{})
	results := make(chan *mcp.Error, len(firstCalls))
	var wg sync.WaitGroup
	for _, c := range firstCalls {
		wg.Add(1)
		go func(c call) {
			defer wg.Done()
			<-start
			_, rpcErr := h.Handle(context.Background(), c.method, c.params)
			results <- rpcErr
		}(c)
	}
	close(start)
	wg.Wait()
	close(results)

	for rpcErr := range results {
		if rpcErr != nil {
			t.Fatalf("first call failed: %+v", rpcErr)
		}
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("wire ran %d times, want exactly 1", got)
	}

	h.mu.Lock()
	shared := h.wired
	h.mu.Unlock()
	mu.Lock()
	stores := append([]*store.Store(nil), opened...)
	mu.Unlock()
	if shared == nil || len(stores) != 1 || shared.store != stores[0] {
		t.Fatalf("store not shared: wired=%p opened stores=%d", shared, len(stores))
	}

	// Shutdown closes the one shared store.
	h.Close()
	if _, err := stores[0].LastEventID(context.Background()); err == nil {
		t.Fatal("store still usable after Close, want it closed")
	}
}
