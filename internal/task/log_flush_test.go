package task

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hamzahraihan/antakarsa/internal/agent"
	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/git"
	"github.com/hamzahraihan/antakarsa/internal/runner"
)

// TestSuperviseFlushesLogTailBeforeCompletion proves the batched log writer is
// drained before the terminal status is recorded: every line the child emitted
// is in the store, and the terminal lifecycle event is still the last one.
func TestSuperviseFlushesLogTailBeforeCompletion(t *testing.T) {
	dir, st := newTestRepo(t)
	const lines = 250
	script := make([]agent.Event, 0, lines)
	for i := 0; i < lines; i++ {
		script = append(script, agent.Event{Type: "log", Message: fmt.Sprintf("tail line %d", i)})
	}
	fake := &agent.Fake{Script: agent.Script{Events: script}}
	svc := New(dir, st, git.New(dir), fake, runner.Direct{}, Config{LaunchSupervisor: noSupervisor})

	res, err := launch(t, svc, "log-tail", contract.CreateTaskArgs{Prompt: "p"})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}

	events, err := st.Events(context.Background(), res.TaskID)
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	stdout := 0
	for _, event := range events {
		if event.Kind == string(runner.StreamStdout) {
			stdout++
		}
	}
	if stdout != lines {
		t.Fatalf("stored %d stdout events, want %d: the tail was lost", stdout, lines)
	}
	last := events[len(events)-1]
	if last.Kind != "lifecycle" || !strings.HasPrefix(last.Message, "finished status=") {
		t.Fatalf("last event = %q %q, want the terminal lifecycle event", last.Kind, last.Message)
	}

	data, err := os.ReadFile(filepath.Join(dir, ".ak", "logs", res.TaskID+".log"))
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	if !strings.Contains(string(data), fmt.Sprintf("tail line %d", lines-1)) {
		t.Fatal("the log file is missing the tail: its buffer was not flushed")
	}
}
