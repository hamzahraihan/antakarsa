//go:build windows

package task

import (
	"errors"
	"fmt"
	"os/exec"
)

func killProcessGroup(pid int) error {
	cmd := exec.Command("taskkill", "/F", "/T", "/PID", fmt.Sprintf("%d", pid))
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 128 {
			return nil // taskkill: no such process; already gone
		}
		return err
	}
	return nil
}
