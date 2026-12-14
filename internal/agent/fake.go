package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// FakeName is the adapter name of the scripted fake agent, which is the CLI
// default and is registered by the CLI rather than by BuiltinAdapters because
// it needs a script.
const FakeName = "fake"

// Fake is a scripted agent used by tests and by the CLI demo. It runs the same
// binary with a hidden subcommand that follows a JSON script, so task creation
// exercises a real process, real files and real exit codes.
type Fake struct {
	// BinaryPath is the executable to run. It defaults to the current process.
	BinaryPath string
	// ArgPrefix is placed before the script flag. It defaults to
	// ["__fake-agent"].
	ArgPrefix []string
	// Script is the program the fake agent follows.
	Script Script
	// ResumeFunc, when set, scripts Resume: it receives the session ID and
	// returns the resume arguments and whether resume is supported. Nil
	// (the default) means resume is unsupported, as before.
	ResumeFunc func(sessionID string) ([]string, bool)
}

// Name implements Agent.
func (f *Fake) Name() string { return FakeName }

// Detect implements Agent.
func (f *Fake) Detect(_ context.Context) (DetectInfo, error) {
	path, err := f.binaryPath()
	if err != nil {
		return DetectInfo{Name: FakeName, Found: false}, nil
	}
	_, statErr := os.Stat(path)
	return DetectInfo{
		Name:    FakeName,
		Found:   statErr == nil,
		Version: "scripted",
		Path:    path,
		Launch:  true,
		Attach:  true,
	}, nil
}

// BuildCommand implements Agent. It writes the script to a temporary directory
// and asks the same binary to run it in the task worktree.
func (f *Fake) BuildCommand(_ context.Context, req Request) (Command, error) {
	path, err := f.binaryPath()
	if err != nil {
		return Command{}, err
	}
	dir, err := os.MkdirTemp("", "antakarsa-agent-")
	if err != nil {
		return Command{}, fmt.Errorf("create agent script directory: %w", err)
	}
	scriptPath := filepath.Join(dir, "script.json")
	data, err := json.Marshal(f.Script)
	if err != nil {
		_ = os.RemoveAll(dir)
		return Command{}, fmt.Errorf("encode fake agent script: %w", err)
	}
	if err := os.WriteFile(scriptPath, data, 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return Command{}, fmt.Errorf("write fake agent script: %w", err)
	}

	prefix := f.ArgPrefix
	if prefix == nil {
		prefix = []string{"__fake-agent"}
	}
	args := append(append([]string{}, prefix...), "--script", scriptPath)

	return Command{
		Path: path,
		Args: args,
		Dir:  req.WorkDir,
		Env:  append(os.Environ(), "ANTAKARSA_FAKE=1"),
		Cleanup: func() error {
			return os.RemoveAll(dir)
		},
	}, nil
}

func (f *Fake) binaryPath() (string, error) {
	if f.BinaryPath != "" {
		return f.BinaryPath, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate current executable: %w", err)
	}
	return exe, nil
}

// ParseEvent implements Agent. A non-JSON line is kept as a raw event so output
// from an unexpected agent is never silently dropped.
func (f *Fake) ParseEvent(line []byte) (Event, bool) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return Event{}, false
	}
	var ev Event
	if err := json.Unmarshal(trimmed, &ev); err != nil {
		return Event{Type: "raw", Message: string(trimmed)}, true
	}
	if ev.Type == "" {
		ev.Type = "raw"
	}
	return ev, true
}

// Resume implements Agent. Without a ResumeFunc the fake agent has no
// resumable sessions.
func (f *Fake) Resume(sessionID string) ([]string, bool) {
	if f.ResumeFunc != nil {
		return f.ResumeFunc(sessionID)
	}
	return nil, false
}

// SandboxProfile implements Agent.
func (f *Fake) SandboxProfile() Profile { return Profile{} }

// RunScriptFile decodes and runs a script file. It is what the hidden CLI
// subcommand calls.
func RunScriptFile(path, workDir string, stdout, stderr io.Writer) int {
	f, err := os.Open(path)
	if err != nil {
		fmt.Fprintf(stderr, "fake agent: open script: %v\n", err)
		return 2
	}
	defer f.Close()

	script, err := DecodeScript(f)
	if err != nil {
		fmt.Fprintf(stderr, "fake agent: %v\n", err)
		return 2
	}
	return RunScript(script, workDir, stdout, stderr)
}
