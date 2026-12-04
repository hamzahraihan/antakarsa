// Package runner decides how an agent process starts. The Direct runner starts
// the process directly; core code must not assume which runner is in use.
package runner

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/agent"
)

// Stream names the pipe an output line came from.
type Stream string

const (
	// StreamStdout is the child's standard output.
	StreamStdout Stream = "stdout"
	// StreamStderr is the child's standard error.
	StreamStderr Stream = "stderr"
)

// waitDelay bounds how long Wait waits for output pipes after the context is
// done, so a grandchild holding a pipe cannot hang the task forever.
const waitDelay = 5 * time.Second

// Hooks receive lifecycle callbacks while the process runs. Both are optional.
type Hooks struct {
	// OnStart is called with the child's PID right after a successful start.
	OnStart func(pid int)
	// OnLine is called for each complete output line, without its terminator.
	OnLine func(stream Stream, line []byte)
}

// Result describes how a process ended.
type Result struct {
	PID      int
	ExitCode int
	TimedOut bool
	Canceled bool
	WaitErr  error
	Duration time.Duration
	// Violations holds machine-readable actions the sandbox blocked. It is
	// empty for runners without a sandbox.
	Violations []Violation
}

// Success reports a clean exit that was neither timed out nor canceled.
func (r Result) Success() bool {
	return r.ExitCode == 0 && !r.TimedOut && !r.Canceled
}

// Runner starts an agent process and waits for it.
type Runner interface {
	Name() string
	Run(ctx context.Context, cmd agent.Command, hooks Hooks) (Result, error)
}

// Direct starts the agent process directly, in its own process group, and kills
// the whole group on cancel or timeout.
type Direct struct{}

// RefusingRunner is a runner that fails every launch with a fixed reason.
// A host that asked for a sandbox and cannot satisfy it (a missing binary,
// an unresolvable spec) refuses the task instead of silently running an
// unconfined child. The failure is a clean error, not a crash, and the
// task row records it so get_status can explain why.
type RefusingRunner struct {
	// Reason is the message Run returns. It should name the missing piece.
	Reason string
}

// Name implements Runner.
func (r RefusingRunner) Name() string { return "refusing" }

// Run implements Runner. It never starts a process.
func (r RefusingRunner) Run(_ context.Context, _ agent.Command, _ Hooks) (Result, error) {
	return Result{}, errors.New(r.Reason)
}

// Name implements Runner.
func (Direct) Name() string { return "direct" }

// Run implements Runner.
func (Direct) Run(ctx context.Context, cmd agent.Command, hooks Hooks) (Result, error) {
	if cmd.Path == "" {
		return Result{}, errors.New("runner: command path is empty")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	c := exec.CommandContext(ctx, cmd.Path, cmd.Args...)
	c.Dir = cmd.Dir
	if cmd.Env != nil {
		c.Env = cmd.Env
	}
	if cmd.Stdin != nil {
		c.Stdin = cmd.Stdin
	}
	if cmd.Cleanup != nil {
		defer func() { _ = cmd.Cleanup() }()
	}

	group := newProcessGroup()
	group.beforeStart(c)

	stdout, err := c.StdoutPipe()
	if err != nil {
		return Result{}, fmt.Errorf("runner: stdout pipe: %w", err)
	}
	stderr, err := c.StderrPipe()
	if err != nil {
		return Result{}, fmt.Errorf("runner: stderr pipe: %w", err)
	}

	start := time.Now()
	// Install cancellation before Start: os/exec starts its watchCtx goroutine
	// in Start and reads Cancel and WaitDelay from it.
	c.Cancel = func() error {
		return group.kill()
	}
	c.WaitDelay = waitDelay
	if err := c.Start(); err != nil {
		return Result{}, fmt.Errorf("runner: start %s: %w", cmd.Path, err)
	}
	pid := c.Process.Pid
	if err := group.afterStart(pid); err != nil {
		_ = c.Process.Kill()
		_ = c.Wait()
		return Result{PID: pid}, fmt.Errorf("runner: attach process group: %w", err)
	}
	defer func() { _ = group.close() }()

	if hooks.OnStart != nil {
		hooks.OnStart(pid)
	}

	done := make(chan struct{}, 2)
	go func() {
		streamLines(stdout, StreamStdout, hooks.OnLine)
		done <- struct{}{}
	}()
	go func() {
		streamLines(stderr, StreamStderr, hooks.OnLine)
		done <- struct{}{}
	}()

	waitErr := c.Wait()
	<-done
	<-done

	res := Result{
		PID:      pid,
		Duration: time.Since(start),
		WaitErr:  waitErr,
	}
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
		} else {
			res.ExitCode = -1
		}
	}
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		res.TimedOut = true
	case errors.Is(ctx.Err(), context.Canceled):
		res.Canceled = true
	}
	return res, nil
}

// streamLines reads complete lines from r and passes them to onLine. The final
// partial line, if any, is delivered when the pipe closes.
func streamLines(r io.Reader, stream Stream, onLine func(Stream, []byte)) {
	if onLine == nil {
		_, _ = io.Copy(io.Discard, r)
		return
	}
	br := bufio.NewReaderSize(r, 64*1024)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			line = trimLineEnding(line)
			onLine(stream, line)
		}
		if err != nil {
			return
		}
	}
}

func trimLineEnding(line []byte) []byte {
	for len(line) > 0 && (line[len(line)-1] == '\n' || line[len(line)-1] == '\r') {
		line = line[:len(line)-1]
	}
	return line
}
