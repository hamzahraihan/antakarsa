package task

import (
	"context"
	"errors"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/agent"
	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/git"
	"github.com/hamzahraihan/antakarsa/internal/runner"
	"github.com/hamzahraihan/antakarsa/internal/store"
)

// TestMain makes the test binary act as the fake agent when it is started with
// the hidden subcommand, so Supervise is exercised against a real child process.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "__fake-agent" {
		fs := flag.NewFlagSet("fake-agent", flag.ContinueOnError)
		script := fs.String("script", "", "script path")
		workdir := fs.String("workdir", "", "working directory")
		_ = fs.Parse(os.Args[2:])
		wd := *workdir
		if wd == "" {
			wd, _ = os.Getwd()
		}
		os.Exit(agent.RunScriptFile(*script, wd, os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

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

func TestCreateDefaultsAgentPluginsToInherit(t *testing.T) {
	dir, st := newTestRepo(t)
	svc := testService(dir, st, Config{LaunchSupervisor: func(string) error { return nil }})
	res, err := svc.Create(context.Background(), contract.CreateTaskArgs{
		Name: "inherit", Prompt: "p", Mode: contract.ModeLaunch,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	task, err := st.Get(context.Background(), res.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.AgentPlugins != "inherit" {
		t.Fatalf("stored agent_plugins = %q, want inherit", task.AgentPlugins)
	}
}

func TestCreateRefusesPluginlessAgentBeforeCreatingAWorktree(t *testing.T) {
	dir, st := newTestRepo(t)
	svc := testService(dir, st, Config{LaunchSupervisor: func(string) error { return nil }})
	res, err := svc.Create(context.Background(), contract.CreateTaskArgs{
		Name: "no-plugins", Prompt: "p", Mode: contract.ModeLaunch, AgentPlugins: "none",
	})
	if !errors.Is(err, contract.ErrUnsupported) {
		t.Fatalf("Create error = %v, want ErrUnsupported", err)
	}
	if !strings.Contains(err.Error(), "cannot disable host plugins") {
		t.Fatalf("error = %v, want the adapter to explain the rejection", err)
	}
	if res.TaskID != "" {
		t.Fatalf("Create returned a task despite rejecting the config: %+v", res)
	}
	matches, globErr := filepath.Glob(filepath.Join(dir, ".ak", "worktree-*"))
	if globErr != nil {
		t.Fatal(globErr)
	}
	if len(matches) != 0 {
		t.Fatalf("worktree was created before validation: %v", matches)
	}
}

func TestCreateRejectsUnknownAgentPluginsValue(t *testing.T) {
	dir, st := newTestRepo(t)
	svc := testService(dir, st, Config{LaunchSupervisor: func(string) error { return nil }})
	_, err := svc.Create(context.Background(), contract.CreateTaskArgs{
		Name: "bad-plugins", Prompt: "p", Mode: contract.ModeLaunch, AgentPlugins: "sometimes",
	})
	if !errors.Is(err, contract.ErrInvalidInput) {
		t.Fatalf("Create error = %v, want ErrInvalidInput", err)
	}
}

func TestCreatePersistsPluginsNoneForAdapterThatSupportsIt(t *testing.T) {
	dir, st := newTestRepo(t)
	bin := filepath.Join(t.TempDir(), "agent-bin")
	a, err := agent.NewGeneric(agent.Definition{
		Name:            "genericx",
		Binary:          bin,
		Args:            []string{"{prompt}"},
		PluginsNoneArgs: []string{"--no-plugins"},
	})
	if err != nil {
		t.Fatalf("NewGeneric: %v", err)
	}
	svc := New(dir, st, git.New(dir), a, runner.Direct{}, Config{LaunchSupervisor: func(string) error { return nil }})
	res, err := svc.Create(context.Background(), contract.CreateTaskArgs{
		Name: "pluginless", Prompt: "p", Mode: contract.ModeLaunch, AgentPlugins: "none",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	task, err := st.Get(context.Background(), res.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.AgentPlugins != "none" || task.Agent != "genericx" {
		t.Fatalf("stored agent/agent_plugins = %s/%s, want genericx/none", task.Agent, task.AgentPlugins)
	}
}

// noSupervisor records that a test launches Supervise itself.
func noSupervisor(string) error { return nil }

// launch runs one task to completion synchronously.
func launch(t *testing.T, svc *Service, name string, args contract.CreateTaskArgs) (contract.CreateTaskResult, error) {
	t.Helper()
	args.Name = name
	args.Mode = contract.ModeLaunch
	if args.Timeout == 0 {
		args.Timeout = 20
	}
	res, err := svc.Create(context.Background(), args)
	if err != nil {
		return res, err
	}
	if err := svc.Supervise(context.Background(), res.TaskID); err != nil {
		return res, err
	}
	return res, nil
}

func TestSuperviseRunsFakeAgentAndCommitsOutside(t *testing.T) {
	dir, st := newTestRepo(t)
	fake := &agent.Fake{Script: agent.Script{
		Files:  []agent.FileOp{{Path: "result.txt", Content: "done\n"}},
		Events: []agent.Event{{Type: "log", Message: "working"}},
	}}
	svc := New(dir, st, git.New(dir), fake, runner.Direct{}, Config{LaunchSupervisor: noSupervisor})

	res, err := launch(t, svc, "real-child", contract.CreateTaskArgs{Prompt: "use antakarsa, ulw add auth"})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	task, err := st.Get(context.Background(), res.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != string(contract.StatusCompleted) || task.Outcome != string(contract.OutcomeCleanExit) {
		t.Fatalf("status = %s/%s, want completed/clean_exit", task.Status, task.Outcome)
	}
	if task.PID == nil || task.ExitCode == nil || *task.ExitCode != 0 {
		t.Fatalf("pid/exit = %v/%v, want a real process and exit 0", task.PID, task.ExitCode)
	}
	data, err := os.ReadFile(filepath.Join(task.WorktreePath, "result.txt"))
	if err != nil {
		t.Fatalf("read agent output: %v", err)
	}
	if string(data) != "done\n" {
		t.Fatalf("result.txt = %q", data)
	}
	log := exec.Command("git", "log", "--oneline")
	log.Dir = task.WorktreePath
	out, err := log.CombinedOutput()
	if err != nil {
		t.Fatalf("git log: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "task "+res.TaskID) {
		t.Fatalf("Antakarsa did not commit the agent's changes: %s", out)
	}
}

func TestSuperviseSettlesOnTerminalEventBeforeExit(t *testing.T) {
	dir, st := newTestRepo(t)
	fake := &agent.Fake{Script: agent.Script{
		Events:  []agent.Event{{Type: "done", Message: "finished"}},
		SleepMS: 15000,
	}}
	svc := New(dir, st, git.New(dir), &settlingAgent{Fake: fake, success: "done"}, runner.Direct{}, Config{LaunchSupervisor: noSupervisor})
	start := time.Now()
	res, err := launch(t, svc, "event-settled", contract.CreateTaskArgs{Prompt: "p"})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("run took %v; the terminal event should have settled it early", elapsed)
	}
	task, err := st.Get(context.Background(), res.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != string(contract.StatusCompleted) || task.Outcome != string(contract.OutcomeCleanExit) {
		t.Fatalf("status = %s/%s, want completed/clean_exit", task.Status, task.Outcome)
	}
	if task.ExitCode == nil || *task.ExitCode != 0 {
		t.Fatalf("exit code = %v, want 0 after a success event", task.ExitCode)
	}
}

func TestSuperviseFailureEventFailsWithTheEventMessage(t *testing.T) {
	dir, st := newTestRepo(t)
	fake := &agent.Fake{Script: agent.Script{
		Events:  []agent.Event{{Type: "error", Message: "model refused"}},
		SleepMS: 15000,
	}}
	svc := New(dir, st, git.New(dir), &settlingAgent{Fake: fake, failure: "error"}, runner.Direct{}, Config{LaunchSupervisor: noSupervisor})

	res, err := launch(t, svc, "event-failed", contract.CreateTaskArgs{Prompt: "p"})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	task, err := st.Get(context.Background(), res.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != string(contract.StatusFailed) || task.Outcome != string(contract.OutcomeNonzeroExit) {
		t.Fatalf("status = %s/%s, want failed/nonzero_exit", task.Status, task.Outcome)
	}
	if task.Error == nil || *task.Error != "model refused" {
		t.Fatalf("task error = %v, want the event message", task.Error)
	}
}

func TestSuperviseTimesOutARetryingChild(t *testing.T) {
	dir, st := newTestRepo(t)
	// A child that keeps retrying a blocked commit never exits; the timeout must
	// end the run instead of hanging the supervisor.
	fake := &agent.Fake{Script: agent.Script{SleepMS: 5000}}
	svc := New(dir, st, git.New(dir), fake, runner.Direct{}, Config{LaunchSupervisor: noSupervisor})
	start := time.Now()
	res, err := launch(t, svc, "retry-loop", contract.CreateTaskArgs{Prompt: "p", Timeout: 1})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 8*time.Second {
		t.Fatalf("timeout took %v, want about one second", elapsed)
	}
	task, err := st.Get(context.Background(), res.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != string(contract.StatusTimedOut) || task.Outcome != string(contract.OutcomeTimedOut) {
		t.Fatalf("status = %s/%s, want timed_out/timed_out", task.Status, task.Outcome)
	}
}

// settlingAgent is the fake agent with an event-based completion rule.
type settlingAgent struct {
	*agent.Fake
	success string
	failure string
}

func (s *settlingAgent) NewTracker() agent.Tracker {
	return &settleTracker{success: s.success, failure: s.failure}
}

type settleTracker struct{ success, failure string }

func (t *settleTracker) Observe(ev agent.Event) (bool, bool) {
	if t.success != "" && ev.Type == t.success {
		return true, true
	}
	if t.failure != "" && ev.Type == t.failure {
		return true, false
	}
	return false, false
}
