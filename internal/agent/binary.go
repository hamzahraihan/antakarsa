package agent

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// resolveAgentBinary returns the path to run for a built-in adapter. An
// explicit path wins, otherwise the binary is looked up in PATH.
func resolveAgentBinary(name, explicit string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	path, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("agent %s: %w", name, err)
	}
	return path, nil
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
