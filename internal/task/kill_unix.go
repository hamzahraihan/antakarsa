//go:build unix

package task

import (
	"syscall"
)

func killProcessGroup(pid int) error {
	return syscall.Kill(-pid, syscall.SIGKILL)
}
