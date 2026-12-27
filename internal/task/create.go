package task

import (
	"context"
	"fmt"
	"math"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/agent"
	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/platform"
	"github.com/hamzahraihan/antakarsa/internal/store"
	"github.com/hamzahraihan/antakarsa/internal/worktree"
)

// hostGOOS is the host platform the cross-boundary check classifies. It is a
// variable so tests can force a Windows host on any CI platform, where
// runtime.GOOS is never windows.
var hostGOOS = runtime.GOOS

// Create prepares a worktree and branch, records the task and, in launch mode,
// starts supervising the agent. It returns as soon as the task exists.
func (s *Service) Create(ctx context.Context, args contract.CreateTaskArgs) (contract.CreateTaskResult, error) {
	if strings.TrimSpace(args.Name) == "" {
		return contract.CreateTaskResult{}, contract.WithDetails(
			contract.Wrap(contract.ErrInvalidInput, "name is required"),
			map[string]any{"field": "name"})
	}
	mode := args.Mode
	if mode == "" {
		mode = contract.ModeLaunch
	}
	if !mode.Valid() {
		return contract.CreateTaskResult{}, contract.WithDetails(
			contract.Wrap(contract.ErrInvalidInput, "invalid mode %q", mode),
			map[string]any{"field": "mode", "value": string(mode)})
	}
	plugins, err := agent.ParsePlugins(args.AgentPlugins)
	if err != nil {
		return contract.CreateTaskResult{}, contract.Wrap(contract.ErrInvalidInput, "%v", err)
	}
	policy := args.OnCollision
	if policy == "" {
		policy = contract.CollisionSuffix
	}
	if policy != contract.CollisionSuffix && policy != contract.CollisionFail {
		return contract.CreateTaskResult{}, contract.WithDetails(
			contract.Wrap(contract.ErrInvalidInput, "invalid on_collision %q: want %q or %q",
				args.OnCollision, contract.CollisionSuffix, contract.CollisionFail),
			map[string]any{"field": "on_collision", "value": args.OnCollision})
	}
	// Bound the timeout before any worktree exists: an out-of-range value
	// must be rejected, never overflow into a negative duration. A
	// non-positive timeout keeps the configured default, as before.
	timeout := s.config.DefaultTimeout
	if args.Timeout > 0 || math.IsNaN(args.Timeout) {
		d, err := secondsToDuration(args.Timeout)
		if err != nil {
			return contract.CreateTaskResult{}, err
		}
		timeout = d
	}
	// A configuration the adapter cannot run is rejected before a worktree or
	// process exists, so a rejected request leaves nothing behind.
	a, err := s.agentFor(args.Agent)
	if err != nil {
		return contract.CreateTaskResult{}, err
	}
	if err := agent.ValidateRequest(a, agent.Request{Prompt: args.Prompt, AgentPlugins: plugins}); err != nil {
		return contract.CreateTaskResult{}, contract.WrapErr(contract.ErrUnsupported, err, "agent configuration rejected")
	}
	if err := recursionGuard(); err != nil {
		return contract.CreateTaskResult{}, err
	}
	// A cross-boundary host and repo (a Windows host with a WSL repository)
	// cannot share files or processes reliably, so refuse before any worktree
	// is created. doctor reports the same condition.
	if refused, detail := platform.Classify(hostGOOS, s.repoRoot, os.Getenv("WSL_DISTRO_NAME")); refused {
		return contract.CreateTaskResult{}, fmt.Errorf("%w: %s", contract.ErrCrossBoundary, detail)
	}
	// With the fail policy, check the requested slug's path and branch before
	// reserving a slot or calling Prepare (which can append .gitignore), so a
	// collision leaves nothing behind. allocate re-checks the same condition
	// after Prepare in case another process took the name meanwhile.
	if policy == contract.CollisionFail {
		if err := s.checkRequestedCollision(ctx, args.Name, args.WorktreeRoot, args.HostRoot); err != nil {
			return contract.CreateTaskResult{}, err
		}
	}
	// Reserve a slot before any worktree or git work. The reservation is held
	// for the whole create and released if anything below fails, so a slow
	// worktree add does not hold a database transaction (and its write lock).
	taskID := store.NewID()
	if err := s.reserve(ctx, taskID, mode); err != nil {
		return contract.CreateTaskResult{}, err
	}
	finalized := false
	defer func() {
		if !finalized {
			_ = s.store.ReleaseReservation(context.Background(), taskID)
		}
	}()
	base, err := s.baseBranch(ctx)
	if err != nil {
		return contract.CreateTaskResult{}, err
	}

	prepared, err := worktree.Prepare(ctx, s.git, worktree.Options{
		RepoRoot:     s.repoRoot,
		Name:         args.Name,
		RootOverride: args.WorktreeRoot,
		HostRoot:     args.HostRoot,
		DefaultRoot:  s.config.WorktreeRootDefault,
	})
	if err != nil {
		return contract.CreateTaskResult{}, err
	}

	path, branch, err := s.allocate(ctx, prepared.Root, prepared.Slug, args.Name, policy)
	if err != nil {
		return contract.CreateTaskResult{}, err
	}
	if err := worktree.EnsureRoot(prepared.Root); err != nil {
		return contract.CreateTaskResult{}, err
	}
	if err := s.git.WorktreeAdd(ctx, path, branch, base); err != nil {
		return contract.CreateTaskResult{}, fmt.Errorf("create worktree %s: %w", path, err)
	}

	t := store.Task{
		ID:           taskID,
		Name:         prepared.Slug,
		Title:        args.Name,
		Prompt:       args.Prompt,
		Mode:         string(mode),
		Status:       string(contract.StatusRunning),
		Outcome:      string(contract.OutcomeUnknown),
		Agent:        a.Name(),
		AgentPlugins: plugins,
		RepoRoot:     s.repoRoot,
		WorktreePath: path,
		Branch:       branch,
		BaseBranch:   base,
	}
	if s.config.SessionID != "" {
		session := s.config.SessionID
		t.SessionID = &session
	}
	if mode == contract.ModeAttach {
		t.Status = string(contract.StatusAttached)
	} else {
		seconds := int(timeout / time.Second)
		t.TimeoutSeconds = &seconds
	}

	if err := s.store.FinalizeReservation(ctx, t); err != nil {
		_ = s.git.WorktreeRemove(ctx, path, true)
		_ = s.git.DeleteBranch(ctx, branch, true)
		return contract.CreateTaskResult{}, fmt.Errorf("record task: %w", err)
	}
	finalized = true
	_ = s.store.AppendEvent(ctx, t.ID, "lifecycle", "task created")

	if mode == contract.ModeLaunch {
		if s.config.LaunchSupervisor != nil {
			if err := s.config.LaunchSupervisor(t.ID); err != nil {
				s.finish(t.ID, contract.StatusFailed, contract.OutcomeCrashed, nil, "could not start supervisor: "+err.Error())
				return contract.CreateTaskResult{}, fmt.Errorf("start supervisor: %w", err)
			}
		} else {
			s.wg.Add(1)
			go func(id string) {
				defer s.wg.Done()
				_ = s.Supervise(context.Background(), id)
			}(t.ID)
		}
	}

	stored, err := s.store.Get(ctx, t.ID)
	if err != nil {
		return contract.CreateTaskResult{}, err
	}

	result := contract.CreateTaskResult{
		TaskID:       t.ID,
		WorktreePath: path,
		Branch:       branch,
		RepoRoot:     s.repoRoot,
		Mode:         mode,
		Status:       contract.TaskStatus(stored.Status),
		PID:          stored.PID,
	}
	if mode == contract.ModeLaunch {
		seconds := timeout.Seconds()
		result.Timeout = &seconds
	}
	if prepared.GitignoreWarning != "" {
		warning := prepared.GitignoreWarning
		result.GitignoreWarning = &warning
	}
	return result, nil
}
