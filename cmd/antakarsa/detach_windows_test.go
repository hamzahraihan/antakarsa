//go:build windows

package main

import (
	"syscall"
	"testing"
)

// The supervisor must start detached from the launcher's console so
// closing that console cannot kill it mid-task (see
// detach_windows.go).
func TestDetachAttrDetachedProcess(t *testing.T) {
	attr := detachAttr()
	if attr == nil {
		t.Fatal("detachAttr() = nil on windows, want detached attributes")
	}
	if attr.CreationFlags&detachedProcess == 0 {
		t.Errorf("CreationFlags = %#x, want DETACHED_PROCESS (%#x) set", attr.CreationFlags, detachedProcess)
	}
	if attr.CreationFlags&syscall.CREATE_NEW_PROCESS_GROUP == 0 {
		t.Errorf("CreationFlags = %#x, want CREATE_NEW_PROCESS_GROUP set", attr.CreationFlags)
	}
}
