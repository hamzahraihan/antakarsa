package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/agent"
)

// standInSandbox is an agentbox stand-in: it records what it was given and
// leaves the child command unchanged. It does not confine anything itself.
type standInSandbox struct {
	buildErr error
	built    int
	profile  agent.Profile
	spec     SandboxSpec
}

func (s *standInSandbox) Name() string { return "stand-in" }

func (s *standInSandbox) Build(cmd agent.Command, profile agent.Profile, spec SandboxSpec) (agent.Command, error) {
	s.built += 1
	s.profile = profile
	s.spec = spec
	if s.buildErr != nil {
		return agent.Command{}, s.buildErr
	}
	env := append([]string{}, cmd.Env...)
	cmd.Env = append(env, "ANTAKARSA_SANDBOX_STAND_IN=1")
	return cmd, nil
}

func testProfile() agent.Profile {
	return agent.Profile{
		WritablePaths: []string{"/work"},
		Env:           []string{"PATH"},
		NetworkHosts:  []string{"example.com"},
	}
}

func TestParseViolation(t *testing.T) {
	v, ok := ParseViolation([]byte(`{"op":"write","path":"/outside","reason":"blocked"}`))
	if !ok || v.Operation != "write" || v.Path != "/outside" {
		t.Fatalf("violation = %+v, %t", v, ok)
	}
	for _, line := range []string{
		`{"type":"log","message":"hello"}`,
		`{"op":"write"}`,
		`not json`,
	} {
		if _, ok := ParseViolation([]byte(line)); ok {
			t.Fatalf("%q parsed as a violation", line)
		}
	}
}

func TestAgentboxRefusesAnUnconfinedLaunch(t *testing.T) {
	box := Agentbox{Sandbox: &standInSandbox{}, Spec: SandboxSpec{Worktree: t.TempDir()}}
	if _, err := box.Run(context.Background(), helperCommand("echo"), Hooks{}); err == nil ||
		!strings.Contains(err.Error(), "without a sandbox profile") {
		t.Fatalf("error = %v, want a missing-profile refusal", err)
	}
}

func TestAgentboxRefusesAMissingSandbox(t *testing.T) {
	box := Agentbox{Profile: testProfile(), Spec: SandboxSpec{Worktree: t.TempDir()}}
	if _, err := box.Run(context.Background(), helperCommand("echo"), Hooks{}); err == nil ||
		!strings.Contains(err.Error(), "no sandbox") {
		t.Fatalf("error = %v, want a missing-sandbox refusal", err)
	}
}

func TestAgentboxRefusesAWorktreeEscape(t *testing.T) {
	worktree := t.TempDir()
	cmd := helperCommand("echo")
	cmd.Dir = filepath.Dir(worktree)
	box := Agentbox{Sandbox: &standInSandbox{}, Profile: testProfile(), Spec: SandboxSpec{Worktree: worktree}}
	if _, err := box.Run(context.Background(), cmd, Hooks{}); err == nil ||
		!strings.Contains(err.Error(), "outside the worktree") {
		t.Fatalf("error = %v, want a worktree escape refusal", err)
	}
}

func TestAgentboxReportsSandboxBuildFailure(t *testing.T) {
	sentinel := errors.New("cannot start sandbox")
	box := Agentbox{
		Sandbox: &standInSandbox{buildErr: sentinel},
		Profile: testProfile(),
		Spec:    SandboxSpec{Worktree: t.TempDir()},
	}
	cmd := helperCommand("echo")
	cmd.Dir = box.Spec.Worktree
	_, err := box.Run(context.Background(), cmd, Hooks{})
	if !errors.Is(err, sentinel) {
		t.Fatalf("error = %v, want the sandbox failure", err)
	}
}

func TestAgentboxCollectsViolationsAndPassesOutputThrough(t *testing.T) {
	worktree := t.TempDir()
	cmd := helperCommand("violation")
	cmd.Dir = worktree
	sandbox := &standInSandbox{}
	box := Agentbox{Sandbox: sandbox, Profile: testProfile(), Spec: SandboxSpec{Worktree: worktree}}

	seen := []string{}
	result, err := box.Run(context.Background(), cmd, Hooks{
		OnLine: func(_ Stream, line []byte) { seen = append(seen, string(line)) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Success() || result.ExitCode != 0 {
		t.Fatalf("result = %+v, want a clean exit", result)
	}
	if len(result.Violations) != 1 || result.Violations[0].Operation != "write" ||
		result.Violations[0].Path != "/outside/file" {
		t.Fatalf("violations = %+v", result.Violations)
	}
	if len(seen) != 3 || seen[0] != `{"type":"log","message":"before"}` ||
		seen[1] != `{"op":"write","path":"/outside/file","reason":"blocked by stand-in sandbox"}` ||
		seen[2] != `{"type":"log","message":"after"}` {
		t.Fatalf("forwarded lines = %q", seen)
	}
	if sandbox.built != 1 || len(sandbox.profile.Env) != 1 || sandbox.spec.Worktree != worktree {
		t.Fatalf("sandbox was not given the task profile and spec: %+v %+v", sandbox.profile, sandbox.spec)
	}
	if strings.Contains(strings.Join(cmd.Env, "\n"), "ANTAKARSA_SANDBOX_STAND_IN=1") {
		t.Fatal("the original command was mutated instead of the wrapped one")
	}
}

func TestAgentboxKeepsTheChildExitCode(t *testing.T) {
	worktree := t.TempDir()
	cmd := helperCommand("fail")
	cmd.Dir = worktree
	box := Agentbox{Sandbox: &standInSandbox{}, Profile: testProfile(), Spec: SandboxSpec{Worktree: worktree}}
	result, err := box.Run(context.Background(), cmd, Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Success() || result.ExitCode != 3 {
		t.Fatalf("result = %+v, want exit code 3", result)
	}
}

func TestAgentboxPassesProfileFilesThroughStandIn(t *testing.T) {
	// A profile is data: the same shape the agent adapters return and a data
	// file can decode. The stand-in must receive it unchanged.
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory")
	}
	profile := agent.Profile{ReadOnlyPaths: []string{filepath.Join(home, ".config")}}
	worktree := t.TempDir()
	sandbox := &standInSandbox{}
	box := Agentbox{Sandbox: sandbox, Profile: profile, Spec: SandboxSpec{Worktree: worktree, Home: home}}
	cmd := helperCommand("echo")
	cmd.Dir = worktree
	if _, err := box.Run(context.Background(), cmd, Hooks{}); err != nil {
		t.Fatal(err)
	}
	if len(sandbox.profile.ReadOnlyPaths) != 1 || sandbox.profile.ReadOnlyPaths[0] != profile.ReadOnlyPaths[0] {
		t.Fatalf("profile = %+v", sandbox.profile)
	}
	if sandbox.spec.Home != home {
		t.Fatalf("spec = %+v", sandbox.spec)
	}
}

func TestAgentboxHandsLimitsToTheSandbox(t *testing.T) {
	// Limits are per task, so the runner must pass them through untouched;
	// the sandbox owns applying them.
	worktree := t.TempDir()
	limits := Limits{CPUSeconds: 2, MemoryBytes: 256 << 20, WallClockSeconds: 90}
	sandbox := &standInSandbox{}
	box := Agentbox{Sandbox: sandbox, Profile: testProfile(), Spec: SandboxSpec{Worktree: worktree, Limits: limits}}
	cmd := helperCommand("echo")
	cmd.Dir = worktree
	if _, err := box.Run(context.Background(), cmd, Hooks{}); err != nil {
		t.Fatal(err)
	}
	if sandbox.spec.Limits != limits {
		t.Fatalf("limits = %+v, want %+v", sandbox.spec.Limits, limits)
	}
}

func TestAgentboxCancelsTheChildAndItsGroup(t *testing.T) {
	worktree := t.TempDir()
	cmd := helperCommand("hang")
	cmd.Dir = worktree
	box := Agentbox{Sandbox: &standInSandbox{}, Profile: testProfile(), Spec: SandboxSpec{Worktree: worktree}}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan struct{})
	result, err := box.Run(ctx, cmd, Hooks{
		OnStart: func(int) {
			close(started)
			cancel()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	default:
		t.Fatal("OnStart was never called")
	}
	if !result.Canceled {
		t.Fatalf("result = %+v, want Canceled", result)
	}
}

func TestAgentboxKillsGrandchildrenWithTheGroup(t *testing.T) {
	// The wrapper starts the sandbox, and the agent may start its own
	// children. A timeout must take down the whole process group, not just
	// the process Antakarsa started. If only the direct child were killed,
	// the grandchild would hold the pipe open until WaitDelay (5s).
	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()

	worktree := t.TempDir()
	cmd := helperCommand("spawn")
	cmd.Dir = worktree
	box := Agentbox{Sandbox: &standInSandbox{}, Profile: testProfile(), Spec: SandboxSpec{Worktree: worktree}}

	var mu sync.Mutex
	var sawGrandchild bool
	start := time.Now()
	result, err := box.Run(ctx, cmd, Hooks{
		OnLine: func(_ Stream, line []byte) {
			if strings.HasPrefix(string(line), "grandchild=") {
				mu.Lock()
				sawGrandchild = true
				mu.Unlock()
			}
		},
	})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	if !result.TimedOut {
		t.Fatalf("result = %+v, want TimedOut", result)
	}
	mu.Lock()
	got := sawGrandchild
	mu.Unlock()
	if !got {
		t.Error("grandchild PID line was never captured")
	}
	if elapsed > 4*time.Second {
		t.Fatalf("Run took %s; the grandchild was not killed with the group", elapsed)
	}
}
