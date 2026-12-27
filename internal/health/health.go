// Package health inspects a repository's task store and worktree layout for
// stale or orphaned state, read-only. Doctor renders the report, and prune can
// reuse the same selection before deleting anything.
package health

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/git"
	"github.com/hamzahraihan/antakarsa/internal/store"
	"github.com/hamzahraihan/antakarsa/internal/worktree"
)

// Options configure one read-only health scan.
type Options struct {
	// RepoRoot is the repository to inspect. Relative paths resolve against
	// the process working directory.
	RepoRoot string
	// WorktreeRoot is the configured fallback worktree root
	// (ANTAKARSA_WORKTREE_ROOT or the config file's worktree_root), if any.
	// Relative values resolve against RepoRoot. The default <RepoRoot>/.ak
	// root is always scanned too.
	WorktreeRoot string
	// DBPath overrides the task database location; empty means
	// DefaultDBPath(RepoRoot). The file is opened read-only and is never
	// created, migrated or written.
	DBPath string
	// Now overrides the clock for age calculations; zero means time.Now().
	Now time.Time
}

// StaleAttachedTask is an attached task that still holds a session slot but
// whose worktree is gone, whose branch is missing, or whose branch is already
// merged into its base.
type StaleAttachedTask struct {
	TaskID         string   `json:"task_id"`
	Name           string   `json:"name"`
	WorktreePath   string   `json:"worktree_path"`
	WorktreeExists bool     `json:"worktree_exists"`
	Branch         string   `json:"branch"`
	BranchExists   bool     `json:"branch_exists"`
	BranchMerged   bool     `json:"branch_merged"`
	AgeSeconds     int64    `json:"age_seconds"`
	CreatedAt      string   `json:"created_at"`
	Reasons        []string `json:"reasons"`
}

// OrphanWorktree is a worktree directory under a known root that no task row
// references.
type OrphanWorktree struct {
	Path string `json:"path"`
	Name string `json:"name"`
	Root string `json:"root"`
}

// StaleRegistration is a git worktree registration whose directory is missing.
// The scan reports it and never prunes it. Referenced records whether a task
// row points at the same worktree path; prune never removes referenced
// registrations. It is Go-only context for prune and is not part of the
// doctor JSON report.
type StaleRegistration struct {
	Path       string `json:"path"`
	Branch     string `json:"branch"`
	Referenced bool   `json:"-"`
}

// Report is the machine-readable result of one scan. The three finding arrays
// are always non-nil so JSON renders [] rather than null.
type Report struct {
	StaleAttachedTasks []StaleAttachedTask `json:"stale_attached_tasks"`
	OrphanWorktrees    []OrphanWorktree    `json:"orphan_worktrees"`
	StaleRegistrations []StaleRegistration `json:"stale_registrations"`
	// Warnings records non-fatal problems reading the store or scanning a
	// root; the rest of the report is still produced.
	Warnings []string `json:"warnings,omitempty"`
}

// DefaultDBPath is the task database location for a repository.
func DefaultDBPath(repoRoot string) string {
	return ResolveDBPath(repoRoot, "")
}

// ResolveDBPath resolves the task database path for a repository: an override
// replaces the default location, and a relative override resolves against the
// repository root. Empty means <repoRoot>/.ak/antakarsa.db.
func ResolveDBPath(repoRoot, override string) string {
	if strings.TrimSpace(override) != "" {
		if filepath.IsAbs(override) {
			return override
		}
		return filepath.Join(repoRoot, override)
	}
	return filepath.Join(repoRoot, worktree.DefaultRoot, "antakarsa.db")
}

// Collect scans the repository's task store, known worktree roots and git
// worktree registrations without writing anything. It never creates the
// database or .ak/ directory, never migrates or reconciles the store, and
// never prunes registrations.
func Collect(ctx context.Context, opts Options) Report {
	report := Report{
		StaleAttachedTasks: []StaleAttachedTask{},
		OrphanWorktrees:    []OrphanWorktree{},
		StaleRegistrations: []StaleRegistration{},
	}
	if strings.TrimSpace(opts.RepoRoot) == "" {
		report.Warnings = append(report.Warnings, "repo root is required for task health")
		return report
	}
	repoRoot, err := filepath.Abs(opts.RepoRoot)
	if err != nil {
		report.Warnings = append(report.Warnings, fmt.Sprintf("resolve repo root: %v", err))
		return report
	}
	repoRoot = filepath.Clean(repoRoot)
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}

	allTasks := readTasks(ctx, repoRoot, opts.DBPath, &report)
	referenced := taskWorktreePaths(allTasks)

	gitClient := git.New(repoRoot)
	worktrees, wtErr := gitClient.WorktreeList(ctx)
	registered := make(map[string]git.Worktree, len(worktrees))
	if wtErr == nil {
		for _, wt := range worktrees {
			key := PathKey(wt.Path)
			registered[key] = wt
			if _, statErr := os.Stat(wt.Path); statErr != nil {
				report.StaleRegistrations = append(report.StaleRegistrations, StaleRegistration{
					Path:       DisplayPath(wt.Path),
					Branch:     wt.Branch,
					Referenced: referenced[key],
				})
			}
		}
	}
	sort.Slice(report.StaleRegistrations, func(i, j int) bool {
		return report.StaleRegistrations[i].Path < report.StaleRegistrations[j].Path
	})
	// A non-git repo has no registrations to inspect; doctor stays useful
	// elsewhere, so that error is not a warning here.

	for _, t := range allTasks {
		if t.Status != string(contract.StatusAttached) {
			continue
		}
		stale, ok := staleAttached(ctx, gitClient, t, now)
		if ok {
			report.StaleAttachedTasks = append(report.StaleAttachedTasks, stale)
		}
	}

	report.OrphanWorktrees = findOrphans(repoRoot, opts.WorktreeRoot, allTasks, referenced, registered, &report)
	return report
}

// readTasks reads every task row through the read-only store handle. A missing
// database means no tasks, not an error, and must not be created.
func readTasks(ctx context.Context, repoRoot, dbOverride string, report *Report) []store.Task {
	dbPath := ResolveDBPath(repoRoot, dbOverride)
	if _, err := os.Stat(dbPath); err != nil {
		if !os.IsNotExist(err) {
			report.Warnings = append(report.Warnings, fmt.Sprintf("inspect task store %s: %v", dbPath, err))
		}
		return nil
	}
	ro, err := store.OpenReadOnly(ctx, dbPath)
	if err != nil {
		report.Warnings = append(report.Warnings, fmt.Sprintf("read task store %s: %v", dbPath, err))
		return nil
	}
	defer func() { _ = ro.Close() }()
	tasks, err := ro.List(ctx)
	if err != nil {
		report.Warnings = append(report.Warnings, fmt.Sprintf("list tasks from %s: %v", dbPath, err))
		return nil
	}
	return tasks
}

// staleAttached reports one attached task when its worktree is missing, its
// branch is missing, or its branch is already merged into the base branch.
func staleAttached(ctx context.Context, gc *git.Client, t store.Task, now time.Time) (StaleAttachedTask, bool) {
	worktreeExists := false
	if strings.TrimSpace(t.WorktreePath) != "" {
		if info, err := os.Stat(t.WorktreePath); err == nil && info.IsDir() {
			worktreeExists = true
		}
	}
	branchExists, err := gc.BranchExists(ctx, t.Branch)
	if err != nil {
		branchExists = false
	}
	branchMerged := false
	if branchExists && t.BaseBranch != "" {
		if unmerged, err := gc.UnmergedCommits(ctx, t.Branch, t.BaseBranch); err == nil && unmerged == 0 {
			branchMerged = true
		}
	}
	var reasons []string
	if !worktreeExists {
		reasons = append(reasons, "worktree missing")
	}
	if !branchExists {
		reasons = append(reasons, "branch missing")
	} else if branchMerged {
		reasons = append(reasons, "branch merged")
	}
	if len(reasons) == 0 {
		return StaleAttachedTask{}, false
	}
	age := int64(now.Sub(t.CreatedAt).Seconds())
	if age < 0 {
		age = 0
	}
	return StaleAttachedTask{
		TaskID:         t.ID,
		Name:           t.Name,
		WorktreePath:   DisplayPath(t.WorktreePath),
		WorktreeExists: worktreeExists,
		Branch:         t.Branch,
		BranchExists:   branchExists,
		BranchMerged:   branchMerged,
		AgeSeconds:     age,
		CreatedAt:      t.CreatedAt.UTC().Format(time.RFC3339Nano),
		Reasons:        reasons,
	}, true
}

// findOrphans scans the known worktree roots for worktree directories that no
// task row references. Known roots are the default <repo>/.ak, the configured
// fallback root when set, and the parent directory of every recorded task
// worktree. The main repository checkout is never reported.
func findOrphans(repoRoot, configuredRoot string, tasks []store.Task, referenced map[string]bool, registered map[string]git.Worktree, report *Report) []OrphanWorktree {
	seenRoots := map[string]bool{}
	roots := []string{}
	addRoot := func(root string) {
		if strings.TrimSpace(root) == "" {
			return
		}
		abs, err := filepath.Abs(root)
		if err != nil {
			return
		}
		key := PathKey(abs)
		if seenRoots[key] {
			return
		}
		seenRoots[key] = true
		roots = append(roots, filepath.Clean(abs))
	}
	addRoot(filepath.Join(repoRoot, worktree.DefaultRoot))
	if strings.TrimSpace(configuredRoot) != "" {
		root := configuredRoot
		if !filepath.IsAbs(root) {
			root = filepath.Join(repoRoot, root)
		}
		addRoot(root)
	}
	for _, t := range tasks {
		if strings.TrimSpace(t.WorktreePath) == "" {
			continue
		}
		parent := filepath.Dir(filepath.Clean(t.WorktreePath))
		// Never scan a filesystem root (or the repo checkout itself as a
		// parent containing unrelated worktree-like dirs); the parent is the
		// recorded worktree root.
		if filepath.Dir(parent) == parent {
			continue
		}
		addRoot(parent)
	}
	sort.Strings(roots)

	repoKey := PathKey(repoRoot)
	orphans := []OrphanWorktree{}
	seenOrphans := map[string]bool{}
	for _, root := range roots {
		entries, err := os.ReadDir(root)
		if err != nil {
			if !os.IsNotExist(err) {
				report.Warnings = append(report.Warnings, fmt.Sprintf("scan worktree root %s: %v", root, err))
			}
			continue
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			name := entry.Name()
			path := filepath.Join(root, name)
			key := PathKey(path)
			if key == repoKey || referenced[key] || seenOrphans[key] {
				continue
			}
			if !isWorktreeDir(path, name, registered, key) {
				continue
			}
			seenOrphans[key] = true
			orphans = append(orphans, OrphanWorktree{
				Path: DisplayPath(path),
				Name: name,
				Root: root,
			})
		}
	}
	sort.Slice(orphans, func(i, j int) bool { return orphans[i].Path < orphans[j].Path })
	return orphans
}

// isWorktreeDir reports whether an immediate child of a known root looks like
// a worktree directory: it is registered with git, uses the worktree- naming
// convention of the default and configured roots, or contains a .git file or
// directory (as recorded roots from other hosts do).
func isWorktreeDir(path, name string, registered map[string]git.Worktree, key string) bool {
	if _, ok := registered[key]; ok {
		return true
	}
	if strings.HasPrefix(name, "worktree-") {
		return true
	}
	if _, err := os.Lstat(filepath.Join(path, ".git")); err == nil {
		return true
	}
	return false
}

// taskWorktreePaths returns the identity keys of every worktree path a task
// row references.
func taskWorktreePaths(tasks []store.Task) map[string]bool {
	referenced := make(map[string]bool, len(tasks))
	for _, t := range tasks {
		if strings.TrimSpace(t.WorktreePath) != "" {
			referenced[PathKey(t.WorktreePath)] = true
		}
	}
	return referenced
}

// DisplayPath returns an absolute cleaned path for display.
func DisplayPath(path string) string {
	if path == "" {
		return ""
	}
	if abs, err := filepath.Abs(path); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(path)
}

// PathKey normalises a path for identity comparisons, resolving symlinks when
// the path (or its existing prefix) can be resolved so /var and /private/var
// spellings of the same directory compare equal.
func PathKey(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	abs = filepath.Clean(abs)
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved)
	}
	return abs
}
