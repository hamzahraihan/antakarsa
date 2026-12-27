package task

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/store"
)

func makeBranch(t *testing.T, dir, branch string) {
	t.Helper()
	cmd := exec.Command("git", "branch", branch)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git branch %s: %v\n%s", branch, err, out)
	}
}

func collisionDetails(t *testing.T, err error) map[string]any {
	t.Helper()
	if !errors.Is(err, contract.ErrConflict) {
		t.Fatalf("error = %v, want ErrConflict", err)
	}
	if code := contract.ErrorCodeFor(err); code != contract.CodeConflict {
		t.Fatalf("code = %q, want %q", code, contract.CodeConflict)
	}
	details := contract.DetailsFor(err)
	if details == nil {
		t.Fatalf("collision error has no structured details: %v", err)
	}
	return details
}

func assertNoTasks(t *testing.T, st *store.Store) {
	t.Helper()
	tasks, err := st.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(tasks) != 0 {
		t.Fatalf("failed create left task rows: %+v", tasks)
	}
}

// TestCreateCollisionFailPathRefusesAndLeaksNothing covers a filesystem path
// collision with on_collision=fail: conflict error naming the slug/path, path
// state in details, no branch/dir/task/gitignore created, and the session slot
// is still available for a follow-up create.
func TestCreateCollisionFailPathRefusesAndLeaksNothing(t *testing.T) {
	t.Setenv("ANTAKARSA_DEPTH", "")
	dir, st := newTestRepo(t)
	ctx := context.Background()
	taken := filepath.Join(dir, ".ak", "worktree-taken")
	if err := os.MkdirAll(taken, 0o755); err != nil {
		t.Fatal(err)
	}

	svc := testService(dir, st, Config{
		MaxConcurrent:      10,
		MaxTasksPerSession: 1, // one slot: a leaked reservation would block the follow-up
	})
	_, err := svc.Create(ctx, contract.CreateTaskArgs{
		Name: "taken", Prompt: "p", Mode: contract.ModeAttach, OnCollision: contract.CollisionFail,
	})
	details := collisionDetails(t, err)
	if details["name"] != "taken" || details["slug"] != "taken" {
		t.Errorf("details name/slug = %v/%v, want taken/taken", details["name"], details["slug"])
	}
	if details["path_exists"] != true || details["branch_exists"] != false || details["collision"] != "path" {
		t.Errorf("details = %v, want path_exists true branch_exists false collision path", details)
	}
	wantPath := filepath.Join(dir, ".ak", "worktree-taken")
	if details["worktree_path"] != wantPath || details["branch"] != "ak/taken" {
		t.Errorf("details path/branch = %v/%v, want %s/ak/taken", details["worktree_path"], details["branch"], wantPath)
	}
	if !strings.Contains(err.Error(), "taken") || !strings.Contains(err.Error(), wantPath) {
		t.Errorf("error = %q, want it to name the slug and colliding path", err)
	}
	if exists, _ := testGitBranchExists(t, dir, "ak/taken"); exists {
		t.Error("branch ak/taken was created despite the collision refusal")
	}
	if _, statErr := os.Stat(filepath.Join(dir, ".gitignore")); !os.IsNotExist(statErr) {
		t.Errorf(".gitignore was touched on a refused create: %v", statErr)
	}
	assertNoTasks(t, st)

	// The slot is free: a follow-up create with the same session succeeds.
	res, err := svc.Create(ctx, contract.CreateTaskArgs{Name: "after-collision", Prompt: "p", Mode: contract.ModeAttach})
	if err != nil {
		t.Fatalf("follow-up Create after collision refusal: %v", err)
	}
	if res.Branch != "ak/after-collision" {
		t.Errorf("follow-up branch = %q, want ak/after-collision", res.Branch)
	}
}

// TestCreateCollisionFailBranchOnlyRefuses covers branch-only collision:
// the path is free but ak/<slug> exists, so fail refuses naming the branch,
// creates no worktree directory and leaks no slot.
func TestCreateCollisionFailBranchOnlyRefuses(t *testing.T) {
	t.Setenv("ANTAKARSA_DEPTH", "")
	dir, st := newTestRepo(t)
	ctx := context.Background()
	makeBranch(t, dir, "ak/taken-branch")
	svc := testService(dir, st, Config{MaxConcurrent: 10, MaxTasksPerSession: 1})

	_, err := svc.Create(ctx, contract.CreateTaskArgs{
		Name: "taken-branch", Prompt: "p", Mode: contract.ModeAttach, OnCollision: contract.CollisionFail,
	})
	details := collisionDetails(t, err)
	if details["path_exists"] != false || details["branch_exists"] != true || details["collision"] != "branch" {
		t.Errorf("details = %v, want path_exists false branch_exists true collision branch", details)
	}
	if details["branch"] != "ak/taken-branch" {
		t.Errorf("details.branch = %v, want ak/taken-branch", details["branch"])
	}
	if !strings.Contains(err.Error(), "ak/taken-branch") {
		t.Errorf("error = %q, want it to name the colliding branch", err)
	}
	wantPath := filepath.Join(dir, ".ak", "worktree-taken-branch")
	if _, statErr := os.Stat(wantPath); !os.IsNotExist(statErr) {
		t.Errorf("refused branch collision created worktree path %s: %v", wantPath, statErr)
	}
	if _, statErr := os.Stat(filepath.Join(dir, ".gitignore")); !os.IsNotExist(statErr) {
		t.Errorf(".gitignore was touched on a refused create: %v", statErr)
	}
	assertNoTasks(t, st)

	if _, err := svc.Create(ctx, contract.CreateTaskArgs{Name: "follow", Prompt: "p", Mode: contract.ModeAttach}); err != nil {
		t.Fatalf("follow-up Create after branch collision refusal: %v", err)
	}
}

// TestCreateCollisionFailBothTaken compares path+branch collision kind and
// message when an existing task already owns both the path and branch.
func TestCreateCollisionFailBothTaken(t *testing.T) {
	t.Setenv("ANTAKARSA_DEPTH", "")
	dir, st := newTestRepo(t)
	ctx := context.Background()
	svc := testService(dir, st, Config{MaxConcurrent: 10})
	first, err := svc.Create(ctx, contract.CreateTaskArgs{Name: "both", Prompt: "p", Mode: contract.ModeAttach})
	if err != nil {
		t.Fatalf("first Create: %v", err)
	}
	_, err = svc.Create(ctx, contract.CreateTaskArgs{
		Name: "both", Prompt: "p", Mode: contract.ModeAttach, OnCollision: contract.CollisionFail,
	})
	details := collisionDetails(t, err)
	if details["path_exists"] != true || details["branch_exists"] != true || details["collision"] != "path_and_branch" {
		t.Fatalf("details = %v, want path_and_branch", details)
	}
	if details["worktree_path"] != first.WorktreePath || details["branch"] != first.Branch {
		t.Errorf("details collision = %v/%v, want existing %s/%s", details["worktree_path"], details["branch"], first.WorktreePath, first.Branch)
	}
	if !strings.Contains(err.Error(), first.WorktreePath) || !strings.Contains(err.Error(), first.Branch) {
		t.Errorf("error = %q, want it to name both the path and branch", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, ".ak", "worktree-both-2")); !os.IsNotExist(statErr) {
		t.Errorf("refused create made a suffixed worktree: %v", statErr)
	}
	tasks, err := st.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].ID != first.TaskID {
		t.Fatalf("tasks = %+v, want only the first task", tasks)
	}
}

// TestCreateCollisionSuffixDefaultAndExplicit pins backward-compatible suffix
// allocation (default empty policy and explicit suffix), including a
// branch-only collision that skips to the next free suffix, with the result
// reporting the actual suffix path and branch.
func TestCreateCollisionSuffixDefaultAndExplicit(t *testing.T) {
	t.Setenv("ANTAKARSA_DEPTH", "")
	dir, st := newTestRepo(t)
	ctx := context.Background()
	svc := testService(dir, st, Config{MaxConcurrent: 20})

	first, err := svc.Create(ctx, contract.CreateTaskArgs{Name: "dup", Prompt: "p", Mode: contract.ModeAttach})
	if err != nil {
		t.Fatalf("first Create: %v", err)
	}
	if first.Branch != "ak/dup" || !strings.HasSuffix(first.WorktreePath, "worktree-dup") {
		t.Fatalf("first result = %s %s, want ak/dup and worktree-dup", first.Branch, first.WorktreePath)
	}
	second, err := svc.Create(ctx, contract.CreateTaskArgs{Name: "dup", Prompt: "p", Mode: contract.ModeAttach})
	if err != nil {
		t.Fatalf("second default Create: %v", err)
	}
	if second.Branch != "ak/dup-2" || !strings.HasSuffix(second.WorktreePath, "worktree-dup-2") {
		t.Fatalf("second result = %s %s, want ak/dup-2 and worktree-dup-2", second.Branch, second.WorktreePath)
	}
	third, err := svc.Create(ctx, contract.CreateTaskArgs{
		Name: "dup", Prompt: "p", Mode: contract.ModeAttach, OnCollision: contract.CollisionSuffix,
	})
	if err != nil {
		t.Fatalf("third explicit suffix Create: %v", err)
	}
	if third.Branch != "ak/dup-3" || !strings.HasSuffix(third.WorktreePath, "worktree-dup-3") {
		t.Fatalf("third result = %s %s, want ak/dup-3 and worktree-dup-3", third.Branch, third.WorktreePath)
	}
	for _, res := range []contract.CreateTaskResult{first, second, third} {
		if info, err := os.Stat(res.WorktreePath); err != nil || !info.IsDir() {
			t.Errorf("reported worktree %s missing: %v", res.WorktreePath, err)
		}
	}

	// Branch-only collision under suffix skips to the next free suffix.
	makeBranch(t, dir, "ak/branch-only")
	suffixed, err := svc.Create(ctx, contract.CreateTaskArgs{Name: "branch-only", Prompt: "p", Mode: contract.ModeAttach})
	if err != nil {
		t.Fatalf("branch-only suffix Create: %v", err)
	}
	if suffixed.Branch != "ak/branch-only-2" || !strings.HasSuffix(suffixed.WorktreePath, "worktree-branch-only-2") {
		t.Fatalf("branch-only suffix result = %s %s, want ak/branch-only-2 and worktree-branch-only-2", suffixed.Branch, suffixed.WorktreePath)
	}
}

// TestCreateRejectsInvalidCollisionPolicy pins invalid on_collision values as
// invalid input with structured details, creating nothing and leaking no slot.
func TestCreateRejectsInvalidCollisionPolicy(t *testing.T) {
	t.Setenv("ANTAKARSA_DEPTH", "")
	dir, st := newTestRepo(t)
	ctx := context.Background()
	svc := testService(dir, st, Config{MaxConcurrent: 10, MaxTasksPerSession: 1})

	_, err := svc.Create(ctx, contract.CreateTaskArgs{
		Name: "policy-test", Prompt: "p", Mode: contract.ModeAttach, OnCollision: "bogus",
	})
	if !errors.Is(err, contract.ErrInvalidInput) {
		t.Fatalf("error = %v, want ErrInvalidInput", err)
	}
	if contract.ErrorCodeFor(err) != contract.CodeInvalidInput {
		t.Fatalf("code = %q, want invalid_input", contract.ErrorCodeFor(err))
	}
	details := contract.DetailsFor(err)
	if details["field"] != "on_collision" || details["value"] != "bogus" {
		t.Fatalf("details = %v, want field on_collision value bogus", details)
	}
	if _, statErr := os.Stat(filepath.Join(dir, ".ak", "worktree-policy-test")); !os.IsNotExist(statErr) {
		t.Errorf("invalid policy created a worktree directory: %v", statErr)
	}
	if exists, _ := testGitBranchExists(t, dir, "ak/policy-test"); exists {
		t.Error("invalid policy created branch ak/policy-test")
	}
	assertNoTasks(t, st)
	if _, err := svc.Create(ctx, contract.CreateTaskArgs{Name: "after-invalid", Prompt: "p", Mode: contract.ModeAttach}); err != nil {
		t.Fatalf("follow-up Create after invalid policy: %v", err)
	}
}

func testGitBranchExists(t *testing.T, dir, branch string) (bool, error) {
	t.Helper()
	cmd := exec.Command("git", "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1")
	err := cmd.Run()
	if err == nil {
		return true, nil
	}
	return false, nil
}
