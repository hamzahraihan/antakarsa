package task

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/git"
	"github.com/hamzahraihan/antakarsa/internal/runner"
	"github.com/hamzahraihan/antakarsa/internal/store"
)

// seedOccupant inserts a task row directly for session-status and session-cap
// tests, with a controllable status, session bucket (nil = legacy NULL) and
// creation time.
func seedOccupant(t *testing.T, st *store.Store, dir, id, name, status string, session *string, createdAt time.Time) {
	t.Helper()
	if err := st.Create(context.Background(), store.Task{
		ID:           id,
		Name:         name,
		Title:        name,
		Prompt:       "p",
		Mode:         "attach",
		Status:       status,
		Outcome:      "unknown",
		Agent:        "fake",
		RepoRoot:     dir,
		WorktreePath: filepath.Join(dir, ".ak", "worktree-"+id),
		Branch:       "ak/" + id,
		BaseBranch:   "main",
		SessionID:    session,
		CreatedAt:    createdAt,
	}); err != nil {
		t.Fatalf("seed occupant %s: %v", id, err)
	}
}

// JSON-round-trip the envelope so assertions run against the exact wire shape
// (details is a JSON object, active_tasks is an array of objects).
func envelopeJSON(t *testing.T, err error) map[string]any {
	t.Helper()
	raw, marshalErr := json.Marshal(contract.ErrorEnvelopeFor(err))
	if marshalErr != nil {
		t.Fatalf("marshal envelope: %v", marshalErr)
	}
	var env map[string]any
	if unmarshalErr := json.Unmarshal(raw, &env); unmarshalErr != nil {
		t.Fatalf("unmarshal envelope: %v", unmarshalErr)
	}
	return env
}

// TestSessionLimitErrorOnCreateNamesOccupants covers a default/empty session
// at its limit: legacy NULL-session and explicit-empty tasks plus a live
// reservation occupy the slots, the structured error carries code
// session_task_limit with the session label, limit, active count and one entry
// per occupant, and nothing is created for the refused task.
func TestSessionLimitErrorOnCreateNamesOccupants(t *testing.T) {
	t.Setenv("ANTAKARSA_DEPTH", "")
	ctx := context.Background()
	dir, st := newTestRepo(t)
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	empty := ""
	seedOccupant(t, st, dir, "t_legacy", "legacy-task", string(contract.StatusAttached), nil, base)
	seedOccupant(t, st, dir, "t_conflicted", "conflicted-task", string(contract.StatusConflicted), &empty, base.Add(time.Second))
	res, err := st.Reserve(ctx, store.ReserveOptions{ID: "r_live", SessionID: "", Mode: "attach"})
	if err != nil {
		t.Fatalf("Reserve live: %v", err)
	}

	svc := testService(dir, st, Config{
		MaxConcurrent:      10,
		MaxTasksPerSession: 3,
		LaunchSupervisor:   noSupervisor,
	})
	_, err = svc.Create(ctx, contract.CreateTaskArgs{
		Name: "over-limit", Prompt: "p", Mode: contract.ModeAttach,
	})
	if !errors.Is(err, contract.ErrMaxTasks) {
		t.Fatalf("Create over limit error = %v, want ErrMaxTasks", err)
	}
	if code := contract.ErrorCodeFor(err); code != contract.CodeSessionTaskLimit {
		t.Fatalf("code = %q, want %q", code, contract.CodeSessionTaskLimit)
	}
	if !strings.Contains(err.Error(), "session (default) reached its limit of 3 active tasks") {
		t.Fatalf("error = %q, want the human refusal naming the default session and limit", err)
	}

	env := envelopeJSON(t, err)
	if env["ok"] != false || env["code"] != contract.CodeSessionTaskLimit {
		t.Fatalf("envelope = %v, want ok false code session_task_limit", env)
	}
	details, ok := env["details"].(map[string]any)
	if !ok {
		t.Fatalf("details = %T, want an object", env["details"])
	}
	if details["session"] != "(default)" {
		t.Errorf("details.session = %v, want (default)", details["session"])
	}
	if details["limit_kind"] != "session" {
		t.Errorf("details.limit_kind = %v, want session", details["limit_kind"])
	}
	if n := int(details["limit"].(float64)); n != 3 {
		t.Errorf("details.limit = %d, want 3", n)
	}
	if n := int(details["active_count"].(float64)); n != 3 {
		t.Errorf("details.active_count = %d, want 3", n)
	}
	if n := int(details["remaining"].(float64)); n != 0 {
		t.Errorf("details.remaining = %d, want 0", n)
	}
	tasks, ok := details["active_tasks"].([]any)
	if !ok {
		t.Fatalf("details.active_tasks = %T, want an array", details["active_tasks"])
	}
	if len(tasks) != 3 {
		t.Fatalf("active_tasks = %d entries, want 3 (one per counted slot): %v", len(tasks), tasks)
	}
	byID := map[string]map[string]any{}
	for _, raw := range tasks {
		entry, _ := raw.(map[string]any)
		id, _ := entry["task_id"].(string)
		byID[id] = entry
		for _, key := range []string{"task_id", "kind", "name", "repo_root", "mode", "status", "created_at"} {
			if _, present := entry[key]; !present {
				t.Errorf("occupant %s missing %q: %v", id, key, entry)
			}
		}
		if entry["repo_root"] != dir {
			t.Errorf("occupant %s repo_root = %v, want %s", id, entry["repo_root"], dir)
		}
	}
	for _, id := range []string{"t_legacy", "t_conflicted", "r_live"} {
		if _, present := byID[id]; !present {
			t.Errorf("occupant %s missing from active_tasks: %v", id, tasks)
		}
	}
	if got := byID["t_legacy"]; got["kind"] != "task" || got["name"] != "legacy-task" || got["status"] != "attached" {
		t.Errorf("legacy occupant = %v, want task legacy-task attached", got)
	}
	if got := byID["t_conflicted"]; got["kind"] != "task" || got["name"] != "conflicted-task" || got["status"] != "conflicted" {
		t.Errorf("conflicted occupant = %v, want task conflicted-task conflicted", got)
	}
	if got := byID["r_live"]; got["kind"] != "reservation" || got["name"] != nil || got["status"] != "reserved" || got["mode"] != "attach" {
		t.Errorf("reservation occupant = %v, want reservation with null name and reserved status (id %s)", got, res.ID)
	}
	if !strings.Contains(res.ID, "r_live") {
		t.Errorf("reservation id = %q, want r_live", res.ID)
	}

	// The refusal reserved nothing and created no worktree.
	matches, globErr := filepath.Glob(filepath.Join(dir, ".ak", "worktree-over-limit*"))
	if globErr != nil {
		t.Fatal(globErr)
	}
	if len(matches) != 0 {
		t.Fatalf("refused create left worktree directories: %v", matches)
	}
}

// TestSessionLimitErrorOnCreateIsScopedToTheSessionBucket pins that a named
// session counts only its own active tasks (terminal and other sessions
// excluded) and reports its own label.
func TestSessionLimitErrorOnCreateIsScopedToTheSessionBucket(t *testing.T) {
	t.Setenv("ANTAKARSA_DEPTH", "")
	ctx := context.Background()
	dir, st := newTestRepo(t)
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	sessA := "sess-a"
	sessB := "sess-b"
	seedOccupant(t, st, dir, "t_a_running", "a-running", string(contract.StatusRunning), &sessA, base)
	seedOccupant(t, st, dir, "t_a_done", "a-done", string(contract.StatusCompleted), &sessA, base.Add(time.Second))
	seedOccupant(t, st, dir, "t_b_running", "b-running", string(contract.StatusRunning), &sessB, base.Add(2*time.Second))

	svc := testService(dir, st, Config{
		SessionID:          "sess-a",
		MaxConcurrent:      10,
		MaxTasksPerSession: 1,
		LaunchSupervisor:   noSupervisor,
	})
	_, err := svc.Create(ctx, contract.CreateTaskArgs{
		Name: "named-over", Prompt: "p", Mode: contract.ModeAttach,
	})
	if !errors.Is(err, contract.ErrMaxTasks) {
		t.Fatalf("Create over limit error = %v, want ErrMaxTasks", err)
	}
	details := contract.DetailsFor(err)
	session, _ := details["session"].(string)
	if session != "sess-a" {
		t.Errorf("details.session = %q, want sess-a", session)
	}
	entries, ok := details["active_tasks"].([]contract.SessionActiveTask)
	if !ok {
		t.Fatalf("details.active_tasks = %T, want []contract.SessionActiveTask", details["active_tasks"])
	}
	if len(entries) != 1 || entries[0].TaskID != "t_a_running" || entries[0].Kind != store.ActiveKindTask {
		t.Fatalf("active_tasks = %+v, want only t_a_running (terminal and sess-b excluded)", entries)
	}
	if entries[0].Name == nil || *entries[0].Name != "a-running" {
		t.Errorf("entry name = %v, want a-running", entries[0].Name)
	}
	if entries[0].RepoRoot != dir || entries[0].Mode != contract.ModeAttach || entries[0].Status != string(contract.StatusRunning) {
		t.Errorf("entry = %+v, want repo %s mode attach status running", entries[0], dir)
	}
}

// TestSessionLimitErrorOnResumeNamesOccupants covers a refused resume: the
// completed task being resumed is terminal and not an occupant, while the
// running task and live reservation holding the session's limit are listed.
func TestSessionLimitErrorOnResumeNamesOccupants(t *testing.T) {
	t.Setenv("ANTAKARSA_DEPTH", "")
	ctx := context.Background()
	dir, st := newTestRepo(t)
	svc := New(dir, st, git.New(dir), resumableFake(), runner.Direct{}, Config{
		SessionID:          "sess-resume",
		MaxConcurrent:      10,
		MaxTasksPerSession: 2,
		LaunchSupervisor:   noSupervisor,
	})
	done := setupCompletedTask(t, svc, st, "resume-session-full")
	sess := "sess-resume"
	seedOccupant(t, st, dir, "t_blocker", "blocker-task", string(contract.StatusRunning), &sess, time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	if _, err := st.Reserve(ctx, store.ReserveOptions{ID: "r_resume_live", SessionID: "sess-resume", Mode: "attach"}); err != nil {
		t.Fatalf("Reserve: %v", err)
	}

	_, err := svc.Resume(ctx, done.TaskID, "again", 0)
	if !errors.Is(err, contract.ErrMaxTasks) {
		t.Fatalf("Resume at session limit error = %v, want ErrMaxTasks", err)
	}
	if contract.ErrorCodeFor(err) != contract.CodeSessionTaskLimit {
		t.Fatalf("code = %q, want session_task_limit", contract.ErrorCodeFor(err))
	}
	env := envelopeJSON(t, err)
	details := env["details"].(map[string]any)
	if details["session"] != "sess-resume" {
		t.Errorf("details.session = %v, want sess-resume", details["session"])
	}
	if int(details["limit"].(float64)) != 2 || int(details["active_count"].(float64)) != 2 || int(details["remaining"].(float64)) != 0 {
		t.Errorf("details = %v, want limit 2 active_count 2 remaining 0", details)
	}
	tasks := details["active_tasks"].([]any)
	if len(tasks) != 2 {
		t.Fatalf("active_tasks = %v, want 2 entries", tasks)
	}
	seen := map[string]string{}
	for _, raw := range tasks {
		entry := raw.(map[string]any)
		seen[entry["task_id"].(string)] = entry["kind"].(string)
	}
	if seen["t_blocker"] != "task" || seen["r_resume_live"] != "reservation" {
		t.Fatalf("active_tasks = %v, want t_blocker (task) and r_resume_live (reservation)", tasks)
	}
	if _, present := seen[done.TaskID]; present {
		t.Fatalf("completed task %s appeared as an occupant: %v", done.TaskID, tasks)
	}
	stored, err := st.Get(ctx, done.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != string(contract.StatusCompleted) {
		t.Fatalf("refused resume moved the task to %s, want completed", stored.Status)
	}
}

// TestConcurrencyLimitKeepsItsCodeAndNamesTheKind pins that the global
// concurrency cap still behaves as before (ErrMaxTasks, readable message) and
// is distinguished from the session limit by details.limit_kind.
func TestConcurrencyLimitKeepsItsCodeAndNamesTheKind(t *testing.T) {
	t.Setenv("ANTAKARSA_DEPTH", "")
	ctx := context.Background()
	dir, st := newTestRepo(t)
	svc := testService(dir, st, Config{
		MaxConcurrent:      1,
		MaxTasksPerSession: 10,
		LaunchSupervisor:   noSupervisor,
	})
	if _, err := svc.Create(ctx, contract.CreateTaskArgs{Name: "first", Prompt: "p", Mode: contract.ModeLaunch}); err != nil {
		t.Fatalf("first Create: %v", err)
	}
	_, err := svc.Create(ctx, contract.CreateTaskArgs{Name: "second", Prompt: "p", Mode: contract.ModeLaunch})
	if !errors.Is(err, contract.ErrMaxTasks) {
		t.Fatalf("second Create error = %v, want ErrMaxTasks", err)
	}
	if contract.ErrorCodeFor(err) != contract.CodeSessionTaskLimit {
		t.Fatalf("code = %q, want session_task_limit (ErrMaxTasks)", contract.ErrorCodeFor(err))
	}
	if !strings.Contains(err.Error(), "concurrency cap of 1 running agents reached") {
		t.Fatalf("error = %q, want the existing concurrency message", err)
	}
	details := contract.DetailsFor(err)
	if details["limit_kind"] != "concurrency" || details["max_concurrent"] != 1 {
		t.Fatalf("details = %v, want limit_kind concurrency and max_concurrent 1", details)
	}
	if _, hasTasks := details["active_tasks"]; hasTasks {
		t.Errorf("concurrency details = %v, want no session active_tasks list", details)
	}
}

// TestSessionStatusDefaultBucketAndLegacyRows pins that session_status reports
// the default (empty) bucket including legacy NULL-session rows and explicit
// empty rows, with attached/conflicted tasks and live reservations counted,
// terminal rows and other sessions excluded, and remaining slots computed.
func TestSessionStatusDefaultBucketAndLegacyRows(t *testing.T) {
	ctx := context.Background()
	dir, st := newTestRepo(t)
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	empty := ""
	named := "sess-other"
	seedOccupant(t, st, dir, "t_legacy", "legacy", string(contract.StatusAttached), nil, base)
	seedOccupant(t, st, dir, "t_empty", "empty-conflicted", string(contract.StatusConflicted), &empty, base.Add(time.Second))
	seedOccupant(t, st, dir, "t_terminal", "done", string(contract.StatusCompleted), nil, base.Add(2*time.Second))
	seedOccupant(t, st, dir, "t_other", "other-session", string(contract.StatusRunning), &named, base.Add(3*time.Second))
	if _, err := st.Reserve(ctx, store.ReserveOptions{ID: "r_default", SessionID: "", Mode: "attach"}); err != nil {
		t.Fatalf("Reserve: %v", err)
	}

	svc := testService(dir, st, Config{MaxTasksPerSession: 5})
	res, err := svc.SessionStatus(ctx, contract.SessionStatusArgs{})
	if err != nil {
		t.Fatalf("SessionStatus: %v", err)
	}
	if res.Session != "(default)" || res.Limit != 5 || res.ActiveCount != 3 || res.Remaining != 2 {
		t.Fatalf("SessionStatus = %+v, want session (default) limit 5 active 3 remaining 2", res)
	}
	if len(res.ActiveTasks) != 3 {
		t.Fatalf("ActiveTasks = %+v, want 3 entries", res.ActiveTasks)
	}
	if err := contract.ValidateResult("session_status", res); err != nil {
		t.Fatalf("SessionStatus result does not match schema: %v", err)
	}
	byID := map[string]contract.SessionActiveTask{}
	for _, entry := range res.ActiveTasks {
		byID[entry.TaskID] = entry
	}
	if _, present := byID["t_terminal"]; present {
		t.Errorf("terminal task appeared in active_tasks: %+v", res.ActiveTasks)
	}
	if _, present := byID["t_other"]; present {
		t.Errorf("other-session task appeared in the default bucket: %+v", res.ActiveTasks)
	}
	if got := byID["t_legacy"]; got.Kind != store.ActiveKindTask || got.Name == nil || *got.Name != "legacy" ||
		got.RepoRoot != dir || got.Status != string(contract.StatusAttached) || got.CreatedAt == "" {
		t.Errorf("legacy entry = %+v, want attached task in the default bucket", got)
	}
	if got := byID["t_empty"]; got.Kind != store.ActiveKindTask || got.Status != string(contract.StatusConflicted) {
		t.Errorf("empty-session entry = %+v, want conflicted task in the default bucket", got)
	}
	if got := byID["r_default"]; got.Kind != store.ActiveKindReservation || got.Name != nil ||
		got.RepoRoot != dir || got.Mode != contract.ModeAttach || got.Status != "reserved" || got.CreatedAt == "" {
		t.Errorf("reservation entry = %+v, want reservation with null name, repo_root %s, status reserved", got, dir)
	}
	// Newest first: the reservation was created after the seeded rows.
	if res.ActiveTasks[0].TaskID != "r_default" {
		t.Errorf("first active task = %s, want the newest (r_default)", res.ActiveTasks[0].TaskID)
	}

	// The named session sees only its own running task, with slots free.
	namedSvc := testService(dir, st, Config{SessionID: "sess-other", MaxTasksPerSession: 3})
	namedRes, err := namedSvc.SessionStatus(ctx, contract.SessionStatusArgs{})
	if err != nil {
		t.Fatalf("SessionStatus(named): %v", err)
	}
	if namedRes.Session != "sess-other" || namedRes.ActiveCount != 1 || namedRes.Remaining != 2 || namedRes.Limit != 3 {
		t.Fatalf("named SessionStatus = %+v, want sess-other active 1 limit 3 remaining 2", namedRes)
	}
	if len(namedRes.ActiveTasks) != 1 || namedRes.ActiveTasks[0].TaskID != "t_other" {
		t.Fatalf("named ActiveTasks = %+v, want only t_other", namedRes.ActiveTasks)
	}
}

// TestSessionStatusEmptyAndOverCap pins free slots on an empty store (the
// active_tasks JSON is an empty array, not null) and a pre-existing over-cap
// bucket (active count above the limit, remaining floored at 0, every occupant
// still listed).
func TestSessionStatusEmptyAndOverCap(t *testing.T) {
	ctx := context.Background()
	dir, st := newTestRepo(t)
	svc := testService(dir, st, Config{MaxTasksPerSession: 4})
	res, err := svc.SessionStatus(ctx, contract.SessionStatusArgs{})
	if err != nil {
		t.Fatalf("SessionStatus empty: %v", err)
	}
	if res.Session != "(default)" || res.Limit != 4 || res.ActiveCount != 0 || res.Remaining != 4 {
		t.Fatalf("empty SessionStatus = %+v, want default limit 4 active 0 remaining 4", res)
	}
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(raw), `"active_tasks":[]`) {
		t.Fatalf("empty status JSON = %s, want active_tasks as an empty array", raw)
	}
	if err := contract.ValidateResult("session_status", res); err != nil {
		t.Fatalf("empty result does not match schema: %v", err)
	}

	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for i, id := range []string{"t_one", "t_two", "t_three"} {
		seedOccupant(t, st, dir, id, id, string(contract.StatusRunning), nil, base.Add(time.Duration(i)*time.Second))
	}
	overSvc := testService(dir, st, Config{MaxTasksPerSession: 2})
	over, err := overSvc.SessionStatus(ctx, contract.SessionStatusArgs{})
	if err != nil {
		t.Fatalf("SessionStatus over cap: %v", err)
	}
	if over.ActiveCount != 3 || len(over.ActiveTasks) != 3 || over.Remaining != 0 || over.Limit != 2 {
		t.Fatalf("over-cap SessionStatus = %+v, want limit 2 active 3 listed 3 remaining 0", over)
	}
	if err := contract.ValidateResult("session_status", over); err != nil {
		t.Fatalf("over-cap result does not match schema: %v", err)
	}
}
