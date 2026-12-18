package task

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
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

func TestCreateUsesWorktreeRootDefault(t *testing.T) {
	dir, st := newTestRepo(t)
	externalDefault := t.TempDir()
	perCall := t.TempDir()
	svc := testService(dir, st, Config{WorktreeRootDefault: externalDefault})

	res, err := svc.Create(context.Background(), contract.CreateTaskArgs{
		Name: "outside-default", Prompt: "p", Mode: contract.ModeAttach,
	})
	if err != nil {
		t.Fatalf("Create with default root: %v", err)
	}
	if !strings.HasPrefix(filepath.Clean(res.WorktreePath), filepath.Clean(externalDefault)) {
		t.Errorf("worktree_path = %q, want under default root %q", res.WorktreePath, externalDefault)
	}
	if _, statErr := os.Stat(filepath.Join(dir, ".gitignore")); !errors.Is(statErr, os.ErrNotExist) {
		t.Error(".gitignore must not be touched for an external default root")
	}

	res, err = svc.Create(context.Background(), contract.CreateTaskArgs{
		Name: "per-call-wins", Prompt: "p", Mode: contract.ModeAttach, WorktreeRoot: perCall,
	})
	if err != nil {
		t.Fatalf("Create with per-call root: %v", err)
	}
	if !strings.HasPrefix(filepath.Clean(res.WorktreePath), filepath.Clean(perCall)) {
		t.Errorf("worktree_path = %q, want under per-call root %q", res.WorktreePath, perCall)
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

// TestCreateRefusesCrossBoundary covers the guard doctor already reports: a
// Windows host with a WSL repository is refused before any worktree exists.
func TestCreateRefusesCrossBoundary(t *testing.T) {
	t.Setenv("ANTAKARSA_DEPTH", "")
	t.Setenv("WSL_DISTRO_NAME", "Ubuntu")
	orig := hostGOOS
	hostGOOS = "windows"
	t.Cleanup(func() { hostGOOS = orig })

	dir, st := newTestRepo(t)
	svc := testService(dir, st, Config{LaunchSupervisor: noSupervisor})
	res, err := svc.Create(context.Background(), contract.CreateTaskArgs{
		Name: "cross-boundary", Prompt: "p", Mode: contract.ModeLaunch,
	})
	if !errors.Is(err, contract.ErrCrossBoundary) {
		t.Fatalf("Create error = %v, want ErrCrossBoundary", err)
	}
	if !strings.Contains(err.Error(), "cross-boundary") {
		t.Fatalf("error = %v, want it to name the cross-boundary refusal", err)
	}
	wantMessage := "cross-boundary setup refused: Windows host with a WSL repository; run the binary, plugin and repo in one environment"
	if err.Error() != wantMessage {
		t.Fatalf("error = %q, want %q", err.Error(), wantMessage)
	}
	if res.TaskID != "" {
		t.Fatalf("Create returned a task despite refusing: %+v", res)
	}
	matches, globErr := filepath.Glob(filepath.Join(dir, ".ak", "worktree-*"))
	if globErr != nil {
		t.Fatal(globErr)
	}
	if len(matches) != 0 {
		t.Fatalf("worktree was created before the cross-boundary check: %v", matches)
	}
}

// TestCreateAllowsWSLHost is the peer case: running inside WSL (a Linux host
// with WSL_DISTRO_NAME set) is the supported setup, so Create proceeds.
func TestCreateAllowsWSLHost(t *testing.T) {
	t.Setenv("ANTAKARSA_DEPTH", "")
	t.Setenv("WSL_DISTRO_NAME", "Ubuntu")
	orig := hostGOOS
	hostGOOS = "linux"
	t.Cleanup(func() { hostGOOS = orig })

	dir, st := newTestRepo(t)
	svc := testService(dir, st, Config{LaunchSupervisor: noSupervisor})
	res, err := svc.Create(context.Background(), contract.CreateTaskArgs{
		Name: "wsl-host", Prompt: "p", Mode: contract.ModeLaunch,
	})
	if err != nil {
		t.Fatalf("Create in WSL: %v", err)
	}
	if res.TaskID == "" {
		t.Fatal("Create returned no task for a supported WSL host")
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

// TestMergeMergesCompletedTask exercises the merge gate end to end: the
// gate's MergeTree result is threaded into the merge instead of being
// recomputed, and the base branch advances to the merge commit.
func TestMergeMergesCompletedTask(t *testing.T) {
	dir, st := newTestRepo(t)
	fake := &agent.Fake{Script: agent.Script{
		Files:  []agent.FileOp{{Path: "result.txt", Content: "done\n"}},
		Events: []agent.Event{{Type: "log", Message: "working"}},
	}}
	svc := New(dir, st, git.New(dir), fake, runner.Direct{}, Config{LaunchSupervisor: noSupervisor})

	res, err := launch(t, svc, "merge-gate", contract.CreateTaskArgs{Prompt: "p"})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}

	merged, err := svc.Merge(context.Background(), contract.MergeTaskArgs{TaskID: res.TaskID, Confirm: true})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if !merged.Merged || merged.Commit == "" {
		t.Fatalf("Merge result = %+v, want a merged commit", merged)
	}
	if merged.Status != contract.StatusMerged {
		t.Fatalf("Merge status = %s, want merged", merged.Status)
	}
	base, err := git.New(dir).ResolveRef(context.Background(), "refs/heads/main")
	if err != nil {
		t.Fatalf("ResolveRef main: %v", err)
	}
	if base != merged.Commit {
		t.Errorf("main = %s, want merge commit %s", base, merged.Commit)
	}
	task, err := st.Get(context.Background(), res.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != string(contract.StatusMerged) {
		t.Errorf("stored status = %s, want merged", task.Status)
	}
}

// TestMergeGateProcessCount pins how many git processes one plain merge
// spawns. The gate resolves both tips once and reuses them for the
// empty-diff check, merge-tree and the merge commit, so the count is: the
// version probe (first merge-tree on this client), one rev-parse pair,
// diff --quiet, merge-tree, commit-tree, update-ref and the stale-base
// worktree list. Before the tips were threaded through, base and branch were
// resolved separately, one process more.
func TestMergeGateProcessCount(t *testing.T) {
	dir, st := newTestRepo(t)
	fake := &agent.Fake{Script: agent.Script{
		Files: []agent.FileOp{{Path: "result.txt", Content: "done\n"}},
	}}
	g := git.New(dir)
	svc := New(dir, st, g, fake, runner.Direct{}, Config{LaunchSupervisor: noSupervisor})

	res, err := launch(t, svc, "process-count", contract.CreateTaskArgs{Prompt: "p"})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	before := g.ExecCount()
	if _, err := svc.Merge(context.Background(), contract.MergeTaskArgs{TaskID: res.TaskID, Confirm: true}); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	const want = 7
	if got := g.ExecCount() - before; got != want {
		t.Errorf("merge gate spawned %d git processes, want %d", got, want)
	}
}

// TestMergeWarnsWhenCheckedOutBaseIsStale covers the UX trap: a plain merge
// advances the base ref but leaves the checkout that has the base branch
// checked out on the previous commit, where merged files look deleted.
func TestMergeWarnsWhenCheckedOutBaseIsStale(t *testing.T) {
	dir, st := newTestRepo(t)
	fake := &agent.Fake{Script: agent.Script{
		Files: []agent.FileOp{{Path: "result.txt", Content: "done\n"}},
	}}
	svc := New(dir, st, git.New(dir), fake, runner.Direct{}, Config{LaunchSupervisor: noSupervisor})

	res, err := launch(t, svc, "stale-base", contract.CreateTaskArgs{Prompt: "p"})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	merged, err := svc.Merge(context.Background(), contract.MergeTaskArgs{TaskID: res.TaskID, Confirm: true})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if !merged.Merged || merged.Commit == "" {
		t.Fatalf("Merge result = %+v, want a merged commit", merged)
	}
	if merged.Warning == nil {
		t.Fatal("Warning = nil, want a stale-checkout warning for a plain merge")
	}
	for _, want := range []string{"main", "stale", "refresh_base"} {
		if !strings.Contains(*merged.Warning, want) {
			t.Errorf("Warning = %q, want it to mention %q", *merged.Warning, want)
		}
	}
	// The ref advanced while the checkout stayed behind: the merged file is
	// absent from the checked-out tree.
	base, err := git.New(dir).ResolveRef(context.Background(), "refs/heads/main")
	if err != nil {
		t.Fatalf("ResolveRef main: %v", err)
	}
	if base != merged.Commit {
		t.Errorf("main = %s, want merge commit %s", base, merged.Commit)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "result.txt")); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("checked-out result.txt stat = %v, want the stale checkout to lack it", statErr)
	}
}

// TestMergeRefreshBaseLeavesNoStaleWarning is the regression guard for the
// refresh path: a successful fast-forward moves the checkout with the ref, so
// no stale warning is reported.
func TestMergeRefreshBaseLeavesNoStaleWarning(t *testing.T) {
	dir, st := newTestRepo(t)
	fake := &agent.Fake{Script: agent.Script{
		Files: []agent.FileOp{{Path: "result.txt", Content: "done\n"}},
	}}
	svc := New(dir, st, git.New(dir), fake, runner.Direct{}, Config{LaunchSupervisor: noSupervisor})

	res, err := launch(t, svc, "refreshed-base", contract.CreateTaskArgs{Prompt: "p"})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	merged, err := svc.Merge(context.Background(), contract.MergeTaskArgs{TaskID: res.TaskID, Confirm: true, RefreshBase: true})
	if err != nil {
		t.Fatalf("Merge with refresh_base: %v", err)
	}
	if !merged.Merged {
		t.Fatalf("Merge result = %+v, want merged", merged)
	}
	if merged.Warning != nil {
		t.Fatalf("Warning = %q, want nil after a successful fast-forward", *merged.Warning)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "result.txt")); statErr != nil {
		t.Errorf("checked-out result.txt after refresh: %v, want the fast-forwarded file", statErr)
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
	t.Setenv(agent.EnvBinaryOverride("genericx"), bin)
	a, err := agent.NewGeneric(agent.Definition{
		Name:            "genericx",
		Binary:          "agent-bin",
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
func TestSupervisePassesTheTaskLimitsToTheRunner(t *testing.T) {
	dir, st := newTestRepo(t)
	var got runner.Limits
	var gotWorktree string
	svc := testService(dir, st, Config{
		SandboxCPUSeconds:  2,
		SandboxMemoryBytes: 256 << 20,
		RunnerFor: func(a agent.Agent, worktree string, limits runner.Limits) runner.Runner {
			got, gotWorktree = limits, worktree
			return runner.Direct{}
		},
	})
	res, err := launch(t, svc, "limits", contract.CreateTaskArgs{Prompt: "p", Timeout: 7})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	want := runner.Limits{CPUSeconds: 2, MemoryBytes: 256 << 20, WallClockSeconds: 7}
	if got != want {
		t.Fatalf("limits = %+v, want %+v", got, want)
	}
	if gotWorktree != res.WorktreePath {
		t.Fatalf("worktree = %q, want %q", gotWorktree, res.WorktreePath)
	}
}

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

func TestSuperviseRecordsTheTerminalLifecycleEvent(t *testing.T) {
	dir, st := newTestRepo(t)
	fake := &agent.Fake{Script: agent.Script{
		Files: []agent.FileOp{{Path: "result.txt", Content: "done\n"}},
	}}
	svc := New(dir, st, git.New(dir), fake, runner.Direct{}, Config{LaunchSupervisor: noSupervisor})

	res, err := launch(t, svc, "terminal-event", contract.CreateTaskArgs{Prompt: "p"})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	assertTerminalEvent(t, st, res.TaskID, "finished status=completed outcome=clean_exit")
}

func TestSuperviseRecordsATerminalEventForAFailedRun(t *testing.T) {
	dir, st := newTestRepo(t)
	fake := &agent.Fake{Script: agent.Script{
		Events:  []agent.Event{{Type: "error", Message: "model refused"}},
		SleepMS: 15000,
	}}
	svc := New(dir, st, git.New(dir), &settlingAgent{Fake: fake, failure: "error"}, runner.Direct{}, Config{LaunchSupervisor: noSupervisor})

	res, err := launch(t, svc, "terminal-event-failed", contract.CreateTaskArgs{Prompt: "p"})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	assertTerminalEvent(t, st, res.TaskID, "finished status=failed outcome=nonzero_exit")
}

// assertTerminalEvent checks a task's stream ends with exactly one lifecycle
// event carrying want, and that the event has a cursor id.
func assertTerminalEvent(t *testing.T, st *store.Store, taskID, want string) {
	t.Helper()
	events, err := st.Events(context.Background(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) == 0 {
		t.Fatal("no events recorded")
	}
	last := events[len(events)-1]
	if last.Kind != "lifecycle" || last.Message != want {
		t.Fatalf("last event = %q %q, want lifecycle %q", last.Kind, last.Message, want)
	}
	if last.ID == 0 {
		t.Fatal("terminal event has no cursor id")
	}
	terminals := 0
	for _, e := range events {
		if strings.HasPrefix(e.Message, "finished status=") {
			terminals++
		}
	}
	if terminals != 1 {
		t.Fatalf("%d terminal events, want exactly one", terminals)
	}
}

func TestKillRecordsExactlyOneKilledEvent(t *testing.T) {
	dir, st := newTestRepo(t)
	fake := &agent.Fake{Script: agent.Script{
		Files: []agent.FileOp{{Path: "result.txt", Content: "done\n"}},
	}}
	svc := New(dir, st, git.New(dir), fake, runner.Direct{}, Config{LaunchSupervisor: noSupervisor})

	res, err := launch(t, svc, "killed-task", contract.CreateTaskArgs{Prompt: "p"})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	if _, err := svc.Kill(context.Background(), contract.KillTaskArgs{TaskID: res.TaskID, Confirm: true, Force: true}); err != nil {
		t.Fatalf("kill: %v", err)
	}
	events, err := st.Events(context.Background(), res.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	killed := 0
	for _, e := range events {
		if e.Kind == "lifecycle" && e.Message == "killed" {
			killed++
		}
	}
	if killed != 1 {
		t.Fatalf("%d killed events, want exactly one", killed)
	}
	if last := events[len(events)-1]; last.Message != "killed" {
		t.Fatalf("last event = %q, want killed", last.Message)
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

func TestCreateResolvesPerTaskAgent(t *testing.T) {
	dir, st := newTestRepo(t)
	other := &eventShapeAgent{Fake: &agent.Fake{}, name: "other"}
	var resolved string
	svc := testService(dir, st, Config{
		ResolveAgent: func(name string) (agent.Agent, error) {
			resolved = name
			if name == "other" {
				return other, nil
			}
			return nil, contract.Wrap(contract.ErrInvalidInput, "unknown agent %q", name)
		},
		LaunchSupervisor: noSupervisor,
	})

	res, err := svc.Create(context.Background(), contract.CreateTaskArgs{
		Name: "per-task-agent", Prompt: "p", Mode: contract.ModeLaunch, Agent: "other",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if resolved != "other" {
		t.Fatalf("resolved %q, want other", resolved)
	}
	task, err := st.Get(context.Background(), res.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.Agent != "other" {
		t.Fatalf("stored agent = %q, want other", task.Agent)
	}
}

func TestCreateRejectsUnknownPerTaskAgentBeforeWorktree(t *testing.T) {
	dir, st := newTestRepo(t)
	svc := testService(dir, st, Config{
		ResolveAgent: func(name string) (agent.Agent, error) {
			return nil, contract.Wrap(contract.ErrInvalidInput, "unknown agent %q", name)
		},
	})

	_, err := svc.Create(context.Background(), contract.CreateTaskArgs{
		Name: "unknown-agent", Prompt: "p", Mode: contract.ModeLaunch, Agent: "no-such-agent",
	})
	if !errors.Is(err, contract.ErrInvalidInput) {
		t.Fatalf("Create error = %v, want ErrInvalidInput", err)
	}
	matches, err := filepath.Glob(filepath.Join(dir, ".ak", "worktree-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 0 {
		t.Fatalf("worktree created for an unknown agent: %v", matches)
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

// eventShapeAgent is the fake agent reading its output through a real adapter's
// parser, so the supervised child emits that adapter's event format.
type eventShapeAgent struct {
	*agent.Fake
	name  string
	parse func([]byte) (agent.Event, bool)
}

func (a *eventShapeAgent) Name() string { return a.name }

func (a *eventShapeAgent) ParseEvent(line []byte) (agent.Event, bool) { return a.parse(line) }

func TestSuperviseCapturesSessionFromAdapterEventShapes(t *testing.T) {
	claude := agent.NewClaude("claude")
	cases := []struct {
		name    string
		parse   func([]byte) (agent.Event, bool)
		session string
	}{
		{"claude", claude.ParseEvent, "claude-session"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir, st := newTestRepo(t)
			fake := &agent.Fake{Script: agent.Script{
				Events: []agent.Event{{Type: "system", Subtype: "init", SessionID: tc.session}},
			}}
			a := &eventShapeAgent{Fake: fake, name: tc.name, parse: tc.parse}
			svc := New(dir, st, git.New(dir), a, runner.Direct{}, Config{LaunchSupervisor: noSupervisor})

			res, err := launch(t, svc, "shape-"+tc.name, contract.CreateTaskArgs{Prompt: "p"})
			if err != nil {
				t.Fatalf("launch: %v", err)
			}
			task, err := st.Get(context.Background(), res.TaskID)
			if err != nil {
				t.Fatal(err)
			}
			if task.Status != string(contract.StatusCompleted) {
				t.Fatalf("status = %s/%s", task.Status, task.Outcome)
			}
			// The adapter-reported session lands in AgentSessionID, never in
			// the host SessionID (stamped at create; unset here).
			if task.AgentSessionID != tc.session {
				t.Fatalf("agent session = %q, want %q", task.AgentSessionID, tc.session)
			}
			if task.SessionID != nil {
				t.Fatalf("host session = %v, want nil (agent session must not overwrite it)", *task.SessionID)
			}
		})
	}
}

// TestSuperviseSettlesThroughADataFileAgent drives completion from a definition
// file: the fake child emits the definition's own event type, which settles the
// run before the process would have exited.
func TestSuperviseSettlesThroughADataFileAgent(t *testing.T) {
	dir, st := newTestRepo(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	scriptPath := filepath.Join(t.TempDir(), "script.json")
	data, err := json.Marshal(agent.Script{
		Events:  []agent.Event{{Type: "finished", Message: "done"}},
		SleepMS: 15000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(scriptPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(agent.EnvBinaryOverride("fileagent"), exe)
	a, err := agent.NewGeneric(agent.Definition{
		Name:   "fileagent",
		Binary: filepath.Base(exe),
		Args:   []string{"__fake-agent", "--script", scriptPath, "{prompt}"},
		Completion: agent.CompletionRule{
			Mode:    "events",
			Success: []string{"done"},
		},
		Events: &agent.EventMap{Types: map[string]string{"finished": "done"}},
	})
	if err != nil {
		t.Fatalf("definition: %v", err)
	}
	svc := New(dir, st, git.New(dir), a, runner.Direct{}, Config{LaunchSupervisor: noSupervisor})

	start := time.Now()
	res, err := launch(t, svc, "file-agent", contract.CreateTaskArgs{Prompt: "p"})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("run took %v; the definition's success event should have settled it", elapsed)
	}
	task, err := st.Get(context.Background(), res.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.Agent != "fileagent" || task.Status != string(contract.StatusCompleted) {
		t.Fatalf("agent/status = %s/%s", task.Agent, task.Status)
	}
	if task.ExitCode == nil || *task.ExitCode != 0 {
		t.Fatalf("exit code = %v, want 0 after a success event", task.ExitCode)
	}
}

// violationsRunner is a runner that reports machine-readable sandbox
// violations for every launched child, so tests can pin how get_status surfaces
// a blocked write without needing a real sandbox.
type violationsRunner struct {
	violations []runner.Violation
}

func (r violationsRunner) Name() string { return "stand-in-sandbox" }

func (r violationsRunner) Run(ctx context.Context, cmd agent.Command, hooks runner.Hooks) (runner.Result, error) {
	result, err := runner.Direct{}.Run(ctx, cmd, hooks)
	if len(r.violations) > 0 {
		result.Violations = r.violations
	}
	return result, err
}

func TestStatusReportsSandboxViolations(t *testing.T) {
	dir, st := newTestRepo(t)
	fake := &agent.Fake{Script: agent.Script{
		Files: []agent.FileOp{{Path: "result.txt", Content: "done\n"}},
	}}
	runner := violationsRunner{violations: []runner.Violation{
		{Operation: "write", Path: "/home/user/outside.txt", Reason: "outside worktree"},
	}}
	svc := New(dir, st, git.New(dir), fake, runner, Config{LaunchSupervisor: noSupervisor})

	res, err := launch(t, svc, "sandboxed", contract.CreateTaskArgs{Prompt: "p"})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	status, err := svc.Status(context.Background(), res.TaskID)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if len(status.Violations) != 1 {
		t.Fatalf("violations = %+v, want one recorded", status.Violations)
	}
	if status.Violations[0].Operation != "write" || status.Violations[0].Path != "/home/user/outside.txt" {
		t.Fatalf("violation = %+v, want the recorded op and path", status.Violations[0])
	}
}

func TestStatusReportsNoViolationsWithoutASandbox(t *testing.T) {
	dir, st := newTestRepo(t)
	fake := &agent.Fake{Script: agent.Script{
		Files: []agent.FileOp{{Path: "result.txt", Content: "done\n"}},
	}}
	svc := New(dir, st, git.New(dir), fake, runner.Direct{}, Config{LaunchSupervisor: noSupervisor})

	res, err := launch(t, svc, "unsandboxed", contract.CreateTaskArgs{Prompt: "p"})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	status, err := svc.Status(context.Background(), res.TaskID)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if len(status.Violations) != 0 {
		t.Fatalf("violations = %+v, want none without a sandbox", status.Violations)
	}
}

func TestStatusReportsTheRecordedFailureReason(t *testing.T) {
	dir, st := newTestRepo(t)
	fake := &agent.Fake{Script: agent.Script{
		Events:  []agent.Event{{Type: "error", Message: "model refused"}},
		SleepMS: 15000,
	}}
	svc := New(dir, st, git.New(dir), &settlingAgent{Fake: fake, failure: "error"}, runner.Direct{}, Config{LaunchSupervisor: noSupervisor})

	res, err := launch(t, svc, "reason-failed", contract.CreateTaskArgs{Prompt: "p"})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	status, err := svc.Status(context.Background(), res.TaskID)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if status.Reason == nil || *status.Reason != "model refused" {
		t.Fatalf("reason = %v, want the stored failure message", status.Reason)
	}
}

func TestStatusReportsNoReasonAfterACleanExit(t *testing.T) {
	dir, st := newTestRepo(t)
	fake := &agent.Fake{Script: agent.Script{
		Files: []agent.FileOp{{Path: "result.txt", Content: "done\n"}},
	}}
	svc := New(dir, st, git.New(dir), fake, runner.Direct{}, Config{LaunchSupervisor: noSupervisor})

	res, err := launch(t, svc, "reason-clean", contract.CreateTaskArgs{Prompt: "p"})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	status, err := svc.Status(context.Background(), res.TaskID)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if status.Reason != nil {
		t.Fatalf("reason = %q, want nil after a clean exit", *status.Reason)
	}
}

func TestOpenLogCreatesPrivateDirAndFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix permission bits are not represented on windows")
	}
	repo := t.TempDir()
	svc := &Service{repoRoot: repo}
	file := svc.openLog("t_perm")
	if file == nil {
		t.Fatal("openLog returned nil")
	}
	defer file.Close()
	logDir := filepath.Join(repo, ".ak", "logs")
	logPath := filepath.Join(logDir, "t_perm.log")
	if got, err := os.Stat(logPath); err != nil {
		t.Fatalf("stat log file: %v", err)
	} else if perm := got.Mode().Perm(); perm != 0o600 {
		t.Errorf("log file perm = %04o, want 0600", perm)
	}
	if got, err := os.Stat(logDir); err != nil {
		t.Fatalf("stat log dir: %v", err)
	} else if perm := got.Mode().Perm(); perm != 0o700 {
		t.Errorf("log dir perm = %04o, want 0700", perm)
	}
}

// TestSuperviseCommitsNestedFilesWrittenByChild simulates the files a child's
// own subagents leave behind: they are inside the worktree and Antakarsa commits
// them from outside.
func TestSuperviseCommitsNestedFilesWrittenByChild(t *testing.T) {
	dir, st := newTestRepo(t)
	files := []agent.FileOp{
		{Path: "internal/auth/handler.go", Content: "package auth\n"},
		{Path: "internal/auth/handler_test.go", Content: "package auth\n"},
		{Path: "notes/subagent.md", Content: "- drafted by a child subagent\n"},
	}
	fake := &agent.Fake{Script: agent.Script{Files: files}}
	svc := New(dir, st, git.New(dir), fake, runner.Direct{}, Config{LaunchSupervisor: noSupervisor})

	res, err := launch(t, svc, "nested-writes", contract.CreateTaskArgs{Prompt: "p"})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	task, err := st.Get(context.Background(), res.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if _, err := os.Stat(filepath.Join(task.WorktreePath, f.Path)); err != nil {
			t.Fatalf("%s was not written in the worktree: %v", f.Path, err)
		}
	}
	show := exec.Command("git", "show", "--name-only", "--format=", "HEAD")
	show.Dir = task.WorktreePath
	out, err := show.CombinedOutput()
	if err != nil {
		t.Fatalf("git show: %v\n%s", err, out)
	}
	for _, f := range files {
		if !strings.Contains(string(out), f.Path) {
			t.Fatalf("commit does not include %s:\n%s", f.Path, out)
		}
	}
	status := exec.Command("git", "status", "--porcelain")
	status.Dir = task.WorktreePath
	if out, err := status.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "" {
		t.Fatalf("worktree not clean after the outside commit: %v\n%s", err, out)
	}
}

func TestDiffIsCappedWithTruncationMarker(t *testing.T) {
	dir, st := newTestRepo(t)
	svc := testService(dir, st, Config{})
	res, err := svc.Create(context.Background(), contract.CreateTaskArgs{
		Name: "big-diff", Prompt: "p", Mode: contract.ModeAttach,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// Commit a change larger than the diff cap on the task branch.
	var big strings.Builder
	for big.Len() < git.DiffCapBytes+64*1024 {
		big.WriteString("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcde\n")
	}
	if err := os.WriteFile(filepath.Join(res.WorktreePath, "big.txt"), []byte(big.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "big.txt"}, {"commit", "-m", "big change"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = res.WorktreePath
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	got, err := svc.Diff(context.Background(), contract.GetDiffArgs{TaskID: res.TaskID, Stat: true})
	if err != nil {
		t.Fatalf("Diff: %v", err)
	}
	if !strings.Contains(got.Diff, "[antakarsa] diff truncated at") {
		t.Errorf("Diff missing truncation marker (len %d)", len(got.Diff))
	}
	if len(got.Diff) > git.DiffCapBytes+200 {
		t.Errorf("Diff is %d bytes, want at most the cap plus the marker", len(got.Diff))
	}
	if got.Stat == "" {
		t.Error("Stat is empty for stat=true; get_diff returns both the diff and the stat")
	}
}

// TestCreateConcurrencyCapIsAtomic starts more creates than the cap allows at
// once. Exactly one must win: the slot is reserved before the worktree work, in
// one serialized transaction, not checked and then taken later.
func TestCreateConcurrencyCapIsAtomic(t *testing.T) {
	t.Setenv("ANTAKARSA_DEPTH", "")
	dir, st := newTestRepo(t)
	svc := testService(dir, st, Config{
		MaxConcurrent:      1,
		MaxTasksPerSession: 100,
		LaunchSupervisor:   noSupervisor, // the winner keeps its running slot
	})

	const n = 8
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = svc.Create(context.Background(), contract.CreateTaskArgs{
				Name: fmt.Sprintf("parallel-%d", i), Prompt: "p", Mode: contract.ModeLaunch,
			})
		}(i)
	}
	wg.Wait()

	ok := 0
	for _, err := range errs {
		if err == nil {
			ok++
			continue
		}
		if !errors.Is(err, contract.ErrMaxTasks) {
			t.Fatalf("unexpected Create error: %v", err)
		}
	}
	if ok != 1 {
		t.Fatalf("successful creates = %d, want exactly 1", ok)
	}
}

// TestCreatePerSessionLimitAppliesToEmptySession covers a create without
// --session: the empty session is its own bucket and is bounded, not exempt.
func TestCreatePerSessionLimitAppliesToEmptySession(t *testing.T) {
	t.Setenv("ANTAKARSA_DEPTH", "")
	dir, st := newTestRepo(t)
	svc := testService(dir, st, Config{
		MaxConcurrent:      10,
		MaxTasksPerSession: 1,
		LaunchSupervisor:   noSupervisor,
	})
	ctx := context.Background()
	if _, err := svc.Create(ctx, contract.CreateTaskArgs{
		Name: "first", Prompt: "p", Mode: contract.ModeLaunch,
	}); err != nil {
		t.Fatalf("first Create: %v", err)
	}
	if _, err := svc.Create(ctx, contract.CreateTaskArgs{
		Name: "second", Prompt: "p", Mode: contract.ModeLaunch,
	}); !errors.Is(err, contract.ErrMaxTasks) {
		t.Fatalf("second Create error = %v, want ErrMaxTasks", err)
	}
}

// TestCreateReleasesReservationWhenWorktreeFails makes the worktree step fail
// after the reservation is taken; the slot must be given back, or the cap would
// leak for the rest of the process.
func TestCreateReleasesReservationWhenWorktreeFails(t *testing.T) {
	t.Setenv("ANTAKARSA_DEPTH", "")
	dir, st := newTestRepo(t)
	ctx := context.Background()

	failing := New(dir, st, git.New(dir), &agent.Fake{}, runner.Direct{}, Config{
		MaxConcurrent:    1,
		BaseBranch:       "no-such-branch",
		LaunchSupervisor: noSupervisor,
	})
	if _, err := failing.Create(ctx, contract.CreateTaskArgs{
		Name: "will-fail", Prompt: "p", Mode: contract.ModeLaunch,
	}); err == nil {
		t.Fatal("Create with a missing base branch succeeded, want a worktree failure")
	}

	// Same store and repository: the failed create must not still hold the slot.
	working := New(dir, st, git.New(dir), &agent.Fake{}, runner.Direct{}, Config{
		MaxConcurrent:    1,
		LaunchSupervisor: noSupervisor,
	})
	if _, err := working.Create(ctx, contract.CreateTaskArgs{
		Name: "after-failure", Prompt: "p", Mode: contract.ModeLaunch,
	}); err != nil {
		t.Fatalf("Create after a failed worktree add: %v", err)
	}
}
