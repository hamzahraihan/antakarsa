//go:build unix

package runner

import (
	"errors"
	"os/exec"
	"sync"
	"syscall"
)

type processGroup struct {
	mu  sync.Mutex
	pid int
}

func newProcessGroup() *processGroup { return &processGroup{} }

func (g *processGroup) beforeStart(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func (g *processGroup) afterStart(pid int) error {
	g.mu.Lock()
	g.pid = pid
	g.mu.Unlock()
	return nil
}

func (g *processGroup) kill() error {
	g.mu.Lock()
	pid := g.pid
	g.mu.Unlock()
	if pid == 0 {
		return nil
	}
	err := syscall.Kill(-pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}

func (g *processGroup) close() error { return nil }
