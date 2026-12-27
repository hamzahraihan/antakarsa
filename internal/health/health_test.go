package health

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/git"
	"github.com/hamzahraihan/antakarsa/internal/store"
)

// initGitRepo creates a repository with one commit on main. It deliberately
// leaves .ak absent so absent-database behavior is observable.
func initGitRepo(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	gc := git.New(dir)
	if err := gc.Init(ctx, "main"); err != nil {
		t.Fatalf("git init: %v", err)
	}
	if err := gc.SetIdentity(ctx, "Antakarsa Health Test", "health@antakarsa.invalid"); err != nil {
		t.Fatalf("set identity: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("initial\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := gc.AddAll(ctx); err != nil {
		t.Fatalf("stage initial commit: %v", err)
	}
	if _, err := gc.Commit(ctx, "initial"); err != nil {
		t.Fatalf("commit initial: %v", err)
	}
	return dir
}

func commitFile(t *testing.T, dir, name string) {
	t.Helper()
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(name+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gc := git.New(dir).InWorktree(dir)
	if err := gc.AddAll(ctx); err != nil {
		t.Fatalf("stage %s: %v", name, err)
	}
	if _, err := gc.Commit(ctx, "add "+name); err != nil {
		t.Fatalf("commit %s: %v", name, err)
	}
}

func addWorktree(t *testing.T, repo, path, branch string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := git.New(repo).WorktreeAdd(context.Background(), path, branch, "main"); err != nil {
		t.Fatalf("worktree add %s (%s): %v", path, branch, err)
	}
}

func seedTask(t *testing.T, st *store.Store, task store.Task) {
	t.Helper()
	if err := st.Create(context.Background(), task); err != nil {
		t.Fatalf("seed task %s: %v", task.ID, err)
	}
}

func taskRow(id, name, status, wtPath, branch, base string, createdAt time.Time) store.Task {
	return store.Task{
		ID:           id,
		Name:         name,
		Title:        name,
		Prompt:       "p",
		Mode:         "attach",
		Status:       status,
		Outcome:      "unknown",
		Agent:        "fake",
		RepoRoot:     "/repo",
		WorktreePath: wtPath,
		Branch:       branch,
		BaseBranch:   base,
		CreatedAt:    createdAt,
	}
}

// TestCollectAbsentDatabaseCreatesNothing pins that a repository with no task
// database reports empty findings and no .ak/ directory or database is created.
func TestCollectAbsentDatabaseCreatesNothing(t *testing.T) {
	dir := initGitRepo(t)
	report := Collect(context.Background(), Options{RepoRoot: dir, Now: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)})
	if len(report.StaleAttachedTasks) != 0 || len(report.OrphanWorktrees) != 0 || len(report.StaleRegistrations) != 0 {
		t.Fatalf("empty repo report = %+v, want no findings", report)
	}
	if len(report.Warnings) != 0 {
		t.Fatalf("empty repo warnings = %v, want none", report.Warnings)
	}
	if _, err := os.Stat(filepath.Join(dir, ".ak")); !os.IsNotExist(err) {
		t.Fatalf("health scan created .ak/: err = %v, want not-exist", err)
	}
	if _, err := os.Stat(DefaultDBPath(dir)); !os.IsNotExist(err) {
		t.Fatalf("health scan created the database: err = %v, want not-exist", err)
	}
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, want := range []string{`"stale_attached_tasks":[]`, `"orphan_worktrees":[]`, `"stale_registrations":[]`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("empty report JSON = %s, want %s", raw, want)
		}
	}
}

// TestCollectStaleAttachedOrphansAndRegistrations exercises the full scan:
// attached tasks with missing worktrees, missing branches and merged branches
// are reported with age and branch state; an attached task whose worktree and
// unmerged branch are healthy, and terminal tasks, are not; orphan worktrees
// under the default, configured and recorded roots are reported while
// referenced worktrees, plain directories and the main checkout are not; and a
// missing-but-registered worktree is reported without being pruned.
func TestCollectStaleAttachedOrphansAndRegistrations(t *testing.T) {
	repo := initGitRepo(t)
	defaultRoot := filepath.Join(repo, ".ak")
	configRoot := filepath.Join(t.TempDir(), "configured-root")
	recordedRoot := filepath.Join(t.TempDir(), "recorded-root")
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	created := now.Add(-3*time.Hour - 30*time.Minute) // 12600 seconds old

	// Default root: referenced worktrees and one unreferenced orphan.
	healthyWT := filepath.Join(defaultRoot, "worktree-healthy")
	addWorktree(t, repo, healthyWT, "ak/healthy")
	commitFile(t, healthyWT, "work.txt") // unmerged commit: branch stays unmerged

	mergedWT := filepath.Join(defaultRoot, "worktree-merged")
	addWorktree(t, repo, mergedWT, "ak/merged") // no commit: branch points at main

	missingWT := filepath.Join(defaultRoot, "worktree-missing-wt")
	addWorktree(t, repo, missingWT, "ak/missing-wt")
	commitFile(t, missingWT, "gone.txt")
	if err := os.RemoveAll(missingWT); err != nil { // stale registration left behind
		t.Fatalf("remove worktree dir: %v", err)
	}

	unreferencedStale := filepath.Join(defaultRoot, "worktree-unref-stale")
	addWorktree(t, repo, unreferencedStale, "ak/unref-stale")
	if err := os.RemoveAll(unreferencedStale); err != nil { // unreferenced stale registration
		t.Fatalf("remove unreferenced worktree dir: %v", err)
	}

	terminalWT := filepath.Join(defaultRoot, "worktree-terminal")
	addWorktree(t, repo, terminalWT, "ak/terminal")

	orphanDefault := filepath.Join(defaultRoot, "worktree-orphan")
	addWorktree(t, repo, orphanDefault, "ak/orphan")

	// A referenced plain directory stands in for an attached task whose
	// worktree exists but whose branch is missing.
	branchMissingWT := filepath.Join(defaultRoot, "worktree-branch-missing")
	if err := os.MkdirAll(branchMissingWT, 0o755); err != nil {
		t.Fatal(err)
	}

	// Plain non-worktree entries under the default root must not be flagged.
	if err := os.MkdirAll(filepath.Join(defaultRoot, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(defaultRoot, "notes.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Configured root: one orphan worktree and one plain directory.
	orphanConfig := filepath.Join(configRoot, "worktree-config-orphan")
	addWorktree(t, repo, orphanConfig, "ak/config-orphan")
	if err := os.MkdirAll(filepath.Join(configRoot, "not-a-worktree"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Recorded root: one referenced worktree (discovered from its task row)
	// and one orphan sibling under the same root.
	recordedKeep := filepath.Join(recordedRoot, "run-keep")
	addWorktree(t, repo, recordedKeep, "ak/recorded-keep")
	orphanRecorded := filepath.Join(recordedRoot, "run-orphan")
	addWorktree(t, repo, orphanRecorded, "ak/recorded-orphan")

	// Seed the task store (this is the only creator of .ak/antakarsa.db).
	st, err := store.Open(context.Background(), DefaultDBPath(repo))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	seedTask(t, st, taskRow("t_healthy", "healthy", string(contract.StatusAttached), healthyWT, "ak/healthy", "main", created))
	seedTask(t, st, taskRow("t_missing_wt", "missing-wt", string(contract.StatusAttached), missingWT, "ak/missing-wt", "main", created))
	seedTask(t, st, taskRow("t_branch_missing", "branch-missing", string(contract.StatusAttached), branchMissingWT, "ak/no-such-branch", "main", created))
	seedTask(t, st, taskRow("t_merged", "merged", string(contract.StatusAttached), mergedWT, "ak/merged", "main", created))
	seedTask(t, st, taskRow("t_terminal", "terminal", string(contract.StatusCompleted), terminalWT, "ak/terminal", "main", created))
	seedTask(t, st, taskRow("t_recorded_keep", "recorded-keep", string(contract.StatusCompleted), recordedKeep, "ak/recorded-keep", "main", created))
	if err := st.Close(); err != nil {
		t.Fatalf("Close store: %v", err)
	}

	// Capture registrations before the scan so we can prove it never prunes.
	beforeList, err := git.New(repo).WorktreeList(context.Background())
	if err != nil {
		t.Fatalf("WorktreeList before: %v", err)
	}

	report := Collect(context.Background(), Options{
		RepoRoot:     repo,
		WorktreeRoot: configRoot,
		Now:          now,
	})
	if len(report.Warnings) != 0 {
		t.Fatalf("warnings = %v, want none", report.Warnings)
	}

	// Stale attached tasks: exact set and fields.
	stale := map[string]StaleAttachedTask{}
	for _, s := range report.StaleAttachedTasks {
		stale[s.TaskID] = s
	}
	if len(report.StaleAttachedTasks) != 3 || len(stale) != 3 {
		t.Fatalf("stale attached tasks = %+v, want t_missing_wt, t_branch_missing and t_merged", report.StaleAttachedTasks)
	}
	for _, healthy := range []string{"t_healthy", "t_terminal", "t_recorded_keep"} {
		if _, present := stale[healthy]; present {
			t.Errorf("%s should not be flagged: %+v", healthy, stale[healthy])
		}
	}
	checkStale := func(id string, wtExists, branchExists, merged bool, reasons string) {
		t.Helper()
		s, ok := stale[id]
		if !ok {
			t.Fatalf("missing stale attached task %s: %+v", id, report.StaleAttachedTasks)
		}
		if s.WorktreeExists != wtExists || s.BranchExists != branchExists || s.BranchMerged != merged {
			t.Errorf("%s = %+v, want worktree_exists=%t branch_exists=%t branch_merged=%t", id, s, wtExists, branchExists, merged)
		}
		if s.AgeSeconds != 12600 {
			t.Errorf("%s age_seconds = %d, want 12600", id, s.AgeSeconds)
		}
		if s.Name == "" || s.CreatedAt != created.UTC().Format(time.RFC3339Nano) {
			t.Errorf("%s name/created_at = %q/%q, want %q", id, s.Name, s.CreatedAt, created.UTC().Format(time.RFC3339Nano))
		}
		if got := strings.Join(s.Reasons, ","); got != reasons {
			t.Errorf("%s reasons = %q, want %q", id, got, reasons)
		}
	}
	checkStale("t_missing_wt", false, true, false, "worktree missing")
	checkStale("t_branch_missing", true, false, false, "branch missing")
	checkStale("t_merged", true, true, true, "branch merged")

	// Orphan worktrees: one per root, nothing referenced or non-worktree.
	orphans := map[string]OrphanWorktree{}
	for _, o := range report.OrphanWorktrees {
		orphans[PathKey(o.Path)] = o
	}
	if len(report.OrphanWorktrees) != 3 {
		t.Fatalf("orphan worktrees = %+v, want exactly 3 (default, configured, recorded roots)", report.OrphanWorktrees)
	}
	for _, tc := range []struct{ path, root string }{
		{orphanDefault, defaultRoot},
		{orphanConfig, configRoot},
		{orphanRecorded, recordedRoot},
	} {
		got, ok := orphans[PathKey(tc.path)]
		if !ok {
			t.Errorf("orphan %s missing: %+v", tc.path, report.OrphanWorktrees)
			continue
		}
		if PathKey(got.Root) != PathKey(tc.root) {
			t.Errorf("orphan %s root = %s, want %s", tc.path, got.Root, tc.root)
		}
		if got.Name != filepath.Base(tc.path) {
			t.Errorf("orphan %s name = %q, want %q", tc.path, got.Name, filepath.Base(tc.path))
		}
	}
	for _, notOrphan := range []string{healthyWT, mergedWT, terminalWT, branchMissingWT, recordedKeep, repo, filepath.Join(defaultRoot, "logs"), filepath.Join(configRoot, "not-a-worktree")} {
		if _, present := orphans[PathKey(notOrphan)]; present {
			t.Errorf("%s was falsely flagged as an orphan", notOrphan)
		}
	}

	// Stale registrations: both removed directories, still registered after;
	// the task-referenced one is marked referenced, the unreferenced one not.
	if len(report.StaleRegistrations) != 2 {
		t.Fatalf("stale registrations = %+v, want %s and %s", report.StaleRegistrations, missingWT, unreferencedStale)
	}
	byPath := map[string]StaleRegistration{}
	for _, reg := range report.StaleRegistrations {
		byPath[PathKey(reg.Path)] = reg
	}
	ref, ok := byPath[PathKey(missingWT)]
	if !ok || ref.Branch != "ak/missing-wt" || !ref.Referenced {
		t.Errorf("referenced stale registration = %+v, want %s branch ak/missing-wt referenced", ref, missingWT)
	}
	unref, ok := byPath[PathKey(unreferencedStale)]
	if !ok || unref.Branch != "ak/unref-stale" || unref.Referenced {
		t.Errorf("unreferenced stale registration = %+v, want %s branch ak/unref-stale unreferenced", unref, unreferencedStale)
	}
	afterList, err := git.New(repo).WorktreeList(context.Background())
	if err != nil {
		t.Fatalf("WorktreeList after: %v", err)
	}
	if len(afterList) != len(beforeList) {
		t.Fatalf("health scan changed git worktree registrations: before %d after %d", len(beforeList), len(afterList))
	}
}

// TestCollectGoesReadOnlyWhenDatabaseExists pins that an existing database is
// not mutated (no schema migration, no new files) and its rows are read.
func TestCollectGoesReadOnlyWhenDatabaseExists(t *testing.T) {
	repo := initGitRepo(t)
	wt := filepath.Join(repo, ".ak", "worktree-old")
	addWorktree(t, repo, wt, "ak/old")
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	st, err := store.Open(context.Background(), DefaultDBPath(repo))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	seedTask(t, st, taskRow("t_old", "old", string(contract.StatusAttached), wt, "ak/old", "main", base))
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	dbPath := DefaultDBPath(repo)
	beforeInfo, err := os.Stat(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	entriesBefore, err := os.ReadDir(filepath.Dir(dbPath))
	if err != nil {
		t.Fatal(err)
	}
	report := Collect(context.Background(), Options{RepoRoot: repo, Now: base.Add(2 * time.Hour)})
	entriesAfter, err := os.ReadDir(filepath.Dir(dbPath))
	if err != nil {
		t.Fatal(err)
	}
	if len(entriesAfter) != len(entriesBefore) {
		t.Fatalf("health scan changed store directory entries: before %d after %d", len(entriesBefore), len(entriesAfter))
	}
	afterInfo, err := os.Stat(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if afterInfo.Size() != beforeInfo.Size() {
		t.Errorf("database size changed during health scan: %d -> %d", beforeInfo.Size(), afterInfo.Size())
	}
	if len(report.StaleAttachedTasks) != 1 {
		t.Fatalf("stale attached tasks = %+v, want the old attached task", report.StaleAttachedTasks)
	}
	// The orphan worktree scan still sees the referenced worktree as kept.
	for _, o := range report.OrphanWorktrees {
		if PathKey(o.Path) == PathKey(wt) {
			t.Fatalf("referenced worktree %s was flagged as orphan", wt)
		}
	}
}
