//go:build windows

package procutil

import (
	"os/exec"
	"syscall"
	"testing"
)

// createNoWindowFlag is CREATE_NO_WINDOW, asserted as a literal so a
// wrong constant in the implementation cannot pass against itself.
const createNoWindowFlag = 0x08000000

// A console child of a parent with no console must not allocate a
// visible window, so HideWindow sets CREATE_NO_WINDOW.
func TestHideWindowSetsCreateNoWindow(t *testing.T) {
	cmd := exec.Command("antakarsa")
	if cmd.SysProcAttr != nil {
		t.Fatalf("fresh cmd SysProcAttr = %+v, want nil", cmd.SysProcAttr)
	}
	HideWindow(cmd)
	if cmd.SysProcAttr == nil {
		t.Fatal("HideWindow left SysProcAttr nil on windows, want CREATE_NO_WINDOW attributes")
	}
	if cmd.SysProcAttr.CreationFlags&createNoWindowFlag == 0 {
		t.Errorf("CreationFlags = %#x, want CREATE_NO_WINDOW (%#x) set",
			cmd.SysProcAttr.CreationFlags, createNoWindowFlag)
	}
}

// HideWindow must not clobber attributes a caller already set.
func TestHideWindowPreservesExistingFlags(t *testing.T) {
	cmd := exec.Command("antakarsa")
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
	HideWindow(cmd)
	var want uint32 = syscall.CREATE_NEW_PROCESS_GROUP | createNoWindowFlag
	if cmd.SysProcAttr.CreationFlags != want {
		t.Errorf("CreationFlags = %#x, want %#x", cmd.SysProcAttr.CreationFlags, want)
	}
}
