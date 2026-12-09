//go:build unix

package main

import "testing"

// The supervisor must start in its own session so a launcher-session
// teardown cannot kill it mid-task (see detach_unix.go).
func TestDetachAttrSetsid(t *testing.T) {
	attr := detachAttr()
	if attr == nil {
		t.Fatal("detachAttr() = nil on unix, want Setsid attributes")
	}
	if !attr.Setsid {
		t.Errorf("detachAttr().Setsid = false, want true")
	}
}
