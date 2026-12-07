package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/agent"
)

// agentboxCLI is a stand-in Sandbox implementation that shells out to the
// real `agentbox` binary. The CLI's interface contract is frozen:
//
//	agentbox run --profile <json-file> --violations-json -- <agent...>
//
// where <json-file> is an object with the SandboxSpec paths plus the
// agent.Profile arrays. Violations are printed one JSON object per line on
// stdout in the same shape ParseViolation accepts.
type agentboxCLI struct {
	binary string
}

// NewAgentboxCLI returns a Sandbox that wraps the agentbox binary at
// binaryPath. An empty path means the binary is looked up on PATH. The
// returned error names a missing binary so the runner fails before it
// starts the child, not after it is halfway through a task.
func NewAgentboxCLI(binaryPath string) (Sandbox, error) {
	bin := binaryPath
	if bin == "" {
		bin = "agentbox"
	}
	if _, err := exec.LookPath(bin); err != nil {
		return nil, fmt.Errorf("runner: agentbox: %w", err)
	}
	return agentboxCLI{binary: bin}, nil
}

// Name implements Sandbox.
func (s agentboxCLI) Name() string { return "agentbox" }

// Build implements Sandbox.
func (s agentboxCLI) Build(cmd agent.Command, profile agent.Profile, spec SandboxSpec) (agent.Command, error) {
	dir := cmd.Dir
	if dir == "" {
		dir = "."
	}
	profileFile := filepath.Join(dir, ".antakarsa-agentbox.json")

	data, err := marshalAgentboxProfile(profile, spec)
	if err != nil {
		return agent.Command{}, err
	}
	if err := os.WriteFile(profileFile, data, 0o600); err != nil {
		return agent.Command{}, fmt.Errorf("runner: agentbox: write profile: %w", err)
	}

	args := []string{
		"run",
		"--profile", profileFile,
		"--violations-json",
		"--",
		cmd.Path,
	}
	args = append(args, cmd.Args...)

	env := JoinEnv(cmd.Env, profile.Env)
	wrapped := agent.Command{
		Path:    s.binary,
		Args:    args,
		Dir:     cmd.Dir,
		Env:     env,
		Stdin:   cmd.Stdin,
		Cleanup: func() error { return os.Remove(profileFile) },
	}
	return wrapped, nil
}

// agentboxProfileDocument is the JSON document the agentbox CLI reads. It
// mirrors SandboxSpec plus the agent's Profile so the CLI owns the
// validation; Antakarsa only hands over the paths and arrays it knows.
type agentboxProfileDocument struct {
	Worktree      string          `json:"worktree"`
	CommonGitDir  string          `json:"common_git_dir"`
	MainTree      string          `json:"main_tree"`
	Home          string          `json:"home"`
	ReadOnlyPaths []string        `json:"read_only_paths,omitempty"`
	WritablePaths []string        `json:"writable_paths,omitempty"`
	Env           []string        `json:"env,omitempty"`
	NetworkHosts  []string        `json:"network_hosts,omitempty"`
	Limits        *limitsDocument `json:"limits,omitempty"`
}

// limitsDocument is the resource block. Bytes and seconds are unquoted so the
// sandbox does not have to parse duration or size strings.
type limitsDocument struct {
	CPUSeconds       int   `json:"cpu_seconds,omitempty"`
	MemoryBytes      int64 `json:"memory_bytes,omitempty"`
	WallClockSeconds int   `json:"wall_clock_seconds,omitempty"`
}

func marshalAgentboxProfile(p agent.Profile, spec SandboxSpec) ([]byte, error) {
	// A profile names the variables the child keeps; the sandbox reads their
	// values from its own environment. An assignment would put a secret into a
	// file inside the agent's writable worktree, so it is refused here rather
	// than written and leaked.
	for _, entry := range p.Env {
		if entry == "" || strings.ContainsRune(entry, '=') {
			return nil, fmt.Errorf(
				"runner: agentbox: profile env entry %q is not a variable name; a profile lists names and the sandbox reads their values from its own environment",
				entry,
			)
		}
	}
	doc := agentboxProfileDocument{
		Worktree:      spec.Worktree,
		CommonGitDir:  spec.CommonGitDir,
		MainTree:      spec.MainTree,
		Home:          spec.Home,
		ReadOnlyPaths: p.ReadOnlyPaths,
		WritablePaths: p.WritablePaths,
		Env:           p.Env,
		NetworkHosts:  p.NetworkHosts,
	}
	if !spec.Limits.Empty() {
		doc.Limits = &limitsDocument{
			CPUSeconds:       spec.Limits.CPUSeconds,
			MemoryBytes:      spec.Limits.MemoryBytes,
			WallClockSeconds: spec.Limits.WallClockSeconds,
		}
	}
	data, err := json.Marshal(&doc)
	if err != nil {
		return nil, fmt.Errorf("runner: agentbox: encode profile: %w", err)
	}
	// Pretty-print so a rejected launch can be read without re-running.
	var buf bytes.Buffer
	if err := json.Indent(&buf, data, "", "  "); err != nil {
		return nil, fmt.Errorf("runner: agentbox: indent profile: %w", err)
	}
	return buf.Bytes(), nil
}

// AgentboxContractVersion is the version of the interface in
// docs/agentbox-contract.md: the argv layout, the profile document fields and
// the violation shape. It is not the Antakarsa tool contract, and it does not
// appear in any --json output yet. Bump it here and in that document together.
const AgentboxContractVersion = 1

// requiredFlags are the agentbox flags the frozen argv layout depends on. The
// list is deliberately small: these are the flags a launch cannot work
// without, and doctor checks them against the installed binary's help text so
// an upstream rename is visible before a task runs.
var requiredFlags = []string{"--profile", "--violations-json"}

// MissingFlags reports which required flags do not appear in a `run --help`
// text. An empty result means the text advertises all of them. The check is a
// substring test on purpose: help formatting is the external tool's to change,
// and only the flag names are ours.
func MissingFlags(help string) []string {
	var missing []string
	for _, flag := range requiredFlags {
		if !strings.Contains(help, flag) {
			missing = append(missing, flag)
		}
	}
	return missing
}

// ProbeFlags asks the binary what its run command accepts and reports the
// required flags its help text omits. A binary that cannot answer the probe
// fails the check rather than passing it.
func ProbeFlags(ctx context.Context, binary string) ([]string, error) {
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(probeCtx, binary, "run", "--help").CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("runner: agentbox run --help: %w", err)
	}
	return MissingFlags(string(out)), nil
}

// IsViolation is a convenience alias for ParseViolation so callers can
// import runner and use the shorter name.
func IsViolation(line []byte) (Violation, bool) { return ParseViolation(line) }

// JoinEnv merges the base environment with extra KEY=VALUE strings, keeping
// the first occurrence of each key and preserving order.
func JoinEnv(base []string, extra []string) []string {
	if len(extra) == 0 {
		return base
	}
	index := map[string]int{}
	for i, kv := range base {
		if eq := strings.IndexByte(kv, '='); eq >= 0 {
			index[kv[:eq]] = i
		}
	}
	out := append([]string{}, base...)
	for _, kv := range extra {
		eq := strings.IndexByte(kv, '=')
		if eq < 0 {
			continue
		}
		if _, exists := index[kv[:eq]]; exists {
			continue
		}
		out = append(out, kv)
	}
	return out
}
