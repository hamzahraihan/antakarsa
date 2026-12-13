//go:build !windows

package procutil

import (
	"os/exec"
	"testing"
)

// Off Windows there is no console window to hide, so HideWindow must
// leave the command's process attributes untouched.
func TestHideWindowNoopOffWindows(t *testing.T) {
	cmd := exec.Command("antakarsa")
	HideWindow(cmd)
	if cmd.SysProcAttr != nil {
		t.Errorf("HideWindow set SysProcAttr = %+v off windows, want nil", cmd.SysProcAttr)
	}
}
