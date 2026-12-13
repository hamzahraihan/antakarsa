package agent

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/procutil"
)

// EnvBinaryOverride names the environment variable that points a built-in
// adapter at a specific binary: ANTAKARSA_AGENT_BIN_OPENCODE for opencode,
// ANTAKARSA_AGENT_BIN_CLAUDE for claude, and so on. It exists because a
// binary found on PATH is not always the one to run, most often on Windows
// where an npm install puts a batch shim there instead of the executable.
func EnvBinaryOverride(name string) string {
	sanitized := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z':
			return r - 'a' + 'A'
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		default:
			return '_'
		}
	}, name)
	return "ANTAKARSA_AGENT_BIN_" + sanitized
}

// LookupBinary finds the binary for an adapter by name: the environment
// override first, then PATH. The result is checked to be launchable with
// arguments, so a caller hears about an unusable shim now rather than as an
// opaque exit code later.
func LookupBinary(name string) (string, error) {
	path := strings.TrimSpace(os.Getenv(EnvBinaryOverride(name)))
	source := "the override"
	if path == "" {
		found, err := exec.LookPath(name)
		if err != nil {
			return "", fmt.Errorf("agent %s: %w", name, err)
		}
		path = found
		source = "PATH"
	}
	if err := checkLaunchable(runtime.GOOS, name, path); err != nil {
		return "", fmt.Errorf("agent %s (%s): %w", name, source, err)
	}
	return path, nil
}

// resolveAgentBinary returns the path to run for a built-in adapter. An
// explicit path wins, otherwise the binary is looked up. Either way the path
// must be launchable with arguments.
func resolveAgentBinary(name, explicit string) (string, error) {
	if explicit == "" {
		return LookupBinary(name)
	}
	if err := checkLaunchable(runtime.GOOS, name, explicit); err != nil {
		return "", fmt.Errorf("agent %s: %w", name, err)
	}
	return explicit, nil
}

// checkLaunchable refuses a Windows batch shim that os/exec cannot start.
//
// Windows runs a .bat or .cmd through cmd.exe, which re-parses the command
// line. When the shim's path needs quoting and the command carries more than
// one argument, cmd.exe splits the path at the first space and fails with
// "'C:\Users\Name' is not recognized as an internal or external command". An
// npm global install lands under the user's profile, so this is the normal
// case for npm-installed agents. A single argument such as --version survives,
// which is why detection succeeds while a real run does not.
//
// Antakarsa never builds a shell command line to work around this, because
// doing so would put the prompt through a shell. It refuses instead and names
// the ways out. The check runs whenever a path is resolved, so the failure
// arrives before a worktree is created rather than as an opaque exit code.
func checkLaunchable(goos, name, path string) error {
	if goos != "windows" {
		return nil
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".bat", ".cmd":
	default:
		return nil
	}
	if !needsQuoting(path) {
		return nil
	}
	return fmt.Errorf(
		"resolved to the batch shim %q, which Windows cannot start with arguments because its path contains a space; "+
			"set %s to the native executable, install it under a path without spaces, or run inside WSL2",
		path, EnvBinaryOverride(name),
	)
}

// needsQuoting reports whether os/exec has to quote an argument to keep it a
// single argv element. Windows then hands the quoted command line to cmd.exe,
// which is where a batch path with a space stops being one token.
func needsQuoting(s string) bool {
	return s == "" || strings.ContainsAny(s, " \t\"")
}

// probeAgentVersion runs the version command with a short timeout and returns
// its first line. A missing or failing version command is not an error: the
// adapter is still usable.
func probeAgentVersion(ctx context.Context, path string, args ...string) string {
	vctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(vctx, path, args...)
	procutil.HideWindow(cmd)
	out, err := cmd.CombinedOutput()
	version := strings.TrimSpace(string(out))
	if err != nil && version == "" {
		return ""
	}
	if i := strings.IndexByte(version, '\n'); i >= 0 {
		version = strings.TrimSpace(version[:i])
	}
	return version
}
