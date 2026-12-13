//go:build windows

package task

import (
	"errors"
	"fmt"
	"os/exec"
	"syscall"
)

func killProcessGroup(pid int) error {
	cmd := exec.Command("taskkill", "/F", "/T", "/PID", fmt.Sprintf("%d", pid))
	// No visible console window for the short-lived taskkill child.
	// CREATE_NO_WINDOW is not named by the standard library.
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 128 {
			return nil // taskkill: no such process; already gone
		}
		return err
	}
	return nil
}
