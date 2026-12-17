// Package platform classifies the host environment Antakarsa runs in, so the
// same cross-boundary refusal is applied by doctor and by create_task.
package platform

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// crossBoundaryPrefix and crossBoundaryDetail compose the one refusal
// sentence: a Windows host cannot mix with a WSL repository, because the
// binary, plugin and repo must share one environment. Classify returns the
// detail and Reason prefixes it for user-facing errors.
const (
	crossBoundaryPrefix = "cross-boundary setup refused"
	crossBoundaryDetail = "Windows host with a WSL repository; run the binary, plugin and repo in one environment"
)

// CrossBoundary reports whether the running host and repoRoot form a
// cross-boundary setup, and the detail to refuse it. It is the single source of
// that decision: doctor reports it and create_task refuses on it.
func CrossBoundary(repoRoot string) (bool, string) {
	return Classify(runtime.GOOS, repoRoot, os.Getenv("WSL_DISTRO_NAME"))
}

// Classify is CrossBoundary with the host facts passed in, so a test can force a
// Windows host on any CI platform. wslDistro is WSL_DISTRO_NAME, which is set
// when the process itself runs inside WSL. The second result is the refusal
// detail, empty when the setup is allowed.
func Classify(goos, repoRoot, wslDistro string) (bool, string) {
	if goos == "windows" && (isWSLPath(repoRoot) || wslDistro != "") {
		return true, crossBoundaryDetail
	}
	return false, ""
}

// Reason composes the refusal sentence from Classify's detail.
func Reason(detail string) string {
	return crossBoundaryPrefix + ": " + detail
}

// isWSLPath recognises a repository root that Windows reaches into WSL: a UNC
// path to the WSL share, or a path under /mnt, WSL's view of the Windows drives.
func isWSLPath(path string) bool {
	lower := strings.ToLower(filepath.ToSlash(path))
	return strings.HasPrefix(lower, "//wsl$/") ||
		strings.HasPrefix(lower, "//wsl.localhost/") ||
		strings.HasPrefix(lower, "/mnt/")
}

// readProcVersion reads /proc/version, the file agentbox's WSL detection
// inspects. It is a variable so a test can force the decision on any host.
var readProcVersion = func() string {
	data, err := os.ReadFile("/proc/version")
	if err != nil {
		return ""
	}
	return string(data)
}

// WSL reports whether the process runs inside WSL, by the same /proc/version
// test agentbox uses. The sandbox's /mnt masking follows agentbox's decision,
// so ours has to match it.
func WSL() bool {
	return wslFrom(runtime.GOOS, readProcVersion())
}

// wslFrom is WSL with the host facts passed in: a Linux kernel whose version
// string names Microsoft. It mirrors agentbox's wsl_detected (case-insensitive
// "microsoft"), so a plain Linux kernel is never mistaken for WSL.
func wslFrom(goos, versionText string) bool {
	return goos == "linux" && strings.Contains(strings.ToLower(versionText), "microsoft")
}

// AgentboxHidesPath reports whether agentbox masks path inside its sandbox: on
// WSL it mounts a tmpfs over /mnt, WSL's view of the Windows drives, unless
// --allow-mnt is passed, and does so before changing into the project
// directory. A worktree, repository or home under /mnt is then unreachable
// unless the caller opts in.
func AgentboxHidesPath(path string) bool {
	return WSL() && underMnt(path)
}

// underMnt reports whether path is /mnt or lies inside it. The prefix test is
// separator-safe, so /mntx is not under /mnt, and case-sensitive, matching the
// Linux path the sandbox sees.
func underMnt(path string) bool {
	cleaned := filepath.ToSlash(filepath.Clean(path))
	return cleaned == "/mnt" || strings.HasPrefix(cleaned, "/mnt/")
}
