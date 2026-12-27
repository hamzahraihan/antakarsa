package task

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hamzahraihan/antakarsa/internal/agent"
	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/git"
	"github.com/hamzahraihan/antakarsa/internal/runner"
	"github.com/hamzahraihan/antakarsa/internal/store"
)

// TestKillProcessGroupAlreadyDead pins the kill-task rescue path: a task
// whose child already exited (ESRCH on unix, taskkill exit 128 on
// windows) must kill cleanly so Kill can still record the killed status
// instead of erroring out and leaving the task running forever.
func TestKillProcessGroupAlreadyDead(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start short-lived process: %v", err)
	}
	pid := cmd.Process.Pid
	if err := cmd.Wait(); err != nil {
		t.Fatalf("wait short-lived process: %v", err)
	}
	if err := killProcessGroup(pid); err != nil {
		t.Fatalf("killProcessGroup(dead pid %d) = %v, want nil (already gone)", pid, err)
	}
}

// TestKillReportsBothRemovals pins the success shape: both the worktree and
// the branch are reported removed, and status/removed stay consistent.
func TestKillReportsBothRemovals(t *testing.T) {
	t.Run("dirty launch task with force", func(t *testing.T) {
		dir, st := newTestRepo(t)
		fake := &agent.Fake{Script: agent.Script{
			Files: []agent.FileOp{{Path: "result.txt", Content: "done\n"}},
		}}
		svc := New(dir, st, git.New(dir), fake, runner.Direct{}, Config{LaunchSupervisor: noSupervisor})
		res, err := launch(t, svc, "kill-both", contract.CreateTaskArgs{Prompt: "p"})
		if err != nil {
			t.Fatalf("launch: %v", err)
		}
		killed, err := svc.Kill(context.Background(), contract.KillTaskArgs{TaskID: res.TaskID, Confirm: true, Force: true})
		if err != nil {
			t.Fatalf("Kill: %v", err)
		}
		assertBothRemoved(t, dir, st, res, killed)
	})

	t.Run("clean task without force", func(t *testing.T) {
		dir, st := newTestRepo(t)
		svc := testService(dir, st, Config{LaunchSupervisor: noSupervisor})
		res, err := svc.Create(context.Background(), contract.CreateTaskArgs{
			Name: "kill-clean", Prompt: "p", Mode: contract.ModeLaunch,
		})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		killed, err := svc.Kill(context.Background(), contract.KillTaskArgs{TaskID: res.TaskID, Confirm: true})
		if err != nil {
			t.Fatalf("Kill clean task without force: %v", err)
		}
		assertBothRemoved(t, dir, st, res, killed)
	})
}

func assertBothRemoved(t *testing.T, dir string, st *store.Store, res contract.CreateTaskResult, killed contract.KillTaskResult) {
	t.Helper()
	if !killed.WorktreeRemoved || !killed.BranchDeleted || !killed.Removed {
		t.Fatalf("kill result = %+v, want worktree_removed, branch_deleted and removed all true", killed)
	}
	if killed.Reason != nil {
		t.Fatalf("reason = %q, want nil when both removals succeeded", *killed.Reason)
	}
	if killed.Status != contract.StatusKilled {
		t.Fatalf("status = %s, want killed", killed.Status)
	}
	if _, err := os.Stat(res.WorktreePath); !os.IsNotExist(err) {
		t.Fatalf("worktree %s still exists after kill: %v", res.WorktreePath, err)
	}
	exists, err := git.New(dir).BranchExists(context.Background(), res.Branch)
	if err != nil {
		t.Fatalf("BranchExists: %v", err)
	}
	if exists {
		t.Fatalf("branch %s still exists after kill", res.Branch)
	}
	task, err := st.Get(context.Background(), res.TaskID)
	if err != nil {
		t.Fatalf("stored task: %v", err)
	}
	if task.Status != string(contract.StatusKilled) {
		t.Fatalf("stored status = %s, want killed", task.Status)
	}
}

// TestKillDeletesBranchBehindMissingWorktreeRegistration is the regression
// test for the ordering bug: a worktree directory removed outside git leaves
// a stale registration that makes git refuse branch deletion. Kill must prune
// stale registrations before deleting the branch, and report the deletion.
func TestKillDeletesBranchBehindMissingWorktreeRegistration(t *testing.T) {
	dir, st := newTestRepo(t)
	fake := &agent.Fake{Script: agent.Script{
		Files: []agent.FileOp{{Path: "result.txt", Content: "done\n"}},
	}}
	svc := New(dir, st, git.New(dir), fake, runner.Direct{}, Config{LaunchSupervisor: noSupervisor})
	res, err := launch(t, svc, "missing-worktree", contract.CreateTaskArgs{Prompt: "p"})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	// Remove the directory outside git, leaving the registration behind.
	if err := os.RemoveAll(res.WorktreePath); err != nil {
		t.Fatalf("remove worktree directory: %v", err)
	}
	registered := false
	list, err := git.New(dir).WorktreeList(context.Background())
	if err != nil {
		t.Fatalf("WorktreeList: %v", err)
	}
	for _, wt := range list {
		if wt.Branch == res.Branch {
			registered = true
		}
	}
	if !registered {
		t.Fatalf("branch %s is not registered as a worktree after directory removal: %+v", res.Branch, list)
	}

	killed, err := svc.Kill(context.Background(), contract.KillTaskArgs{TaskID: res.TaskID, Confirm: true, Force: true})
	if err != nil {
		t.Fatalf("Kill: %v", err)
	}
	if !killed.WorktreeRemoved || !killed.BranchDeleted || !killed.Removed {
		t.Fatalf("kill result = %+v, want worktree_removed, branch_deleted and removed true", killed)
	}
	if killed.Reason != nil {
		t.Fatalf("reason = %q, want nil", *killed.Reason)
	}
	if exists, err := git.New(dir).BranchExists(context.Background(), res.Branch); err != nil {
		t.Fatalf("BranchExists: %v", err)
	} else if exists {
		t.Fatalf("branch %s survived kill of a missing-but-registered worktree", res.Branch)
	}
	list, err = git.New(dir).WorktreeList(context.Background())
	if err != nil {
		t.Fatalf("WorktreeList after kill: %v", err)
	}
	for _, wt := range list {
		if wt.Branch == res.Branch {
			t.Fatalf("stale worktree registration for %s survived kill: %+v", res.Branch, list)
		}
	}
}

// TestKillSucceedsWhenBranchAlreadyAbsentWithoutForce pins the regression:
// a clean task whose branch was already deleted outside Antakarsa must not
// fail the unmerged-commit check. Non-force kill reports both removals true.
func TestKillSucceedsWhenBranchAlreadyAbsentWithoutForce(t *testing.T) {
	ctx := context.Background()
	dir, st := newTestRepo(t)
	svc := testService(dir, st, Config{LaunchSupervisor: noSupervisor})
	res, err := svc.Create(ctx, contract.CreateTaskArgs{
		Name: "branch-gone", Prompt: "p", Mode: contract.ModeLaunch,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	// Point the task row at an already-absent branch while keeping its clean
	// worktree: non-force kill must treat the missing branch as zero unmerged
	// commits and report branch_deleted truthfully.
	taskRow, err := st.Get(ctx, res.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	taskRow.Branch = "ak/already-absent"
	if err := st.Update(ctx, taskRow); err != nil {
		t.Fatal(err)
	}
	if exists, err := git.New(dir).BranchExists(ctx, taskRow.Branch); err != nil || exists {
		t.Fatalf("branch %s should not exist: exists=%t err=%v", taskRow.Branch, exists, err)
	}

	killed, err := svc.Kill(ctx, contract.KillTaskArgs{TaskID: res.TaskID, Confirm: true})
	if err != nil {
		t.Fatalf("Kill with absent branch returned error: %v", err)
	}
	if !killed.WorktreeRemoved || !killed.BranchDeleted || !killed.Removed {
		t.Fatalf("kill result = %+v, want worktree_removed, branch_deleted and removed true", killed)
	}
	if killed.Reason != nil {
		t.Fatalf("reason = %q, want nil when both are absent", *killed.Reason)
	}
	if _, err := os.Stat(res.WorktreePath); !os.IsNotExist(err) {
		t.Fatalf("worktree %s still exists after kill: %v", res.WorktreePath, err)
	}
	task, err := st.Get(ctx, res.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != string(contract.StatusKilled) {
		t.Errorf("stored status = %s, want killed", task.Status)
	}
}

// TestKillReportsPartialRemovalTruthfully makes the branch deletion fail while
// the worktree is removed: the task points at the checked-out main branch. The
// result must report worktree_removed true, branch_deleted false, removed
// false and a reason, without claiming both were removed.
func TestKillReportsPartialRemovalTruthfully(t *testing.T) {
	dir, st := newTestRepo(t)
	svc := testService(dir, st, Config{LaunchSupervisor: noSupervisor})
	res, err := svc.Create(context.Background(), contract.CreateTaskArgs{
		Name: "partial-kill", Prompt: "p", Mode: contract.ModeLaunch,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	task, err := st.Get(context.Background(), res.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	// Point the task row at a branch git refuses to delete (checked out in the
	// main checkout) while keeping the real worktree path on disk.
	task.Branch = "main"
	if err := st.Update(context.Background(), task); err != nil {
		t.Fatal(err)
	}

	killed, err := svc.Kill(context.Background(), contract.KillTaskArgs{TaskID: res.TaskID, Confirm: true, Force: true})
	if err != nil {
		t.Fatalf("Kill with partial cleanup returned error %v, want truth result", err)
	}
	if !killed.WorktreeRemoved {
		t.Fatalf("worktree_removed = false, want true (worktree was removed)")
	}
	if killed.BranchDeleted {
		t.Fatalf("branch_deleted = true, want false (main is checked out)")
	}
	if killed.Removed {
		t.Fatalf("removed = true, want false when branch_deleted is false")
	}
	if killed.Reason == nil || !strings.Contains(*killed.Reason, "delete branch") {
		t.Fatalf("reason = %v, want it to explain the branch deletion failure", killed.Reason)
	}
	if killed.Status != contract.StatusKilled {
		t.Fatalf("status = %s, want killed", killed.Status)
	}
	if _, err := os.Stat(res.WorktreePath); !os.IsNotExist(err) {
		t.Fatalf("worktree still exists after kill: %v", err)
	}
	if exists, err := git.New(dir).BranchExists(context.Background(), "main"); err != nil {
		t.Fatalf("BranchExists: %v", err)
	} else if !exists {
		t.Fatal("main branch was deleted; test setup did not exercise the failure")
	}
}

// TestKillRefusesUnsafeRemovalWithoutForce keeps the existing safety checks
// and pins their truthful refusal result: no removal, a reason, and nothing
// deleted on disk.
func TestKillRefusesUnsafeRemovalWithoutForce(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name       string
		setup      func(t *testing.T) (*Service, string, string, string)
		wantReason string
	}{
		{
			name: "dirty worktree",
			setup: func(t *testing.T) (*Service, string, string, string) {
				dir, st := newTestRepo(t)
				svc := testService(dir, st, Config{LaunchSupervisor: noSupervisor})
				res, err := svc.Create(ctx, contract.CreateTaskArgs{
					Name: "dirty-kill", Prompt: "p", Mode: contract.ModeLaunch,
				})
				if err != nil {
					t.Fatalf("Create: %v", err)
				}
				if err := os.WriteFile(filepath.Join(res.WorktreePath, "dirty.txt"), []byte("uncommitted\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				return svc, dir, res.TaskID, res.Branch
			},
			wantReason: "uncommitted changes",
		},
		{
			name: "unmerged commits",
			setup: func(t *testing.T) (*Service, string, string, string) {
				dir, st := newTestRepo(t)
				fake := &agent.Fake{Script: agent.Script{
					Files: []agent.FileOp{{Path: "result.txt", Content: "done\n"}},
				}}
				svc := New(dir, st, git.New(dir), fake, runner.Direct{}, Config{LaunchSupervisor: noSupervisor})
				res, err := launch(t, svc, "unmerged-kill", contract.CreateTaskArgs{Prompt: "p"})
				if err != nil {
					t.Fatalf("launch: %v", err)
				}
				return svc, dir, res.TaskID, res.Branch
			},
			wantReason: "unmerged commit",
		},
		{
			name: "attached worktree",
			setup: func(t *testing.T) (*Service, string, string, string) {
				dir, st := newTestRepo(t)
				svc := testService(dir, st, Config{})
				res, err := svc.Create(ctx, contract.CreateTaskArgs{
					Name: "attached-kill", Prompt: "p", Mode: contract.ModeAttach,
				})
				if err != nil {
					t.Fatalf("Create: %v", err)
				}
				return svc, dir, res.TaskID, res.Branch
			},
			wantReason: "attached session",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, dir, taskID, branch := tc.setup(t)
			task, err := svc.store.Get(ctx, taskID)
			if err != nil {
				t.Fatal(err)
			}
			killed, err := svc.Kill(ctx, contract.KillTaskArgs{TaskID: taskID, Confirm: true})
			if !errors.Is(err, contract.ErrDirtyWorktree) {
				t.Fatalf("Kill error = %v, want ErrDirtyWorktree", err)
			}
			if killed.Removed || killed.WorktreeRemoved || killed.BranchDeleted {
				t.Fatalf("refusal result = %+v, want no removal claimed", killed)
			}
			if killed.Reason == nil || !strings.Contains(*killed.Reason, tc.wantReason) {
				t.Fatalf("reason = %v, want it to mention %q", killed.Reason, tc.wantReason)
			}
			details := contract.DetailsFor(err)
			if details == nil {
				t.Fatalf("refusal error has no structured details: %v", err)
			}
			if details["task_id"] != taskID || details["worktree_path"] != task.WorktreePath || details["branch"] != branch {
				t.Errorf("details = %v, want task_id %s worktree_path %s branch %s", details, taskID, task.WorktreePath, branch)
			}
			if details["status"] != string(killed.Status) || details["removed"] != false ||
				details["worktree_removed"] != false || details["branch_deleted"] != false {
				t.Errorf("details = %v, want status %s and all removal flags false", details, killed.Status)
			}
			if details["reason"] != *killed.Reason {
				t.Errorf("details.reason = %v, want %q", details["reason"], *killed.Reason)
			}
			reasonList, _ := details["reasons"].([]string)
			if len(reasonList) == 0 || !strings.Contains(strings.Join(reasonList, ";"), tc.wantReason) {
				t.Errorf("details.reasons = %v, want it to include %q", details["reasons"], tc.wantReason)
			}
			if !strings.Contains(err.Error(), "not removed") || !strings.Contains(err.Error(), tc.wantReason) {
				t.Errorf("error = %q, want human refusal naming the reason", err)
			}
			if _, err := os.Stat(task.WorktreePath); err != nil {
				t.Fatalf("worktree was touched on refusal: %v", err)
			}
			if exists, err := git.New(dir).BranchExists(ctx, branch); err != nil {
				t.Fatalf("BranchExists: %v", err)
			} else if !exists {
				t.Fatalf("branch %s was deleted on refusal", branch)
			}
		})
	}
}
