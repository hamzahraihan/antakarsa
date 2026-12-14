//go:build linux

package store

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// lookupPIDIdentity reads field 22 (starttime) of /proc/<pid>/stat: the
// tick count at which the process started. A reused PID gets a different
// starttime, which is exactly the distinction a bare PID cannot make.
func lookupPIDIdentity(pid int) (string, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("pid %d: %w", pid, ErrProcessGone)
		}
		return "", fmt.Errorf("read /proc/%d/stat: %v: %w", pid, err, ErrIdentityUnavailable)
	}
	// comm (field 2) is parenthesised and may itself contain spaces or
	// parentheses, so fields are counted from the last ')'. The remainder
	// starts at field 3 (state); field 22 (starttime) is index 19 there.
	rest, ok := strings.CutPrefix(string(data)[strings.LastIndex(string(data), ")")+1:], " ")
	if !ok {
		return "", fmt.Errorf("parse /proc/%d/stat: %w", pid, ErrIdentityUnavailable)
	}
	fields := strings.Fields(rest)
	if len(fields) <= 19 {
		return "", fmt.Errorf("parse /proc/%d/stat: %w", pid, ErrIdentityUnavailable)
	}
	if fields[0] == "Z" {
		// A zombie has exited; its PID slot is already dead weight.
		return "", fmt.Errorf("pid %d: %w", pid, ErrProcessGone)
	}
	if _, err := strconv.ParseUint(fields[19], 10, 64); err != nil {
		return "", fmt.Errorf("parse /proc/%d/stat starttime: %w", pid, ErrIdentityUnavailable)
	}
	return "linux:" + fields[19], nil
}

// pidAlive reports whether a process holds pid, derived from the same /proc
// entry as the identity.
func pidAlive(pid int) (alive, known bool) {
	_, err := lookupPIDIdentity(pid)
	switch {
	case err == nil:
		return true, true
	case errors.Is(err, ErrProcessGone):
		return false, true
	default:
		return false, false
	}
}
