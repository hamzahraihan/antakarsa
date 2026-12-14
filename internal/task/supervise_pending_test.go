package task

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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

// pendingTracker is a tracker that reports Pending until the test releases
// it. All state is mutex-guarded: Observe is called from the runner's
// stdout and stderr writer goroutines, Pending is polled by the supervisor
// after process exit, and release is called from the test goroutine.
type pendingTracker struct {
	mu       sync.Mutex
	pending  bool
	success  string
	failure  string
	observed int
}

func (t *pendingTracker) Observe(ev agent.Event) (bool, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.observed++
	if t.success != "" && ev.Type == t.success {
		return true, true
	}
	if t.failure != "" && ev.Type == t.failure {
		return true, false
	}
	return false, false
}

func (t *pendingTracker) Pending() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.pending
}

func (t *pendingTracker) release() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pending = false
}

func (t *pendingTracker) observedCount() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.observed
}

// pendingAgent is the fake agent with a pending-capable tracker.
type pendingAgent struct {
	*agent.Fake
	tracker *pendingTracker
}

func (a *pendingAgent) NewTracker() agent.Tracker { return a.tracker }

// shortPendingGrace overrides the grace bound for one test.
func shortPendingGrace(t *testing.T, d time.Duration) {
	t.Helper()
	prev := pendingGrace
	pendingGrace = d
	t.Cleanup(func() { pendingGrace = prev })
}

// superviseAsync creates a task and supervises it in a goroutine.
func superviseAsync(t *testing.T, svc *Service, name string, args contract.CreateTaskArgs) (contract.CreateTaskResult, chan error) {
	t.Helper()
	args.Name = name
	args.Mode = contract.ModeLaunch
	if args.Timeout == 0 {
		args.Timeout = 20
	}
	res, err := svc.Create(context.Background(), args)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- svc.Supervise(context.Background(), res.TaskID) }()
	return res, done
}

func waitSupervise(t *testing.T, done chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Supervise: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Supervise did not finish")
	}
}

func storedTask(t *testing.T, st *store.Store, taskID string) store.Task {
	t.Helper()
	task, err := st.Get(context.Background(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func worktreeHasCommit(t *testing.T, worktreePath, taskID string) bool {
	t.Helper()
	cmd := exec.Command("git", "log", "--oneline")
	cmd.Dir = worktreePath
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git log: %v\n%s", err, out)
	}
	return strings.Contains(string(out), "task "+taskID)
}

// TestSupervisePendingDelaysCommitUntilReleased covers exit-with-pending:
// the agent exits 0 while the tracker still reports background work, so the
// supervisor must neither finish nor commit until the tracker clears.
func TestSupervisePendingDelaysCommitUntilReleased(t *testing.T) {
	dir, st := newTestRepo(t)
	tracker := &pendingTracker{pending: true}
	defer tracker.release()
	fake := &agent.Fake{Script: agent.Script{
		Files:  []agent.FileOp{{Path: "result.txt", Content: "done\n"}},
		Events: []agent.Event{{Type: "log", Message: "working"}},
	}}
	svc := New(dir, st, git.New(dir), &pendingAgent{Fake: fake, tracker: tracker}, runner.Direct{}, Config{LaunchSupervisor: noSupervisor})

	res, done := superviseAsync(t, svc, "pending-holds", contract.CreateTaskArgs{Prompt: "p"})

	deadline := time.Now().Add(5 * time.Second)
	for tracker.observedCount() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("agent events never reached the tracker")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Give the process time to exit and the supervisor time to (wrongly, if
	// the drain is missing) finish and commit.
	time.Sleep(500 * time.Millisecond)

	task := storedTask(t, st, res.TaskID)
	if task.Status != string(contract.StatusRunning) {
		t.Fatalf("status = %s while tracker pending, want running", task.Status)
	}
	if worktreeHasCommit(t, res.WorktreePath, res.TaskID) {
		t.Fatal("supervisor committed while tracker still pending")
	}

	tracker.release()
	waitSupervise(t, done)

	task = storedTask(t, st, res.TaskID)
	if task.Status != string(contract.StatusCompleted) || task.Outcome != string(contract.OutcomeCleanExit) {
		t.Fatalf("status = %s/%s, want completed/clean_exit", task.Status, task.Outcome)
	}
	if !worktreeHasCommit(t, res.WorktreePath, res.TaskID) {
		t.Fatal("supervisor did not commit after pending cleared")
	}
}

// TestSupervisePendingGraceExpiryFollowsExitCode covers a tracker stuck in
// pending: the shortened grace expires, the supervisor proceeds, and the
// outcome follows the process exit code.
func TestSupervisePendingGraceExpiryFollowsExitCode(t *testing.T) {
	shortPendingGrace(t, 400*time.Millisecond)
	dir, st := newTestRepo(t)
	tracker := &pendingTracker{pending: true}
	fake := &agent.Fake{Script: agent.Script{
		Files:    []agent.FileOp{{Path: "result.txt", Content: "done\n"}},
		Events:   []agent.Event{{Type: "log", Message: "working"}},
		ExitCode: 3,
	}}
	svc := New(dir, st, git.New(dir), &pendingAgent{Fake: fake, tracker: tracker}, runner.Direct{}, Config{LaunchSupervisor: noSupervisor})

	start := time.Now()
	res, err := launch(t, svc, "pending-expiry", contract.CreateTaskArgs{Prompt: "p"})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	if elapsed := time.Since(start); elapsed >= 8*time.Second {
		t.Fatalf("run took %v; the shortened grace should have expired", elapsed)
	} else if elapsed < 300*time.Millisecond {
		t.Fatalf("run took %v; the grace drain should have waited out its bound", elapsed)
	}

	task := storedTask(t, st, res.TaskID)
	if task.Status != string(contract.StatusFailed) || task.Outcome != string(contract.OutcomeNonzeroExit) {
		t.Fatalf("status = %s/%s, want failed/nonzero_exit from the exit code", task.Status, task.Outcome)
	}
	if worktreeHasCommit(t, res.WorktreePath, res.TaskID) {
		t.Fatal("a failed run must not commit")
	}
}

// TestSupervisePendingTimeoutDuringGrace covers the run deadline expiring
// while the supervisor is draining: the timeout outcome wins and nothing is
// committed, exactly as a timeout during the run would.
func TestSupervisePendingTimeoutDuringGrace(t *testing.T) {
	dir, st := newTestRepo(t)
	tracker := &pendingTracker{pending: true}
	fake := &agent.Fake{Script: agent.Script{
		Files:  []agent.FileOp{{Path: "result.txt", Content: "done\n"}},
		Events: []agent.Event{{Type: "log", Message: "working"}},
	}}
	svc := New(dir, st, git.New(dir), &pendingAgent{Fake: fake, tracker: tracker}, runner.Direct{}, Config{LaunchSupervisor: noSupervisor})

	start := time.Now()
	res, done := superviseAsync(t, svc, "pending-timeout", contract.CreateTaskArgs{Prompt: "p", Timeout: 2})
	waitSupervise(t, done)
	if elapsed := time.Since(start); elapsed >= 8*time.Second {
		t.Fatalf("run took %v; the run deadline should have ended the grace", elapsed)
	}

	task := storedTask(t, st, res.TaskID)
	if task.Status != string(contract.StatusTimedOut) || task.Outcome != string(contract.OutcomeTimedOut) {
		t.Fatalf("status = %s/%s, want timed_out/timed_out", task.Status, task.Outcome)
	}
	if worktreeHasCommit(t, res.WorktreePath, res.TaskID) {
		t.Fatal("a timed-out run must not commit")
	}
}

// TestSuperviseSettledRunSkipsPendingGrace is the early-settle regression:
// a terminal event settles the run even when the tracker also reports
// pending, and the supervisor does not wait out the grace afterwards.
func TestSuperviseSettledRunSkipsPendingGrace(t *testing.T) {
	dir, st := newTestRepo(t)
	tracker := &pendingTracker{pending: true, success: "done"}
	fake := &agent.Fake{Script: agent.Script{
		Events:  []agent.Event{{Type: "done", Message: "finished"}},
		SleepMS: 15000,
	}}
	svc := New(dir, st, git.New(dir), &pendingAgent{Fake: fake, tracker: tracker}, runner.Direct{}, Config{LaunchSupervisor: noSupervisor})

	start := time.Now()
	res, err := launch(t, svc, "settled-pending", contract.CreateTaskArgs{Prompt: "p"})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("run took %v; the terminal event should have settled it early", elapsed)
	}
	task := storedTask(t, st, res.TaskID)
	if task.Status != string(contract.StatusCompleted) || task.Outcome != string(contract.OutcomeCleanExit) {
		t.Fatalf("status = %s/%s, want completed/clean_exit", task.Status, task.Outcome)
	}
}

// concurrentRunner stands in for a child writing to stdout and stderr at
// once: it invokes the line hook from two goroutines, then reports a clean
// exit. The pending tracker must tolerate those concurrent Observe calls
// and the supervisor's Pending polls after Run returns.
type concurrentRunner struct{}

func (concurrentRunner) Name() string { return "concurrent-writers" }

func (r concurrentRunner) Run(_ context.Context, cmd agent.Command, hooks runner.Hooks) (runner.Result, error) {
	if err := os.WriteFile(filepath.Join(cmd.Dir, "result.txt"), []byte("done\n"), 0o644); err != nil {
		return runner.Result{}, err
	}
	if hooks.OnStart != nil {
		hooks.OnStart(4242)
	}
	const lines = 50
	var wg sync.WaitGroup
	for _, stream := range []runner.Stream{runner.StreamStdout, runner.StreamStderr} {
		wg.Add(1)
		go func(stream runner.Stream) {
			defer wg.Done()
			for i := 0; i < lines; i++ {
				line := fmt.Sprintf(`{"type":"log","message":"%s line %d"}`, stream, i)
				hooks.OnLine(stream, []byte(line))
			}
		}(stream)
	}
	wg.Wait()
	return runner.Result{PID: 4242, ExitCode: 0}, nil
}

// TestSupervisePendingConcurrentWritersRace drives concurrent stdout and
// stderr line writers through a pending-capable tracker; run with -race it
// catches unsynchronised tracker state in Observe, Pending, or the drain.
func TestSupervisePendingConcurrentWritersRace(t *testing.T) {
	dir, st := newTestRepo(t)
	tracker := &pendingTracker{pending: true}
	defer tracker.release()
	svc := New(dir, st, git.New(dir), &pendingAgent{Fake: &agent.Fake{}, tracker: tracker}, concurrentRunner{}, Config{LaunchSupervisor: noSupervisor})

	res, done := superviseAsync(t, svc, "pending-concurrent", contract.CreateTaskArgs{Prompt: "p"})

	deadline := time.Now().Add(5 * time.Second)
	for tracker.observedCount() < 100 {
		if time.Now().After(deadline) {
			t.Fatalf("tracker observed %d lines, want 100 from both streams", tracker.observedCount())
		}
		time.Sleep(10 * time.Millisecond)
	}
	// The runner has returned (all lines observed) but the tracker is still
	// pending, so the supervisor must be in the grace drain, not finished.
	time.Sleep(300 * time.Millisecond)
	task := storedTask(t, st, res.TaskID)
	if task.Status != string(contract.StatusRunning) {
		t.Fatalf("status = %s while tracker pending, want running", task.Status)
	}

	tracker.release()
	waitSupervise(t, done)

	task = storedTask(t, st, res.TaskID)
	if task.Status != string(contract.StatusCompleted) || task.Outcome != string(contract.OutcomeCleanExit) {
		t.Fatalf("status = %s/%s, want completed/clean_exit", task.Status, task.Outcome)
	}
	if !worktreeHasCommit(t, res.WorktreePath, res.TaskID) {
		t.Fatal("supervisor did not commit the runner's output after pending cleared")
	}
}
