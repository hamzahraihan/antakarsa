package task

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/agent"
	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/runner"
	"github.com/hamzahraihan/antakarsa/internal/worktree"
)

// Supervise runs one launched task to completion and records its outcome. It is
// safe to call for a task that already finished, in which case it does nothing.
func (s *Service) Supervise(ctx context.Context, taskID string) error {
	t, err := s.getTask(ctx, taskID)
	if err != nil {
		return err
	}
	if t.Status != string(contract.StatusRunning) {
		return nil
	}
	// Supervise resolves the adapter recorded with the task, not the service
	// default, so an out-of-process supervisor picks the right one without
	// trusting its own --agent flag.
	a, err := s.agentFor(t.Agent)
	if err != nil {
		s.finish(taskID, contract.StatusFailed, contract.OutcomeCrashed, nil, err.Error())
		return err
	}
	// The task's wall-clock ceiling is the timeout the supervisor enforces, so
	// the sandbox and the supervisor agree on when the run ends.
	timeout := s.config.DefaultTimeout
	if t.TimeoutSeconds != nil {
		timeout = time.Duration(*t.TimeoutSeconds) * time.Second
	}
	limits := runner.Limits{
		CPUSeconds:       s.config.SandboxCPUSeconds,
		MemoryBytes:      s.config.SandboxMemoryBytes,
		WallClockSeconds: int((timeout + time.Second - 1) / time.Second),
	}
	// The runner is picked per task so a sandboxed launch can confine an
	// adapter that ships a profile while an unconfined task keeps the
	// default runner. A nil RunnerFor falls back to the default. The
	// callback receives the task's worktree and limits so a sandbox runner
	// can fill its SandboxSpec without reading the row again.
	run := s.runner
	if s.config.RunnerFor != nil {
		run = s.config.RunnerFor(a, t.WorktreePath, limits)
	}
	if err := s.store.SetStarted(ctx, taskID); err != nil {
		return err
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	plugins := t.AgentPlugins
	if plugins == "" {
		plugins = "inherit"
	}

	stopWatch := make(chan struct{})
	defer close(stopWatch)
	go s.watchKill(runCtx, taskID, cancel, stopWatch)

	cmd, err := a.BuildCommand(runCtx, agent.Request{Prompt: t.Prompt, WorkDir: t.WorktreePath, AgentPlugins: plugins})
	if err != nil {
		s.finish(taskID, contract.StatusFailed, contract.OutcomeCrashed, nil, err.Error())
		return err
	}
	cmd.Env = append(cmd.Env, "ANTAKARSA_DEPTH=1")

	logFile := s.openLog(taskID)
	if logFile != nil {
		defer logFile.Close()
	}

	// An adapter whose completion rule reads the event stream settles the run
	// as soon as its terminal event arrives; the process is then stopped.
	var tracker agent.Tracker
	if factory, ok := a.(agent.TrackerFactory); ok {
		tracker = factory.NewTracker()
	}
	var trackMu sync.Mutex
	trackSettled, trackSuccess, trackMessage := false, false, ""
	result, err := run.Run(runCtx, cmd, runner.Hooks{
		OnStart: func(pid int) {
			bg := context.Background()
			_ = s.store.SetPID(bg, taskID, pid)
			_ = s.store.AppendEvent(bg, taskID, "lifecycle", fmt.Sprintf("agent started pid=%d", pid))
		},
		OnLine: func(stream runner.Stream, line []byte) {
			bg := context.Background()
			if logFile != nil {
				fmt.Fprintf(logFile, "%s: %s\n", stream, line)
			}
			_ = s.store.AppendEvent(bg, taskID, string(stream), string(line))
			event, ok := a.ParseEvent(line)
			if !ok {
				return
			}
			if event.SessionID != "" {
				_ = s.store.SetSessionID(bg, taskID, event.SessionID)
			}
			if tracker == nil {
				return
			}
			settled, success := tracker.Observe(event)
			if !settled {
				return
			}
			trackMu.Lock()
			if !trackSettled {
				trackSettled, trackSuccess, trackMessage = true, success, event.Message
			}
			trackMu.Unlock()
			cancel()
		},
	})
	if err != nil {
		s.finish(taskID, contract.StatusFailed, contract.OutcomeCrashed, nil, err.Error())
		return err
	}
	s.recordViolations(taskID, result.Violations)

	trackMu.Lock()
	settled, success, settleMessage := trackSettled, trackSuccess, trackMessage
	trackMu.Unlock()

	final, err := s.store.Get(context.Background(), taskID)
	if err == nil && final.Status == string(contract.StatusKilled) {
		exit := result.ExitCode
		_ = s.store.SetStatus(context.Background(), taskID,
			string(contract.StatusKilled), string(contract.OutcomeKilled), &exit, nil)
		return nil
	}

	status, outcome := mapResult(result)
	// An adapter that reports its own failure maps to nonzero_exit even when
	// the process exited 0; the exit field keeps the real code.
	if settled {
		status, outcome = contract.StatusCompleted, contract.OutcomeCleanExit
		if !success {
			status, outcome = contract.StatusFailed, contract.OutcomeNonzeroExit
		}
	}
	exit := result.ExitCode
	if settled && success {
		exit = 0
	}

	if status == contract.StatusCompleted {
		if err := s.commitTaskChanges(taskID, t.WorktreePath); err != nil {
			s.finish(taskID, contract.StatusFailed, contract.OutcomeCrashed, &exit, "commit task changes: "+err.Error())
			return err
		}
	}

	errMsg := ""
	if status == contract.StatusFailed && settled && !success {
		errMsg = settleMessage
	}
	s.finish(taskID, status, outcome, &exit, errMsg)
	return nil
}

// recordViolations persists the blocked actions a sandbox reported, so
// get_status can surface them after the task has finished.
func (s *Service) recordViolations(taskID string, violations []runner.Violation) {
	if len(violations) == 0 {
		return
	}
	data, err := json.Marshal(violations)
	if err != nil {
		return
	}
	_ = s.store.SetViolations(context.Background(), taskID, string(data))
}

func (s *Service) commitTaskChanges(taskID, worktreePath string) error {
	ctx := context.Background()
	wc := s.git.InWorktree(worktreePath)
	clean, err := wc.IsClean(ctx)
	if err != nil {
		return err
	}
	if clean {
		return nil
	}
	if err := wc.AddAll(ctx); err != nil {
		return err
	}
	staged, err := wc.HasStagedChanges(ctx)
	if err != nil {
		return err
	}
	if !staged {
		return nil
	}
	_, err = wc.Commit(ctx, "task "+taskID)
	return err
}

func mapResult(result runner.Result) (contract.TaskStatus, contract.Outcome) {
	switch {
	case result.TimedOut:
		return contract.StatusTimedOut, contract.OutcomeTimedOut
	case result.Canceled:
		return contract.StatusKilled, contract.OutcomeKilled
	case result.ExitCode == 0:
		return contract.StatusCompleted, contract.OutcomeCleanExit
	case result.ExitCode > 0:
		return contract.StatusFailed, contract.OutcomeNonzeroExit
	default:
		return contract.StatusFailed, contract.OutcomeCrashed
	}
}

func (s *Service) watchKill(ctx context.Context, taskID string, cancel func(), done <-chan struct{}) {
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-done:
			return
		case <-ticker.C:
			t, err := s.store.Get(ctx, taskID)
			if err != nil {
				continue
			}
			if t.Status == string(contract.StatusKilled) {
				cancel()
				return
			}
		}
	}
}

func (s *Service) openLog(taskID string) *os.File {
	dir := filepath.Join(s.repoRoot, worktree.DefaultRoot, "logs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil
	}
	file, err := os.OpenFile(filepath.Join(dir, taskID+".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil
	}
	return file
}
