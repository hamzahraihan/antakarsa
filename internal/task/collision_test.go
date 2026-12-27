package task

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/git"
	"github.com/hamzahraihan/antakarsa/internal/store"
)

func makeBranch(t *testing.T, dir, branch string) {
	t.Helper()
	if err := git.New(dir).CreateBranch(context.Background(), branch, ""); err != nil {
		t.Fatalf("create branch %s: %v", branch, err)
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

func testGitBranchExists(t *testing.T, dir, branch string) (bool, error) {
	t.Helper()
	return git.New(dir).BranchExists(context.Background(), branch)
}

// TestCreateCollisionFailRefuses covers on_collision: "fail" for each collision
// kind in one table: a filesystem path collision, a branch-only collision, and
// both taken. Each refusal names the slug/path/branch in the error and
// details, creates no branch/dir/task/gitignore, and leaves the session slot
// free for a follow-up create.
func TestCreateCollisionFailRefuses(t *testing.T) {
	t.Setenv("ANTAKARSA_DEPTH", "")
	ctx := context.Background()

	cases := []struct {
		name       string
		requested  string
		setup      func(t *testing.T, dir string, st *store.Store) (svc *Service, first *contract.CreateTaskResult)
		wantPath   bool
		wantBranch bool
		kind       string
	}{
		{
			name:      "path only",
			requested: "taken",
			setup: func(t *testing.T, dir string, st *store.Store) (*Service, *contract.CreateTaskResult) {
				taken := filepath.Join(dir, ".ak", "worktree-taken")
				if err := os.MkdirAll(taken, 0o755); err != nil {
					t.Fatal(err)
				}
				return testService(dir, st, Config{MaxConcurrent: 10, MaxTasksPerSession: 1}), nil
			},
			wantPath: true,
			kind:     "path",
		},
		{
			name:      "branch only",
			requested: "taken-branch",
			setup: func(t *testing.T, dir string, st *store.Store) (*Service, *contract.CreateTaskResult) {
				makeBranch(t, dir, "ak/taken-branch")
				return testService(dir, st, Config{MaxConcurrent: 10, MaxTasksPerSession: 1}), nil
			},
			wantBranch: true,
			kind:       "branch",
		},
		{
			name:      "path and branch",
			requested: "both",
			setup: func(t *testing.T, dir string, st *store.Store) (*Service, *contract.CreateTaskResult) {
				svc := testService(dir, st, Config{MaxConcurrent: 10})
				first, err := svc.Create(ctx, contract.CreateTaskArgs{Name: "both", Prompt: "p", Mode: contract.ModeAttach})
				if err != nil {
					t.Fatalf("first Create: %v", err)
				}
				return svc, &first
			},
			wantPath:   true,
			wantBranch: true,
			kind:       "path_and_branch",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir, st := newTestRepo(t)
			svc, first := tc.setup(t, dir, st)
			_, err := svc.Create(ctx, contract.CreateTaskArgs{
				Name: tc.requested, Prompt: "p", Mode: contract.ModeAttach, OnCollision: contract.CollisionFail,
			})
			details := collisionDetails(t, err)
			wantSlug := tc.requested
			if details["name"] != tc.requested || details["slug"] != wantSlug {
				t.Errorf("details name/slug = %v/%v, want %s/%s", details["name"], details["slug"], tc.requested, wantSlug)
			}
			if details["path_exists"] != tc.wantPath || details["branch_exists"] != tc.wantBranch || details["collision"] != tc.kind {
				t.Errorf("details = %v, want path_exists %t branch_exists %t collision %s", details, tc.wantPath, tc.wantBranch, tc.kind)
			}
			wantPath := filepath.Join(dir, ".ak", "worktree-"+wantSlug)
			wantBranch := "ak/" + wantSlug
			if tc.kind == "path_and_branch" && first != nil {
				wantPath, wantBranch = first.WorktreePath, first.Branch
			}
			if details["worktree_path"] != wantPath || details["branch"] != wantBranch {
				t.Errorf("details path/branch = %v/%v, want %s/%s", details["worktree_path"], details["branch"], wantPath, wantBranch)
			}
			if !strings.Contains(err.Error(), wantSlug) {
				t.Errorf("error = %q, want it to name the slug %q", err, wantSlug)
			}
			switch tc.kind {
			case "path":
				if !strings.Contains(err.Error(), wantPath) {
					t.Errorf("error = %q, want it to name the colliding path %s", err, wantPath)
				}
			case "branch":
				if !strings.Contains(err.Error(), wantBranch) {
					t.Errorf("error = %q, want it to name the colliding branch %s", err, wantBranch)
				}
			case "path_and_branch":
				if !strings.Contains(err.Error(), wantPath) || !strings.Contains(err.Error(), wantBranch) {
					t.Errorf("error = %q, want it to name both path %s and branch %s", err, wantPath, wantBranch)
				}
			}
			if tc.kind == "path" {
				if exists, _ := testGitBranchExists(t, dir, wantBranch); exists {
					t.Errorf("branch %s was created despite the collision refusal", wantBranch)
				}
			}
			if tc.kind == "branch" {
				if _, statErr := os.Stat(wantPath); !os.IsNotExist(statErr) {
					t.Errorf("refused branch collision created worktree path %s: %v", wantPath, statErr)
				}
			}
			if tc.kind != "path_and_branch" {
				if _, statErr := os.Stat(filepath.Join(dir, ".gitignore")); !os.IsNotExist(statErr) {
					t.Errorf(".gitignore was touched on a refused create: %v", statErr)
				}
			}
			if tc.kind != "path_and_branch" {
				assertNoTasks(t, st)
			} else {
				tasks, err := st.List(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if len(tasks) != 1 || tasks[0].ID != first.TaskID {
					t.Fatalf("tasks = %+v, want only the first task", tasks)
				}
			}
			if _, statErr := os.Stat(filepath.Join(dir, ".ak", "worktree-"+wantSlug+"-2")); !os.IsNotExist(statErr) {
				t.Errorf("refused create made a suffixed worktree: %v", statErr)
			}

			// The slot is free: a follow-up create with the same session succeeds.
			res, err := svc.Create(ctx, contract.CreateTaskArgs{Name: "after-collision", Prompt: "p", Mode: contract.ModeAttach})
			if err != nil {
				t.Fatalf("follow-up Create after collision refusal: %v", err)
			}
			if res.Branch != "ak/after-collision" {
				t.Errorf("follow-up branch = %q, want ak/after-collision", res.Branch)
			}
		})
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
