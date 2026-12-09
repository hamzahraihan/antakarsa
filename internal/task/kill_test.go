package task

import (
	"os"
	"os/exec"
	"testing"
)

// TestKillProcessGroupAlreadyDead pins the kill-task rescue path: a task
// whose child already exited (ESRCH on unix, taskkill exit 128 on
// windows) must kill cleanly so Kill can still record the killed status
// instead of erroring out and leaving the task running forever.
func TestKillProcessGroupAlreadyDead(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start short-lived process: %v", err)
	}
	pid := cmd.Process.Pid
	if err := cmd.Wait(); err != nil {
		t.Fatalf("wait short-lived process: %v", err)
	}
	if err := killProcessGroup(pid); err != nil {
		t.Fatalf("killProcessGroup(dead pid %d) = %v, want nil (already gone)", pid, err)
	}
}
