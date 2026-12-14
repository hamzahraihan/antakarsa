package mcp

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/agent"
	"github.com/hamzahraihan/antakarsa/internal/git"
	"github.com/hamzahraihan/antakarsa/internal/runner"
	"github.com/hamzahraihan/antakarsa/internal/store"
	"github.com/hamzahraihan/antakarsa/internal/task"
)

// newListHandler builds a Handler over a real store, so resources/list goes
// through the same summary listing the MCP server uses.
func newListHandler(t *testing.T) (*Handler, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(context.Background(), filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := task.New(dir, st, git.New(dir), &agent.Fake{}, runner.Direct{}, task.Config{})
	return NewHandler(svc), st
}

// TestListResourcesMatchesTaskSummaries pins the resources/list output: every
// listed task becomes one log URI, newest first, and a task with a large prompt
// or stored violations is no different from any other.
func TestListResourcesMatchesTaskSummaries(t *testing.T) {
	h, st := newListHandler(t)
	ctx := context.Background()
	base := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	for i := 0; i < 3; i++ {
		task := store.Task{
			ID:           fmt.Sprintf("t_%d", i),
			Name:         "resource-test",
			Mode:         "attach",
			Status:       "running",
			Branch:       "ak/resource-test",
			WorktreePath: "/repo/.ak/worktree-resource-test",
			BaseBranch:   "main",
			CreatedAt:    base.Add(time.Duration(i) * time.Minute),
		}
		if i == 1 {
			task.Prompt = strings.Repeat("p", 8<<10)
			task.Violations = `[{"op":"write","path":"/repo/x"}]`
			msg := "boom"
			task.Error = &msg
		}
		if err := st.Create(ctx, task); err != nil {
			t.Fatalf("Create %d: %v", i, err)
		}
	}

	result := h.listResources(ctx)
	m, ok := result.(map[string]any)
	if !ok {
		t.Fatalf("listResources = %T, want map", result)
	}
	resources, ok := m["resources"].([]any)
	if !ok {
		t.Fatalf("resources = %T, want []any", m["resources"])
	}
	want := []string{
		"antakarsa://task/t_2/log",
		"antakarsa://task/t_1/log",
		"antakarsa://task/t_0/log",
	}
	if len(resources) != len(want) {
		t.Fatalf("resources/list returned %d entries, want %d", len(resources), len(want))
	}
	for i, raw := range resources {
		entry, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("resource %d = %T, want map", i, raw)
		}
		if entry["uri"] != want[i] {
			t.Errorf("resource %d uri = %v, want %s", i, entry["uri"], want[i])
		}
		if entry["name"] != fmt.Sprintf("Task %s log", strings.TrimSuffix(strings.TrimPrefix(want[i], taskLogPrefix), "/log")) {
			t.Errorf("resource %d name = %v", i, entry["name"])
		}
		if entry["mimeType"] != "text/plain" {
			t.Errorf("resource %d mimeType = %v, want text/plain", i, entry["mimeType"])
		}
	}
}

// TestListResourcesEmptyStore covers the empty listing: an empty slice, not an
// error, so a host can call resources/list before any task exists.
func TestListResourcesEmptyStore(t *testing.T) {
	h, _ := newListHandler(t)
	result := h.listResources(context.Background())
	m, ok := result.(map[string]any)
	if !ok {
		t.Fatalf("listResources = %T, want map", result)
	}
	resources, ok := m["resources"].([]any)
	if !ok {
		t.Fatalf("resources = %T, want []any", m["resources"])
	}
	if len(resources) != 0 {
		t.Fatalf("resources = %v, want none", resources)
	}
}
