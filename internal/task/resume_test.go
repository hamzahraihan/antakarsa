package task

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/agent"
	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/git"
	"github.com/hamzahraihan/antakarsa/internal/runner"
	"github.com/hamzahraihan/antakarsa/internal/store"
)

// recordingAgent wraps the fake agent and records every BuildCommand request,
// so a resume test can assert the supervisor threaded the recorded agent
// session into the resumed run.
type recordingAgent struct {
	*agent.Fake
	mu   sync.Mutex
	reqs []agent.Request
}

func (r *recordingAgent) BuildCommand(ctx context.Context, req agent.Request) (agent.Command, error) {
	r.mu.Lock()
	r.reqs = append(r.reqs, req)
	r.mu.Unlock()
	return r.Fake.BuildCommand(ctx, req)
}

func (r *recordingAgent) requests() []agent.Request {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]agent.Request(nil), r.reqs...)
}

func resumableFake() *agent.Fake {
	return &agent.Fake{
		ResumeFunc: func(sessionID string) ([]string, bool) {
			if sessionID == "" {
				return nil, false
			}
			return []string{"--resume", sessionID}, true
		},
	}
}

// setupCompletedTask creates one launch task through svc, records an agent
// session on it and marks it completed, ready to resume.
func setupCompletedTask(t *testing.T, svc *Service, st *store.Store, name string) contract.CreateTaskResult {
	t.Helper()
	ctx := context.Background()
	res, err := svc.Create(ctx, contract.CreateTaskArgs{Name: name, Prompt: "first prompt", Mode: contract.ModeLaunch, Timeout: 20})
	if err != nil {
		t.Fatalf("Create %s: %v", name, err)
	}
	if err := st.SetAgentSessionID(ctx, res.TaskID, "sess-1"); err != nil {
		t.Fatalf("SetAgentSessionID: %v", err)
	}
	if err := st.MarkStatus(ctx, res.TaskID, string(contract.StatusCompleted)); err != nil {
		t.Fatalf("MarkStatus completed: %v", err)
	}
	return res
}

func TestResumeHappyPathSecondCommit(t *testing.T) {
	dir, st := newTestRepo(t)
	fake := resumableFake()
	fake.Script = agent.Script{
		Files:  []agent.FileOp{{Path: "result.txt", Content: "one\n"}},
		Events: []agent.Event{{Type: "system", Subtype: "init", SessionID: "sess-1"}},
	}
	rec := &recordingAgent{Fake: fake}
	svc := New(dir, st, git.New(dir), rec, runner.Direct{}, Config{LaunchSupervisor: noSupervisor})

	res, err := launch(t, svc, "resume-happy", contract.CreateTaskArgs{Prompt: "first prompt"})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	task, err := st.Get(context.Background(), res.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.AgentSessionID != "sess-1" {
		t.Fatalf("agent session after first run = %q, want sess-1", task.AgentSessionID)
	}

	// The resumed run writes different content, so it lands as a second
	// commit on the same branch.
	fake.Script.Files = []agent.FileOp{{Path: "result.txt", Content: "two\n"}}

	out, err := svc.Resume(context.Background(), res.TaskID, "second prompt verbatim", 0)
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if out.TaskID != res.TaskID || out.Branch != res.Branch || out.WorktreePath != res.WorktreePath {
		t.Fatalf("Resume result = %+v, want the same task/worktree/branch as %+v", out, res)
	}
	if out.Status != contract.StatusRunning || out.Mode != contract.ModeLaunch {
		t.Fatalf("Resume result status/mode = %s/%s, want running/launch", out.Status, out.Mode)
	}
	if out.Timeout == nil || *out.Timeout != 20 {
		t.Fatalf("Resume timeout = %v, want the stored 20 reused", out.Timeout)
	}
	task, err = st.Get(context.Background(), res.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.Prompt != "second prompt verbatim" {
		t.Fatalf("stored prompt = %q, want the resumed prompt verbatim", task.Prompt)
	}
	if task.AgentSessionID != "sess-1" {
		t.Fatalf("agent session after resume = %q, want preserved sess-1", task.AgentSessionID)
	}

	if err := svc.Supervise(context.Background(), res.TaskID); err != nil {
		t.Fatalf("Supervise resumed run: %v", err)
	}
	task, err = st.Get(context.Background(), res.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != string(contract.StatusCompleted) {
		t.Fatalf("status after resumed run = %s, want completed", task.Status)
	}
	data, err := os.ReadFile(res.WorktreePath + string(os.PathSeparator) + "result.txt")
	if err != nil {
		t.Fatalf("read resumed result.txt: %v", err)
	}
	if string(data) != "two\n" {
		t.Fatalf("result.txt = %q, want the resumed run's content", data)
	}

	// The supervisor threaded the recorded session into the second run only.
	reqs := rec.requests()
	if len(reqs) != 2 {
		t.Fatalf("recorded %d BuildCommand requests, want 2", len(reqs))
	}
	if reqs[0].ResumeSessionID != "" {
		t.Fatalf("first run ResumeSessionID = %q, want empty", reqs[0].ResumeSessionID)
	}
	if reqs[1].ResumeSessionID != "sess-1" || reqs[1].Prompt != "second prompt verbatim" {
		t.Fatalf("resumed request = %+v, want prompt and sess-1 resume", reqs[1])
	}

	// Two Antakarsa commits on the same branch: one per run.
	log := exec.Command("git", "log", "--format=%s")
	log.Dir = res.WorktreePath
	logOut, err := log.CombinedOutput()
	if err != nil {
		t.Fatalf("git log: %v\n%s", err, logOut)
	}
	if n := strings.Count(string(logOut), "task "+res.TaskID); n != 2 {
		t.Fatalf("found %d commits for the task, want exactly 2 (log:\n%s)", n, logOut)
	}
}

func TestResumeTimeoutOverrideAndValidation(t *testing.T) {
	dir, st := newTestRepo(t)
	svc := New(dir, st, git.New(dir), resumableFake(), runner.Direct{}, Config{LaunchSupervisor: noSupervisor})
	res := setupCompletedTask(t, svc, st, "resume-timeout")

	// An out-of-range timeout is rejected before any mutation.
	if _, err := svc.Resume(context.Background(), res.TaskID, "again", 9223372037); !errors.Is(err, contract.ErrInvalidInput) {
		t.Fatalf("Resume with huge timeout error = %v, want ErrInvalidInput", err)
	}
	task, err := st.Get(context.Background(), res.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != string(contract.StatusCompleted) || task.Prompt != "first prompt" {
		t.Fatalf("rejected resume mutated the task: %+v", task)
	}

	out, err := svc.Resume(context.Background(), res.TaskID, "again", 45)
	if err != nil {
		t.Fatalf("Resume with override: %v", err)
	}
	if out.Timeout == nil || *out.Timeout != 45 {
		t.Fatalf("Resume timeout = %v, want override 45", out.Timeout)
	}
	task, err = st.Get(context.Background(), res.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.TimeoutSeconds == nil || *task.TimeoutSeconds != 45 {
		t.Fatalf("stored timeout = %v, want 45", task.TimeoutSeconds)
	}
	if task.Status != string(contract.StatusRunning) {
		t.Fatalf("status = %s, want running after resume", task.Status)
	}
}

func TestResumeGuardMatrix(t *testing.T) {
	ctx := context.Background()

	t.Run("excluded statuses", func(t *testing.T) {
		dir, st := newTestRepo(t)
		svc := New(dir, st, git.New(dir), resumableFake(), runner.Direct{}, Config{LaunchSupervisor: noSupervisor})
		res := setupCompletedTask(t, svc, st, "resume-guards")
		for _, status := range []contract.TaskStatus{contract.StatusKilled, contract.StatusRunning, contract.StatusAttached, contract.StatusMerged} {
			task, err := st.Get(ctx, res.TaskID)
			if err != nil {
				t.Fatal(err)
			}
			task.Status = string(status)
			if err := st.Update(ctx, task); err != nil {
				t.Fatalf("set status %s: %v", status, err)
			}
			if _, err := svc.Resume(ctx, res.TaskID, "again", 0); !errors.Is(err, contract.ErrInvalidInput) {
				t.Errorf("Resume from %s error = %v, want ErrInvalidInput", status, err)
			}
			after, err := st.Get(ctx, res.TaskID)
			if err != nil {
				t.Fatal(err)
			}
			if after.Status != string(status) || after.Prompt != "first prompt" {
				t.Errorf("refused resume from %s mutated the task: status=%s prompt=%q", status, after.Status, after.Prompt)
			}
		}
	})

	t.Run("attached mode", func(t *testing.T) {
		dir, st := newTestRepo(t)
		svc := New(dir, st, git.New(dir), resumableFake(), runner.Direct{}, Config{LaunchSupervisor: noSupervisor})
		res, err := svc.Create(ctx, contract.CreateTaskArgs{Name: "resume-attach", Prompt: "p", Mode: contract.ModeAttach})
		if err != nil {
			t.Fatalf("Create attach: %v", err)
		}
		if err := st.SetAgentSessionID(ctx, res.TaskID, "sess-1"); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Resume(ctx, res.TaskID, "again", 0); !errors.Is(err, contract.ErrUnsupported) {
			t.Fatalf("Resume attached-mode error = %v, want ErrUnsupported", err)
		}
	})

	t.Run("empty agent session", func(t *testing.T) {
		dir, st := newTestRepo(t)
		svc := New(dir, st, git.New(dir), resumableFake(), runner.Direct{}, Config{LaunchSupervisor: noSupervisor})
		res, err := svc.Create(ctx, contract.CreateTaskArgs{Name: "resume-nosession", Prompt: "p", Mode: contract.ModeLaunch})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		if err := st.MarkStatus(ctx, res.TaskID, string(contract.StatusCompleted)); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Resume(ctx, res.TaskID, "again", 0); !errors.Is(err, contract.ErrInvalidInput) {
			t.Fatalf("Resume with no agent session error = %v, want ErrInvalidInput", err)
		}
	})

	t.Run("unsupported adapter", func(t *testing.T) {
		dir, st := newTestRepo(t)
		svc := New(dir, st, git.New(dir), &agent.Fake{}, runner.Direct{}, Config{LaunchSupervisor: noSupervisor})
		res := setupCompletedTask(t, svc, st, "resume-unsupported")
		if _, err := svc.Resume(ctx, res.TaskID, "again", 0); !errors.Is(err, contract.ErrUnsupported) {
			t.Fatalf("Resume with unsupported adapter error = %v, want ErrUnsupported", err)
		}
	})

	t.Run("missing worktree", func(t *testing.T) {
		dir, st := newTestRepo(t)
		svc := New(dir, st, git.New(dir), resumableFake(), runner.Direct{}, Config{LaunchSupervisor: noSupervisor})
		res := setupCompletedTask(t, svc, st, "resume-noworktree")
		if err := os.RemoveAll(res.WorktreePath); err != nil {
			t.Fatalf("remove worktree: %v", err)
		}
		if _, err := svc.Resume(ctx, res.TaskID, "again", 0); !errors.Is(err, contract.ErrInvalidInput) {
			t.Fatalf("Resume with missing worktree error = %v, want ErrInvalidInput", err)
		}
	})
}

func TestResumeCapRefused(t *testing.T) {
	dir, st := newTestRepo(t)
	svc := New(dir, st, git.New(dir), resumableFake(), runner.Direct{}, Config{
		MaxConcurrent:    1,
		LaunchSupervisor: noSupervisor,
	})
	res := setupCompletedTask(t, svc, st, "resume-cap")
	// Fill the single global slot with a running task.
	if _, err := svc.Create(context.Background(), contract.CreateTaskArgs{Name: "resume-cap-blocker", Prompt: "p", Mode: contract.ModeLaunch}); err != nil {
		t.Fatalf("Create blocker: %v", err)
	}
	if _, err := svc.Resume(context.Background(), res.TaskID, "again", 0); !errors.Is(err, contract.ErrMaxTasks) {
		t.Fatalf("Resume at cap error = %v, want ErrMaxTasks", err)
	}
	task, err := st.Get(context.Background(), res.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != string(contract.StatusCompleted) {
		t.Fatalf("refused resume moved the task to %s, want completed", task.Status)
	}
}

func TestResumeSessionScopeNotFound(t *testing.T) {
	dir, st := newTestRepo(t)
	owner := New(dir, st, git.New(dir), resumableFake(), runner.Direct{}, Config{
		SessionID:        "sess-a",
		LaunchSupervisor: noSupervisor,
	})
	res := setupCompletedTask(t, owner, st, "resume-scope")
	other := New(dir, st, git.New(dir), resumableFake(), runner.Direct{}, Config{
		SessionScope:     "sess-b",
		LaunchSupervisor: noSupervisor,
	})
	if _, err := other.Resume(context.Background(), res.TaskID, "again", 0); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("Resume from another session error = %v, want ErrNotFound", err)
	}
}

func TestMergeRefusesRunningTask(t *testing.T) {
	dir, st := newTestRepo(t)
	svc := testService(dir, st, Config{LaunchSupervisor: noSupervisor})
	res, err := svc.Create(context.Background(), contract.CreateTaskArgs{Name: "merge-running", Prompt: "p", Mode: contract.ModeLaunch})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	result, err := svc.Merge(context.Background(), contract.MergeTaskArgs{TaskID: res.TaskID, Confirm: true})
	if !errors.Is(err, contract.ErrInvalidInput) {
		t.Fatalf("Merge running task error = %v, want ErrInvalidInput", err)
	}
	if result.Merged || result.Status != contract.StatusRunning {
		t.Fatalf("Merge result = %+v, want unmerged running refusal", result)
	}
	if result.Reason == nil || !strings.Contains(*result.Reason, "still running") {
		t.Fatalf("Merge reason = %v, want the still-running refusal", result.Reason)
	}
	task, err := st.Get(context.Background(), res.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != string(contract.StatusRunning) {
		t.Fatalf("status = %s, want still running after refused merge", task.Status)
	}
}

// seedStoreTask inserts one task row directly, for TryResume store tests.
func seedStoreTask(t *testing.T, st *store.Store, id, status, session string) {
	t.Helper()
	task := store.Task{
		ID:             id,
		Name:           id,
		Prompt:         "old prompt",
		Mode:           "launch",
		Status:         status,
		Outcome:        "clean_exit",
		Agent:          "fake",
		RepoRoot:       "/repo",
		WorktreePath:   "/repo/.ak/worktree-" + id,
		Branch:         "ak/" + id,
		BaseBranch:     "main",
		AgentSessionID: "sess-1",
	}
	if session != "" {
		s := session
		task.SessionID = &s
	}
	timeout := 20
	task.TimeoutSeconds = &timeout
	pid, supPID := 4242, 4343
	task.PID = &pid
	task.PIDIdentity = "pid-identity"
	task.SupervisorPID = &supPID
	task.SupervisorIdentity = "sup-identity"
	finished := time.Now().UTC()
	task.FinishedAt = &finished
	if err := st.Create(context.Background(), task); err != nil {
		t.Fatalf("seed task %s: %v", id, err)
	}
}

func TestStoreTryResumeConcurrentDoubleResume(t *testing.T) {
	_, st := newTestRepo(t)
	ctx := context.Background()
	seedStoreTask(t, st, "t_resume_cas", string(contract.StatusCompleted), "")
	timeout := 30

	var wg sync.WaitGroup
	results := make(chan bool, 2)
	for _, prompt := range []string{"prompt-a", "prompt-b"} {
		wg.Add(1)
		go func(prompt string) {
			defer wg.Done()
			ok, err := st.TryResume(ctx, "t_resume_cas", prompt, &timeout, 0, 0)
			if err != nil {
				t.Errorf("TryResume(%q): %v", prompt, err)
				ok = false
			}
			results <- ok
		}(prompt)
	}
	wg.Wait()
	close(results)
	wins := 0
	for ok := range results {
		if ok {
			wins++
		}
	}
	if wins != 1 {
		t.Fatalf("concurrent double-resume produced %d winners, want exactly 1", wins)
	}

	got, err := st.Get(ctx, "t_resume_cas")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != string(contract.StatusRunning) {
		t.Fatalf("status = %s, want running", got.Status)
	}
	if got.Prompt != "prompt-a" && got.Prompt != "prompt-b" {
		t.Fatalf("prompt = %q, want one of the two racing prompts", got.Prompt)
	}
	if got.PID != nil || got.PIDIdentity != "" || got.SupervisorPID != nil || got.SupervisorIdentity != "" {
		t.Fatalf("stale pid fields not cleared: pid=%v pid_identity=%q sup=%v sup_identity=%q",
			got.PID, got.PIDIdentity, got.SupervisorPID, got.SupervisorIdentity)
	}
	if got.FinishedAt != nil {
		t.Fatalf("finished_at = %v, want cleared", got.FinishedAt)
	}
	if got.AgentSessionID != "sess-1" {
		t.Fatalf("agent_session_id = %q, want preserved sess-1", got.AgentSessionID)
	}
	if got.TimeoutSeconds == nil || *got.TimeoutSeconds != 30 {
		t.Fatalf("timeout_seconds = %v, want 30", got.TimeoutSeconds)
	}

	events, err := st.Events(ctx, "t_resume_cas")
	if err != nil {
		t.Fatal(err)
	}
	resumed := 0
	for _, e := range events {
		if e.Kind == "lifecycle" && e.Message == "task resumed" {
			resumed++
		}
	}
	if resumed != 1 {
		t.Fatalf("found %d resume lifecycle events, want exactly 1", resumed)
	}
}

func TestStoreTryResumeCapEnforcedInTx(t *testing.T) {
	_, st := newTestRepo(t)
	ctx := context.Background()
	seedStoreTask(t, st, "t_resume_cap", string(contract.StatusCompleted), "sess-x")
	seedStoreTask(t, st, "t_resume_blocker", string(contract.StatusRunning), "sess-x")
	timeout := 30

	// Global cap: one running task already fills a cap of 1.
	if _, err := st.TryResume(ctx, "t_resume_cap", "again", &timeout, 1, 0); !errors.Is(err, store.ErrConcurrencyLimit) {
		t.Fatalf("TryResume at global cap error = %v, want ErrConcurrencyLimit", err)
	}
	// Per-session cap: the running blocker holds the session's one slot.
	if _, err := st.TryResume(ctx, "t_resume_cap", "again", &timeout, 0, 1); !errors.Is(err, store.ErrSessionLimit) {
		t.Fatalf("TryResume at session cap error = %v, want ErrSessionLimit", err)
	}
	got, err := st.Get(ctx, "t_resume_cap")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != string(contract.StatusCompleted) || got.Prompt != "old prompt" {
		t.Fatalf("refused TryResume mutated the task: status=%s prompt=%q", got.Status, got.Prompt)
	}

	// With headroom the same call resumes.
	ok, err := st.TryResume(ctx, "t_resume_cap", "again", &timeout, 2, 2)
	if err != nil {
		t.Fatalf("TryResume with headroom: %v", err)
	}
	if !ok {
		t.Fatal("TryResume with headroom returned false, want resumed")
	}
}
