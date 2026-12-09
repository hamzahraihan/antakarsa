package runner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/agent"
)

// TestHelperProcess is not a real test. It becomes the child process the runner
// tests start, selected by -test.run=TestHelperProcess and HELPER_MODE.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		return
	}
	switch os.Getenv("HELPER_MODE") {
	case "echo":
		fmt.Println(`{"type":"log","message":"hello"}`)
		fmt.Fprintln(os.Stderr, "warn")
		os.Exit(0)
	case "fail":
		fmt.Fprintln(os.Stderr, "boom")
		os.Exit(3)
	case "violation":
		fmt.Println(`{"type":"log","message":"before"}`)
		fmt.Println(`{"op":"write","path":"/outside/file","reason":"blocked by stand-in sandbox"}`)
		fmt.Println(`{"type":"log","message":"after"}`)
		os.Exit(0)
	case "hang":
		time.Sleep(30 * time.Second)
		os.Exit(0)
	case "spawn":
		child := exec.Command(os.Args[0], "-test.run=TestHelperProcess", "--")
		child.Env = append(os.Environ(), "GO_WANT_HELPER_PROCESS=1", "HELPER_MODE=hang")
		child.Stdout = os.Stdout
		child.Stderr = os.Stderr
		if err := child.Start(); err != nil {
			fmt.Fprintf(os.Stderr, "spawn: %v\n", err)
			os.Exit(2)
		}
		fmt.Printf("grandchild=%d\n", child.Process.Pid)
		time.Sleep(30 * time.Second)
		os.Exit(0)
	case "spawn-exit":
		child := exec.Command(os.Args[0], "-test.run=TestHelperProcess", "--")
		child.Env = append(os.Environ(), "GO_WANT_HELPER_PROCESS=1", "HELPER_MODE=hang")
		child.Stdout = os.Stdout
		child.Stderr = os.Stderr
		if err := child.Start(); err != nil {
			fmt.Fprintf(os.Stderr, "spawn: %v\n", err)
			os.Exit(2)
		}
		fmt.Printf("grandchild=%d\n", child.Process.Pid)
		os.Exit(0)
	}
	os.Exit(0)
}

func helperCommand(mode string) agent.Command {
	return agent.Command{
		Path: os.Args[0],
		Args: []string{"-test.run=TestHelperProcess", "--"},
		Env:  append(os.Environ(), "GO_WANT_HELPER_PROCESS=1", "HELPER_MODE="+mode),
		Dir:  os.TempDir(),
	}
}

type lineRecord struct {
	stream Stream
	text   string
}

func TestDirectEcho(t *testing.T) {
	var mu sync.Mutex
	var lines []lineRecord
	var startedPID int

	res, err := (Direct{}).Run(context.Background(), helperCommand("echo"), Hooks{
		OnStart: func(pid int) { startedPID = pid },
		OnLine: func(stream Stream, line []byte) {
			mu.Lock()
			lines = append(lines, lineRecord{stream: stream, text: string(line)})
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.Success() {
		t.Fatalf("result = %+v, want success", res)
	}
	if res.PID == 0 || startedPID != res.PID {
		t.Errorf("PID = %d, OnStart pid = %d", res.PID, startedPID)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(lines) != 2 {
		t.Fatalf("lines = %+v, want 2", lines)
	}
	var sawStdout, sawStderr bool
	for _, l := range lines {
		if l.stream == StreamStdout && strings.Contains(l.text, `"hello"`) {
			sawStdout = true
		}
		if l.stream == StreamStderr && l.text == "warn" {
			sawStderr = true
		}
	}
	if !sawStdout || !sawStderr {
		t.Errorf("stdout=%v stderr=%v, lines=%+v", sawStdout, sawStderr, lines)
	}
}

func TestDirectNonZeroExit(t *testing.T) {
	res, err := (Direct{}).Run(context.Background(), helperCommand("fail"), Hooks{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Success() {
		t.Fatal("non-zero exit reported as success")
	}
	if res.ExitCode != 3 {
		t.Errorf("ExitCode = %d, want 3", res.ExitCode)
	}
	if res.WaitErr == nil {
		t.Error("WaitErr is nil for a non-zero exit")
	}
	if res.TimedOut || res.Canceled {
		t.Errorf("unexpected timeout/cancel: %+v", res)
	}
}

func TestDirectTimeoutKillsProcess(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	start := time.Now()
	res, err := (Direct{}).Run(ctx, helperCommand("hang"), Hooks{})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.TimedOut {
		t.Fatalf("result = %+v, want TimedOut", res)
	}
	if elapsed > 10*time.Second {
		t.Fatalf("timeout took %s, process was not killed promptly", elapsed)
	}
}

func TestDirectCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	res, err := (Direct{}).Run(ctx, helperCommand("hang"), Hooks{
		OnStart: func(int) {
			close(started)
			cancel()
		},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	select {
	case <-started:
	default:
		t.Fatal("OnStart was never called")
	}
	if !res.Canceled {
		t.Fatalf("result = %+v, want Canceled", res)
	}
}

func TestDirectStartFailure(t *testing.T) {
	_, err := (Direct{}).Run(context.Background(), agent.Command{
		Path: "definitely-not-a-real-binary-xyz",
	}, Hooks{})
	if err == nil {
		t.Fatal("starting a missing binary should fail")
	}
}

func TestDirectKillsGrandchildren(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()

	var mu sync.Mutex
	var sawGrandchild bool
	start := time.Now()
	res, err := (Direct{}).Run(ctx, helperCommand("spawn"), Hooks{
		OnLine: func(_ Stream, line []byte) {
			if strings.HasPrefix(string(line), "grandchild=") {
				mu.Lock()
				sawGrandchild = true
				mu.Unlock()
			}
		},
	})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.TimedOut {
		t.Fatalf("result = %+v, want TimedOut", res)
	}
	mu.Lock()
	got := sawGrandchild
	mu.Unlock()
	if !got {
		t.Error("grandchild PID line was never captured")
	}
	// If only the direct child were killed, the grandchild would hold the pipe
	// open until WaitDelay (5s). Returning well before that proves the whole
	// group was killed.
	if elapsed > 4*time.Second {
		t.Fatalf("Run took %s; the grandchild was not killed with the group", elapsed)
	}
}

// TestDirectChildExitGrandchildHoldsPipe pins the settling rule for a
// child that exits while a grandchild keeps stdout/stderr open: Run
// must settle from the child's exit code within the drain bound
// instead of waiting for the grandchild to release the pipes. (The
// 2026-12-09 demo hang initially looked like this shape, but turned
// out to be the supervisor dying with its launching session; the
// bounded drain stays as defence in depth — StdoutPipe's contract
// warns that Wait may close the pipes, so EOF after Wait is
// best-effort, never a precondition for settling.)
func TestDirectChildExitGrandchildHoldsPipe(t *testing.T) {
	var mu sync.Mutex
	grandchildPID := 0
	start := time.Now()
	res, err := (Direct{}).Run(context.Background(), helperCommand("spawn-exit"), Hooks{
		OnLine: func(_ Stream, line []byte) {
			if strings.HasPrefix(string(line), "grandchild=") {
				var pid int
				if _, err := fmt.Sscanf(string(line), "grandchild=%d", &pid); err == nil {
					mu.Lock()
					grandchildPID = pid
					mu.Unlock()
				}
			}
		},
	})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.Success() {
		t.Fatalf("result = %+v, want clean success from the child's exit 0", res)
	}
	// Run must not wait out the grandchild's 30s sleep. The drain
	// bound is waitDelay (5s); allow generous slack.
	if elapsed > 15*time.Second {
		t.Fatalf("Run took %s; pipe drain was not bounded", elapsed)
	}
	mu.Lock()
	pid := grandchildPID
	mu.Unlock()
	if pid > 0 {
		if p, err := os.FindProcess(pid); err == nil {
			_ = p.Kill() // best effort; the drain-expiry group kill usually got it
		}
	}
}
