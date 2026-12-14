//go:build !linux && !windows

package store

import (
	"errors"
	"fmt"
	"syscall"
)

// lookupPIDIdentity is unavailable off Linux/Windows (the supported hosts
// are Linux, macOS-in-WSL and Windows; macOS has no /proc). SetPID then
// stores an empty identity and callers fall back to legacy PID-only
// behaviour, exactly as for pre-v6 rows.
func lookupPIDIdentity(pid int) (string, error) {
	return "", fmt.Errorf("pid %d: %w", pid, ErrIdentityUnavailable)
}

// pidAlive probes with signal 0 on the unix-ish platforms that reach this
// file (darwin, the BSDs): ESRCH proves the PID is free, EPERM proves a
// process exists but belongs to another user.
func pidAlive(pid int) (alive, known bool) {
	if pid <= 0 {
		return false, true
	}
	err := syscall.Kill(pid, syscall.Signal(0))
	switch {
	case err == nil:
		return true, true
	case errors.Is(err, syscall.ESRCH):
		return false, true
	case errors.Is(err, syscall.EPERM):
		return true, true
	default:
		return false, false
	}
}
