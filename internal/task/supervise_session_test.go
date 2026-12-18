package task

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"testing"

	"github.com/hamzahraihan/antakarsa/internal/agent"
	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/git"
	"github.com/hamzahraihan/antakarsa/internal/runner"
	"github.com/hamzahraihan/antakarsa/internal/store"
	_ "modernc.org/sqlite"
)

// installAgentSessionWriteRecorder adds a trigger that logs every UPDATE of
// tasks.agent_session_id into the task's own event log. The store exposes no
// statement trace, but its event log is readable through the store API, so
// this is how a test counts the writes the supervisor issues.
func installAgentSessionWriteRecorder(t *testing.T, dbPath string) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw database: %v", err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close raw database: %v", err)
		}
	}()
	_, err = db.Exec(`
		CREATE TRIGGER record_agent_session_write
		AFTER UPDATE OF agent_session_id ON tasks
		BEGIN
			INSERT INTO task_events (task_id, seq, at, kind, message)
			VALUES (NEW.id,
				(SELECT COALESCE(MAX(seq), 0) + 1 FROM task_events WHERE task_id = NEW.id),
				strftime('%Y-%m-%dT%H:%M:%fZ', 'now'),
				'agent_session_write', NEW.agent_session_id);
		END`)
	if err != nil {
		t.Fatalf("create write-recording trigger: %v", err)
	}
}

// runSessionEvents supervises one fake-agent run that emits events with the
// given session IDs, and returns the stored task and every agent session value
// that was actually written, in order.
func runSessionEvents(t *testing.T, events []agent.Event) (store.Task, []string) {
	t.Helper()
	ctx := context.Background()
	dir, st := newTestRepo(t)
	installAgentSessionWriteRecorder(t, st.Path())

	fake := &agent.Fake{Script: agent.Script{Events: events}}
	svc := New(dir, st, git.New(dir), fake, runner.Direct{}, Config{LaunchSupervisor: noSupervisor})
	res, err := launch(t, svc, "session-writes", contract.CreateTaskArgs{Prompt: "p"})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	task, err := st.Get(ctx, res.TaskID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	log, err := st.Events(ctx, res.TaskID)
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	var writes []string
	for _, event := range log {
		if event.Kind == "agent_session_write" {
			writes = append(writes, event.Message)
		}
	}
	return task, writes
}

// TestSupervisePersistsAgentSessionOnlyWhenItChanges pins that a session ID
// repeated on every event line costs one UPDATE, not one per line, while a
// changed ID is still persisted (resume_task reads the last stored value).
func TestSupervisePersistsAgentSessionOnlyWhenItChanges(t *testing.T) {
	const lines = 50
	repeat := func(session string) []agent.Event {
		events := make([]agent.Event, lines)
		for i := range events {
			events[i] = agent.Event{Type: "log", Message: fmt.Sprintf("line %d", i), SessionID: session}
		}
		return events
	}
	cases := []struct {
		name   string
		events []agent.Event
		want   []string
	}{
		{"constant", repeat("sess-1"), []string{"sess-1"}},
		{"changes", append(repeat("sess-1"), repeat("sess-2")...), []string{"sess-1", "sess-2"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			task, writes := runSessionEvents(t, tc.events)
			if !slices.Equal(writes, tc.want) {
				t.Fatalf("agent session writes = %v, want %v", writes, tc.want)
			}
			if last := tc.want[len(tc.want)-1]; task.AgentSessionID != last {
				t.Fatalf("stored agent session = %q, want %q", task.AgentSessionID, last)
			}
		})
	}
}
