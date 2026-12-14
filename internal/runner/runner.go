// Package runner decides how an agent process starts. The Direct runner starts
// the process directly; core code must not assume which runner is in use.
package runner

import (
	"bytes"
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

// waitDelay bounds how long os/exec waits for its output copying after the
// process exits or the context is done. It is what settles a task whose child
// exited but left a grandchild holding the pipes: the exit code is already
// known, so pipe EOF is best-effort, never mandatory.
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

	// Hand os/exec writers rather than pipes: Wait then waits for its copy
	// goroutines (bounded by WaitDelay) instead of closing the pipes the line
	// readers are still draining, so a slow consumer cannot lose the tail.
	c.Stdout = &lineWriter{stream: StreamStdout, onLine: hooks.OnLine}
	c.Stderr = &lineWriter{stream: StreamStderr, onLine: hooks.OnLine}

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

	waitErr := c.Wait()
	// If the child exited but something else held its pipes open (a
	// grandchild), Wait reports ErrWaitDelay after closing them. The exit
	// status is still known, and the held pipe is not a task failure: kill
	// the leftover group and keep the real outcome.
	if errors.Is(waitErr, exec.ErrWaitDelay) {
		_ = group.kill()
		waitErr = nil
	}

	res := Result{
		PID:      pid,
		Duration: time.Since(start),
		WaitErr:  waitErr,
	}
	if c.ProcessState != nil {
		res.ExitCode = c.ProcessState.ExitCode()
	} else if waitErr != nil {
		res.ExitCode = -1
	}
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		res.TimedOut = true
	case errors.Is(ctx.Err(), context.Canceled):
		res.Canceled = true
	}
	return res, nil
}

// maxLineBytes bounds one output line held in memory. A longer line is
// delivered truncated, with a marker, and the rest of it is discarded, so a
// child that never emits a newline cannot grow the reader without bound.
const maxLineBytes = 256 << 10

// lineTruncatedMarker ends a line that was cut at maxLineBytes.
const lineTruncatedMarker = " ...[line truncated]"

// lineWriter splits a child's output into lines for onLine. It holds at most
// maxLineBytes of one line: a longer line is delivered truncated, with a
// marker, and the rest of it is discarded, so a child that never emits a
// newline cannot grow memory without bound. The slice passed to onLine is only
// valid during the call; onLine must copy it to keep it.
type lineWriter struct {
	stream    Stream
	onLine    func(Stream, []byte)
	line      []byte
	truncated bool
}

// Write implements io.Writer for os/exec's output copying.
func (w *lineWriter) Write(p []byte) (int, error) {
	total := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			w.append(p)
			break
		}
		w.append(p[:i])
		w.deliver()
		p = p[i+1:]
	}
	return total, nil
}

func (w *lineWriter) append(chunk []byte) {
	if w.truncated {
		return
	}
	remaining := maxLineBytes - len(w.line)
	if len(chunk) > remaining {
		w.line = append(w.line, chunk[:remaining]...)
		w.truncated = true
		return
	}
	w.line = append(w.line, chunk...)
}

func (w *lineWriter) deliver() {
	out := trimLineEnding(w.line)
	if w.truncated {
		out = append(out, lineTruncatedMarker...)
	}
	if w.onLine != nil {
		w.onLine(w.stream, out)
	}
	w.line = w.line[:0]
	w.truncated = false
}

// flush delivers a final line that had no terminator, if there is one.
func (w *lineWriter) flush() {
	if len(w.line) > 0 || w.truncated {
		w.deliver()
	}
}

// streamLines reads lines from r and passes them to onLine. The final partial
// line, if any, is delivered at EOF.
func streamLines(r io.Reader, stream Stream, onLine func(Stream, []byte)) {
	w := &lineWriter{stream: stream, onLine: onLine}
	_, _ = io.Copy(w, r)
	w.flush()
}

func trimLineEnding(line []byte) []byte {
	for len(line) > 0 && (line[len(line)-1] == '\n' || line[len(line)-1] == '\r') {
		line = line[:len(line)-1]
	}
	return line
}
