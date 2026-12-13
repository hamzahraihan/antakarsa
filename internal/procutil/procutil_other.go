//go:build !windows

package procutil

import "os/exec"

// HideWindow is a no-op off Windows, where processes have no console
// window to hide. It exists so callers need no build tags of their own.
func HideWindow(cmd *exec.Cmd) {}
