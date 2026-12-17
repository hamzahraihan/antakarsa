package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"github.com/hamzahraihan/antakarsa/internal/agent"
)

// Violation is one blocked action reported by a sandbox. Sandboxes emit one
// JSON object per line on stdout, so a host can read violations without parsing
// human prose. The runner collects them and leaves every line to its caller.
type Violation struct {
	Operation string `json:"op"`
	Path      string `json:"path"`
	Reason    string `json:"reason"`
}

// ParseViolation decodes a machine-readable sandbox violation line. The bool is
// false for any other line, so normal agent output passes through untouched.
func ParseViolation(line []byte) (Violation, bool) {
	var v Violation
	if err := json.Unmarshal(line, &v); err != nil {
		return Violation{}, false
	}
	if v.Operation == "" || v.Path == "" {
		return Violation{}, false
	}
	return v, true
}

// Limits are the per-task resource ceilings the sandbox applies. Zero means
// "not set"; the sandbox then decides. WallClock is always set from the task
// timeout, so a runaway child cannot outlive the task.
type Limits struct {
	// CPUSeconds is the total CPU time the child and its group may burn.
	CPUSeconds int
	// MemoryBytes is the peak memory the child and its group may use.
	MemoryBytes int64
	// WallClockSeconds is the wall-clock ceiling, taken from the task timeout.
	WallClockSeconds int
}

// Empty reports whether every ceiling is unset.
func (l Limits) Empty() bool {
	return l.CPUSeconds == 0 && l.MemoryBytes == 0 && l.WallClockSeconds == 0
}

// SandboxSpec names the paths a sandbox must confine for one task. The runner
// does not interpret them: it hands them to the sandbox implementation.
type SandboxSpec struct {
	// Worktree is the only directory the child may write to by default.
	Worktree string
	// CommonGitDir is the repository's git directory: readable, not writable.
	CommonGitDir string
	// MainTree is the user's working tree: never writable.
	MainTree string
	// Home is never writable; credentials are mounted read-only by the sandbox.
	Home string
	// PersistentHome, when set, is passed to agentbox --home-dir: the
	// sandbox HOME survives the run, so agent state under it (caches,
	// sessions) persists across tasks. Empty means the ephemeral sandbox
	// HOME. The directory is caller-owned: it lives outside the worktree
	// and is never the host home itself.
	PersistentHome string
	// AllowMnt exposes /mnt to the sandbox (agentbox --allow-mnt). On WSL,
	// agentbox masks /mnt, the view of every Windows drive, with a tmpfs
	// unless this is set, so a worktree, repository or home under /mnt is
	// unreachable. Allowing keeps /mnt read-only while the project, home
	// and writable binds under it stay writable. It forwards
	// ANTAKARSA_AGENTBOX_ALLOW_MNT.
	AllowMnt bool
	// Limits are the resource ceilings the sandbox applies to this task.
	Limits Limits
}

// Sandbox wraps an agent command so it starts inside a confinement boundary.
// A real implementation is an agentbox adapter; tests use a stand-in.
type Sandbox interface {
	Name() string
	// Build returns the command to start under confinement. It must not change
	// the agent's prompt, and must refuse an empty or invalid profile itself.
	Build(cmd agent.Command, profile agent.Profile, spec SandboxSpec) (agent.Command, error)
}

// LineFilter is an optional Sandbox extension. A sandbox that wraps the
// child's output in its own protocol implements it so the runner sees the
// child's lines: FilterLine returns the stream and line to forward, or
// keep=false to drop the line. It runs before violation collection, so a
// filter may synthesize the violation shape ParseViolation accepts.
type LineFilter interface {
	FilterLine(stream Stream, line []byte) (Stream, []byte, bool)
}

// Agentbox starts an agent inside a sandbox. An agent with no profile is
// refused: an unconfined launch must never happen by accident. The Direct
// runner remains the only option for agents without a profile.
type Agentbox struct {
	Sandbox Sandbox
	Profile agent.Profile
	Spec    SandboxSpec
}

// Name implements Runner.
func (a Agentbox) Name() string { return "agentbox" }

// Run implements Runner. It passes stdout and stderr through, records any
// machine-readable violations, and preserves the child's real exit code.
func (a Agentbox) Run(ctx context.Context, cmd agent.Command, hooks Hooks) (Result, error) {
	if a.Sandbox == nil {
		return Result{}, errors.New("runner: agentbox has no sandbox")
	}
	if len(a.Profile.ReadOnlyPaths) == 0 && len(a.Profile.WritablePaths) == 0 &&
		len(a.Profile.Env) == 0 && len(a.Profile.NetworkHosts) == 0 {
		return Result{}, errors.New("runner: agent refuses to start without a sandbox profile")
	}
	if a.Spec.Worktree == "" {
		return Result{}, errors.New("runner: agentbox has no worktree to confine to")
	}
	if cmd.Dir != "" {
		dir, err := filepath.Abs(cmd.Dir)
		if err != nil {
			return Result{}, fmt.Errorf("runner: resolve command directory: %w", err)
		}
		worktree, err := filepath.Abs(a.Spec.Worktree)
		if err != nil {
			return Result{}, fmt.Errorf("runner: resolve worktree: %w", err)
		}
		rel, err := filepath.Rel(worktree, dir)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return Result{}, fmt.Errorf("runner: command directory %s is outside the worktree", cmd.Dir)
		}
	}

	wrapped, err := a.Sandbox.Build(cmd, a.Profile, a.Spec)
	if err != nil {
		return Result{}, fmt.Errorf("runner: sandbox %s: %w", a.Sandbox.Name(), err)
	}

	var mu sync.Mutex
	violations := []Violation{}
	forward := hooks.OnLine
	collect := func(stream Stream, line []byte) {
		if v, ok := ParseViolation(line); ok {
			mu.Lock()
			violations = append(violations, v)
			mu.Unlock()
		}
		if forward != nil {
			forward(stream, line)
		}
	}
	// The filter must run before the collector: it turns a sandbox's protocol
	// envelope into the violation shape the collector records.
	if filter, ok := a.Sandbox.(LineFilter); ok {
		hooks.OnLine = filterLines(filter, collect)
	} else {
		hooks.OnLine = collect
	}

	result, err := (Direct{}).Run(ctx, wrapped, hooks)
	mu.Lock()
	result.Violations = violations
	mu.Unlock()
	return result, err
}

// filterLines applies a sandbox's output filter before the caller sees a line.
func filterLines(filter LineFilter, next func(Stream, []byte)) func(Stream, []byte) {
	return func(stream Stream, line []byte) {
		stream, line, keep := filter.FilterLine(stream, line)
		if keep && next != nil {
			next(stream, line)
		}
	}
}
