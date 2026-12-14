package task

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/store"
)

// TestSleepHelperProcess is the disposable child the PID-identity tests own:
// re-executions under ANTAKARSA_TEST_SLEEP=1 sleep instead of running tests,
// so a test can hold a real, known-live PID and signal only that process.
func TestSleepHelperProcess(t *testing.T) {
	if os.Getenv("ANTAKARSA_TEST_SLEEP") != "1" {
		return
	}
	time.Sleep(time.Minute)
}

// spawnSleeper starts a child this test owns and arranges its cleanup. The
// child is never a foreign process, so signalling it is safe by construction.
func spawnSleeper(t *testing.T) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestSleepHelperProcess$")
	cmd.Env = append(os.Environ(), "ANTAKARSA_TEST_SLEEP=1")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleeper: %v", err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	})
	return cmd
}

func runningTaskWithPID(id string, pid int, identity string) store.Task {
	return store.Task{
		ID: id, Name: "demo", Mode: "launch", Status: string(contract.StatusRunning),
		Outcome: "unknown", Agent: "fake",
		RepoRoot: "/repo", WorktreePath: "/repo/.ak/worktree-demo",
		Branch: "ak/demo", BaseBranch: "main",
		PID: &pid, PIDIdentity: identity,
	}
}

// deadPIDForTest returns the PID of a child that has already exited and been
// reaped. The classification checks in callers guard against immediate PID
// reuse on platforms where that is conceivable.
func deadPIDForTest(t *testing.T) int {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	return pid
}

// agedPastLegacyGrace backdates a fabricated row's timestamps beyond
// legacyPIDGrace, making it a legacy row reconcile may judge by its agent
// PID alone. (A freshly created row is young and protected by the grace.)
func agedPastLegacyGrace(task store.Task) store.Task {
	at := time.Now().UTC().Add(-2 * legacyPIDGrace)
	task.CreatedAt = at
	task.UpdatedAt = at
	return task
}

// TestKillRefusesStalePIDMismatch is the regression test for the row-10
// finding: a task whose stored identity does not match the process now
// holding its PID must not be signalled. The PID here is a live sleeper
// this test owns, with a bogus identity stored directly — if Kill wrongly
// signalled it, the sleeper would die and the survival check below fails.
func TestKillRefusesStalePIDMismatch(t *testing.T) {
	dir, st := newTestRepo(t)
	svc := testService(dir, st, Config{LaunchSupervisor: noSupervisor})

	sleeper := spawnSleeper(t)
	task := runningTaskWithPID("t_stale", sleeper.Process.Pid, "bogus-identity")
	if err := st.Create(context.Background(), task); err != nil {
		t.Fatalf("Create: %v", err)
	}

	_, err := svc.Kill(context.Background(), contract.KillTaskArgs{TaskID: "t_stale", Confirm: true, Force: true})
	if err == nil {
		t.Fatal("Kill with mismatched identity succeeded, want ErrStalePID refusal")
	}
	if !strings.Contains(err.Error(), "stale pid") {
		t.Fatalf("Kill error = %v, want it to name the stale pid", err)
	}
	// The sleeper must still be alive and the task still running: nothing
	// was signalled and no terminal state was recorded.
	if store.ClassifyPID(sleeper.Process.Pid, "") != store.PIDStatusAlive {
		t.Fatal("sleeper died: Kill signalled a pid whose identity mismatched")
	}
	got, err := st.Get(context.Background(), "t_stale")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != string(contract.StatusRunning) {
		t.Fatalf("status = %s, want still running after refused kill", got.Status)
	}
}

// TestKillRefusesStalePIDWhenProcessGone covers the gone half of the stored
// identity contract: identity present, no process at the PID.
func TestKillRefusesStalePIDWhenProcessGone(t *testing.T) {
	if _, err := store.LookupPIDIdentity(os.Getpid()); err != nil {
		t.Skipf("no process identity on this platform: %v", err)
	}
	dir, st := newTestRepo(t)
	svc := testService(dir, st, Config{LaunchSupervisor: noSupervisor})

	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	deadPID := cmd.Process.Pid
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	task := runningTaskWithPID("t_gone", deadPID, "windows:1")
	if err := st.Create(context.Background(), task); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := svc.Kill(context.Background(), contract.KillTaskArgs{TaskID: "t_gone", Confirm: true, Force: true}); err == nil || !strings.Contains(err.Error(), "stale pid") {
		t.Fatalf("Kill error = %v, want stale pid refusal", err)
	}
}

// TestKillSignalsVerifiedPID is the positive path: SetPID captures the
// sleeper's real identity, and Kill then signals exactly that process (the
// test's own child), records killed, and removes the worktree as usual.
func TestKillSignalsVerifiedPID(t *testing.T) {
	if _, err := store.LookupPIDIdentity(os.Getpid()); err != nil {
		t.Skipf("no process identity on this platform: %v", err)
	}
	dir, st := newTestRepo(t)
	svc := testService(dir, st, Config{LaunchSupervisor: noSupervisor})

	res, err := svc.Create(context.Background(), contract.CreateTaskArgs{
		Name: "verified-kill", Prompt: "p", Mode: contract.ModeLaunch,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	sleeper := spawnSleeper(t)
	if err := st.SetPID(context.Background(), res.TaskID, sleeper.Process.Pid); err != nil {
		t.Fatalf("SetPID: %v", err)
	}
	got, err := st.Get(context.Background(), res.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if got.PIDIdentity == "" {
		t.Fatal("SetPID stored no identity for a live process")
	}

	if _, err := svc.Kill(context.Background(), contract.KillTaskArgs{TaskID: res.TaskID, Confirm: true, Force: true}); err != nil {
		t.Fatalf("Kill verified pid: %v", err)
	}
	done := make(chan struct{})
	go func() { _ = sleeper.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("sleeper was not terminated by Kill")
	}
	got, err = st.Get(context.Background(), res.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != string(contract.StatusKilled) {
		t.Fatalf("status = %s, want killed", got.Status)
	}
}

// TestValidatePIDForKillLegacyEmptyIdentity pins the back-compat contract:
// a row with no stored identity is signalled exactly as before schema v6.
func TestValidatePIDForKillLegacyEmptyIdentity(t *testing.T) {
	task := runningTaskWithPID("t_legacy", 424242, "")
	if err := validatePIDForKill(task); err != nil {
		t.Fatalf("validatePIDForKill(empty identity) = %v, want nil (legacy)", err)
	}
}

func TestReconcileMarksDeadPIDRunningTaskFailed(t *testing.T) {
	dir, st := newTestRepo(t)
	svc := testService(dir, st, Config{})

	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	deadPID := cmd.Process.Pid
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if store.ClassifyPID(deadPID, "") == store.PIDStatusAlive {
		t.Skipf("pid %d was immediately reused; cannot test the dead path", deadPID)
	}
	// Legacy row (no supervisor PID) aged past the grace: judged by its
	// (gone) agent PID alone, as before schema v7.
	if err := st.Create(context.Background(), agedPastLegacyGrace(runningTaskWithPID("t_dead", deadPID, ""))); err != nil {
		t.Fatalf("Create dead: %v", err)
	}
	// A non-running task with a dead PID must be untouched: reconcile
	// scans running tasks only.
	done := runningTaskWithPID("t_done", deadPID, "")
	done.Status = string(contract.StatusCompleted)
	if err := st.Create(context.Background(), done); err != nil {
		t.Fatalf("Create completed: %v", err)
	}

	res, err := svc.Reconcile(context.Background())
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if res.Checked != 1 || res.Failed != 1 {
		t.Fatalf("Reconcile = %+v, want Checked=1 Failed=1", res)
	}
	got, err := st.Get(context.Background(), "t_dead")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != string(contract.StatusFailed) {
		t.Fatalf("dead-pid task status = %s, want failed", got.Status)
	}
	gotDone, err := st.Get(context.Background(), "t_done")
	if err != nil {
		t.Fatal(err)
	}
	if gotDone.Status != string(contract.StatusCompleted) {
		t.Fatalf("completed task status = %s, want untouched completed", gotDone.Status)
	}
}

func TestReconcileLeavesAliveAndMismatchedAloneCases(t *testing.T) {
	dir, st := newTestRepo(t)
	svc := testService(dir, st, Config{})

	// Alive + unverifiable (legacy empty identity, our own live PID): left
	// running.
	self := os.Getpid()
	if err := st.Create(context.Background(), runningTaskWithPID("t_alive-legacy", self, "")); err != nil {
		t.Fatalf("Create legacy: %v", err)
	}
	// Alive + mismatched stored identity, legacy row aged past the grace:
	// the original is gone even though someone live holds the PID, so the
	// task fails — but the live holder (our sleeper) must never be
	// signalled.
	sleeper := spawnSleeper(t)
	if _, err := store.LookupPIDIdentity(sleeper.Process.Pid); err == nil {
		if err := st.Create(context.Background(), agedPastLegacyGrace(runningTaskWithPID("t_alive-mismatch", sleeper.Process.Pid, "bogus-identity"))); err != nil {
			t.Fatalf("Create mismatch: %v", err)
		}
	} else {
		t.Logf("no identity on this platform (%v); exercising mismatch via classification is covered in store tests", err)
	}
	// Alive + verified identity: left running.
	if err := st.Create(context.Background(), runningTaskWithPID("t_alive-verified", self, "")); err != nil {
		t.Fatalf("Create verified: %v", err)
	}
	if err := st.SetPID(context.Background(), "t_alive-verified", self); err != nil {
		t.Fatalf("SetPID: %v", err)
	}

	res, err := svc.Reconcile(context.Background())
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	wantFailed := 0
	if _, err := store.LookupPIDIdentity(sleeper.Process.Pid); err == nil {
		wantFailed = 1
	}
	if res.Failed != wantFailed {
		t.Fatalf("Reconcile Failed = %d, want %d (result %+v)", res.Failed, wantFailed, res)
	}
	for id, want := range map[string]string{
		"t_alive-legacy":   string(contract.StatusRunning),
		"t_alive-verified": string(contract.StatusRunning),
	} {
		got, err := st.Get(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != want {
			t.Errorf("%s status = %s, want %s", id, got.Status, want)
		}
	}
	if wantFailed == 1 {
		got, err := st.Get(context.Background(), "t_alive-mismatch")
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != string(contract.StatusFailed) {
			t.Errorf("mismatch task status = %s, want failed", got.Status)
		}
		if store.ClassifyPID(sleeper.Process.Pid, "") != store.PIDStatusAlive {
			t.Fatal("sleeper died: reconcile must never signal a reused pid")
		}
	}
}

// TestReconcileLeavesYoungOrphanReservation pins the age cutoff at the
// service level: a just-created orphan (Reserve without Finalize, as a
// crashed create leaves behind) is younger than one hour and survives; the
// old-orphan deletion itself is covered against fabricated timestamps in
// the store tests.
func TestReconcileLeavesYoungOrphanReservation(t *testing.T) {
	dir, st := newTestRepo(t)
	svc := testService(dir, st, Config{})

	resv, err := st.Reserve(context.Background(), store.ReserveOptions{Mode: "launch", MaxConcurrent: 1})
	if err != nil {
		t.Fatalf("Reserve: %v", err)
	}
	_ = resv

	res, err := svc.Reconcile(context.Background())
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if res.ReservationsReclaimed != 0 {
		t.Fatalf("ReservationsReclaimed = %d, want 0 for a young orphan", res.ReservationsReclaimed)
	}
	// The reservation still holds the concurrency slot, proving it survived.
	if _, err := st.Reserve(context.Background(), store.ReserveOptions{Mode: "launch", MaxConcurrent: 1}); err == nil {
		t.Fatal("second Reserve succeeded: young orphan reservation was reclaimed too early")
	}
}

// TestReconcileLeavesRunningWhenAgentGoneButSupervisorAlive is the
// regression test for the false-fail seen in TestThreeTasksTwoMergesAndAConflict:
// the agent child exits while its supervisor is still finalizing (reading
// the result, committing the task's changes), and any CLI/MCP process that
// reconciles in that window must not fail the task. Liveness follows the
// supervisor PID, not the agent PID.
func TestReconcileLeavesRunningWhenAgentGoneButSupervisorAlive(t *testing.T) {
	dir, st := newTestRepo(t)
	svc := testService(dir, st, Config{})

	self := os.Getpid()
	selfIdentity, _ := store.LookupPIDIdentity(self) // "" is fine: held-PID liveness still classifies alive

	// Agent PID gone (child exited), supervisor = this live test process.
	deadAgent := deadPIDForTest(t)
	if store.ClassifyPID(deadAgent, "") == store.PIDStatusAlive {
		t.Skipf("pid %d was immediately reused; cannot test the agent-gone path", deadAgent)
	}
	gone := runningTaskWithPID("t_sup-alive-agent-gone", deadAgent, "")
	gone.SupervisorPID = &self
	gone.SupervisorIdentity = selfIdentity
	if err := st.Create(context.Background(), gone); err != nil {
		t.Fatalf("Create agent-gone: %v", err)
	}

	// Agent PID reused by a stranger (mismatched identity), supervisor alive:
	// the supervisor may be finalizing, so this is left running too.
	sleeper := spawnSleeper(t)
	reused := runningTaskWithPID("t_sup-alive-agent-reused", sleeper.Process.Pid, "bogus-identity")
	reused.SupervisorPID = &self
	reused.SupervisorIdentity = selfIdentity
	if err := st.Create(context.Background(), reused); err != nil {
		t.Fatalf("Create agent-reused: %v", err)
	}

	res, err := svc.Reconcile(context.Background())
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if res.Failed != 0 {
		t.Fatalf("Reconcile Failed = %d, want 0 (supervisor alive) — result %+v", res.Failed, res)
	}
	for _, id := range []string{"t_sup-alive-agent-gone", "t_sup-alive-agent-reused"} {
		got, err := st.Get(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != string(contract.StatusRunning) {
			t.Fatalf("%s status = %s, want still running while its supervisor is alive", id, got.Status)
		}
	}
	if store.ClassifyPID(sleeper.Process.Pid, "") != store.PIDStatusAlive {
		t.Fatal("sleeper died: reconcile must never signal any PID")
	}
}

// TestReconcileFailsWhenSupervisorGoneOrMismatched: once the supervisor PID
// is gone (or was reused by a different process), nobody will settle the
// row, so the task fails/crashed — even if the agent PID still points at a
// live process, which must never be signalled.
func TestReconcileFailsWhenSupervisorGoneOrMismatched(t *testing.T) {
	dir, st := newTestRepo(t)
	svc := testService(dir, st, Config{})

	sleeper := spawnSleeper(t)
	self := os.Getpid()

	// Supervisor gone, agent PID live and verified.
	deadSup := deadPIDForTest(t)
	if store.ClassifyPID(deadSup, "") == store.PIDStatusAlive {
		t.Skipf("pid %d was immediately reused; cannot test the supervisor-gone path", deadSup)
	}
	gone := runningTaskWithPID("t_sup-gone", sleeper.Process.Pid, "")
	gone.SupervisorPID = &deadSup
	gone.SupervisorIdentity = "bogus-identity"
	if err := st.Create(context.Background(), gone); err != nil {
		t.Fatalf("Create supervisor-gone: %v", err)
	}
	if err := st.SetPID(context.Background(), "t_sup-gone", sleeper.Process.Pid); err != nil {
		t.Fatalf("SetPID agent: %v", err)
	}

	// Supervisor PID reused: a live process (the sleeper) holds it, but the
	// stored identity does not match that process. Only meaningful where a
	// mismatched identity classifies as such.
	mismatchOK := false
	if _, err := store.LookupPIDIdentity(sleeper.Process.Pid); err == nil {
		mismatchOK = store.ClassifyPID(sleeper.Process.Pid, "bogus-identity") == store.PIDStatusMismatch
	}
	if mismatchOK {
		reused := runningTaskWithPID("t_sup-reused", self, "")
		reused.SupervisorPID = &sleeper.Process.Pid
		reused.SupervisorIdentity = "bogus-identity"
		if err := st.Create(context.Background(), reused); err != nil {
			t.Fatalf("Create supervisor-reused: %v", err)
		}
	}

	res, err := svc.Reconcile(context.Background())
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	wantFailed := 1
	if mismatchOK {
		wantFailed = 2
	}
	if res.Failed != wantFailed {
		t.Fatalf("Reconcile Failed = %d, want %d — result %+v", res.Failed, wantFailed, res)
	}
	for _, id := range []string{"t_sup-gone", "t_sup-reused"} {
		got, err := st.Get(context.Background(), id)
		if err != nil {
			if id == "t_sup-reused" && !mismatchOK {
				continue
			}
			t.Fatal(err)
		}
		if got.Status != string(contract.StatusFailed) || got.Outcome != string(contract.OutcomeCrashed) {
			t.Fatalf("%s = %s/%s, want failed/crashed", id, got.Status, got.Outcome)
		}
		if got.Error == nil || !strings.Contains(*got.Error, "supervisor pid") {
			t.Fatalf("%s error = %v, want it to name the supervisor pid", id, got.Error)
		}
	}
	if store.ClassifyPID(sleeper.Process.Pid, "") != store.PIDStatusAlive {
		t.Fatal("sleeper died: reconcile must never signal a reused pid")
	}
}

// TestReconcileLegacyGrace pins the legacy rule: a running row with no
// supervisor PID and a gone agent PID is left alone while it is young (its
// unrecorded supervisor may be finalizing), and failed only once it is
// older than legacyPIDGrace — the pre-v7 behaviour, deferred.
func TestReconcileLegacyGrace(t *testing.T) {
	dir, st := newTestRepo(t)
	svc := testService(dir, st, Config{})

	deadAgent := deadPIDForTest(t)
	if store.ClassifyPID(deadAgent, "") == store.PIDStatusAlive {
		t.Skipf("pid %d was immediately reused; cannot test the legacy path", deadAgent)
	}
	// Young: created now, no supervisor PID, agent PID gone.
	if err := st.Create(context.Background(), runningTaskWithPID("t_legacy-young", deadAgent, "")); err != nil {
		t.Fatalf("Create young legacy: %v", err)
	}
	// Old: same shape, backdated past the grace.
	if err := st.Create(context.Background(), agedPastLegacyGrace(runningTaskWithPID("t_legacy-old", deadAgent, ""))); err != nil {
		t.Fatalf("Create old legacy: %v", err)
	}

	res, err := svc.Reconcile(context.Background())
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if res.Failed != 1 {
		t.Fatalf("Reconcile Failed = %d, want 1 (only the old legacy row) — result %+v", res.Failed, res)
	}
	young, err := st.Get(context.Background(), "t_legacy-young")
	if err != nil {
		t.Fatal(err)
	}
	if young.Status != string(contract.StatusRunning) {
		t.Fatalf("young legacy status = %s, want still running inside the grace", young.Status)
	}
	old, err := st.Get(context.Background(), "t_legacy-old")
	if err != nil {
		t.Fatal(err)
	}
	if old.Status != string(contract.StatusFailed) || old.Outcome != string(contract.OutcomeCrashed) {
		t.Fatalf("old legacy = %s/%s, want failed/crashed", old.Status, old.Outcome)
	}
}

// TestSuperviseRecordsSupervisorPID proves the wiring reconcile depends on:
// Supervise records its own process as the task's supervisor, separately
// from the agent child's PID recorded by SetPID.
func TestSuperviseRecordsSupervisorPID(t *testing.T) {
	dir, st := newTestRepo(t)
	svc := testService(dir, st, Config{LaunchSupervisor: noSupervisor})

	res, err := svc.Create(context.Background(), contract.CreateTaskArgs{
		Name: "sup-pid", Prompt: "p", Mode: contract.ModeLaunch,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := svc.Supervise(context.Background(), res.TaskID); err != nil {
		t.Fatalf("Supervise: %v", err)
	}
	got, err := st.Get(context.Background(), res.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if got.SupervisorPID == nil || *got.SupervisorPID != os.Getpid() {
		t.Fatalf("SupervisorPID = %v, want this process (%d) recorded by Supervise", got.SupervisorPID, os.Getpid())
	}
	if got.PID == nil {
		t.Fatal("agent PID is nil after Supervise, want the fake child's PID recorded separately")
	}
	if *got.PID == *got.SupervisorPID {
		t.Fatalf("agent PID %d equals supervisor PID; the child PID must be recorded separately", *got.PID)
	}
}
