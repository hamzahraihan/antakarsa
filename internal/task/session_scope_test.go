package task

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/agent"
	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/git"
	"github.com/hamzahraihan/antakarsa/internal/runner"
	"github.com/hamzahraihan/antakarsa/internal/store"
)

// seedSessionTask inserts one completed task stamped with session (nil for a
// session-less task) directly in the store, as tasks from different host
// sessions would appear in a shared database.
func seedSessionTask(t *testing.T, st *store.Store, id string, session *string) {
	t.Helper()
	if err := st.Create(context.Background(), store.Task{
		ID:         id,
		Name:       "scope-test",
		Mode:       "attach",
		Status:     string(contract.StatusCompleted),
		Outcome:    "succeeded",
		Agent:      "fake",
		RepoRoot:   "/repo",
		Branch:     "ak/" + id,
		BaseBranch: "main",
		SessionID:  session,
	}); err != nil {
		t.Fatalf("Create %s: %v", id, err)
	}
}

func strPtr(s string) *string { return &s }

// TestSuperviseAgentSessionDoesNotHideTaskFromHostScope is the regression
// test for the session conflation: the host session is stamped at create,
// the agent then reports its own session on an event, and a scoped service
// for the host session must still list and read its own launched task,
// with the agent session recorded separately in agent_session_id.
func TestSuperviseAgentSessionDoesNotHideTaskFromHostScope(t *testing.T) {
	dir, st := newTestRepo(t)
	fake := &agent.Fake{Script: agent.Script{
		Events: []agent.Event{{Type: "system", Subtype: "init", SessionID: "agent-sess"}},
	}}
	svc := New(dir, st, git.New(dir), fake, runner.Direct{}, Config{
		SessionID:        "host-sess",
		SessionScope:     "host-sess",
		LaunchSupervisor: noSupervisor,
	})

	res, err := launch(t, svc, "agent-session-scope", contract.CreateTaskArgs{Prompt: "p"})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}

	task, err := st.Get(context.Background(), res.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.SessionID == nil || *task.SessionID != "host-sess" {
		t.Fatalf("host SessionID = %v, want host-sess untouched by the agent event", task.SessionID)
	}
	if task.AgentSessionID != "agent-sess" {
		t.Fatalf("AgentSessionID = %q, want agent-sess stored separately", task.AgentSessionID)
	}

	// The scoped service still sees its own task in List (via the summary
	// projection's session_id) and through the getTask gate in Status.
	list, err := svc.List(context.Background(), "")
	if err != nil {
		t.Fatalf("scoped List: %v", err)
	}
	if len(list.Tasks) != 1 || list.Tasks[0].TaskID != res.TaskID {
		t.Fatalf("scoped List = %+v, want only own task %s", list.Tasks, res.TaskID)
	}
	if _, err := svc.Status(context.Background(), res.TaskID); err != nil {
		t.Fatalf("scoped Status own task: %v", err)
	}
}

// TestSessionScopeListAndReads covers row-7 session scoping at the service
// layer: a scoped service lists and reads only its own session's tasks, and
// another session's task is indistinguishable from a missing one.
func TestSessionScopeListAndReads(t *testing.T) {
	dir, st := newTestRepo(t)
	seedSessionTask(t, st, "t_scope_a", strPtr("sess-a"))
	seedSessionTask(t, st, "t_scope_b", strPtr("sess-b"))
	seedSessionTask(t, st, "t_scope_none", nil)
	if err := st.AppendEvent(context.Background(), "t_scope_b", "lifecycle", "b event"); err != nil {
		t.Fatalf("AppendEvent: %v", err)
	}

	scoped := testService(dir, st, Config{SessionScope: "sess-a"})

	// List returns only the scoped session's task (empty-session excluded).
	list, err := scoped.List(context.Background(), "")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list.Tasks) != 1 || list.Tasks[0].TaskID != "t_scope_a" {
		t.Fatalf("scoped List = %+v, want only t_scope_a", list.Tasks)
	}
	// The projection carries session_id internally, but the serialized
	// summary must not gain a field: contract.TaskSummary and
	// schemas/list_tasks.json have no session property.
	raw, err := json.Marshal(list)
	if err != nil {
		t.Fatalf("marshal List: %v", err)
	}
	if strings.Contains(string(raw), "session") {
		t.Fatalf("List JSON = %s, want no session field leaked from the projection", raw)
	}

	// The scoped service's legacy SessionID-only construction scopes too:
	// the CLI wires --session into SessionID, and that must not lose the
	// confinement.
	legacy := testService(dir, st, Config{SessionID: "sess-a"})
	legacyList, err := legacy.List(context.Background(), "")
	if err != nil {
		t.Fatalf("legacy List: %v", err)
	}
	if len(legacyList.Tasks) != 1 || legacyList.Tasks[0].TaskID != "t_scope_a" {
		t.Fatalf("legacy-scoped List = %+v, want only t_scope_a", legacyList.Tasks)
	}

	// Own task: readable by every read-by-id method.
	if _, err := scoped.Status(context.Background(), "t_scope_a"); err != nil {
		t.Fatalf("Status own: %v", err)
	}
	if _, _, err := scoped.EventsAfter(context.Background(), "t_scope_a", 0, 10); err != nil {
		t.Fatalf("EventsAfter own: %v", err)
	}
	waitRes, err := scoped.Wait(context.Background(), []string{"t_scope_a"}, time.Minute)
	if err != nil {
		t.Fatalf("Wait own: %v", err)
	}
	if waitRes.Outcome != "finished" {
		t.Fatalf("Wait own outcome = %q, want finished", waitRes.Outcome)
	}

	// Another session's task (and a session-less one): NotFound from every
	// read-by-id method, identical to a task that does not exist.
	for _, id := range []string{"t_scope_b", "t_scope_none", "t_scope_missing"} {
		if _, err := scoped.Status(context.Background(), id); !errors.Is(err, contract.ErrNotFound) {
			t.Errorf("Status(%s) error = %v, want ErrNotFound", id, err)
		}
		if _, err := scoped.Diff(context.Background(), contract.GetDiffArgs{TaskID: id}); !errors.Is(err, contract.ErrNotFound) {
			t.Errorf("Diff(%s) error = %v, want ErrNotFound", id, err)
		}
		if _, err := scoped.CheckConflicts(context.Background(), id); !errors.Is(err, contract.ErrNotFound) {
			t.Errorf("CheckConflicts(%s) error = %v, want ErrNotFound", id, err)
		}
		if _, err := scoped.Events(context.Background(), id); !errors.Is(err, contract.ErrNotFound) {
			t.Errorf("Events(%s) error = %v, want ErrNotFound", id, err)
		}
		if _, _, err := scoped.EventsAfter(context.Background(), id, 0, 10); !errors.Is(err, contract.ErrNotFound) {
			t.Errorf("EventsAfter(%s) error = %v, want ErrNotFound", id, err)
		}
		if _, err := scoped.Wait(context.Background(), []string{id}, time.Second); !errors.Is(err, contract.ErrNotFound) {
			t.Errorf("Wait(%s) error = %v, want ErrNotFound", id, err)
		}
	}

	// Unscoped (legacy CLI without --session): sees everything, as before.
	unscoped := testService(dir, st, Config{})
	all, err := unscoped.List(context.Background(), "")
	if err != nil {
		t.Fatalf("unscoped List: %v", err)
	}
	if len(all.Tasks) != 3 {
		t.Fatalf("unscoped List returned %d tasks, want 3", len(all.Tasks))
	}
	if _, err := unscoped.Status(context.Background(), "t_scope_b"); err != nil {
		t.Fatalf("unscoped Status(t_scope_b): %v", err)
	}
	events, err := unscoped.Events(context.Background(), "t_scope_b")
	if err != nil {
		t.Fatalf("unscoped Events(t_scope_b): %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("unscoped Events(t_scope_b) = %d events, want 1", len(events))
	}
}
