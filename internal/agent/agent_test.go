package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFakeParseEvent(t *testing.T) {
	f := &Fake{}

	ev, ok := f.ParseEvent([]byte(`{"type":"log","message":"hello"}`))
	if !ok {
		t.Fatal("valid JSON line was ignored")
	}
	if ev.Type != "log" || ev.Message != "hello" {
		t.Errorf("event = %+v", ev)
	}

	ev, ok = f.ParseEvent([]byte(`not json`))
	if !ok {
		t.Fatal("non-JSON line was ignored")
	}
	if ev.Type != "raw" || ev.Message != "not json" {
		t.Errorf("raw event = %+v", ev)
	}

	ev, ok = f.ParseEvent([]byte(`{"message":"no type"}`))
	if !ok || ev.Type != "raw" {
		t.Errorf("missing type should become raw, got %+v ok=%v", ev, ok)
	}

	if _, ok := f.ParseEvent([]byte("   \r\n")); ok {
		t.Error("blank line should be ignored")
	}
}

func TestRunScriptWritesFilesAndEvents(t *testing.T) {
	work := t.TempDir()
	script := Script{
		Files: []FileOp{
			{Path: "src/app.go", Content: "package main\n"},
			{Path: "README.md", Content: "changed\n"},
		},
		Events: []Event{
			{Type: "log", Message: "starting"},
			{Type: "done", Message: "finished", SessionID: "sess_1"},
		},
	}
	var stdout, stderr bytes.Buffer
	code := RunScript(script, work, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit code = %d, stderr = %s", code, stderr.String())
	}

	data, err := os.ReadFile(filepath.Join(work, "src", "app.go"))
	if err != nil {
		t.Fatalf("read written file: %v", err)
	}
	if string(data) != "package main\n" {
		t.Errorf("file content = %q", data)
	}

	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("event lines = %d, want 2 (%q)", len(lines), stdout.String())
	}
	var last Event
	if err := json.Unmarshal([]byte(lines[1]), &last); err != nil {
		t.Fatalf("decode event: %v", err)
	}
	if last.Type != "done" || last.SessionID != "sess_1" {
		t.Errorf("last event = %+v", last)
	}
}

func TestRunScriptRejectsEscapingPath(t *testing.T) {
	work := t.TempDir()
	script := Script{Files: []FileOp{{Path: "../escape.txt", Content: "bad"}}}
	var stdout, stderr bytes.Buffer
	code := RunScript(script, work, &stdout, &stderr)
	if code == 0 {
		t.Fatal("escaping path should fail")
	}
	if !strings.Contains(stderr.String(), "escapes") {
		t.Errorf("stderr = %q, want escape message", stderr.String())
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(work), "escape.txt")); err == nil {
		t.Fatal("file was written outside the workdir")
	}
}

func TestRunScriptExitCodeAndStderr(t *testing.T) {
	work := t.TempDir()
	script := Script{ExitCode: 3, Stderr: "boom\n"}
	var stdout, stderr bytes.Buffer
	code := RunScript(script, work, &stdout, &stderr)
	if code != 3 {
		t.Errorf("exit code = %d, want 3", code)
	}
	if stderr.String() != "boom\n" {
		t.Errorf("stderr = %q", stderr.String())
	}
}

func TestFakeBuildCommandWritesScriptAndCleansUp(t *testing.T) {
	ctx := context.Background()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	f := &Fake{
		BinaryPath: exe,
		Script:     Script{Files: []FileOp{{Path: "a.txt", Content: "x"}}},
	}
	cmd, err := f.BuildCommand(ctx, Request{WorkDir: t.TempDir(), Prompt: "do it"})
	if err != nil {
		t.Fatalf("BuildCommand: %v", err)
	}
	if cmd.Path != exe {
		t.Errorf("Path = %q, want %q", cmd.Path, exe)
	}
	if len(cmd.Args) < 2 || cmd.Args[0] != "__fake-agent" {
		t.Errorf("Args = %v, want __fake-agent prefix", cmd.Args)
	}
	scriptPath := cmd.Args[len(cmd.Args)-1]
	data, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatalf("read generated script: %v", err)
	}
	var decoded Script
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("decode generated script: %v", err)
	}
	if len(decoded.Files) != 1 || decoded.Files[0].Path != "a.txt" {
		t.Errorf("script files = %+v", decoded.Files)
	}

	if cmd.Cleanup == nil {
		t.Fatal("Cleanup is nil")
	}
	if err := cmd.Cleanup(); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(scriptPath)); !os.IsNotExist(err) {
		t.Errorf("script directory still exists after cleanup")
	}
}

func TestFakeDetect(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	f := &Fake{BinaryPath: exe}
	info, err := f.Detect(context.Background())
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	if !info.Found || info.Name != "fake" || !info.Launch || !info.Attach {
		t.Errorf("DetectInfo = %+v", info)
	}

	missing := &Fake{BinaryPath: filepath.Join(t.TempDir(), "nope")}
	info, err = missing.Detect(context.Background())
	if err != nil {
		t.Fatalf("Detect missing: %v", err)
	}
	if info.Found {
		t.Error("missing binary reported as found")
	}
}

func TestFakeResumeUnsupported(t *testing.T) {
	f := &Fake{}
	if args, ok := f.Resume("sess_1"); ok || args != nil {
		t.Errorf("Resume = %v, %v; want nil, false", args, ok)
	}
}

func FuzzParseEvent(f *testing.F) {
	for _, seed := range []string{`{"type":"message","message":"hello"}`, `not json`, ``, `{"session_id":"s-1"}`, `{"type":"","message":""}`} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, line string) {
		ev, ok := (&Fake{}).ParseEvent([]byte(line))
		if !ok && strings.TrimSpace(line) != "" {
			t.Fatalf("non-empty line was dropped: %q", line)
		}
		if ok && ev.Type == "" {
			t.Fatalf("parsed event has no type: %+v", ev)
		}
	})
}
