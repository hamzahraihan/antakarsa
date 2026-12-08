package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/agent"
)

// agentboxCLI runs an agent under the real `agentbox` binary:
//
//	agentbox run --project <worktree> --json --net <off|proxy> [--config <toml>]
//	    [--cpu-limit <seconds>] [--memory-limit <bytes>] [--timeout <seconds>]
//	    -- <agent-path> <agent-args...>
//
// agentbox prints one JSON event per line on stdout (schema version 1). The
// adapter unwraps the child's stdout and stderr and turns a `denied` event into
// an Antakarsa violation. Anything the profile asks for that agentbox cannot
// honour makes Build fail; it is never silently dropped.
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

// agentboxKeptEnv is the child environment agentbox constructs: an empty
// environment plus this allowlist. Inherited API keys are deliberately never
// passed, so a profile naming one cannot be honoured.
var agentboxKeptEnv = map[string]bool{
	"PATH": true,
	"HOME": true,
	"LANG": true,
	"TERM": true,
}

// Build implements Sandbox.
func (s agentboxCLI) Build(cmd agent.Command, profile agent.Profile, spec SandboxSpec) (agent.Command, error) {
	if spec.Worktree == "" {
		return agent.Command{}, fmt.Errorf("runner: agentbox: a worktree is required")
	}
	if err := checkAgentboxProfile(profile, spec); err != nil {
		return agent.Command{}, err
	}

	args := []string{"run", "--project", spec.Worktree, "--json"}
	var temporary string
	if len(profile.NetworkHosts) > 0 {
		configFile, dir, err := writeProxyConfig(profile.NetworkHosts)
		if err != nil {
			return agent.Command{}, err
		}
		temporary = dir
		args = append(args, "--net", "proxy", "--config", configFile)
	} else {
		// Always explicit: the recorded mode is the mode that ran even if
		// agentbox's own default changes.
		args = append(args, "--net", "off")
	}
	if spec.Limits.CPUSeconds > 0 {
		args = append(args, "--cpu-limit", strconv.Itoa(spec.Limits.CPUSeconds))
	}
	if spec.Limits.MemoryBytes > 0 {
		args = append(args, "--memory-limit", strconv.FormatInt(spec.Limits.MemoryBytes, 10))
	}
	if spec.Limits.WallClockSeconds > 0 {
		args = append(args, "--timeout", strconv.Itoa(spec.Limits.WallClockSeconds))
	}
	args = append(args, "--", cmd.Path)
	args = append(args, cmd.Args...)

	wrapped := agent.Command{
		Path:  s.binary,
		Args:  args,
		Dir:   cmd.Dir,
		Env:   cmd.Env,
		Stdin: cmd.Stdin,
	}
	if temporary != "" {
		wrapped.Cleanup = func() error { return os.RemoveAll(temporary) }
	}
	return wrapped, nil
}

// checkAgentboxProfile refuses what agentbox cannot enforce. agentbox makes
// every path outside the project read-only and grants writes only inside the
// project, its ephemeral HOME and /tmp; it starts the child with a fixed
// environment allowlist. Silently narrowing the boundary is what the contract
// forbids, so each unhonourable field is an error.
func checkAgentboxProfile(profile agent.Profile, spec SandboxSpec) error {
	for _, name := range profile.Env {
		if name == "" || strings.ContainsRune(name, '=') {
			return fmt.Errorf("runner: agentbox: profile env entry %q is not a variable name", name)
		}
		if !agentboxKeptEnv[name] {
			return fmt.Errorf(
				"runner: agentbox: cannot keep environment variable %q; agentbox starts the child with only PATH, HOME, LANG and TERM, and credentials must come from its credential proxy or files",
				name,
			)
		}
	}
	for _, path := range profile.WritablePaths {
		if !withinWorktree(spec.Worktree, path) {
			return fmt.Errorf(
				"runner: agentbox: cannot make %q writable; agentbox writes only inside the worktree",
				path,
			)
		}
	}
	guarded := append([]string{spec.CommonGitDir, spec.MainTree, spec.Home}, profile.ReadOnlyPaths...)
	for _, path := range guarded {
		if path != "" && withinWorktree(spec.Worktree, path) {
			return fmt.Errorf(
				"runner: agentbox: cannot make %q read-only inside the writable worktree",
				path,
			)
		}
	}
	return nil
}

// withinWorktree reports whether path resolves inside worktree.
func withinWorktree(worktree, path string) bool {
	root, err := filepath.Abs(worktree)
	if err != nil {
		return false
	}
	target, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(resolvePath(root), resolvePath(target))
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// resolvePath resolves symlinks in every prefix that exists and keeps the
// remainder as given, so a path that is about to be created still compares
// against a resolved root. macOS reports /var as /private/var, and the caller
// never sees the difference.
func resolvePath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	parent := filepath.Dir(path)
	if parent == path {
		return path
	}
	return filepath.Join(resolvePath(parent), filepath.Base(path))
}

// writeProxyConfig writes a private agentbox config that allows exactly hosts
// in proxy mode. The directory is outside the worktree so the agent cannot
// edit its own egress policy. The caller removes dir when the Run ends.
func writeProxyConfig(hosts []string) (file, dir string, err error) {
	dir, err = os.MkdirTemp("", "antakarsa-agentbox-")
	if err != nil {
		return "", "", fmt.Errorf("runner: agentbox: create proxy config directory: %w", err)
	}
	var text strings.Builder
	text.WriteString("[proxy]\nallow = [")
	for i, host := range hosts {
		if !validHost(host) {
			os.RemoveAll(dir)
			return "", "", fmt.Errorf("runner: agentbox: invalid network host %q", host)
		}
		if i > 0 {
			text.WriteString(", ")
		}
		text.WriteString(strconv.Quote(host))
	}
	text.WriteString("]\n")

	file = filepath.Join(dir, "agentbox.toml")
	if err := os.WriteFile(file, []byte(text.String()), 0o600); err != nil {
		os.RemoveAll(dir)
		return "", "", fmt.Errorf("runner: agentbox: write proxy config: %w", err)
	}
	return file, dir, nil
}

// validHost keeps the host list to plain hostnames: agentbox matches exact
// hostnames, and quoting must not be breakable from a host value.
func validHost(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	for _, r := range host {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.', r == '-':
		default:
			return false
		}
	}
	return true
}

// agentboxEvent is one line of agentbox's --json stream (schema version 1).
type agentboxEvent struct {
	Version      int    `json:"version"`
	Type         string `json:"type"`
	Text         string `json:"text"`
	Kind         string `json:"kind"`
	Path         string `json:"path"`
	PolicyChange string `json:"policy_change"`
}

// FilterLine implements LineFilter. It unwraps agentbox's JSON envelope so the
// runner forwards the child's own lines, and turns a denied event into the
// violation shape ParseViolation accepts. A line that is not a version 1
// envelope passes through unchanged: agentbox's own messages are plain stderr,
// and a truncated final event must not disappear.
func (s agentboxCLI) FilterLine(stream Stream, line []byte) (Stream, []byte, bool) {
	var event agentboxEvent
	if err := json.Unmarshal(line, &event); err != nil || event.Version != 1 {
		return stream, line, true
	}
	switch event.Type {
	case "stdout":
		return StreamStdout, []byte(strings.TrimSuffix(event.Text, "\n")), event.Text != ""
	case "stderr":
		return StreamStderr, []byte(strings.TrimSuffix(event.Text, "\n")), event.Text != ""
	case "denied":
		reason := strings.TrimSpace(event.Kind + " " + event.PolicyChange)
		data, err := json.Marshal(Violation{Operation: "denied", Path: event.Path, Reason: reason})
		if err != nil {
			return stream, line, true
		}
		return StreamStdout, data, true
	case "limit_hit":
		return StreamStderr, []byte("agentbox: limit hit: " + event.Kind), true
	default:
		// started and exited carry no child output; the exit code comes from
		// the process status.
		return stream, nil, false
	}
}

// AgentboxContractVersion is the version of the interface in
// docs/agentbox-contract.md: the argv layout, the event translation and the
// violation shape. It is not the Antakarsa tool contract, and it does not
// appear in any --json output yet. Bump it here and in that document together.
const AgentboxContractVersion = 2

// requiredFlags are the agentbox flags the argv layout depends on. The list is
// deliberately small: these are the flags a launch cannot work without, and
// doctor checks them against the installed binary's help text so an upstream
// rename is visible before a task runs.
var requiredFlags = []string{
	"--project", "--json", "--net", "--timeout", "--cpu-limit", "--memory-limit",
}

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
