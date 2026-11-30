//go:build !unix && !windows

package task

import "errors"

func killProcessGroup(pid int) error {
	return errors.New("killProcessGroup not supported on this platform")
}
