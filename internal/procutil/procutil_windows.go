//go:build windows

// Package procutil adjusts how child processes are started. It is a
// low-level package: it imports only the standard library, so any
// package (including internal/git) may use it without a cycle.
package procutil

import (
	"os/exec"
	"syscall"
)

// createNoWindow is CREATE_NO_WINDOW: the child is not allocated a
// new console window. The standard library does not name it.
const createNoWindow = 0x08000000

// HideWindow marks cmd so Windows does not allocate a visible console
// window for the child. Without CREATE_NO_WINDOW, a console child of a
// parent that has no console (a GUI host, or Antakarsa's own detached
// supervisor) gets a window of its own: persistent for long-lived
// children, flashing for short-lived probes. It preserves any process
// attributes already set on cmd.
func HideWindow(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= createNoWindow
}
