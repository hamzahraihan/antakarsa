//go:build unix

package main

import "syscall"

// detachAttr returns process attributes that put the supervisor in its
// own session, detached from the launching process's session and
// controlling terminal. The supervisor must outlive the launcher
// (a CLI create-task exits immediately; a WSL2 session's teardown
// kills everything left in its session), because it alone settles
// the task's terminal status when the child finishes.
func detachAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}
