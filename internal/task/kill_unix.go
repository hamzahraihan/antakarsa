//go:build unix

package task

import (
	"errors"
	"syscall"
)

func killProcessGroup(pid int) error {
	err := syscall.Kill(-pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return nil // already gone; the caller still records the kill
	}
	return err
}
