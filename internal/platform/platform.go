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
