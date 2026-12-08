package runner

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/hamzahraihan/antakarsa/internal/agent"
)

// writeFakeAgentbox creates a tiny stand-in shell script that records its
// argv, copies the profile file to a temp location, and emits one violation
// JSON line before exec'ing the agent. It returns the path to the fake.
// On Windows the stand-in cannot be built with /bin/sh, so it returns "".
func writeFakeAgentbox(t *testing.T, dir string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		return ""
	}
	script := `#!/bin/sh
# fake agentbox: forward argv to the agent, emit one violation JSON line
while [ "$1" != "--" ]; do
  if [ "$1" = "--profile" ]; then
    shift
    cp "$1" /tmp/antakarsa-agentbox-profile-copy.json 2>/dev/null || true
  fi
  shift
done
# Consume the "--" separator; dash's exec treats a leading "--" as the command.
shift
echo '{"op":"write","path":"/outside","reason":"fake sandbox"}'
exec "$@"
`
	bin := filepath.Join(dir, "fake-agentbox")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake agentbox: %v", err)
	}
	return bin
}

// TestAgentboxRunnerSurfacesViolations runs the full Agentbox runner with a
// POSIX stand-in sandbox that reports one blocked write, and asserts the
// violation is collected into the result. Skipped on Windows.
func TestAgentboxRunnerSurfacesViolations(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake-agentbox stand-in requires POSIX sh")
	}
	dir := t.TempDir()
	bin := writeFakeAgentbox(t, dir)
	sbx, err := NewAgentboxCLI(bin)
	if err != nil {
		t.Fatalf("NewAgentboxCLI: %v", err)
	}
	profile := agent.Profile{WritablePaths: []string{"/home/u/.claude"}}
	spec := SandboxSpec{Worktree: dir, CommonGitDir: filepath.Join(dir, ".git"), MainTree: dir, Home: "/home/u"}
	runner := Agentbox{Sandbox: sbx, Profile: profile, Spec: spec}

	cmd := agent.Command{Path: "true", Dir: dir, Env: []string{"PATH=/usr/bin"}}
	var mu sync.Mutex
	var forwarded int
	hooks := Hooks{
		OnStart: func(int) {},
		OnLine:  func(Stream, []byte) { mu.Lock(); forwarded++; mu.Unlock() },
	}
	result, err := runner.Run(context.Background(), cmd, hooks)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.ExitCode != 0 {
		t.Fatalf("exit = %d, want 0", result.ExitCode)
	}
	if len(result.Violations) != 1 {
		t.Fatalf("violations = %+v, want one", result.Violations)
	}
	if result.Violations[0].Operation != "write" || result.Violations[0].Path != "/outside" {
		t.Fatalf("violation = %+v, want the stand-in's blocked write", result.Violations[0])
	}
	mu.Lock()
	defer mu.Unlock()
	if forwarded < 1 {
		t.Errorf("forwarded %d lines, want at least one (the violation)", forwarded)
	}
}

func TestNewAgentboxCLIRefusesAMissingBinary(t *testing.T) {
	_, err := NewAgentboxCLI("definitely-not-a-binary-antakarsa-test")
	if err == nil {
		t.Fatal("expected an error for a missing binary")
	}
}

func TestAgentboxCLIBuildsTheStableFlagLayout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake-agentbox stand-in requires POSIX sh")
	}
	dir := t.TempDir()
	bin := writeFakeAgentbox(t, dir)
	sbx, err := NewAgentboxCLI(bin)
	if err != nil {
		t.Fatalf("NewAgentboxCLI: %v", err)
	}

	profile := agent.Profile{
		ReadOnlyPaths: []string{"/home/u/.claude.json"},
		WritablePaths: []string{"/home/u/.claude"},
		Env:           []string{"ANTHROPIC_API_KEY"},
		NetworkHosts:  []string{"api.anthropic.com"},
	}
	spec := SandboxSpec{
		Worktree: "/wt", CommonGitDir: "/repo/.git", MainTree: "/repo", Home: "/home/u",
		Limits: Limits{CPUSeconds: 2, MemoryBytes: 256 << 20, WallClockSeconds: 90},
	}

	cmd := agent.Command{Path: "true", Args: nil, Dir: dir, Env: []string{"PATH=/usr/bin"}}
	wrapped, err := sbx.Build(cmd, profile, spec)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	if wrapped.Path != bin {
		t.Fatalf("Path = %q, want the fake binary %q", wrapped.Path, bin)
	}
	wantPrefix := []string{"run", "--profile", filepath.Join(dir, ".antakarsa-agentbox.json"), "--violations-json", "--", "true"}
	if !slicesEqual(wrapped.Args, wantPrefix) {
		t.Errorf("args = %v, want %v", wrapped.Args, wantPrefix)
	}

	data, err := os.ReadFile(filepath.Join(dir, ".antakarsa-agentbox.json"))
	if err != nil {
		t.Fatalf("profile file: %v", err)
	}
	for _, want := range []string{`"worktree": "/wt"`, `"common_git_dir": "/repo/.git"`, `"main_tree": "/repo"`, `"home": "/home/u"`, `"read_only_paths"`, `"network_hosts"`, `"limits"`, `"cpu_seconds": 2`, `"memory_bytes": 268435456`, `"wall_clock_seconds": 90`, `"ANTHROPIC_API_KEY"`} {
		if !bytes.Contains(data, []byte(want)) {
			t.Errorf("profile document missing %s:\n%s", want, data)
		}
	}
	// The child keeps the parent environment; filtering it down to the profile
	// names is the sandbox's job, because only it can drop a variable.
	merged := strings.Join(wrapped.Env, "\n")
	if !strings.Contains(merged, "PATH=/usr/bin") {
		t.Errorf("env not passed through: %v", wrapped.Env)
	}
	if wrapped.Cleanup == nil {
		t.Fatal("Cleanup is nil")
	}
}

// TestAgentboxProfileRefusesAnEnvAssignment pins that a profile carrying
// NAME=value is refused before the file is written, so a credential cannot end
// up in the agent's writable worktree.
func TestAgentboxProfileRefusesAnEnvAssignment(t *testing.T) {
	for _, entry := range []string{"ANTHROPIC_API_KEY=sk-x", ""} {
		_, err := marshalAgentboxProfile(
			agent.Profile{Env: []string{entry}},
			SandboxSpec{Worktree: "/wt"},
		)
		if err == nil {
			t.Fatalf("marshalAgentboxProfile accepted env entry %q", entry)
		}
		if !strings.Contains(err.Error(), "variable name") {
			t.Errorf("error = %q, want it to explain that a profile lists names", err)
		}
	}
}

func TestAgentboxProfileOmitsUnsetLimits(t *testing.T) {
	data, err := marshalAgentboxProfile(agent.Profile{WritablePaths: []string{"/x"}}, SandboxSpec{Worktree: "/wt"})
	if err != nil {
		t.Fatalf("marshalAgentboxProfile: %v", err)
	}
	if bytes.Contains(data, []byte(`"limits"`)) {
		t.Fatalf("profile document has an empty limits block:\n%s", data)
	}
}

func TestAgentboxCLIRunsAndReportsViolations(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake-agentbox stand-in requires POSIX sh")
	}
	dir := t.TempDir()
	bin := writeFakeAgentbox(t, dir)
	sbx, err := NewAgentboxCLI(bin)
	if err != nil {
		t.Fatalf("NewAgentboxCLI: %v", err)
	}

	profile := agent.Profile{WritablePaths: []string{"/x"}}
	spec := SandboxSpec{Worktree: dir}

	// macOS keeps echo in /bin, so the sandbox PATH must cover both.
	cmd := agent.Command{Path: "echo", Args: []string{"hi"}, Dir: dir, Env: []string{"PATH=/usr/bin:/bin"}}
	wrapped, err := sbx.Build(cmd, profile, spec)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	var mu sync.Mutex
	var lines [][]byte
	hooks := Hooks{
		OnStart: func(int) {},
		OnLine:  func(Stream, []byte) {},
	}
	hooks.OnLine = func(s Stream, line []byte) {
		mu.Lock()
		lines = append(lines, line)
		mu.Unlock()
	}

	result, err := (Direct{}).Run(context.Background(), wrapped, hooks)
	if err != nil {
		t.Fatalf("Direct.Run: %v", err)
	}
	if result.ExitCode != 0 {
		t.Fatalf("exit = %d, want 0", result.ExitCode)
	}

	violationFound := false
	mu.Lock()
	for _, line := range lines {
		if _, ok := ParseViolation(line); ok {
			violationFound = true
		}
	}
	mu.Unlock()
	if !violationFound {
		t.Fatalf("no violation line among output:\n%s", joinAll(lines))
	}
	if _, statErr := os.Stat(filepath.Join(dir, ".antakarsa-agentbox.json")); !os.IsNotExist(statErr) {
		t.Errorf("profile file still present: %v", statErr)
	}
}

func TestJoinEnvKeepsBaseAndAddsExtra(t *testing.T) {
	base := []string{"PATH=/usr/bin", "A=1", "B=2"}
	extra := []string{"A=new", "C=3", "D=4"}
	got := JoinEnv(base, extra)
	want := "PATH=/usr/bin\nA=1\nB=2\nC=3\nD=4"
	if strings.Join(got, "\n") != want {
		t.Errorf("JoinEnv = %q, want %q", got, want)
	}
}

func TestIsViolationIsAnAliasForParseViolation(t *testing.T) {
	v, ok := IsViolation([]byte(`{"op":"read","path":"/x","reason":"blocked"}`))
	if !ok {
		t.Fatal("IsViolation returned false for a valid line")
	}
	if v.Operation != "read" || v.Path != "/x" || v.Reason != "blocked" {
		t.Errorf("violation = %+v", v)
	}
	if _, ok := IsViolation([]byte(`plain agent output`)); ok {
		t.Error("IsViolation matched a plain line")
	}
}

func TestMissingFlagsChecksTheFrozenSet(t *testing.T) {
	full := "usage: agentbox run --profile <file> --violations-json -- <cmd...>"
	if missing := MissingFlags(full); len(missing) != 0 {
		t.Fatalf("MissingFlags = %v, want none", missing)
	}
	if got := MissingFlags("usage: agentbox run --profile <file>"); !slicesEqual(got, []string{"--violations-json"}) {
		t.Fatalf("MissingFlags = %v, want [--violations-json]", got)
	}
	if got := MissingFlags(""); !slicesEqual(got, []string{"--profile", "--violations-json"}) {
		t.Fatalf("MissingFlags = %v, want every required flag", got)
	}
}

// slicesEqual compares two string slices element by element.
func slicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// joinAll concatenates the captured output lines into a single string for
// test failure messages.
func joinAll(lines [][]byte) string {
	var sb strings.Builder
	for _, l := range lines {
		fmt.Fprintf(&sb, "%s\n", l)
	}
	return sb.String()
}
