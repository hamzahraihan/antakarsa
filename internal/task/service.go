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

func (s *Service) getTask(ctx context.Context, id string) (store.Task, error) {
	t, err := s.store.Get(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return store.Task{}, contract.Wrap(contract.ErrNotFound, "task %s not found", id)
	}
	if err != nil {
		return store.Task{}, err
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

func (s *Service) checkLimits(ctx context.Context, mode contract.Mode) error {
	if s.config.SessionID != "" {
		n, err := s.store.CountActiveForSession(ctx, s.config.SessionID)
		if err != nil {
			return err
		}
		if n >= s.config.MaxTasksPerSession {
			return contract.Wrap(contract.ErrMaxTasks,
				"session %s already has %d active tasks", s.config.SessionID, n)
		}
	}
	if mode == contract.ModeLaunch {
		n, err := s.store.CountRunning(ctx)
		if err != nil {
			return err
		}
		if n >= s.config.MaxConcurrent {
			return contract.Wrap(contract.ErrMaxTasks,
				"concurrency cap of %d running agents reached", s.config.MaxConcurrent)
		}
	}
	return nil
}

func recursionGuard() error {
	depth, err := strconv.Atoi(os.Getenv("ANTAKARSA_DEPTH"))
	if err != nil {
		depth = 0
	}
	if depth > 0 {
		return contract.Wrap(contract.ErrRecursion,
			"ANTAKARSA_DEPTH=%d; a launched agent may not create tasks", depth)
	}
	return nil
}

func (s *Service) allocate(ctx context.Context, root, slug string) (path, branch string, err error) {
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
