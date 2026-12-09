//go:build !unix && !windows

package main

import "syscall"

// detachAttr has no platform detachment mechanism to apply; the
// supervisor runs in the launcher's process group, as before.
func detachAttr() *syscall.SysProcAttr {
	return nil
}
