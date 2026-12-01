package git

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// newRepo creates a temporary git repository with one commit on main and
// returns a client bound to it. Tests never touch the real repository or the
// user's home directory.
func newRepo(t *testing.T) *Client {
	t.Helper()
	dir := t.TempDir()
	c := New(dir)

	run(t, dir, "init", "-b", "main")
	run(t, dir, "config", "user.name", "Antakarsa Test")
	run(t, dir, "config", "user.email", "test@antakarsa.invalid")
	run(t, dir, "config", "commit.gpgsign", "false")

	writeFile(t, filepath.Join(dir, "README.md"), "initial\n")
	run(t, dir, "add", "README.md")
	run(t, dir, "commit", "-m", "initial commit")
	return c
}

func run(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestVersionParses(t *testing.T) {
	c := newRepo(t)
	major, minor, err := c.Version(context.Background())
	if err != nil {
		t.Fatalf("Version: %v", err)
	}
	if major < 2 {
		t.Fatalf("major version = %d, want >= 2", major)
	}
	_ = minor
}

func TestToplevel(t *testing.T) {
	c := newRepo(t)
	root, err := c.Toplevel(context.Background())
	if err != nil {
		t.Fatalf("Toplevel: %v", err)
	}
	want, err := filepath.EvalSymlinks(c.RepoRoot)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	got, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	if got != want {
		t.Errorf("Toplevel = %q, want %q", got, want)
	}
}

func TestWorktreeAddListRemove(t *testing.T) {
	ctx := context.Background()
	c := newRepo(t)
	wtPath := filepath.Join(t.TempDir(), "worktree-demo")

	if err := c.WorktreeAdd(ctx, wtPath, "ak/demo", "main"); err != nil {
		t.Fatalf("WorktreeAdd: %v", err)
	}

	list, err := c.WorktreeList(ctx)
	if err != nil {
		t.Fatalf("WorktreeList: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("worktree count = %d, want 2 (%v)", len(list), list)
	}
	found := false
	for _, wt := range list {
		if filepath.Clean(wt.Path) == filepath.Clean(wtPath) {
			found = true
			if wt.Branch != "ak/demo" {
				t.Errorf("worktree branch = %q, want ak/demo", wt.Branch)
			}
		}
	}
	if !found {
		t.Fatalf("worktree %q not listed: %v", wtPath, list)
	}

	if err := c.WorktreeRemove(ctx, wtPath, false); err != nil {
		t.Fatalf("WorktreeRemove clean: %v", err)
	}
}

func TestWorktreeRemoveRefusesDirtyWithoutForce(t *testing.T) {
	ctx := context.Background()
	c := newRepo(t)
	wtPath := filepath.Join(t.TempDir(), "worktree-dirty")
	if err := c.WorktreeAdd(ctx, wtPath, "ak/dirty", "main"); err != nil {
		t.Fatalf("WorktreeAdd: %v", err)
	}
	writeFile(t, filepath.Join(wtPath, "dirty.txt"), "uncommitted\n")

	if err := c.WorktreeRemove(ctx, wtPath, false); err == nil {
		t.Fatal("WorktreeRemove of dirty worktree without force should fail")
	}
	if err := c.WorktreeRemove(ctx, wtPath, true); err != nil {
		t.Fatalf("WorktreeRemove with force: %v", err)
	}
}

func TestIsClean(t *testing.T) {
	ctx := context.Background()
	c := newRepo(t)
	clean, err := c.IsClean(ctx)
	if err != nil {
		t.Fatalf("IsClean: %v", err)
	}
	if !clean {
		t.Fatal("fresh repo should be clean")
	}
	writeFile(t, filepath.Join(c.RepoRoot, "new.txt"), "x\n")
	clean, err = c.IsClean(ctx)
	if err != nil {
		t.Fatalf("IsClean: %v", err)
	}
	if clean {
		t.Fatal("repo with an untracked file should be dirty")
	}
}

func TestIsIgnored(t *testing.T) {
	ctx := context.Background()
	c := newRepo(t)
	ignored, err := c.IsIgnored(ctx, ".ak/")
	if err != nil {
		t.Fatalf("IsIgnored: %v", err)
	}
	if ignored {
		t.Fatal(".ak/ should not be ignored before .gitignore exists")
	}
	writeFile(t, filepath.Join(c.RepoRoot, ".gitignore"), ".ak/\n")
	ignored, err = c.IsIgnored(ctx, ".ak/")
	if err != nil {
		t.Fatalf("IsIgnored: %v", err)
	}
	if !ignored {
		t.Fatal(".ak/ should be ignored after .gitignore contains it")
	}
}

func TestUnmergedCommits(t *testing.T) {
	ctx := context.Background()
	c := newRepo(t)
	wtPath := filepath.Join(t.TempDir(), "worktree-count")
	if err := c.WorktreeAdd(ctx, wtPath, "ak/count", "main"); err != nil {
		t.Fatalf("WorktreeAdd: %v", err)
	}
	wt := c.InWorktree(wtPath)
	writeFile(t, filepath.Join(wtPath, "a.txt"), "a\n")
	if err := wt.AddAll(ctx); err != nil {
		t.Fatalf("AddAll: %v", err)
	}
	if _, err := wt.Commit(ctx, "add a"); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	n, err := c.UnmergedCommits(ctx, "ak/count", "main")
	if err != nil {
		t.Fatalf("UnmergedCommits: %v", err)
	}
	if n != 1 {
		t.Errorf("UnmergedCommits = %d, want 1", n)
	}
}

func TestMergeTreeClean(t *testing.T) {
	ctx := context.Background()
	c := newRepo(t)
	wtPath := filepath.Join(t.TempDir(), "worktree-clean")
	if err := c.WorktreeAdd(ctx, wtPath, "ak/clean", "main"); err != nil {
		t.Fatalf("WorktreeAdd: %v", err)
	}
	wt := c.InWorktree(wtPath)
	writeFile(t, filepath.Join(wtPath, "feature.txt"), "feature\n")
	if err := wt.AddAll(ctx); err != nil {
		t.Fatalf("AddAll: %v", err)
	}
	if _, err := wt.Commit(ctx, "add feature"); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	res, err := c.MergeTree(ctx, "main", "ak/clean")
	if err != nil {
		t.Fatalf("MergeTree clean: %v", err)
	}
	if res.Tree == "" {
		t.Fatal("clean merge should produce a tree")
	}
	if len(res.Conflicts) != 0 {
		t.Fatalf("clean merge reported conflicts: %v", res.Conflicts)
	}
}

func TestMergeTreeConflict(t *testing.T) {
	ctx := context.Background()
	c := newRepo(t)

	// Task branch changes README.md one way.
	wtPath := filepath.Join(t.TempDir(), "worktree-conflict")
	if err := c.WorktreeAdd(ctx, wtPath, "ak/conflict", "main"); err != nil {
		t.Fatalf("WorktreeAdd: %v", err)
	}
	wt := c.InWorktree(wtPath)
	writeFile(t, filepath.Join(wtPath, "README.md"), "task version\n")
	if err := wt.AddAll(ctx); err != nil {
		t.Fatalf("AddAll: %v", err)
	}
	if _, err := wt.Commit(ctx, "task edits readme"); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	// Base branch changes the same line differently.
	writeFile(t, filepath.Join(c.RepoRoot, "README.md"), "base version\n")
	run(t, c.RepoRoot, "add", "README.md")
	run(t, c.RepoRoot, "commit", "-m", "base edits readme")

	res, err := c.MergeTree(ctx, "main", "ak/conflict")
	if !errors.Is(err, ErrMergeConflict) {
		t.Fatalf("MergeTree conflict error = %v, want ErrMergeConflict", err)
	}
	if len(res.Conflicts) != 1 || res.Conflicts[0] != "README.md" {
		t.Fatalf("MergeTree conflicts = %v, want [README.md]", res.Conflicts)
	}
}

func TestMergeNoWorktreeAdvancesBaseWithoutTouchingWorkingTree(t *testing.T) {
	ctx := context.Background()
	c := newRepo(t)
	wtPath := filepath.Join(t.TempDir(), "worktree-merge")
	if err := c.WorktreeAdd(ctx, wtPath, "ak/merge", "main"); err != nil {
		t.Fatalf("WorktreeAdd: %v", err)
	}
	wt := c.InWorktree(wtPath)
	writeFile(t, filepath.Join(wtPath, "merged.txt"), "merged\n")
	if err := wt.AddAll(ctx); err != nil {
		t.Fatalf("AddAll: %v", err)
	}
	if _, err := wt.Commit(ctx, "add merged file"); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	// Leave an uncommitted change in the main tree; a safe merge must not lose it.
	writeFile(t, filepath.Join(c.RepoRoot, "uncommitted.txt"), "keep me\n")

	res, err := c.MergeNoWorktree(ctx, "main", "ak/merge", "merge ak/merge")
	if err != nil {
		t.Fatalf("MergeNoWorktree: %v", err)
	}
	if res.Commit == "" {
		t.Fatal("merge commit is empty")
	}

	// The base branch now contains the merged file.
	out, err := c.run(ctx, "show", "main:merged.txt")
	if err != nil {
		t.Fatalf("show main:merged.txt: %v", err)
	}
	if out != "merged\n" {
		t.Errorf("merged content = %q, want %q", out, "merged\n")
	}

	// The user's uncommitted file is still there: the working tree was untouched.
	if _, err := os.Stat(filepath.Join(c.RepoRoot, "uncommitted.txt")); err != nil {
		t.Fatalf("uncommitted file was lost: %v", err)
	}
}

func TestMergeNoWorktreeRefusesConflict(t *testing.T) {
	ctx := context.Background()
	c := newRepo(t)
	wtPath := filepath.Join(t.TempDir(), "worktree-merge-conflict")
	if err := c.WorktreeAdd(ctx, wtPath, "ak/mc", "main"); err != nil {
		t.Fatalf("WorktreeAdd: %v", err)
	}
	wt := c.InWorktree(wtPath)
	writeFile(t, filepath.Join(wtPath, "README.md"), "task\n")
	if err := wt.AddAll(ctx); err != nil {
		t.Fatalf("AddAll: %v", err)
	}
	if _, err := wt.Commit(ctx, "task edit"); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	writeFile(t, filepath.Join(c.RepoRoot, "README.md"), "base\n")
	run(t, c.RepoRoot, "add", "README.md")
	run(t, c.RepoRoot, "commit", "-m", "base edit")

	baseBefore, err := c.ResolveRef(ctx, "refs/heads/main")
	if err != nil {
		t.Fatalf("ResolveRef: %v", err)
	}
	if _, err := c.MergeNoWorktree(ctx, "main", "ak/mc", "merge"); !errors.Is(err, ErrMergeConflict) {
		t.Fatalf("MergeNoWorktree conflict error = %v, want ErrMergeConflict", err)
	}
	baseAfter, err := c.ResolveRef(ctx, "refs/heads/main")
	if err != nil {
		t.Fatalf("ResolveRef: %v", err)
	}
	if baseBefore != baseAfter {
		t.Errorf("base branch moved despite conflict: %s -> %s", baseBefore, baseAfter)
	}
}

func TestDiffAndNameOnly(t *testing.T) {
	ctx := context.Background()
	c := newRepo(t)
	wtPath := filepath.Join(t.TempDir(), "worktree-diff")
	if err := c.WorktreeAdd(ctx, wtPath, "ak/diff", "main"); err != nil {
		t.Fatalf("WorktreeAdd: %v", err)
	}
	wt := c.InWorktree(wtPath)
	writeFile(t, filepath.Join(wtPath, "d.txt"), "d\n")
	if err := wt.AddAll(ctx); err != nil {
		t.Fatalf("AddAll: %v", err)
	}
	if _, err := wt.Commit(ctx, "add d"); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	diff, err := c.Diff(ctx, "main", "ak/diff", false)
	if err != nil {
		t.Fatalf("Diff: %v", err)
	}
	if diff == "" {
		t.Fatal("Diff returned empty output for a changed branch")
	}
	names, err := c.DiffNameOnly(ctx, "main", "ak/diff")
	if err != nil {
		t.Fatalf("DiffNameOnly: %v", err)
	}
	if len(names) != 1 || names[0] != "d.txt" {
		t.Errorf("DiffNameOnly = %v, want [d.txt]", names)
	}
}
