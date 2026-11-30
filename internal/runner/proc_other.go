//go:build !unix && !windows

package runner

import (
	"os"
	"os/exec"
)

type processGroup struct {
	pid int
}

func newProcessGroup() *processGroup { return &processGroup{} }

func (g *processGroup) beforeStart(cmd *exec.Cmd) {}

func (g *processGroup) afterStart(pid int) error {
	g.pid = pid
	return nil
}

func (g *processGroup) kill() error {
	if g.pid == 0 {
		return nil
	}
	p, err := os.FindProcess(g.pid)
	if err != nil {
		return err
	}
	return p.Kill()
}

func (g *processGroup) close() error { return nil }
