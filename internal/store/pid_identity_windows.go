//go:build windows

package store

import (
	"errors"
	"fmt"

	"golang.org/x/sys/windows"
)

// lookupPIDIdentity reads the process creation time (a FILETIME) via
// GetProcessTimes. Two different processes that reuse one PID have
// different creation times, which is the distinction a bare PID cannot
// make. golang.org/x/sys is already a module dependency (the runner uses
// it for job objects), so no new dependency is introduced.
func lookupPIDIdentity(pid int) (string, error) {
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
			return "", fmt.Errorf("pid %d: %w", pid, ErrProcessGone)
		}
		return "", fmt.Errorf("open process %d: %v: %w", pid, err, ErrIdentityUnavailable)
	}
	defer func() { _ = windows.CloseHandle(handle) }()

	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(handle, &creation, &exit, &kernel, &user); err != nil {
		return "", fmt.Errorf("get process times %d: %v: %w", pid, err, ErrIdentityUnavailable)
	}
	ticks := uint64(creation.HighDateTime)<<32 | uint64(creation.LowDateTime)
	return fmt.Sprintf("windows:%d", ticks), nil
}

// pidAlive reports whether a process holds pid. An access-denied open still
// proves a process exists there.
func pidAlive(pid int) (alive, known bool) {
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
			return false, true
		}
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return true, true
		}
		return false, false
	}
	_ = windows.CloseHandle(handle)
	return true, true
}
