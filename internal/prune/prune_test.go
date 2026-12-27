package prune

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/git"
	"github.com/hamzahraihan/antakarsa/internal/health"
	"github.com/hamzahraihan/antakarsa/internal/store"
)

func initRepo(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	gc := git.New(dir)
	if err := gc.Init(ctx, "main"); err != nil {
		t.Fatalf("git init: %v", err)
	}
	if err := gc.SetIdentity(ctx, "Antakarsa Prune Test", "prune@antakarsa.invalid"); err != nil {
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

func addWorktree(t *testing.T, repo, path, branch string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := git.New(repo).WorktreeAdd(context.Background(), path, branch, "main"); err != nil {
		t.Fatalf("worktree add %s (%s): %v", path, branch, err)
	}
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

func seedTask(t *testing.T, st *store.Store, id, name, wtPath, branch, base string, createdAt time.Time) {
	t.Helper()
	if err := st.Create(context.Background(), store.Task{
		ID: id, Name: name, Title: name, Prompt: "p", Mode: "attach",
		Status: string(contract.StatusAttached), Outcome: "unknown", Agent: "fake",
		RepoRoot: "/repo", WorktreePath: wtPath, Branch: branch, BaseBranch: base,
		CreatedAt: createdAt,
	}); err != nil {
		t.Fatalf("seed task %s: %v", id, err)
	}
}

func taskStatus(t *testing.T, st *store.Store, id string) string {
	t.Helper()
	task, err := st.Get(context.Background(), id)
	if err != nil {
		t.Fatalf("Get %s: %v", id, err)
	}
	return task.Status
}

func treeEntries(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// TestRunDryRunNoDatabaseChangesNothing pins the no-database dry-run case: no
// .ak/ or database is created, no findings are reported, and the result matches
// the schema.
func TestRunDryRunNoDatabaseChangesNothing(t *testing.T) {
	repo := initRepo(t)
	res, err := Run(context.Background(), Options{RepoRoot: repo, Now: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatalf("Run dry-run: %v", err)
	}
	if !res.DryRun || res.Applied || res.OlderThanSeconds != nil {
		t.Fatalf("result flags = %+v, want dry_run true applied false", res)
	}
	if len(res.OrphanWorktrees) != 0 || len(res.StaleRegistrations) != 0 || len(res.StaleAttachedTasks) != 0 {
		t.Fatalf("no-database result has findings: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(repo, ".ak")); !os.IsNotExist(err) {
		t.Fatalf("prune dry-run created .ak/: err = %v, want not-exist", err)
	}
	if err := contract.ValidateResult("prune", res); err != nil {
		t.Fatalf("prune result does not match schema: %v", err)
	}
	text := Text(res)
	for _, want := range []string{"dry_run=true", "applied=false", "orphan_worktrees=0", "stale_registrations=0", "stale_attached_tasks=0"} {
		if !strings.Contains(text, want) {
			t.Errorf("text missing %q:\n%s", want, text)
		}
	}
}

// TestRunDryRunReportsWithoutMutating pins that dry-run reports every candidate
// from the shared health selection (clean, dirty and unmerged orphan
// worktrees, a stale registration, reclaimable and skipped attached tasks)
// while changing nothing on disk, in git or in the task store.
func TestRunDryRunReportsWithoutMutating(t *testing.T) {
	repo := initRepo(t)
	defaultRoot := filepath.Join(repo, ".ak")
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	created := now.Add(-2 * time.Hour)

	orphanClean := filepath.Join(defaultRoot, "worktree-orphan")
	addWorktree(t, repo, orphanClean, "ak/orphan")
	orphanDirty := filepath.Join(defaultRoot, "worktree-orphan-dirty")
	addWorktree(t, repo, orphanDirty, "ak/orphan-dirty")
	if err := os.WriteFile(filepath.Join(orphanDirty, "dirty.txt"), []byte("uncommitted\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	orphanUnmerged := filepath.Join(defaultRoot, "worktree-orphan-unmerged")
	addWorktree(t, repo, orphanUnmerged, "ak/orphan-unmerged")
	commitFile(t, orphanUnmerged, "ahead.txt")

	stalePath := filepath.Join(defaultRoot, "worktree-stale-reg")
	addWorktree(t, repo, stalePath, "ak/stale-reg")
	if err := os.RemoveAll(stalePath); err != nil {
		t.Fatal(err)
	}

	missingAttached := filepath.Join(defaultRoot, "worktree-missing-attached")
	existsAttached := filepath.Join(defaultRoot, "worktree-exists-attached")
	if err := os.MkdirAll(existsAttached, 0o755); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(context.Background(), health.DefaultDBPath(repo))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	seedTask(t, st, "t_missing", "missing-attached", missingAttached, "ak/missing-attached", "main", created)
	seedTask(t, st, "t_exists", "exists-attached", existsAttached, "ak/no-such-branch", "main", created)
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	regBefore, err := git.New(repo).WorktreeList(context.Background())
	if err != nil {
		t.Fatalf("WorktreeList before: %v", err)
	}
	entriesBefore := treeEntries(t, defaultRoot)

	scan := health.Collect(context.Background(), health.Options{RepoRoot: repo, Now: now})
	res, err := Run(context.Background(), Options{RepoRoot: repo, Now: now})
	if err != nil {
		t.Fatalf("Run dry-run: %v", err)
	}
	if !res.DryRun || res.Applied {
		t.Fatalf("result flags = %+v, want dry-run", res)
	}
	if err := contract.ValidateResult("prune", res); err != nil {
		t.Fatalf("dry-run result does not match schema: %v", err)
	}

	// The candidates are exactly the shared health selection.
	if len(res.OrphanWorktrees) != len(scan.OrphanWorktrees) ||
		len(res.StaleRegistrations) != len(scan.StaleRegistrations) ||
		len(res.StaleAttachedTasks) != len(scan.StaleAttachedTasks) {
		t.Fatalf("prune selection differs from health: prune %+v health %+v", res, scan)
	}

	orphanActions := map[string]string{}
	for _, o := range res.OrphanWorktrees {
		orphanActions[health.PathKey(o.Path)] = o.Action
		if o.Reason == nil || *o.Reason == "" {
			if o.Action == ActionWouldRefuse {
				t.Errorf("refused orphan %s has no reason", o.Path)
			}
		}
	}
	if orphanActions[health.PathKey(orphanClean)] != ActionWouldRemove {
		t.Errorf("clean orphan action = %q, want would_remove", orphanActions[health.PathKey(orphanClean)])
	}
	if orphanActions[health.PathKey(orphanDirty)] != ActionWouldRefuse {
		t.Errorf("dirty orphan action = %q, want would_refuse", orphanActions[health.PathKey(orphanDirty)])
	}
	if orphanActions[health.PathKey(orphanUnmerged)] != ActionWouldRefuse {
		t.Errorf("unmerged orphan action = %q, want would_refuse", orphanActions[health.PathKey(orphanUnmerged)])
	}
	if len(res.StaleRegistrations) != 1 || res.StaleRegistrations[0].Action != ActionWouldPrune ||
		health.PathKey(res.StaleRegistrations[0].Path) != health.PathKey(stalePath) {
		t.Fatalf("stale registrations = %+v, want %s would_prune", res.StaleRegistrations, stalePath)
	}
	attached := map[string]contract.PruneStaleAttachedTask{}
	for _, a := range res.StaleAttachedTasks {
		attached[a.TaskID] = a
	}
	if got := attached["t_missing"]; got.Action != ActionWouldReclaim || got.WorktreeExists {
		t.Errorf("t_missing = %+v, want would_reclaim with worktree_exists false", got)
	}
	if got := attached["t_exists"]; got.Action != ActionSkipped || got.Reason == nil || !strings.Contains(*got.Reason, "worktree still exists") {
		t.Errorf("t_exists = %+v, want skipped because its worktree exists", got)
	}

	// Dry-run changed nothing: directories still exist, registrations and task
	// rows untouched.
	for _, path := range []string{orphanClean, orphanDirty, orphanUnmerged, existsAttached} {
		if info, err := os.Stat(path); err != nil || !info.IsDir() {
			t.Errorf("dry-run removed or changed %s: %v", path, err)
		}
	}
	regAfter, err := git.New(repo).WorktreeList(context.Background())
	if err != nil {
		t.Fatalf("WorktreeList after: %v", err)
	}
	if len(regAfter) != len(regBefore) {
		t.Fatalf("dry-run changed git worktree registrations: before %d after %d", len(regBefore), len(regAfter))
	}
	if got := treeEntries(t, defaultRoot); strings.Join(got, ",") != strings.Join(entriesBefore, ",") {
		t.Fatalf("dry-run changed .ak entries: before %v after %v", entriesBefore, got)
	}
	st2, err := store.OpenReadOnly(context.Background(), health.DefaultDBPath(repo))
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	if got := taskStatus(t, st2, "t_missing"); got != string(contract.StatusAttached) {
		t.Errorf("dry-run changed t_missing status to %s, want attached", got)
	}
	events, err := st2.Events(context.Background(), "t_missing")
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	if len(events) != 0 {
		t.Errorf("dry-run appended events: %+v", events)
	}
	_ = st2.Close()

	text := Text(res)
	for _, want := range []string{
		"orphan_worktree path=" + orphanClean + " root=" + defaultRoot + " action=would_remove",
		"orphan_worktree path=" + orphanDirty + " root=" + defaultRoot + " action=would_refuse",
		"stale_registration path=" + stalePath + " branch=ak/stale-reg action=would_prune",
		"stale_attached_task task_id=t_missing name=missing-attached",
		"action=would_reclaim",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("text missing %q:\n%s", want, text)
		}
	}
}

// TestRunApplyReclaimsSafelyAndRefusesDirty pins apply behavior: clean orphan
// removed, stale registration pruned, dirty/unmerged orphan refused without
// force and removed with force, missing-worktree attached task killed with an
// event, and attached tasks whose worktree still exists untouched.
func TestRunApplyReclaimsSafelyAndRefusesDirty(t *testing.T) {
	repo := initRepo(t)
	defaultRoot := filepath.Join(repo, ".ak")
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	created := now.Add(-3 * time.Hour)

	orphanClean := filepath.Join(defaultRoot, "worktree-orphan")
	addWorktree(t, repo, orphanClean, "ak/orphan")
	orphanDirty := filepath.Join(defaultRoot, "worktree-orphan-dirty")
	addWorktree(t, repo, orphanDirty, "ak/orphan-dirty")
	if err := os.WriteFile(filepath.Join(orphanDirty, "dirty.txt"), []byte("uncommitted\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	orphanUnmerged := filepath.Join(defaultRoot, "worktree-orphan-unmerged")
	addWorktree(t, repo, orphanUnmerged, "ak/orphan-unmerged")
	commitFile(t, orphanUnmerged, "ahead.txt")

	stalePath := filepath.Join(defaultRoot, "worktree-stale-reg")
	addWorktree(t, repo, stalePath, "ak/stale-reg")
	if err := os.RemoveAll(stalePath); err != nil {
		t.Fatal(err)
	}

	missingAttached := filepath.Join(defaultRoot, "worktree-missing-attached")
	existsAttached := filepath.Join(defaultRoot, "worktree-exists-attached")
	if err := os.MkdirAll(existsAttached, 0o755); err != nil {
		t.Fatal(err)
	}
	mergedAttached := filepath.Join(defaultRoot, "worktree-merged-attached")
	addWorktree(t, repo, mergedAttached, "ak/merged-attached")

	st, err := store.Open(context.Background(), health.DefaultDBPath(repo))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	seedTask(t, st, "t_missing", "missing-attached", missingAttached, "ak/missing-attached", "main", created)
	seedTask(t, st, "t_exists", "exists-attached", existsAttached, "ak/no-such-branch", "main", created)
	seedTask(t, st, "t_merged", "merged-attached", mergedAttached, "ak/merged-attached", "main", created)
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	res, err := Run(context.Background(), Options{RepoRoot: repo, Now: now, Apply: true})
	if err != nil {
		t.Fatalf("Run apply: %v", err)
	}
	if res.DryRun || !res.Applied {
		t.Fatalf("result flags = %+v, want applied", res)
	}
	if err := contract.ValidateResult("prune", res); err != nil {
		t.Fatalf("apply result does not match schema: %v", err)
	}

	actions := map[string]contract.PruneOrphanWorktree{}
	for _, o := range res.OrphanWorktrees {
		actions[health.PathKey(o.Path)] = o
	}
	if got := actions[health.PathKey(orphanClean)]; got.Action != ActionRemoved {
		t.Errorf("clean orphan = %+v, want removed", got)
	}
	if got, ok := actions[health.PathKey(orphanDirty)]; !ok || got.Action != ActionRefused || got.Reason == nil ||
		!strings.Contains(*got.Reason, "uncommitted changes") {
		t.Errorf("dirty orphan = %+v, want refused for uncommitted changes", got)
	}
	if got, ok := actions[health.PathKey(orphanUnmerged)]; !ok || got.Action != ActionRefused || got.Reason == nil ||
		!strings.Contains(*got.Reason, "unmerged commit") {
		t.Errorf("unmerged orphan = %+v, want refused for unmerged commits", got)
	}
	if _, err := os.Stat(orphanClean); !os.IsNotExist(err) {
		t.Errorf("clean orphan %s still exists after apply: %v", orphanClean, err)
	}
	for _, kept := range []string{orphanDirty, orphanUnmerged} {
		if info, err := os.Stat(kept); err != nil || !info.IsDir() {
			t.Errorf("refused orphan %s was removed: %v", kept, err)
		}
	}

	if len(res.StaleRegistrations) != 1 || res.StaleRegistrations[0].Action != ActionPruned {
		t.Fatalf("stale registrations = %+v, want pruned", res.StaleRegistrations)
	}
	regs, err := git.New(repo).WorktreeList(context.Background())
	if err != nil {
		t.Fatalf("WorktreeList: %v", err)
	}
	for _, wt := range regs {
		if health.PathKey(wt.Path) == health.PathKey(stalePath) {
			t.Errorf("stale registration %s survived prune", stalePath)
		}
	}

	attached := map[string]contract.PruneStaleAttachedTask{}
	for _, a := range res.StaleAttachedTasks {
		attached[a.TaskID] = a
	}
	if got := attached["t_missing"]; got.Action != ActionReclaimed {
		t.Errorf("t_missing = %+v, want reclaimed", got)
	}
	if got := attached["t_exists"]; got.Action != ActionSkipped || got.Reason == nil {
		t.Errorf("t_exists = %+v, want skipped", got)
	}
	if got := attached["t_merged"]; got.Action != ActionSkipped || got.Reason == nil {
		t.Errorf("t_merged = %+v, want skipped", got)
	}

	st2, err := store.OpenReadOnly(context.Background(), health.DefaultDBPath(repo))
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	if got := taskStatus(t, st2, "t_missing"); got != string(contract.StatusKilled) {
		t.Errorf("t_missing status = %s, want killed", got)
	}
	task, err := st2.Get(context.Background(), "t_missing")
	if err != nil {
		t.Fatal(err)
	}
	if task.Outcome != string(contract.OutcomeKilled) {
		t.Errorf("t_missing outcome = %s, want killed", task.Outcome)
	}
	events, err := st2.Events(context.Background(), "t_missing")
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	foundKilled := false
	for _, e := range events {
		if e.Kind == "lifecycle" && e.Message == "killed" {
			foundKilled = true
		}
	}
	if !foundKilled {
		t.Errorf("t_missing events = %+v, want a lifecycle killed event", events)
	}
	for _, untouched := range []string{"t_exists", "t_merged"} {
		if got := taskStatus(t, st2, untouched); got != string(contract.StatusAttached) {
			t.Errorf("%s status = %s, want attached (worktree exists, must not be reclaimed)", untouched, got)
		}
	}
	_ = st2.Close()

	// Refusals are reported as problems for the CLI's non-zero apply exit.
	problems := Problems(res)
	if len(problems) != 2 {
		t.Fatalf("Problems = %v, want the two refused orphans", problems)
	}

	// Second apply with --force removes the dirty and unmerged orphans.
	forced, err := Run(context.Background(), Options{RepoRoot: repo, Now: now, Apply: true, Force: true})
	if err != nil {
		t.Fatalf("Run apply --force: %v", err)
	}
	forcedActions := map[string]string{}
	for _, o := range forced.OrphanWorktrees {
		forcedActions[health.PathKey(o.Path)] = o.Action
	}
	for _, path := range []string{orphanDirty, orphanUnmerged} {
		if got := forcedActions[health.PathKey(path)]; got != ActionRemoved {
			t.Errorf("forced orphan %s action = %q, want removed", path, got)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("forced orphan %s still exists: %v", path, err)
		}
	}
	if problems := Problems(forced); len(problems) != 0 {
		t.Errorf("forced apply problems = %v, want none", problems)
	}
}

// TestRunRegistrationsSkipReferenced pins that stale git worktree
// registrations referenced by a task row are reported as skipped with a reason
// and never pruned (including during apply), while an unreferenced stale
// registration is still selectively pruned.
func TestRunRegistrationsSkipReferenced(t *testing.T) {
	repo := initRepo(t)
	defaultRoot := filepath.Join(repo, ".ak")
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	referencedPath := filepath.Join(defaultRoot, "worktree-referenced-reg")
	addWorktree(t, repo, referencedPath, "ak/referenced-reg")
	if err := os.RemoveAll(referencedPath); err != nil {
		t.Fatal(err)
	}
	unreferencedPath := filepath.Join(defaultRoot, "worktree-unreferenced-reg")
	addWorktree(t, repo, unreferencedPath, "ak/unreferenced-reg")
	if err := os.RemoveAll(unreferencedPath); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(context.Background(), health.DefaultDBPath(repo))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	// The attached task is young enough that --older-than skips it, but its
	// row still references the stale registration path.
	seedTask(t, st, "t_referenced", "referenced-reg", referencedPath, "ak/referenced-reg", "main", now.Add(-1*time.Hour))
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	dry, err := Run(context.Background(), Options{RepoRoot: repo, Now: now, OlderThan: 2 * time.Hour})
	if err != nil {
		t.Fatalf("Run dry-run: %v", err)
	}
	dryRegs := map[string]contract.PruneStaleRegistration{}
	for _, reg := range dry.StaleRegistrations {
		dryRegs[health.PathKey(reg.Path)] = reg
	}
	if got := dryRegs[health.PathKey(referencedPath)]; got.Action != ActionSkipped || got.Reason == nil ||
		!strings.Contains(*got.Reason, "referenced by a task row") {
		t.Errorf("referenced dry registration = %+v, want skipped with referenced reason", got)
	}
	if got := dryRegs[health.PathKey(unreferencedPath)]; got.Action != ActionWouldPrune {
		t.Errorf("unreferenced dry registration = %+v, want would_prune", got)
	}

	applied, err := Run(context.Background(), Options{RepoRoot: repo, Now: now, Apply: true, OlderThan: 2 * time.Hour})
	if err != nil {
		t.Fatalf("Run apply: %v", err)
	}
	if err := contract.ValidateResult("prune", applied); err != nil {
		t.Fatalf("apply result does not match schema: %v", err)
	}
	appliedRegs := map[string]contract.PruneStaleRegistration{}
	for _, reg := range applied.StaleRegistrations {
		appliedRegs[health.PathKey(reg.Path)] = reg
	}
	if got := appliedRegs[health.PathKey(referencedPath)]; got.Action != ActionSkipped || got.Reason == nil ||
		!strings.Contains(*got.Reason, "referenced by a task row") {
		t.Errorf("referenced applied registration = %+v, want skipped with referenced reason", got)
	}
	if got := appliedRegs[health.PathKey(unreferencedPath)]; got.Action != ActionPruned {
		t.Errorf("unreferenced applied registration = %+v, want pruned", got)
	}

	regs, err := git.New(repo).WorktreeList(context.Background())
	if err != nil {
		t.Fatalf("WorktreeList: %v", err)
	}
	remaining := map[string]bool{}
	for _, wt := range regs {
		remaining[health.PathKey(wt.Path)] = true
	}
	if !remaining[health.PathKey(referencedPath)] {
		t.Errorf("referenced registration %s was pruned indirectly", referencedPath)
	}
	if remaining[health.PathKey(unreferencedPath)] {
		t.Errorf("unreferenced registration %s survived apply", unreferencedPath)
	}
	if problems := Problems(applied); len(problems) != 0 {
		t.Errorf("apply problems = %v, want none (skips are not failures)", problems)
	}

	ro, err := store.OpenReadOnly(context.Background(), health.DefaultDBPath(repo))
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	defer ro.Close()
	if got := taskStatus(t, ro, "t_referenced"); got != string(contract.StatusAttached) {
		t.Errorf("referenced task status = %s, want attached (below older-than)", got)
	}
}

// TestRunAgeThresholdFiltersAttachedTasks pins --older-than: only stale
// attached tasks at least that old are reclaimed; younger ones and ones whose
// worktree still exists are reported as skipped and left attached.
func TestRunAgeThresholdFiltersAttachedTasks(t *testing.T) {
	repo := initRepo(t)
	defaultRoot := filepath.Join(repo, ".ak")
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	present := filepath.Join(defaultRoot, "worktree-present")
	if err := os.MkdirAll(present, 0o755); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(context.Background(), health.DefaultDBPath(repo))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	seedTask(t, st, "t_young", "young", filepath.Join(defaultRoot, "worktree-young"), "ak/young", "main", now.Add(-1*time.Hour))
	seedTask(t, st, "t_old", "old", filepath.Join(defaultRoot, "worktree-old"), "ak/old", "main", now.Add(-5*time.Hour))
	seedTask(t, st, "t_present", "present", present, "ak/present", "main", now.Add(-10*time.Hour))
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Dry-run with the threshold reports the filter without applying it.
	dry, err := Run(context.Background(), Options{RepoRoot: repo, Now: now, OlderThan: 2 * time.Hour})
	if err != nil {
		t.Fatalf("Run dry-run: %v", err)
	}
	if dry.OlderThanSeconds == nil || *dry.OlderThanSeconds != 7200 {
		t.Fatalf("older_than_seconds = %v, want 7200", dry.OlderThanSeconds)
	}
	dryActions := map[string]contract.PruneStaleAttachedTask{}
	for _, a := range dry.StaleAttachedTasks {
		dryActions[a.TaskID] = a
	}
	if got := dryActions["t_old"]; got.Action != ActionWouldReclaim {
		t.Errorf("t_old dry action = %+v, want would_reclaim", got)
	}
	if got := dryActions["t_young"]; got.Action != ActionSkipped || got.Reason == nil || !strings.Contains(*got.Reason, "older-than") {
		t.Errorf("t_young dry action = %+v, want skipped by older-than", got)
	}
	if got := dryActions["t_present"]; got.Action != ActionSkipped || got.Reason == nil || !strings.Contains(*got.Reason, "worktree still exists") {
		t.Errorf("t_present dry action = %+v, want skipped because worktree exists", got)
	}

	applied, err := Run(context.Background(), Options{RepoRoot: repo, Now: now, Apply: true, OlderThan: 2 * time.Hour})
	if err != nil {
		t.Fatalf("Run apply: %v", err)
	}
	actions := map[string]contract.PruneStaleAttachedTask{}
	for _, a := range applied.StaleAttachedTasks {
		actions[a.TaskID] = a
	}
	if got := actions["t_old"]; got.Action != ActionReclaimed {
		t.Errorf("t_old applied action = %+v, want reclaimed", got)
	}
	if got := actions["t_young"]; got.Action != ActionSkipped {
		t.Errorf("t_young applied action = %+v, want skipped", got)
	}
	if got := actions["t_present"]; got.Action != ActionSkipped {
		t.Errorf("t_present applied action = %+v, want skipped", got)
	}
	ro, err := store.OpenReadOnly(context.Background(), health.DefaultDBPath(repo))
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	defer ro.Close()
	if got := taskStatus(t, ro, "t_old"); got != string(contract.StatusKilled) {
		t.Errorf("t_old status = %s, want killed", got)
	}
	for _, id := range []string{"t_young", "t_present"} {
		if got := taskStatus(t, ro, id); got != string(contract.StatusAttached) {
			t.Errorf("%s status = %s, want attached", id, got)
		}
	}
	// A default run (no threshold) still leaves the existing-worktree task
	// alone but would reclaim the young missing-worktree one in dry-run.
	noLimit, err := Run(context.Background(), Options{RepoRoot: repo, Now: now})
	if err != nil {
		t.Fatalf("Run dry-run without threshold: %v", err)
	}
	if noLimit.OlderThanSeconds != nil {
		t.Errorf("older_than_seconds = %v, want nil when unset", noLimit.OlderThanSeconds)
	}
	noLimitActions := map[string]contract.PruneStaleAttachedTask{}
	for _, a := range noLimit.StaleAttachedTasks {
		noLimitActions[a.TaskID] = a
	}
	if got, present := noLimitActions["t_young"]; !present || got.Action != ActionWouldReclaim {
		t.Errorf("t_young without threshold = %+v (present=%t), want would_reclaim", got, present)
	}
	if got, present := noLimitActions["t_present"]; !present || got.Action != ActionSkipped {
		t.Errorf("t_present without threshold = %+v (present=%t), want skipped", got, present)
	}
}

func TestRunRejectsInvalidOptions(t *testing.T) {
	repo := initRepo(t)
	ctx := context.Background()
	if _, err := Run(ctx, Options{}); !errors.Is(err, contract.ErrInvalidInput) {
		t.Errorf("empty repo error = %v, want ErrInvalidInput", err)
	}
	if _, err := Run(ctx, Options{RepoRoot: repo, OlderThan: -time.Second}); !errors.Is(err, contract.ErrInvalidInput) {
		t.Errorf("negative older-than error = %v, want ErrInvalidInput", err)
	}
	if _, err := Run(ctx, Options{RepoRoot: filepath.Join(repo, "does-not-exist")}); !errors.Is(err, contract.ErrInvalidInput) {
		t.Errorf("missing repo error = %v, want ErrInvalidInput", err)
	}
}
