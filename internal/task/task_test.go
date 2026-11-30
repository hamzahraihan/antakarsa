package task

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/hamzahraihan/antakarsa/internal/agent"
	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/git"
	"github.com/hamzahraihan/antakarsa/internal/runner"
	"github.com/hamzahraihan/antakarsa/internal/store"
)

func newTestRepo(t *testing.T) (string, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-b", "main")
	run("config", "user.name", "Antakarsa Test")
	run("config", "user.email", "test@antakarsa.invalid")
	run("config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("initial\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "README.md")
	run("commit", "-m", "initial")

	st, err := store.Open(context.Background(), filepath.Join(dir, ".ak", "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return dir, st
}

func testService(dir string, st *store.Store, cfg Config) *Service {
	return New(dir, st, git.New(dir), &agent.Fake{}, runner.Direct{}, cfg)
}

func TestCreateStoresPromptVerbatim(t *testing.T) {
	dir, st := newTestRepo(t)
	prompt := "use antakarsa, ulw add auth\n  preserve indentation and 'quotes' exactly\n"

	var supervised string
	svc := testService(dir, st, Config{
		LaunchSupervisor: func(id string) error {
			supervised = id
			return nil
		},
	})
	res, err := svc.Create(context.Background(), contract.CreateTaskArgs{
		Name: "issue-42", Prompt: prompt, Mode: contract.ModeLaunch,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if supervised != res.TaskID {
		t.Fatalf("supervisor got %q, want %q", supervised, res.TaskID)
	}
	task, err := st.Get(context.Background(), res.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.Prompt != prompt {
		t.Fatalf("stored prompt = %q, want %q", task.Prompt, prompt)
	}
	if task.Mode != string(contract.ModeLaunch) || task.Status != string(contract.StatusRunning) {
		t.Fatalf("task mode/status = %s/%s, want launch/running", task.Mode, task.Status)
	}
	if _, err := os.Stat(res.WorktreePath); err != nil {
		t.Fatalf("worktree not created: %v", err)
	}
	if res.Branch != "ak/issue-42" {
		t.Fatalf("branch = %q, want ak/issue-42", res.Branch)
	}
}

func TestCreateRefusesRecursion(t *testing.T) {
	dir, st := newTestRepo(t)
	t.Setenv("ANTAKARSA_DEPTH", "1")
	svc := testService(dir, st, Config{})
	_, err := svc.Create(context.Background(), contract.CreateTaskArgs{
		Name: "nested", Prompt: "ulw", Mode: contract.ModeLaunch,
	})
	if !errors.Is(err, contract.ErrRecursion) {
		t.Fatalf("Create error = %v, want ErrRecursion", err)
	}
}

func TestCreateEnforcesConcurrencyCap(t *testing.T) {
	dir, st := newTestRepo(t)
	svc := testService(dir, st, Config{
		MaxConcurrent:    1,
		LaunchSupervisor: func(string) error { return nil },
	})
	if _, err := svc.Create(context.Background(), contract.CreateTaskArgs{
		Name: "first", Prompt: "one", Mode: contract.ModeLaunch,
	}); err != nil {
		t.Fatalf("first Create: %v", err)
	}
	if _, err := svc.Create(context.Background(), contract.CreateTaskArgs{
		Name: "second", Prompt: "two", Mode: contract.ModeLaunch,
	}); !errors.Is(err, contract.ErrMaxTasks) {
		t.Fatalf("second Create error = %v, want ErrMaxTasks", err)
	}
}

func TestMergeRefusesWithoutConfirmation(t *testing.T) {
	dir, st := newTestRepo(t)
	svc := testService(dir, st, Config{})
	_, err := svc.Merge(context.Background(), contract.MergeTaskArgs{TaskID: "t_missing"})
	if !errors.Is(err, contract.ErrNeedsConfirmation) {
		t.Fatalf("Merge error = %v, want ErrNeedsConfirmation", err)
	}
}

func TestKillRefusesWithoutConfirmation(t *testing.T) {
	dir, st := newTestRepo(t)
	svc := testService(dir, st, Config{})
	_, err := svc.Kill(context.Background(), contract.KillTaskArgs{TaskID: "t_missing"})
	if !errors.Is(err, contract.ErrNeedsConfirmation) {
		t.Fatalf("Kill error = %v, want ErrNeedsConfirmation", err)
	}
}
