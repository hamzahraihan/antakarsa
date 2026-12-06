package agent

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// resolveAgentBinary returns the path to run for a built-in adapter. An
// explicit path wins, otherwise the binary is looked up in PATH. Either way
// the path must be launchable with arguments.
func resolveAgentBinary(name, explicit string) (string, error) {
	path := explicit
	if path == "" {
		found, err := exec.LookPath(name)
		if err != nil {
			return "", fmt.Errorf("agent %s: %w", name, err)
		}
		path = found
	}
	if err := checkLaunchable(runtime.GOOS, path); err != nil {
		return "", fmt.Errorf("agent %s: %w", name, err)
	}
	return path, nil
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
func checkLaunchable(goos, path string) error {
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
			"point the agent at the native executable, install it under a path without spaces, or run inside WSL2",
		path,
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
	out, err := exec.CommandContext(vctx, path, args...).CombinedOutput()
	version := strings.TrimSpace(string(out))
	if err != nil && version == "" {
		return ""
	}
	if i := strings.IndexByte(version, '\n'); i >= 0 {
		version = strings.TrimSpace(version[:i])
	}
	return version
}
