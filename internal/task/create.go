package task

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/agent"
	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/store"
	"github.com/hamzahraihan/antakarsa/internal/worktree"
)

// Create prepares a worktree and branch, records the task and, in launch mode,
// starts supervising the agent. It returns as soon as the task exists.
func (s *Service) Create(ctx context.Context, args contract.CreateTaskArgs) (contract.CreateTaskResult, error) {
	if strings.TrimSpace(args.Name) == "" {
		return contract.CreateTaskResult{}, contract.Wrap(contract.ErrInvalidInput, "name is required")
	}
	mode := args.Mode
	if mode == "" {
		mode = contract.ModeLaunch
	}
	if !mode.Valid() {
		return contract.CreateTaskResult{}, contract.Wrap(contract.ErrInvalidInput, "invalid mode %q", mode)
	}
	plugins, err := agent.ParsePlugins(args.AgentPlugins)
	if err != nil {
		return contract.CreateTaskResult{}, contract.Wrap(contract.ErrInvalidInput, "%v", err)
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
	if err := s.checkLimits(ctx, mode); err != nil {
		return contract.CreateTaskResult{}, err
	}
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

	path, branch, err := s.allocate(ctx, prepared.Root, prepared.Slug)
	if err != nil {
		return contract.CreateTaskResult{}, err
	}
	if err := worktree.EnsureRoot(prepared.Root); err != nil {
		return contract.CreateTaskResult{}, err
	}
	if err := s.git.WorktreeAdd(ctx, path, branch, base); err != nil {
		return contract.CreateTaskResult{}, fmt.Errorf("create worktree %s: %w", path, err)
	}

	timeout := s.config.DefaultTimeout
	if args.Timeout > 0 {
		timeout = time.Duration(args.Timeout * float64(time.Second))
	}

	t := store.Task{
		ID:           store.NewID(),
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

	if err := s.store.Create(ctx, t); err != nil {
		_ = s.git.WorktreeRemove(ctx, path, true)
		_ = s.git.DeleteBranch(ctx, branch, true)
		return contract.CreateTaskResult{}, fmt.Errorf("record task: %w", err)
	}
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
