package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hamzahraihan/antakarsa/internal/agent"
	"github.com/hamzahraihan/antakarsa/internal/git"
	"github.com/hamzahraihan/antakarsa/internal/runner"
	"github.com/hamzahraihan/antakarsa/internal/store"
	"github.com/hamzahraihan/antakarsa/internal/task"
)

// newLogHandler builds a Handler over a real store seeded with one task, so a
// resources/read test exercises the paging path end to end.
func newLogHandler(t *testing.T, taskID string) (*Handler, *store.Store, string) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Create(ctx, store.Task{
		ID:           taskID,
		Name:         "log-test",
		Mode:         "launch",
		Status:       "running",
		RepoRoot:     dir,
		WorktreePath: dir,
		Branch:       "ak/log-test",
		BaseBranch:   "main",
	}); err != nil {
		t.Fatalf("Create task: %v", err)
	}
	svc := task.New(dir, st, git.New(dir), &agent.Fake{}, runner.Direct{}, task.Config{})
	return NewHandler(svc), st, dir
}

func readLogText(t *testing.T, h *Handler, taskID string) string {
	t.Helper()
	result, rpcErr := h.readResource(context.Background(),
		json.RawMessage(`{"uri":"antakarsa://task/`+taskID+`/log"}`))
	if rpcErr != nil {
		t.Fatalf("readResource: %+v", rpcErr)
	}
	m, ok := result.(map[string]any)
	if !ok {
		t.Fatalf("result = %T, want map", result)
	}
	contents, ok := m["contents"].([]any)
	if !ok || len(contents) != 1 {
		t.Fatalf("contents = %#v, want one entry", m["contents"])
	}
	entry, ok := contents[0].(map[string]any)
	if !ok {
		t.Fatalf("content = %T, want map", contents[0])
	}
	text, ok := entry["text"].(string)
	if !ok {
		t.Fatalf("text = %T, want string", entry["text"])
	}
	return text
}

func TestReadResourceReturnsASmallLogWhole(t *testing.T) {
	const taskID = "t_smalllog"
	h, st, _ := newLogHandler(t, taskID)
	for i := 0; i < 3; i++ {
		if err := st.AppendEvent(context.Background(), taskID, "stdout", fmt.Sprintf("line %d", i)); err != nil {
			t.Fatalf("AppendEvent: %v", err)
		}
	}
	text := readLogText(t, h, taskID)
	for i := 0; i < 3; i++ {
		if !strings.Contains(text, fmt.Sprintf("line %d", i)) {
			t.Errorf("text is missing line %d: %q", i, text)
		}
	}
	if strings.Contains(text, "truncated") {
		t.Errorf("small log was truncated: %q", text)
	}
}

func TestReadResourceCapsALargeLog(t *testing.T) {
	const taskID = "t_biglog"
	h, st, _ := newLogHandler(t, taskID)
	ctx := context.Background()
	const events = 400
	message := strings.Repeat("x", 4096)
	for i := 0; i < events; i++ {
		if err := st.AppendEvent(ctx, taskID, "stdout", fmt.Sprintf("%d %s", i, message)); err != nil {
			t.Fatalf("AppendEvent %d: %v", i, err)
		}
	}

	text := readLogText(t, h, taskID)
	if len(text) > maxLogResourceBytes {
		t.Fatalf("resource text = %d bytes, want <= %d", len(text), maxLogResourceBytes)
	}
	if !strings.Contains(text, "[log truncated") {
		t.Fatalf("large log has no truncation marker (len %d)", len(text))
	}
	if !strings.Contains(text, "next seq") {
		t.Fatalf("truncation marker does not name the next seq: %q", text[len(text)-120:])
	}
	// The first event is always shown; the last is dropped by the cap.
	if !strings.Contains(text, "0 "+message) {
		t.Error("the first event is missing")
	}
}
