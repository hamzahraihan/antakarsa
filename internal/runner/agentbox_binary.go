package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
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
	// Read-only profile files under the host home are staged and copied into
	// the sandbox HOME by a bootstrap wrapper (see stageHomeFiles). This runs
	// after the profile check, so a refused profile never copies anything.
	staged, seedDir, err := stageHomeFiles(profile, spec)
	if err != nil {
		return agent.Command{}, err
	}

	args := []string{"run", "--project", spec.Worktree, "--json"}
	var temporary string
	if len(profile.NetworkHosts) > 0 {
		configFile, dir, err := writeProxyConfig(profile.NetworkHosts)
		if err != nil {
			if seedDir != "" {
				os.RemoveAll(seedDir)
			}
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
	if seedDir != "" {
		// Bootstrap wrapper: copy the staged files into the sandbox HOME,
		// then exec the real agent with its argv unchanged. The shell is
		// agentbox's own child process, so the agent's prompt and exit code
		// are preserved by the exec.
		args = append(args, "--", "/bin/sh", "-c", seedScript(staged), "sh", seedDir, cmd.Path)
	} else {
		args = append(args, "--", cmd.Path)
	}
	args = append(args, cmd.Args...)

	wrapped := agent.Command{
		Path:  s.binary,
		Args:  args,
		Dir:   cmd.Dir,
		Env:   cmd.Env,
		Stdin: cmd.Stdin,
	}
	var cleanups []func() error
	if temporary != "" {
		cleanups = append(cleanups, func() error { return os.RemoveAll(temporary) })
	}
	if seedDir != "" {
		cleanups = append(cleanups, func() error { return os.RemoveAll(seedDir) })
	}
	if len(cleanups) > 0 {
		wrapped.Cleanup = func() error {
			var first error
			for _, cleanup := range cleanups {
				if err := cleanup(); err != nil && first == nil {
					first = err
				}
			}
			return first
		}
	}
	return wrapped, nil
}

// checkAgentboxProfile refuses what agentbox cannot enforce. agentbox makes
// every path outside the project read-only and grants writes only inside the
// project, its ephemeral HOME and /tmp; it starts the child with a fixed
// environment allowlist. Contract v3 maps the profile's home-relative paths
// onto that sandbox HOME: a writable path under the host home is writable
// there (ephemerally), and a read-only file under the host home is staged and
// copied in by Build. Anything else outside the worktree is still refused:
// silently narrowing the boundary is what the contract forbids, so each
// unhonourable field is an error.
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
		if withinWorktree(spec.Worktree, path) {
			continue
		}
		if _, ok := homeRelative(spec.Home, path); ok {
			// The sandbox HOME is writable at the same home-relative
			// location; writes are discarded when the run ends.
			continue
		}
		return fmt.Errorf(
			"runner: agentbox: cannot make %q writable; agentbox writes only inside the worktree and the sandbox HOME",
			path,
		)
	}
	for _, path := range profile.ReadOnlyPaths {
		if withinWorktree(spec.Worktree, path) {
			return fmt.Errorf(
				"runner: agentbox: cannot make %q read-only inside the writable worktree",
				path,
			)
		}
		// A read-only path under the host home is staged and copied into
		// the sandbox HOME by Build; one anywhere else is readable through
		// agentbox's read-only host mount. Either way it is honoured.
	}
	for _, path := range []string{spec.CommonGitDir, spec.MainTree, spec.Home} {
		if path != "" && withinWorktree(spec.Worktree, path) {
			return fmt.Errorf(
				"runner: agentbox: cannot make %q read-only inside the writable worktree",
				path,
			)
		}
	}
	return nil
}

// maxStagedFileBytes caps one staged read-only file. Profile read-only paths
// are config files; a larger file is a state database the caller probably
// meant as writable, and copying it into a seed would import the host's
// whole agent history (and every credential in it) into the sandbox.
const maxStagedFileBytes = 16 << 20

// stageHomeFiles copies each read-only profile file that lives under the
// host home into a private staging directory and returns the home-relative
// paths (slash-separated) plus the staging directory. Build wraps the agent
// in a bootstrap shell that copies the staged files into the sandbox HOME
// before exec'ing the agent, because agentbox owns that HOME and Antakarsa
// cannot write into it from the host. The directory is mode 0700 (MkdirTemp's
// default) and each file 0600; the caller removes the directory when the run
// ends. A missing, non-regular or oversized source is an error naming the
// path, never a silent skip.
func stageHomeFiles(profile agent.Profile, spec SandboxSpec) ([]string, string, error) {
	var rels []string
	var dir string
	fail := func(err error) ([]string, string, error) {
		if dir != "" {
			os.RemoveAll(dir)
		}
		return nil, "", err
	}
	for _, p := range profile.ReadOnlyPaths {
		rel, ok := homeRelative(spec.Home, p)
		if !ok {
			continue
		}
		slash := filepath.ToSlash(rel)
		if strings.ContainsAny(slash, "'\"`$\\\n\r") {
			return fail(fmt.Errorf("runner: agentbox: cannot stage read-only path %q: its home-relative name %q cannot be quoted safely", p, slash))
		}
		source := resolvePath(p)
		info, err := os.Stat(source)
		if err != nil {
			return fail(fmt.Errorf("runner: agentbox: cannot stage read-only path %q: %w", p, err))
		}
		if !info.Mode().IsRegular() {
			return fail(fmt.Errorf("runner: agentbox: cannot stage read-only path %q: not a regular file", p))
		}
		if info.Size() > maxStagedFileBytes {
			return fail(fmt.Errorf("runner: agentbox: cannot stage read-only path %q: %d bytes exceeds the %d byte staging cap", p, info.Size(), maxStagedFileBytes))
		}
		data, err := os.ReadFile(source)
		if err != nil {
			return fail(fmt.Errorf("runner: agentbox: cannot stage read-only path %q: %w", p, err))
		}
		if dir == "" {
			dir, err = os.MkdirTemp(seedStagingParent(spec), "antakarsa-agentbox-seed-")
			if err != nil {
				return fail(fmt.Errorf("runner: agentbox: create seed directory: %w", err))
			}
		}
		dest := filepath.Join(dir, filepath.FromSlash(slash))
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return fail(fmt.Errorf("runner: agentbox: stage read-only path %q: %w", p, err))
		}
		if err := os.WriteFile(dest, data, 0o600); err != nil {
			return fail(fmt.Errorf("runner: agentbox: stage read-only path %q: %w", p, err))
		}
		rels = append(rels, slash)
	}
	return rels, dir, nil
}

// seedStagingParent chooses where the staging directory is created. The
// child reads it from inside the sandbox, so it must sit on a host path the
// sandbox mounts read-only: agentbox's bubblewrap backend gives the child a
// private /tmp, which hides the host /tmp entirely (the December 8 evidence
// run seeded from /var/tmp for exactly this reason). /var/tmp is therefore
// preferred on Unix; the host home (read-only mounted, except for hidden
// credential directories) is the fallback, then the OS temp dir, which is
// what non-Linux test hosts use, where no sandbox runs.
func seedStagingParent(spec SandboxSpec) string {
	if runtime.GOOS != "windows" {
		if info, err := os.Stat("/var/tmp"); err == nil && info.IsDir() {
			return "/var/tmp"
		}
	}
	if spec.Home != "" {
		return spec.Home
	}
	return ""
}

// seedScript is the POSIX shell the bootstrap wrapper runs inside the
// sandbox: copy each staged file from $1 (the staging directory, passed as
// the first argument after the script name) into the matching home-relative
// location under the sandbox HOME, then replace the shell with the agent.
// `shift` drops $1 (the staging directory; $0 is the placeholder script
// name and is not shifted) so "$@" is exactly the agent argv.
func seedScript(rels []string) string {
	var b strings.Builder
	b.WriteString("set -eu; ")
	for _, rel := range rels {
		if dir := path.Dir(rel); dir != "." {
			fmt.Fprintf(&b, "mkdir -p \"$HOME/%s\"; ", dir)
		}
		fmt.Fprintf(&b, "cp \"$1/%s\" \"$HOME/%s\"; ", rel, rel)
	}
	b.WriteString("shift; exec \"$@\"")
	return b.String()
}

// withinWorktree reports whether path resolves inside worktree.
func withinWorktree(worktree, path string) bool {
	return pathWithin(worktree, path)
}

// homeRelative returns path made relative to home when path resolves inside
// home (including home itself, "."). The home may be empty when the caller
// has no host home to map against.
func homeRelative(home, path string) (string, bool) {
	if home == "" {
		return "", false
	}
	root, err := filepath.Abs(home)
	if err != nil {
		return "", false
	}
	target, err := filepath.Abs(path)
	if err != nil {
		return "", false
	}
	rel, err := filepath.Rel(resolvePath(root), resolvePath(target))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return rel, true
}

// pathWithin reports whether path resolves inside root.
func pathWithin(root, path string) bool {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	target, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(resolvePath(rootAbs), resolvePath(target))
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
const AgentboxContractVersion = 3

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
