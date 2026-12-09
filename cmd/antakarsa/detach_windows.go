//go:build windows

package main

import "syscall"

// detachedProcess is DETACHED_PROCESS: the child does not inherit the
// parent's console, so closing the launcher's console cannot kill it.
const detachedProcess = 0x00000008

// detachAttr returns process attributes that detach the supervisor
// from the launching process's console and process group. The
// supervisor must outlive the launcher (a CLI create-task exits
// immediately), because it alone settles the task's terminal status
// when the child finishes.
func detachAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP | detachedProcess,
	}
}
