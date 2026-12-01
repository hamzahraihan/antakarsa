package contract

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

func TestVersionConstantsAreNonEmpty(t *testing.T) {
	if BinaryVersion == "" {
		t.Fatal("BinaryVersion must not be empty")
	}
	if ContractVersion == "" {
		t.Fatal("ContractVersion must not be empty")
	}
}

func TestModeValid(t *testing.T) {
	for _, m := range []Mode{ModeLaunch, ModeAttach} {
		if !m.Valid() {
			t.Errorf("mode %q should be valid", m)
		}
	}
	for _, m := range []Mode{"", "Launch", "sandbox", "launch "} {
		if m.Valid() {
			t.Errorf("mode %q should be invalid", m)
		}
	}
}

func TestTaskStatusTerminal(t *testing.T) {
	terminal := []TaskStatus{StatusCompleted, StatusFailed, StatusTimedOut, StatusKilled, StatusMerged}
	for _, s := range terminal {
		if !s.Terminal() {
			t.Errorf("status %q should be terminal", s)
		}
	}
	active := []TaskStatus{StatusAttached, StatusRunning, StatusConflicted}
	for _, s := range active {
		if s.Terminal() {
			t.Errorf("status %q should not be terminal", s)
		}
	}
}

func TestSentinelErrorsSurviveWrapping(t *testing.T) {
	cases := []struct {
		sentinel error
		code     int
	}{
		{ErrInvalidInput, ExitUsage},
		{ErrConflict, ExitConflict},
		{ErrChecksFailed, ExitChecksFailed},
		{ErrNotFound, ExitError},
		{ErrNeedsConfirmation, ExitError},
	}
	for _, tc := range cases {
		wrapped := Wrap(tc.sentinel, "task %q failed", "t-1")
		if !errors.Is(wrapped, tc.sentinel) {
			t.Errorf("errors.Is(%v, %v) = false, want true", wrapped, tc.sentinel)
		}
		if got := ExitCodeFor(wrapped); got != tc.code {
			t.Errorf("ExitCodeFor(%v) = %d, want %d", wrapped, got, tc.code)
		}
	}
	if got := ExitCodeFor(nil); got != ExitOK {
		t.Errorf("ExitCodeFor(nil) = %d, want %d", got, ExitOK)
	}
}

func TestWrapNilSentinelIsNil(t *testing.T) {
	if err := Wrap(nil, "should not appear"); err != nil {
		t.Fatalf("Wrap(nil) = %v, want nil", err)
	}
}

func TestCreateTaskResultJSONShape(t *testing.T) {
	pid := 4242
	timeout := 30.0
	raw, err := json.Marshal(CreateTaskResult{
		TaskID:       "t-1",
		WorktreePath: ".ak/worktree-demo",
		Branch:       "ak/demo",
		RepoRoot:     "/repo",
		Mode:         ModeLaunch,
		Status:       StatusRunning,
		PID:          &pid,
		Timeout:      &timeout,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	want := []string{
		"task_id", "worktree_path", "branch", "repo_root",
		"mode", "status", "pid", "timeout", "gitignore_warning",
	}
	for _, key := range want {
		if _, ok := got[key]; !ok {
			t.Errorf("create_task result missing key %q; got %v", key, got)
		}
	}
	if got["task_id"] != "t-1" {
		t.Errorf("task_id = %v, want t-1", got["task_id"])
	}
	if got["gitignore_warning"] != nil {
		t.Errorf("gitignore_warning = %v, want null", got["gitignore_warning"])
	}
}

func TestAttachResultHasNoPIDOrTimeout(t *testing.T) {
	raw, err := json.Marshal(CreateTaskResult{
		TaskID:       "t-2",
		WorktreePath: ".ak/worktree-demo",
		Branch:       "ak/demo",
		RepoRoot:     "/repo",
		Mode:         ModeAttach,
		Status:       StatusAttached,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got["pid"] != nil {
		t.Errorf("attach pid = %v, want null", got["pid"])
	}
	if got["timeout"] != nil {
		t.Errorf("attach timeout = %v, want null", got["timeout"])
	}
	if got["status"] != string(StatusAttached) {
		t.Errorf("attach status = %v, want attached", got["status"])
	}
}

func TestEnvelopeShape(t *testing.T) {
	raw, err := json.Marshal(Envelope{OK: false, Error: fmt.Sprintf("%v", ErrNotFound)})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got["ok"] != false {
		t.Errorf("ok = %v, want false", got["ok"])
	}
	if got["error"] != "task not found" {
		t.Errorf("error = %v, want task not found", got["error"])
	}
}

func TestVersionResultShape(t *testing.T) {
	raw, err := json.Marshal(VersionResult{
		BinaryVersion:   BinaryVersion,
		ContractVersion: ContractVersion,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got["binary_version"] != BinaryVersion {
		t.Errorf("binary_version = %v, want %s", got["binary_version"], BinaryVersion)
	}
	if got["contract_version"] != ContractVersion {
		t.Errorf("contract_version = %v, want %s", got["contract_version"], ContractVersion)
	}
}

func FuzzToolArgs(f *testing.F) {
	for _, seed := range []string{
		`{"name":"issue-42","prompt":"ulw add auth","mode":"launch"}`,
		`{"task_ids":["t_1","t_2"],"timeout":30}`,
		`{"task_id":"t_1","confirm":true,"force":true}`,
		`{"name":"","prompt":"","mode":"launch","timeout":-1}`,
		`{"name":"x","prompt":"x","mode":"sandbox"}`,
		`{}`,
		`null`,
		`[]`,
		`{"timeout":1e309}`,
		`{"name":"\\u0000","prompt":"\\ud800"}`,
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, payload string) {
		var create CreateTaskArgs
		if err := json.Unmarshal([]byte(payload), &create); err != nil {
			return
		}
		var wait WaitArgs
		if err := json.Unmarshal([]byte(payload), &wait); err != nil {
			return
		}
		var merge MergeTaskArgs
		if err := json.Unmarshal([]byte(payload), &merge); err != nil {
			return
		}
		var kill KillTaskArgs
		if err := json.Unmarshal([]byte(payload), &kill); err != nil {
			return
		}
	})
}

func TestWrapErrKeepsCauseAndSentinel(t *testing.T) {
	cause := errors.New("adapter said no")
	err := WrapErr(ErrUnsupported, cause, "agent configuration rejected")
	if !errors.Is(err, cause) {
		t.Fatalf("cause is not reachable: %v", err)
	}
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("sentinel is not reachable: %v", err)
	}
	if ExitCodeFor(err) != ExitError {
		t.Fatalf("exit code = %d, want %d", ExitCodeFor(err), ExitError)
	}
	if got := WrapErr(ErrUnsupported, nil, "no cause"); !errors.Is(got, ErrUnsupported) {
		t.Fatalf("nil cause lost the sentinel: %v", got)
	}
}
