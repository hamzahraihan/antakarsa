// Package task is the business logic of Antakarsa: it creates worktrees and
// branches, records tasks, supervises launched agents and runs the merge gate.
// It contains no orchestrator- or agent-specific logic.
package task

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/agent"
	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/git"
	"github.com/hamzahraihan/antakarsa/internal/runner"
	"github.com/hamzahraihan/antakarsa/internal/store"
	"github.com/hamzahraihan/antakarsa/internal/worktree"
)

// Config tunes a Service. Zero values fall back to safe defaults.
type Config struct {
	MaxConcurrent      int
	MaxTasksPerSession int
	DefaultTimeout     time.Duration
	// WorktreeRootDefault is the fallback worktree root (from
	// ANTAKARSA_WORKTREE_ROOT) used when a create call passes neither
	// worktree_root nor host_root. Empty keeps the in-repo .ak default.
	WorktreeRootDefault string
	BaseBranch          string
	SessionID           string
	// SessionScope optionally confines every read (and, via getTask, every
	// by-id operation) to tasks whose session_id equals it; tasks with no
	// session or another session are invisible and report NotFound, so
	// their existence is not leaked. Empty means see-all (legacy CLI
	// behaviour). SessionID remains the identity stamped on tasks this
	// service creates and the quota bucket; when SessionScope is empty it
	// doubles as the scope, so a service built the way the CLI wires
	// --session (SessionID set) is scoped with no extra configuration.
	SessionScope string
	// LaunchSupervisor starts an out-of-process supervisor for a launched task.
	// When nil the service supervises the agent in its own process.
	LaunchSupervisor func(taskID string) error
	// ResolveAgent returns the adapter registered under name. The service calls
	// it for a per-task agent that differs from the default adapter, so the
	// core stays independent of the agent registry. A nil resolver means only
	// the default adapter can be used.
	ResolveAgent func(name string) (agent.Agent, error)
	// RunnerFor returns the runner to supervise a task with. The service calls
	// it with the resolved adapter, the task's worktree and the task's resource
	// limits, so a sandboxed launch can pick a runner per task (Agentbox when
	// the adapter ships a profile, Direct otherwise) and fill the SandboxSpec.
	// When nil the default runner passed to New is used for every task.
	RunnerFor func(a agent.Agent, worktree string, limits runner.Limits) runner.Runner
	// SandboxCPUSeconds and SandboxMemoryBytes are the default resource
	// ceilings for a sandboxed task. Zero means the sandbox decides. The
	// wall-clock ceiling always comes from the task timeout.
	SandboxCPUSeconds  int
	SandboxMemoryBytes int64
}

func (c Config) withDefaults() Config {
	if c.MaxConcurrent <= 0 {
		c.MaxConcurrent = 2
	}
	if c.MaxTasksPerSession <= 0 {
		c.MaxTasksPerSession = 8
	}
	if c.DefaultTimeout <= 0 {
		c.DefaultTimeout = 30 * time.Minute
	}
	return c
}

// Service coordinates worktrees, git, the store and the runner.
type Service struct {
	repoRoot string
	store    *store.Store
	git      *git.Client
	agent    agent.Agent
	runner   runner.Runner
	config   Config
	wg       sync.WaitGroup
	// pollStatus is the kill watcher's status read. Tests replace it to
	// observe the context each poll is made with; nil falls back to the store.
	pollStatus func(ctx context.Context, taskID string) (store.TaskStatus, error)
}

// New returns a Service bound to a repository and its store.
func New(repoRoot string, st *store.Store, g *git.Client, a agent.Agent, r runner.Runner, cfg Config) *Service {
	return &Service{
		repoRoot: repoRoot,
		store:    st,
		git:      g,
		agent:    a,
		runner:   r,
		config:   cfg.withDefaults(),
	}
}

// Drain waits for in-process supervisors to finish.
func (s *Service) Drain() { s.wg.Wait() }

// Config returns the effective configuration.
func (s *Service) Config() Config { return s.config }

// agentFor returns the adapter for a task: the named one when it differs from
// the default, otherwise the default adapter. An empty name always means the
// default, so a task recorded before per-task selection still supervises.
func (s *Service) agentFor(name string) (agent.Agent, error) {
	name = strings.TrimSpace(name)
	if name == "" || name == s.agent.Name() {
		return s.agent, nil
	}
	if s.config.ResolveAgent == nil {
		return nil, contract.Wrap(contract.ErrInvalidInput,
			"unknown agent %q; only the default adapter is available", name)
	}
	return s.config.ResolveAgent(name)
}

// sessionScope returns the effective read scope: the explicit SessionScope
// when set, otherwise SessionID (the value the CLI wires from --session).
// Empty means unscoped: legacy see-all behaviour.
func (s *Service) sessionScope() string {
	if s.config.SessionScope != "" {
		return s.config.SessionScope
	}
	return s.config.SessionID
}

// inSessionScope reports whether t is visible to this service. Unscoped
// services see everything; a scoped service sees only tasks stamped with
// its session — a task with no session (created before session stamping,
// or by a session-less CLI) belongs to no scope and is excluded.
func (s *Service) inSessionScope(t store.Task) bool {
	scope := s.sessionScope()
	if scope == "" {
		return true
	}
	return t.SessionID != nil && *t.SessionID == scope
}

func (s *Service) getTask(ctx context.Context, id string) (store.Task, error) {
	t, err := s.store.Get(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return store.Task{}, contract.WithDetails(
			contract.Wrap(contract.ErrNotFound, "task %s not found", id),
			map[string]any{"task_id": id})
	}
	if err != nil {
		return store.Task{}, err
	}
	// A task in another session reports the exact NotFound a missing task
	// gets, so a scoped caller cannot probe for other sessions' task IDs.
	// Internal supervision is unaffected: the __supervise process is built
	// with no session (unscoped), and an in-process supervisor works on a
	// task this same service just stamped with its session.
	if !s.inSessionScope(t) {
		return store.Task{}, contract.WithDetails(
			contract.Wrap(contract.ErrNotFound, "task %s not found", id),
			map[string]any{"task_id": id})
	}
	return t, nil
}

func (s *Service) baseBranch(ctx context.Context) (string, error) {
	if s.config.BaseBranch != "" {
		return s.config.BaseBranch, nil
	}
	branch, err := s.git.CurrentBranch(ctx)
	if err != nil {
		return "", fmt.Errorf("detect base branch: %w", err)
	}
	if branch == "" {
		return "", contract.Wrap(contract.ErrInvalidInput, "repository is in detached HEAD; set a base branch")
	}
	return branch, nil
}

// reserve takes an atomic slot before any worktree or git work. The
// reservation counts against the per-session limit (an empty session ID is its
// own bucket) and, for launch mode, the global concurrency cap. The reservation
// ID becomes the task ID.
func (s *Service) reserve(ctx context.Context, id string, mode contract.Mode) error {
	opts := store.ReserveOptions{
		ID:            id,
		SessionID:     s.config.SessionID,
		Mode:          string(mode),
		MaxPerSession: s.config.MaxTasksPerSession,
	}
	if mode == contract.ModeLaunch {
		opts.MaxConcurrent = s.config.MaxConcurrent
	}
	if _, err := s.store.Reserve(ctx, opts); err != nil {
		switch {
		case errors.Is(err, store.ErrSessionLimit):
			return contract.WithDetails(
				contract.Wrap(contract.ErrMaxTasks,
					"session %s reached its limit of %d active tasks", s.sessionLabel(), s.config.MaxTasksPerSession),
				map[string]any{
					"session":               s.sessionLabel(),
					"max_tasks_per_session": s.config.MaxTasksPerSession,
				})
		case errors.Is(err, store.ErrConcurrencyLimit):
			return contract.WithDetails(
				contract.Wrap(contract.ErrMaxTasks,
					"concurrency cap of %d running agents reached", s.config.MaxConcurrent),
				map[string]any{"max_concurrent": s.config.MaxConcurrent})
		}
		return err
	}
	return nil
}

// sessionLabel names the session bucket in an error, including the default
// bucket used when no session was given.
func (s *Service) sessionLabel() string {
	if s.config.SessionID == "" {
		return "(default)"
	}
	return s.config.SessionID
}

func recursionGuard() error {
	raw := os.Getenv("ANTAKARSA_DEPTH")
	if raw == "" {
		return nil
	}
	// Fail closed: a non-empty value that is not a strict non-negative
	// decimal (digits only) is refused rather than treated as depth 0, so a
	// malformed guard cannot silently allow a nested launch.
	for _, r := range raw {
		if r < '0' || r > '9' {
			return contract.WithDetails(
				contract.Wrap(contract.ErrRecursion,
					"ANTAKARSA_DEPTH=%q is malformed; a launched agent may not create tasks", raw),
				map[string]any{"antakarsa_depth": raw})
		}
	}
	depth, err := strconv.Atoi(raw)
	if err != nil {
		return contract.WithDetails(
			contract.Wrap(contract.ErrRecursion,
				"ANTAKARSA_DEPTH=%q is malformed; a launched agent may not create tasks", raw),
			map[string]any{"antakarsa_depth": raw})
	}
	if depth > 0 {
		return contract.WithDetails(
			contract.Wrap(contract.ErrRecursion,
				"ANTAKARSA_DEPTH=%d; a launched agent may not create tasks", depth),
			map[string]any{"antakarsa_depth": raw})
	}
	return nil
}

// checkRequestedCollision resolves the requested slug, root, path and branch
// without creating anything and returns the conflict error when the path or
// branch is already taken under the fail collision policy.
func (s *Service) checkRequestedCollision(ctx context.Context, name, worktreeRoot, hostRoot string) error {
	slug, err := worktree.Slug(name)
	if err != nil {
		return err
	}
	root, err := worktree.ResolveRoot(s.repoRoot, worktreeRoot, hostRoot, s.config.WorktreeRootDefault)
	if err != nil {
		return err
	}
	path := worktree.PathFor(root, slug)
	if err := worktree.EnsureInside(root, path); err != nil {
		return err
	}
	return s.collisionErrorFor(ctx, name, slug, path, "ak/"+slug)
}

// collisionErrorFor inspects the requested path and branch and returns nil
// when both are free, or the structured conflict error when either is taken.
func (s *Service) collisionErrorFor(ctx context.Context, name, slug, path, branch string) error {
	pathTaken := false
	if _, statErr := os.Lstat(path); statErr == nil {
		pathTaken = true
	} else if !os.IsNotExist(statErr) {
		return statErr
	}
	branchTaken, err := s.git.BranchExists(ctx, branch)
	if err != nil {
		return err
	}
	return s.collisionError(name, slug, path, branch, pathTaken, branchTaken)
}

// collisionError builds the ErrConflict refusal for the fail collision policy.
// The message and structured details name the requested slug and exactly
// which of the worktree path and branch are already taken.
func (s *Service) collisionError(name, slug, path, branch string, pathTaken, branchTaken bool) error {
	if !pathTaken && !branchTaken {
		return nil
	}
	var taken []string
	if pathTaken {
		taken = append(taken, fmt.Sprintf("worktree path %s", path))
	}
	if branchTaken {
		taken = append(taken, fmt.Sprintf("branch %s", branch))
	}
	kind := ""
	switch {
	case pathTaken && branchTaken:
		kind = "path_and_branch"
	case pathTaken:
		kind = "path"
	default:
		kind = "branch"
	}
	return contract.WithDetails(
		contract.Wrap(contract.ErrConflict,
			"worktree slug %q collides: %s already exists (on_collision=fail); choose another name or use on_collision=suffix",
			slug, strings.Join(taken, " and ")),
		map[string]any{
			"name":          name,
			"slug":          slug,
			"worktree_path": path,
			"branch":        branch,
			"path_exists":   pathTaken,
			"branch_exists": branchTaken,
			"collision":     kind,
			"policy":        contract.CollisionFail,
		})
}

func (s *Service) allocate(ctx context.Context, root, slug, requestedName, policy string) (path, branch string, err error) {
	if policy == contract.CollisionFail {
		path = worktree.PathFor(root, slug)
		if err := worktree.EnsureInside(root, path); err != nil {
			return "", "", err
		}
		branch = "ak/" + slug
		if err := s.collisionErrorFor(ctx, requestedName, slug, path, branch); err != nil {
			return "", "", err
		}
		return path, branch, nil
	}
	for i := 1; i <= 1000; i++ {
		candidate := slug
		if i > 1 {
			candidate = fmt.Sprintf("%s-%d", slug, i)
		}
		path = worktree.PathFor(root, candidate)
		if err := worktree.EnsureInside(root, path); err != nil {
			return "", "", err
		}
		if _, statErr := os.Lstat(path); statErr == nil {
			continue
		}
		branch = "ak/" + candidate
		exists, err := s.git.BranchExists(ctx, branch)
		if err != nil {
			return "", "", err
		}
		if exists {
			continue
		}
		return path, branch, nil
	}
	return "", "", contract.Wrap(contract.ErrInvalidInput, "no free worktree name for %q", slug)
}

// finish records the terminal state and the lifecycle event a stream reader
// waits for, in one transaction, so the event exists whenever the status does.
func (s *Service) finish(id string, status contract.TaskStatus, outcome contract.Outcome, exit *int, msg string) {
	var errMsg *string
	if msg != "" {
		errMsg = &msg
	}
	_, _ = s.store.FinishIfRunningWithEvent(context.Background(), id,
		string(status), string(outcome), exit, errMsg,
		"lifecycle", fmt.Sprintf("finished status=%s outcome=%s", status, outcome))
}

func validStatus(status string) bool {
	switch contract.TaskStatus(status) {
	case contract.StatusAttached, contract.StatusRunning, contract.StatusCompleted,
		contract.StatusFailed, contract.StatusTimedOut, contract.StatusKilled,
		contract.StatusConflicted, contract.StatusMerged:
		return true
	}
	return false
}
