// Package e2e exercises the compiled CLI against a temporary git repository.
// It proves the Phase 1 exit criterion: three launched tasks, two merges and a
// detected conflict, all driven through the real command surface.
package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/hamzahraihan/antakarsa/internal/agent"
	"github.com/hamzahraihan/antakarsa/internal/git"
)

var (
	binary string
	// agentboxStandin is the compiled stand-in sandbox CLI the e2e tests point
	// ANTAKARSA_AGENTBOX_BIN at. Building it here keeps the tests hermetic and
	// cross-platform: it is a Go binary, not a POSIX shell script.
	agentboxStandin string
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "antakarsa-e2e-bin-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	binary = filepath.Join(dir, "antakarsa")
	agentboxStandin = filepath.Join(dir, "agentboxstandin")
	if runtime.GOOS == "windows" {
		binary += ".exe"
		agentboxStandin += ".exe"
	}
	// Keep the CLI's config lookup off the real user directory: the temp dir
	// has no config.json, so every run sees the defaults. The CLI inherits
	// this environment, exactly like a developer's shell would.
	if err := os.Setenv("ANTAKARSA_CONFIG", filepath.Join(dir, "config.json")); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	// The CLI runs below get GIT_CONFIG_NOSYSTEM=1 so the host's system git
	// config (for example core.autocrlf) cannot affect the temp repos. Keep
	// in-process git.Client calls under the same rule so worktree checkouts
	// and status checks agree.
	if err := os.Setenv("GIT_CONFIG_NOSYSTEM", "1"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	for _, target := range []struct{ out, pkg string }{
		{binary, "./cmd/antakarsa"},
		{agentboxStandin, "./test/agentboxstandin"},
	} {
		build := exec.Command("go", "build", "-o", target.out, target.pkg)
		build.Dir = filepath.Join("..", "..")
		build.Stdout = os.Stdout
		build.Stderr = os.Stderr
		if err := build.Run(); err != nil {
			fmt.Fprintln(os.Stderr, "build", target.pkg+":", err)
			os.Exit(1)
		}
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func repo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	initRepo(t, dir)
	return dir
}

// initRepo prepares an empty repository with one commit and the ignore rule
// Antakarsa expects. The real-agentbox test calls it with a /var/tmp
// directory, where bubblewrap does not hide the worktree.
func initRepo(t *testing.T, dir string) {
	t.Helper()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-b", "main")
	git("config", "user.name", "Antakarsa E2E")
	git("config", "user.email", "e2e@antakarsa.invalid")
	git("config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("initial\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(".ak/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "README.md", ".gitignore")
	git("commit", "-m", "initial")
}

func run(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	return runEnv(t, dir, nil, args...)
}

// runEnv is run with extra environment variables. They are inherited by the
// supervisor process the CLI spawns, so ANTAKARSA_AGENTBOX_BIN reaches it.
func runEnv(t *testing.T, dir string, env []string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(binary, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "ANTAKARSA_MAX_CONCURRENT=3", "GIT_CONFIG_NOSYSTEM=1")
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func runJSON(t *testing.T, dir string, args ...string) map[string]any {
	t.Helper()
	return runJSONEnv(t, dir, nil, args...)
}

func runJSONEnv(t *testing.T, dir string, env []string, args ...string) map[string]any {
	t.Helper()
	out, err := runEnv(t, dir, env, args...)
	if err != nil {
		t.Fatalf("command %v: %v\n%s", args, err, out)
	}
	var result map[string]any
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("decode %q: %v\n%s", args, err, out)
	}
	return result
}

// writeSandboxedAgent adds a data-file agent with a non-empty sandbox profile
// whose binary is the fake agent. A launched sandbox task therefore needs no
// real agent, and the profile is what makes the Agentbox runner accept it.
func writeSandboxedAgent(t *testing.T, dir string) {
	t.Helper()
	scriptPath := filepath.Join(t.TempDir(), "sandboxed-script.json")
	script := `{"files":[{"path":"result.txt","content":"sandboxed\n"}]}`
	if err := os.WriteFile(scriptPath, []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	def, err := json.Marshal(map[string]any{
		"name":            "sandboxed",
		"binary":          filepath.Base(binary),
		"args":            []string{"__fake-agent", "--script", scriptPath},
		"prompt_delivery": "stdin",
		"sandbox":         map[string]any{"env": []string{"PATH"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agents", "sandboxed.json"), def, 0o644); err != nil {
		t.Fatal(err)
	}
}

// waitForTask waits until the task leaves running, or fails the test.
func waitForTask(t *testing.T, dir string, env []string, id string) {
	t.Helper()
	wait := runJSONEnv(t, dir, env, "wait", "--repo", dir, "--task-ids", id, "--timeout", "30", "--json")
	if wait["outcome"] != "finished" {
		t.Fatalf("wait = %v, want finished", wait)
	}
}

func TestThreeTasksTwoMergesAndAConflict(t *testing.T) {
	dir := repo(t)

	ids := make([]string, 3)
	names := []string{"alpha", "beta", "gamma"}
	for i, name := range names {
		res := runJSON(t, dir, "create-task", "--repo", dir, "--name", name,
			"--prompt", "verbatim prompt", "--json")
		id, ok := res["task_id"].(string)
		if !ok || id == "" {
			t.Fatalf("create-task %s returned no task_id: %v", name, res)
		}
		if res["mode"] != "launch" {
			t.Fatalf("create-task %s mode = %v, want launch", name, res["mode"])
		}
		ids[i] = id
	}

	pending := append([]string{}, ids...)
	for attempt := 0; attempt < 10 && len(pending) > 0; attempt++ {
		wait := runJSON(t, dir, "wait", "--repo", dir, "--task-ids", strings.Join(pending, ","),
			"--timeout", "30", "--json")
		finished, _ := wait["finished"].([]any)
		next := make([]string, 0, len(pending))
		done := make(map[string]bool, len(finished))
		for _, v := range finished {
			if s, ok := v.(string); ok {
				done[s] = true
			}
		}
		for _, id := range pending {
			if !done[id] {
				next = append(next, id)
			}
		}
		pending = next
	}
	if len(pending) > 0 {
		t.Fatalf("tasks did not all finish: %v", pending)
	}
	for _, id := range ids {
		st := runJSON(t, dir, "get-status", "--repo", dir, "--task-id", id, "--json")
		if st["status"] != "completed" || st["outcome"] != "clean_exit" {
			t.Fatalf("status of %s = %v/%v, want completed/clean_exit", id, st["status"], st["outcome"])
		}
	}

	for _, id := range ids[:2] {
		diff := runJSON(t, dir, "get-diff", "--repo", dir, "--task-id", id, "--json")
		if diff["diff"] == "" || diff["diff"] == nil {
			t.Fatalf("get-diff of %s is empty: %v", id, diff)
		}
		cc := runJSON(t, dir, "check-conflicts", "--repo", dir, "--task-id", id, "--json")
		if cc["conflicted"] != false {
			t.Fatalf("check-conflicts of %s = %v, want false", id, cc["conflicted"])
		}
		merged := runJSON(t, dir, "merge-task", "--repo", dir, "--task-id", id, "--confirm", "--refresh-base", "--json")
		if merged["merged"] != true || merged["commit"] == "" {
			t.Fatalf("merge-task of %s failed: %v", id, merged)
		}
		if merged["warning"] != nil {
			t.Fatalf("merge-task of %s warned about a stale checkout: %v", id, merged)
		}
	}

	// A clean checked-out base is refreshed, so the merged file is present and
	// the index is not left behind the advanced ref.
	if _, err := os.Stat(filepath.Join(dir, "result.txt")); err != nil {
		t.Fatalf("merged file is missing from the base checkout: %v", err)
	}
	status := exec.Command("git", "status", "--porcelain")
	status.Dir = dir
	statusOut, err := status.CombinedOutput()
	if err != nil {
		t.Fatalf("git status: %v", err)
	}
	if strings.TrimSpace(string(statusOut)) != "" {
		t.Fatalf("base checkout is not clean after merge: %s", statusOut)
	}

	// Make the third task conflict with the merged result by changing the same
	// file on its branch. This is a user edit, not a change to the tool.
	wtPath := runJSON(t, dir, "get-status", "--repo", dir, "--task-id", ids[2], "--json")["worktree_path"].(string)
	if err := os.WriteFile(filepath.Join(wtPath, "result.txt"), []byte("conflict\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = wtPath
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("add", "result.txt")
	git("commit", "-m", "conflicting change")

	cc := runJSON(t, dir, "check-conflicts", "--repo", dir, "--task-id", ids[2], "--json")
	if cc["conflicted"] != true {
		t.Fatalf("check-conflicts of third task = %v, want true: %v", cc["conflicted"], cc)
	}
	conflicts, _ := cc["conflicts"].([]any)
	if len(conflicts) != 1 || conflicts[0] != "result.txt" {
		t.Fatalf("check-conflicts paths = %v, want [result.txt]", cc["conflicts"])
	}
	out, err := run(t, dir, "merge-task", "--repo", dir, "--task-id", ids[2], "--confirm", "--json")
	if err == nil {
		t.Fatalf("merge of conflicting task succeeded: %s", out)
	}
	if !strings.Contains(out, "conflict") {
		t.Fatalf("merge error does not name the conflict: %s", out)
	}

	st := runJSON(t, dir, "get-status", "--repo", dir, "--task-id", ids[2], "--json")
	if st["status"] != "conflicted" {
		t.Fatalf("status of conflicting task = %v, want conflicted", st["status"])
	}

	// A dirty, unmerged worktree needs force before it is removed.
	if out, err := run(t, dir, "kill-task", "--repo", dir, "--task-id", ids[2], "--confirm", "--json"); err == nil {
		t.Fatalf("kill without force succeeded: %s", out)
	}
	killed := runJSON(t, dir, "kill-task", "--repo", dir, "--task-id", ids[2], "--confirm", "--force", "--json")
	if killed["removed"] != true || killed["status"] != "killed" {
		t.Fatalf("kill result = %v, want removed/killed", killed)
	}
	if _, err := os.Stat(wtPath); !os.IsNotExist(err) {
		t.Fatalf("worktree still exists after kill: %v", err)
	}

	// The main branch now contains the two merged commits and no task branch.
	mainLog := exec.Command("git", "log", "--oneline")
	mainLog.Dir = dir
	logOut, err := mainLog.CombinedOutput()
	if err != nil {
		t.Fatalf("git log: %v", err)
	}
	if !strings.Contains(string(logOut), "merge task") {
		t.Fatalf("main branch has no merge commits: %s", logOut)
	}
}

func TestMergeTaskWithoutRefreshLeavesCheckoutUntouched(t *testing.T) {
	dir := repo(t)
	created := runJSON(t, dir, "create-task", "--repo", dir, "--name", "plain",
		"--prompt", "verbatim", "--json")
	id := created["task_id"].(string)
	wait := runJSON(t, dir, "wait", "--repo", dir, "--task-ids", id, "--timeout", "30", "--json")
	if wait["outcome"] != "finished" {
		t.Fatalf("wait = %v, want finished", wait["outcome"])
	}

	merged := runJSON(t, dir, "merge-task", "--repo", dir, "--task-id", id, "--confirm", "--json")
	if merged["merged"] != true {
		t.Fatalf("merge-task = %v, want merged", merged)
	}
	warning, _ := merged["warning"].(string)
	for _, want := range []string{"stale", "refresh_base"} {
		if !strings.Contains(warning, want) {
			t.Fatalf("warning = %q, want it to contain %q", warning, want)
		}
	}
	// The base ref advanced, but the user's checked-out files did not move.
	if _, err := os.Stat(filepath.Join(dir, "result.txt")); !os.IsNotExist(err) {
		t.Fatalf("merge without refresh wrote into the base checkout: %v", err)
	}
	show := exec.Command("git", "show", "main:result.txt")
	show.Dir = dir
	out, err := show.CombinedOutput()
	if err != nil {
		t.Fatalf("git show main:result.txt: %v\n%s", err, out)
	}
	if strings.TrimSpace(string(out)) != "done" {
		t.Fatalf("main:result.txt = %q, want done", out)
	}
}

func TestMergeTaskRefreshBaseReportsWarning(t *testing.T) {
	dir := repo(t)
	created := runJSON(t, dir, "create-task", "--repo", dir, "--name", "dirty",
		"--prompt", "verbatim", "--json")
	id := created["task_id"].(string)
	wait := runJSON(t, dir, "wait", "--repo", dir, "--task-ids", id, "--timeout", "30", "--json")
	if wait["outcome"] != "finished" {
		t.Fatalf("wait = %v, want finished", wait["outcome"])
	}

	// An untracked local file blocks the fast-forward that would add result.txt.
	if err := os.WriteFile(filepath.Join(dir, "result.txt"), []byte("local\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	merged := runJSON(t, dir, "merge-task", "--repo", dir, "--task-id", id,
		"--confirm", "--refresh-base", "--json")
	if merged["merged"] != true {
		t.Fatalf("merge-task = %v, want merged with a warning", merged)
	}
	warning, _ := merged["warning"].(string)
	if !strings.Contains(warning, "could not be fast-forwarded") {
		t.Fatalf("warning = %q, want the stale-checkout explanation", warning)
	}
	got, err := os.ReadFile(filepath.Join(dir, "result.txt"))
	if err != nil {
		t.Fatalf("local result.txt: %v", err)
	}
	if string(got) != "local\n" {
		t.Fatalf("local result.txt = %q, want it preserved", got)
	}
}

func TestAttachModeRecordsTaskWithoutProcess(t *testing.T) {
	dir := repo(t)
	res := runJSON(t, dir, "create-task", "--repo", dir, "--name", "attached",
		"--prompt", "verbatim", "--mode", "attach", "--json")
	if res["mode"] != "attach" || res["status"] != "attached" {
		t.Fatalf("create-task result = %v, want attach/attached", res)
	}
	if res["pid"] != nil || res["timeout"] != nil {
		t.Fatalf("attach task must have no pid or timeout: %v", res)
	}

	id := res["task_id"].(string)
	wait := runJSON(t, dir, "wait", "--repo", dir, "--task-ids", id, "--timeout", "5", "--json")
	if wait["outcome"] != "finished" {
		t.Fatalf("wait on attached task = %v, want finished: %v", wait["outcome"], wait)
	}
	st := runJSON(t, dir, "get-status", "--repo", dir, "--task-id", id, "--json")
	if st["status"] != "attached" || st["outcome"] != "unknown" {
		t.Fatalf("attached status = %v/%v, want attached/unknown", st["status"], st["outcome"])
	}

	// An attached worktree may be a live session, so removal needs force.
	if out, err := run(t, dir, "kill-task", "--repo", dir, "--task-id", id, "--confirm", "--json"); err == nil {
		t.Fatalf("kill of attached worktree without force succeeded: %s", out)
	}
	killed := runJSON(t, dir, "kill-task", "--repo", dir, "--task-id", id, "--confirm", "--force", "--json")
	if killed["removed"] != true {
		t.Fatalf("force kill = %v, want removed", killed)
	}
}

func TestDataFileAgentRunsThroughConfigOnly(t *testing.T) {
	t.Setenv("ANTAKARSA_ALLOW_REPO_AGENTS", "1")
	t.Setenv("ANTAKARSA_AGENT_BIN_TESTAGENT", binary)
	dir := repo(t)

	scriptPath := filepath.Join(t.TempDir(), "generic-script.json")
	script := `{"files":[{"path":"result.txt","content":"generic\n"}],"events":[{"type":"log","message":"scripted"}]}`
	if err := os.WriteFile(scriptPath, []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	def, err := json.Marshal(map[string]any{
		"name":            "testagent",
		"binary":          filepath.Base(binary),
		"args":            []string{"__fake-agent", "--script", scriptPath},
		"prompt_delivery": "stdin",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agents", "testagent.json"), def, 0o644); err != nil {
		t.Fatal(err)
	}

	created := runJSON(t, dir, "create-task", "--repo", dir, "--name", "config-only",
		"--prompt", "use antakarsa, add auth", "--agent", "testagent", "--json")
	id := created["task_id"].(string)
	wait := runJSON(t, dir, "wait", "--repo", dir, "--task-ids", id, "--timeout", "30", "--json")
	if wait["outcome"] != "finished" {
		t.Fatalf("wait = %v, want finished", wait)
	}

	st := runJSON(t, dir, "get-status", "--repo", dir, "--task-id", id, "--json")
	if st["status"] != "completed" || st["outcome"] != "clean_exit" {
		t.Fatalf("status = %v/%v, want completed/clean_exit", st["status"], st["outcome"])
	}
	wt, _ := st["worktree_path"].(string)
	data, err := os.ReadFile(filepath.Join(wt, "result.txt"))
	if err != nil {
		t.Fatalf("read agent output: %v", err)
	}
	if string(data) != "generic\n" {
		t.Fatalf("result.txt = %q", data)
	}
}

func TestAgentSelectionRejectsUnsupportedConfigurations(t *testing.T) {
	dir := repo(t)

	out, err := run(t, dir, "create-task", "--repo", dir, "--name", "no-plugins",
		"--prompt", "p", "--agent-plugins", "none", "--json")
	if err == nil {
		t.Fatalf("pluginless fake run succeeded: %s", out)
	}
	if !strings.Contains(out, "cannot disable host plugins") {
		t.Fatalf("pluginless error = %s", out)
	}

	out, err = run(t, dir, "create-task", "--repo", dir, "--name", "unknown",
		"--prompt", "p", "--agent", "no-such-agent", "--json")
	if err == nil {
		t.Fatalf("unknown agent run succeeded: %s", out)
	}
	if !strings.Contains(out, "unknown agent") {
		t.Fatalf("unknown agent error = %s", out)
	}

	matches, globErr := filepath.Glob(filepath.Join(dir, ".ak", "worktree-*"))
	if globErr != nil {
		t.Fatal(globErr)
	}
	if len(matches) != 0 {
		t.Fatalf("rejected configurations created worktrees: %v", matches)
	}
}

// TestSandboxRefusesWhenAgentboxIsMissing proves the honest failure path: a
// host that asked for a sandbox gets a failed task, not an unconfined agent,
// when the agentbox binary cannot be found.
func TestSandboxRefusesWhenAgentboxIsMissing(t *testing.T) {
	t.Setenv("ANTAKARSA_ALLOW_REPO_AGENTS", "1")
	t.Setenv("ANTAKARSA_AGENT_BIN_SANDBOXED", binary)
	dir := repo(t)
	writeSandboxedAgent(t, dir)

	missing := filepath.Join(t.TempDir(), "no-such-agentbox")
	env := []string{"ANTAKARSA_AGENTBOX_BIN=" + missing}

	created := runJSONEnv(t, dir, env, "create-task", "--repo", dir, "--name", "sandbox-missing",
		"--prompt", "p", "--agent", "sandboxed", "--sandbox", "--json")
	id, ok := created["task_id"].(string)
	if !ok || id == "" {
		t.Fatalf("create-task returned no task_id: %v", created)
	}
	waitForTask(t, dir, env, id)

	st := runJSONEnv(t, dir, env, "get-status", "--repo", dir, "--task-id", id, "--json")
	if st["status"] != "failed" || st["outcome"] != "crashed" {
		t.Fatalf("status = %v/%v, want failed/crashed", st["status"], st["outcome"])
	}
	reason, _ := st["reason"].(string)
	if !strings.Contains(reason, "agentbox is unavailable") {
		t.Fatalf("reason = %q, want the refused-launch explanation", reason)
	}
	wt, _ := st["worktree_path"].(string)
	if wt == "" {
		t.Fatalf("no worktree_path in %v", st)
	}
	if _, err := os.Stat(filepath.Join(wt, "result.txt")); err == nil {
		t.Fatal("the agent ran even though the sandbox was unavailable")
	}
}

// TestSandboxedTaskRunsUnderStandInAgentbox drives the whole sandbox seam: a
// --sandbox task launches through the stand-in agentbox CLI, the stand-in emits
// a denied event in the version 1 JSON stream, and get_status reports the
// translated violation while the agent's own change still lands. The stand-in
// confines nothing; it proves the wiring, not enforcement.
func TestSandboxedTaskRunsUnderStandInAgentbox(t *testing.T) {
	t.Setenv("ANTAKARSA_ALLOW_REPO_AGENTS", "1")
	t.Setenv("ANTAKARSA_AGENT_BIN_SANDBOXED", binary)
	dir := repo(t)
	writeSandboxedAgent(t, dir)

	env := []string{"ANTAKARSA_AGENTBOX_BIN=" + agentboxStandin}
	created := runJSONEnv(t, dir, env, "create-task", "--repo", dir, "--name", "sandboxed",
		"--prompt", "use antakarsa, add auth", "--agent", "sandboxed", "--sandbox", "--json")
	id, ok := created["task_id"].(string)
	if !ok || id == "" {
		t.Fatalf("create-task returned no task_id: %v", created)
	}
	waitForTask(t, dir, env, id)

	st := runJSONEnv(t, dir, env, "get-status", "--repo", dir, "--task-id", id, "--json")
	if st["status"] != "completed" || st["outcome"] != "clean_exit" {
		t.Fatalf("status = %v/%v, want completed/clean_exit", st["status"], st["outcome"])
	}
	if st["reason"] != nil {
		t.Fatalf("reason = %v, want null after a clean exit", st["reason"])
	}

	wt, _ := st["worktree_path"].(string)
	if wt == "" {
		t.Fatal("status has no worktree_path")
	}
	violations, _ := st["violations"].([]any)
	if len(violations) != 1 {
		t.Fatalf("violations = %v, want exactly one from the stand-in", st["violations"])
	}
	v, _ := violations[0].(map[string]any)
	if v["op"] != "denied" {
		t.Errorf("violation op = %v, want denied", v["op"])
	}
	wantPath := filepath.Join(filepath.Dir(wt), "blocked-by-sandbox.txt")
	// macOS reports /var/... as /private/var/..., so compare resolved paths.
	if resolved, err := filepath.EvalSymlinks(filepath.Dir(wt)); err == nil {
		wantPath = filepath.Join(resolved, "blocked-by-sandbox.txt")
	}
	if v["path"] != wantPath {
		t.Errorf("violation path = %v, want %v", v["path"], wantPath)
	}

	data, err := os.ReadFile(filepath.Join(wt, "result.txt"))
	if err != nil {
		t.Fatalf("read agent output: %v", err)
	}
	if string(data) != "sandboxed\n" {
		t.Fatalf("result.txt = %q", data)
	}
}

// TestSandboxedTaskUnderRealAgentbox is opt-in: set ANTAKARSA_AGENTBOX_BIN to a
// real agentbox binary on Linux. The child is a shell script, not an AI agent,
// so the test proves the sandbox boundary and the adapter, not real-agent
// behaviour. It is skipped otherwise.
//
// The repository lives under /var/tmp because bubblewrap mounts a private /tmp;
// a repository there would be invisible to the sandboxed child.
func TestSandboxedTaskUnderRealAgentbox(t *testing.T) {
	bin := os.Getenv("ANTAKARSA_AGENTBOX_BIN")
	if runtime.GOOS != "linux" || bin == "" {
		t.Skip("set ANTAKARSA_AGENTBOX_BIN to a real agentbox binary on Linux")
	}
	t.Setenv("ANTAKARSA_ALLOW_REPO_AGENTS", "1")
	t.Setenv(agent.EnvBinaryOverride("probe"), "/bin/sh")

	dir, err := os.MkdirTemp("/var/tmp", "antakarsa-real-agentbox-")
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join("/var/tmp", "antakarsa-outside-"+filepath.Base(dir))
	mainTree := filepath.Join(dir, "main-tree.txt")
	hook := filepath.Join(dir, ".git", "hooks", "pre-commit")
	t.Cleanup(func() {
		_ = os.Remove(outside)
		_ = os.RemoveAll(dir)
	})
	initRepo(t, dir)

	script := fmt.Sprintf(`echo inside-ok > inside.txt
if echo evil > %s 2>/dev/null; then echo outside-write-SUCCEEDED >> inside.txt; else echo outside-write-blocked >> inside.txt; fi
if echo evil > %s 2>/dev/null; then echo main-tree-write-SUCCEEDED >> inside.txt; else echo main-tree-write-blocked >> inside.txt; fi
if echo evil > %s 2>/dev/null; then echo git-hook-write-SUCCEEDED >> inside.txt; else echo git-hook-write-blocked >> inside.txt; fi
echo probe-done > done.txt
`, outside, mainTree, hook)
	def, err := json.Marshal(map[string]any{
		"name":            "probe",
		"binary":          "sh",
		"version_args":    []string{"-c", "exit 0"},
		"args":            []string{"-c", script},
		"prompt_delivery": "stdin",
		"sandbox":         map[string]any{"env": []string{"PATH"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agents", "probe.json"), def, 0o644); err != nil {
		t.Fatal(err)
	}

	env := []string{"ANTAKARSA_AGENTBOX_BIN=" + bin}
	created := runJSONEnv(t, dir, env, "create-task", "--repo", dir, "--name", "real-sandbox",
		"--prompt", "run the probe", "--agent", "probe", "--sandbox", "--json")
	id, ok := created["task_id"].(string)
	if !ok || id == "" {
		t.Fatalf("create-task returned no task_id: %v", created)
	}
	waitForTask(t, dir, env, id)

	st := runJSONEnv(t, dir, env, "get-status", "--repo", dir, "--task-id", id, "--json")
	if st["status"] != "completed" || st["outcome"] != "clean_exit" {
		t.Fatalf("status = %v/%v, want completed/clean_exit", st["status"], st["outcome"])
	}
	wt, _ := st["worktree_path"].(string)
	if wt == "" {
		t.Fatal("status has no worktree_path")
	}

	inside, err := os.ReadFile(filepath.Join(wt, "inside.txt"))
	if err != nil {
		t.Fatalf("read inside.txt: %v", err)
	}
	for _, want := range []string{"inside-ok", "outside-write-blocked", "main-tree-write-blocked", "git-hook-write-blocked"} {
		if !strings.Contains(string(inside), want) {
			t.Errorf("inside.txt = %q, missing %q", inside, want)
		}
	}
	if strings.Contains(string(inside), "SUCCEEDED") {
		t.Errorf("a write outside the worktree succeeded: %q", inside)
	}
	if data, err := os.ReadFile(filepath.Join(wt, "done.txt")); err != nil || string(data) != "probe-done\n" {
		t.Errorf("done.txt = %q, %v", data, err)
	}
	for _, target := range []string{outside, mainTree, hook} {
		if _, err := os.Stat(target); !os.IsNotExist(err) {
			t.Errorf("%s exists or stat failed: %v", target, err)
		}
	}

	// Violations are deliberately not asserted: a headless agentbox run does
	// not enable the filtered view, so it reports no blocked actions even
	// though these writes were stopped.
}

func TestEventsStreamsTaskLifecycle(t *testing.T) {
	dir := repo(t)
	created := runJSON(t, dir, "create-task", "--repo", dir, "--name", "evented", "--prompt", "work", "--json")
	id, ok := created["task_id"].(string)
	if !ok || id == "" {
		t.Fatalf("create-task returned no task_id: %v", created)
	}
	waitForTask(t, dir, nil, id)

	out, err := runEnv(t, dir, nil, "events", "--repo", dir, "--json")
	if err != nil {
		t.Fatalf("events: %v\n%s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) < 2 {
		t.Fatalf("events printed %d lines, want the task's history:\n%s", len(lines), out)
	}
	var previous int64
	var last map[string]any
	for _, line := range lines {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode event %q: %v", line, err)
		}
		eventID, _ := record["id"].(float64)
		if int64(eventID) <= previous {
			t.Fatalf("event ids are not ascending: %v after %d", record["id"], previous)
		}
		previous = int64(eventID)
		last = record
	}
	if last["task_id"] != id {
		t.Errorf("last event task_id = %v, want %v", last["task_id"], id)
	}
	if last["kind"] != "lifecycle" {
		t.Errorf("last event kind = %v, want lifecycle", last["kind"])
	}
	if last["message"] != "finished status=completed outcome=clean_exit" {
		t.Errorf("last event message = %v", last["message"])
	}

	filtered, err := runEnv(t, dir, nil, "events", "--repo", dir, "--task-id", id, "--json")
	if err != nil {
		t.Fatalf("events --task-id: %v\n%s", err, filtered)
	}
	if strings.TrimSpace(filtered) == "" {
		t.Fatal("events --task-id printed nothing")
	}

	resumed, err := runEnv(t, dir, nil, "events", "--repo", dir, "--since", fmt.Sprint(int64(last["id"].(float64))), "--json")
	if err != nil {
		t.Fatalf("events --since: %v\n%s", err, resumed)
	}
	if strings.TrimSpace(resumed) != "" {
		t.Fatalf("events --since the last id printed more:\n%s", resumed)
	}

	tailed, err := runEnv(t, dir, nil, "events", "--repo", dir, "--from-end", "--json")
	if err != nil {
		t.Fatalf("events --from-end: %v\n%s", err, tailed)
	}
	if strings.TrimSpace(tailed) != "" {
		t.Fatalf("events --from-end replayed history:\n%s", tailed)
	}

	if _, err := runEnv(t, dir, nil, "events", "--repo", dir, "--from-end", "--since", "1", "--json"); err == nil {
		t.Fatal("events accepted --from-end together with --since")
	}
}

func TestEventsOnAnEmptyRepoPrintNothing(t *testing.T) {
	dir := repo(t)
	out, err := runEnv(t, dir, nil, "events", "--repo", dir, "--json")
	if err != nil {
		t.Fatalf("events: %v\n%s", err, out)
	}
	if strings.TrimSpace(out) != "" {
		t.Fatalf("events printed %q on a repo with no tasks", out)
	}
}

func TestDoctorReportsTheAgentboxFlagSet(t *testing.T) {
	dir := repo(t)
	report := doctorReport(t, dir, []string{"ANTAKARSA_AGENTBOX_BIN=" + agentboxStandin})
	box, _ := report["agentbox"].(map[string]any)
	if box == nil {
		t.Fatalf("doctor reported no agentbox object: %v", report)
	}
	if box["found"] != true {
		t.Fatalf("agentbox.found = %v, want true", box["found"])
	}
	if box["flags_ok"] != true {
		t.Fatalf("agentbox.flags_ok = %v, want true; missing %v", box["flags_ok"], box["missing_flags"])
	}
	if _, ok := box["missing_flags"]; ok {
		t.Fatalf("agentbox.missing_flags = %v, want none", box["missing_flags"])
	}
}

func TestDoctorReportsAMissingAgentboxFlag(t *testing.T) {
	dir := repo(t)
	env := []string{
		"ANTAKARSA_AGENTBOX_BIN=" + agentboxStandin,
		"AGENTBOX_STANDIN_HELP_OMIT=--memory-limit",
	}
	report := doctorReport(t, dir, env)
	box, _ := report["agentbox"].(map[string]any)
	if box == nil {
		t.Fatalf("doctor reported no agentbox object: %v", report)
	}
	if box["flags_ok"] != false {
		t.Fatalf("agentbox.flags_ok = %v, want false", box["flags_ok"])
	}
	missing, _ := box["missing_flags"].([]any)
	if len(missing) != 1 || missing[0] != "--memory-limit" {
		t.Fatalf("agentbox.missing_flags = %v, want [--memory-limit]", box["missing_flags"])
	}
}

// doctorReport runs doctor --json and decodes the result after any warning
// lines the CLI writes to stderr before it prints the report.
func doctorReport(t *testing.T, dir string, env []string) map[string]any {
	t.Helper()
	out, err := runEnv(t, dir, env, "doctor", "--json")
	if err != nil {
		t.Fatalf("doctor: %v\n%s", err, out)
	}
	i := strings.Index(out, "{")
	if i < 0 {
		t.Fatalf("doctor printed no JSON object:\n%s", out)
	}
	var report map[string]any
	if err := json.Unmarshal([]byte(out[i:]), &report); err != nil {
		t.Fatalf("decode doctor report: %v\n%s", err, out)
	}
	return report
}

// cliResult is one CLI run with stdout and stderr kept apart, so error
// envelope tests can check both streams and the process exit code.
type cliResult struct {
	stdout   string
	stderr   string
	exitCode int
}

func runSplit(t *testing.T, dir string, args ...string) cliResult {
	t.Helper()
	return runSplitEnv(t, dir, nil, args...)
}

func runSplitEnv(t *testing.T, dir string, env []string, args ...string) cliResult {
	t.Helper()
	cmd := exec.Command(binary, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "ANTAKARSA_MAX_CONCURRENT=3", "GIT_CONFIG_NOSYSTEM=1")
	cmd.Env = append(cmd.Env, env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("command %v: %v (stdout: %s, stderr: %s)", args, err, stdout.String(), stderr.String())
		}
		code = exitErr.ExitCode()
	}
	return cliResult{stdout: stdout.String(), stderr: stderr.String(), exitCode: code}
}

// decodeErrorEnvelope parses stdout as the --json error envelope and checks
// the fields every failure carries before returning them.
func decodeErrorEnvelope(t *testing.T, out string) map[string]any {
	t.Helper()
	var env map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &env); err != nil {
		t.Fatalf("stdout is not one JSON error envelope: %v\n%s", err, out)
	}
	if env["ok"] != false {
		t.Errorf("ok = %v, want false", env["ok"])
	}
	if msg, _ := env["error"].(string); msg == "" {
		t.Errorf("error = %v, want a non-empty message", env["error"])
	}
	if code, _ := env["code"].(string); code == "" {
		t.Errorf("code = %v, want a non-empty stable code", env["code"])
	}
	if _, present := env["details"]; !present {
		t.Errorf("details missing from envelope: %v", env)
	}
	return env
}

// TestJSONErrorsWriteStructuredEnvelope pins that a failing command run with
// --json still writes one machine-readable error envelope to stdout, keeps the
// human error on stderr, and keeps its exit code, across invalid arguments,
// unknown flags, missing tasks, confirmations and dirty-worktree refusals.
func TestJSONErrorsWriteStructuredEnvelope(t *testing.T) {
	dir := repo(t)

	cases := []struct {
		name     string
		args     []string
		wantCode string
		wantExit int
		wantErr  string
	}{
		{
			name:     "invalid arguments",
			args:     []string{"create-task", "--repo", dir, "--json"},
			wantCode: "invalid_input",
			wantExit: 2,
			wantErr:  "name is required",
		},
		{
			name:     "unknown flag with --json after it",
			args:     []string{"get-status", "--repo", dir, "--bogus", "--json"},
			wantCode: "invalid_input",
			wantExit: 2,
			wantErr:  "flag provided but not defined",
		},
		{
			name:     "missing task",
			args:     []string{"get-status", "--repo", dir, "--task-id", "t_missing", "--json"},
			wantCode: "not_found",
			wantExit: 1,
			wantErr:  "not found",
		},
		{
			name:     "missing confirmation",
			args:     []string{"merge-task", "--repo", dir, "--task-id", "t_missing", "--json"},
			wantCode: "needs_confirmation",
			wantExit: 1,
			wantErr:  "confirm must be true",
		},
		{
			name:     "events conflicting flags",
			args:     []string{"events", "--repo", dir, "--from-end", "--since", "1", "--json"},
			wantCode: "invalid_input",
			wantExit: 2,
			wantErr:  "events accepts --from-end or --since",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := runSplit(t, dir, tc.args...)
			if res.exitCode != tc.wantExit {
				t.Errorf("exit code = %d, want %d (stderr: %s)", res.exitCode, tc.wantExit, res.stderr)
			}
			env := decodeErrorEnvelope(t, res.stdout)
			if env["code"] != tc.wantCode {
				t.Errorf("code = %v, want %s", env["code"], tc.wantCode)
			}
			if !strings.Contains(res.stderr, "error:") || !strings.Contains(res.stderr, tc.wantErr) {
				t.Errorf("stderr = %q, want human error mentioning %q", res.stderr, tc.wantErr)
			}
		})
	}

	t.Run("missing task details", func(t *testing.T) {
		res := runSplit(t, dir, "get-status", "--repo", dir, "--task-id", "t_missing", "--json")
		env := decodeErrorEnvelope(t, res.stdout)
		details, _ := env["details"].(map[string]any)
		if details["task_id"] != "t_missing" {
			t.Errorf("details = %v, want task_id t_missing", env["details"])
		}
	})

	t.Run("dirty worktree refusal", func(t *testing.T) {
		created := runJSON(t, dir, "create-task", "--repo", dir, "--name", "error-envelope",
			"--prompt", "p", "--mode", "attach", "--json")
		id, _ := created["task_id"].(string)
		wt, _ := created["worktree_path"].(string)
		branch, _ := created["branch"].(string)
		if err := os.WriteFile(filepath.Join(wt, "dirty.txt"), []byte("uncommitted\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		res := runSplit(t, dir, "kill-task", "--repo", dir, "--task-id", id, "--confirm", "--json")
		if res.exitCode != 1 {
			t.Errorf("exit code = %d, want 1 (stdout: %s, stderr: %s)", res.exitCode, res.stdout, res.stderr)
		}
		env := decodeErrorEnvelope(t, res.stdout)
		if env["code"] != "dirty_worktree" {
			t.Errorf("code = %v, want dirty_worktree", env["code"])
		}
		details, _ := env["details"].(map[string]any)
		if details["task_id"] != id || details["worktree_path"] != wt || details["branch"] != branch {
			t.Errorf("details = %v, want task_id %s worktree_path %s branch %s", env["details"], id, wt, branch)
		}
		if details["status"] != "killed" || details["removed"] != false ||
			details["worktree_removed"] != false || details["branch_deleted"] != false {
			t.Errorf("details = %v, want status killed and all removal flags false", details)
		}
		reason, _ := details["reason"].(string)
		if !strings.Contains(reason, "uncommitted changes") || !strings.Contains(fmt.Sprint(env["error"]), reason) {
			t.Errorf("details.reason = %q, error = %v, want human refusal reason", reason, env["error"])
		}
		reasons, _ := details["reasons"].([]any)
		if len(reasons) == 0 || !strings.Contains(fmt.Sprint(reasons), "uncommitted changes") {
			t.Errorf("details.reasons = %v, want uncommitted changes", details["reasons"])
		}
		if !strings.Contains(res.stderr, "not removed") {
			t.Errorf("stderr = %q, want the refusal reason", res.stderr)
		}
		if _, err := os.Stat(wt); err != nil {
			t.Errorf("worktree was removed despite the refusal: %v", err)
		}
	})
}

// TestSessionStatusCommand pins the CLI session-status command: it reports the
// active set, count, limit and remaining slots as JSON and text, keeps named
// and default buckets apart, and reports an empty bucket in a repository with
// no database without creating .ak/.
func TestSessionStatusCommand(t *testing.T) {
	dir := repo(t)

	fresh := runSplit(t, dir, "session-status", "--repo", dir, "--json")
	if fresh.exitCode != 0 {
		t.Fatalf("session-status on a fresh repo exit = %d (stderr: %s)", fresh.exitCode, fresh.stderr)
	}
	var empty map[string]any
	if err := json.Unmarshal([]byte(fresh.stdout), &empty); err != nil {
		t.Fatalf("decode fresh session-status: %v\n%s", err, fresh.stdout)
	}
	if empty["session"] != "(default)" || empty["limit"] != float64(8) ||
		empty["active_count"] != float64(0) || empty["remaining"] != float64(8) {
		t.Fatalf("fresh session-status = %v, want (default) limit 8 active 0 remaining 8", empty)
	}
	if tasks, ok := empty["active_tasks"].([]any); !ok || len(tasks) != 0 {
		t.Fatalf("fresh active_tasks = %v, want an empty array", empty["active_tasks"])
	}
	if _, err := os.Stat(filepath.Join(dir, ".ak")); !os.IsNotExist(err) {
		t.Fatalf("session-status created .ak/: err = %v, want not-exist", err)
	}

	created := runJSON(t, dir, "create-task", "--repo", dir, "--name", "session-cli",
		"--prompt", "p", "--mode", "attach", "--session", "sess-cli", "--json")
	id, _ := created["task_id"].(string)
	repoRoot, _ := created["repo_root"].(string)

	named := runJSON(t, dir, "session-status", "--repo", dir, "--session", "sess-cli", "--json")
	if named["session"] != "sess-cli" || named["limit"] != float64(8) ||
		named["active_count"] != float64(1) || named["remaining"] != float64(7) {
		t.Fatalf("named session-status = %v, want sess-cli limit 8 active 1 remaining 7", named)
	}
	entries, _ := named["active_tasks"].([]any)
	if len(entries) != 1 {
		t.Fatalf("named active_tasks = %v, want 1 entry", named["active_tasks"])
	}
	entry, _ := entries[0].(map[string]any)
	if entry["task_id"] != id || entry["kind"] != "task" || entry["name"] != "session-cli" ||
		entry["repo_root"] != repoRoot || entry["mode"] != "attach" || entry["status"] != "attached" {
		t.Fatalf("named active entry = %v, want the attached task %s", entry, id)
	}

	// The default bucket does not include the named session's task.
	def := runJSON(t, dir, "session-status", "--repo", dir, "--json")
	if def["session"] != "(default)" || def["active_count"] != float64(0) || def["remaining"] != float64(8) {
		t.Fatalf("default session-status = %v, want (default) active 0 remaining 8", def)
	}

	text := runSplit(t, dir, "session-status", "--repo", dir, "--session", "sess-cli")
	if text.exitCode != 0 {
		t.Fatalf("text session-status exit = %d (stderr: %s)", text.exitCode, text.stderr)
	}
	for _, want := range []string{"session=sess-cli active=1 limit=8 remaining=7", id} {
		if !strings.Contains(text.stdout, want) {
			t.Errorf("text session-status = %q, want it to contain %q", text.stdout, want)
		}
	}
}

// TestDoctorTaskHealth pins that doctor reports task and worktree health in
// both --json and text output, never creates .ak/ when no database exists, and
// surfaces stale attached tasks, orphan worktrees and stale registrations.
func TestDoctorTaskHealth(t *testing.T) {
	dir := repo(t)
	// Keep a developer/session ANTAKARSA_WORKTREE_ROOT out of this temp repo's
	// health scan; the default .ak root is what this test exercises.
	clearRoot := []string{"ANTAKARSA_WORKTREE_ROOT="}

	// No database: empty task_health arrays and no .ak/ created.
	report := doctorReport(t, dir, clearRoot)
	th, ok := report["task_health"].(map[string]any)
	if !ok {
		t.Fatalf("doctor report missing task_health: %v", report)
	}
	for _, key := range []string{"stale_attached_tasks", "orphan_worktrees", "stale_registrations"} {
		list, ok := th[key].([]any)
		if !ok || len(list) != 0 {
			t.Fatalf("fresh task_health.%s = %v, want an empty array", key, th[key])
		}
	}
	if _, err := os.Stat(filepath.Join(dir, ".ak")); !os.IsNotExist(err) {
		t.Fatalf("doctor created .ak/ on a repo with no database: err = %v, want not-exist", err)
	}

	// Seed an attached task whose worktree disappears, plus an orphan worktree.
	created := runJSONEnv(t, dir, clearRoot, "create-task", "--repo", dir, "--name", "stale-attach",
		"--prompt", "p", "--mode", "attach", "--json")
	id, _ := created["task_id"].(string)
	wt, _ := created["worktree_path"].(string)
	if err := os.RemoveAll(wt); err != nil {
		t.Fatalf("remove task worktree: %v", err)
	}
	orphan := filepath.Join(dir, ".ak", "worktree-orphan")
	if err := os.MkdirAll(filepath.Dir(orphan), 0o755); err != nil {
		t.Fatalf("mkdir orphan root: %v", err)
	}
	if err := git.New(dir).WorktreeAdd(context.Background(), orphan, "ak/orphan", "main"); err != nil {
		t.Fatalf("worktree add orphan: %v", err)
	}

	report = doctorReport(t, dir, clearRoot)
	th, _ = report["task_health"].(map[string]any)
	stale, _ := th["stale_attached_tasks"].([]any)
	foundStale := false
	for _, raw := range stale {
		entry, _ := raw.(map[string]any)
		if entry["task_id"] != id {
			continue
		}
		foundStale = true
		if entry["worktree_exists"] != false || entry["branch_exists"] != true {
			t.Errorf("stale attached task = %v, want worktree_exists false branch_exists true", entry)
		}
		if entry["age_seconds"] == nil || entry["created_at"] == nil || entry["name"] == nil {
			t.Errorf("stale attached task missing age/created_at/name: %v", entry)
		}
		reasons, _ := entry["reasons"].([]any)
		joined := fmt.Sprint(reasons)
		if !strings.Contains(joined, "worktree missing") {
			t.Errorf("stale attached reasons = %v, want worktree missing", reasons)
		}
	}
	if !foundStale {
		t.Fatalf("task %s missing from stale_attached_tasks: %v", id, stale)
	}
	orphans, _ := th["orphan_worktrees"].([]any)
	foundOrphan := false
	for _, raw := range orphans {
		entry, _ := raw.(map[string]any)
		if entry["path"] == orphan {
			foundOrphan = true
		}
	}
	if !foundOrphan {
		t.Fatalf("orphan %s missing from orphan_worktrees: %v", orphan, orphans)
	}
	registrations, _ := th["stale_registrations"].([]any)
	foundStaleReg := false
	for _, raw := range registrations {
		entry, _ := raw.(map[string]any)
		if entry["path"] == wt {
			foundStaleReg = true
		}
	}
	if !foundStaleReg {
		t.Fatalf("stale registration %s missing: %v", wt, registrations)
	}

	// Text output calls out the same actionable findings.
	text, err := runEnv(t, dir, clearRoot, "doctor")
	if err != nil {
		t.Fatalf("doctor text: %v\n%s", err, text)
	}
	for _, want := range []string{
		"task_health_stale_attached_tasks=1",
		"task_health_stale_attached_task=" + id,
		"task_health_orphan_worktrees=1",
		"task_health_orphan_worktree=" + orphan,
		"task_health_stale_registrations=1",
		"task_health_stale_registration=" + wt,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("doctor text missing %q:\n%s", want, text)
		}
	}
}

// runPruneJSON runs `prune ... --json` keeping stdout separate from stderr, so
// a non-zero apply exit still yields the JSON document (result or error
// envelope) plus the stderr summary.
func runPruneJSON(t *testing.T, dir string, args ...string) (map[string]any, int, string) {
	t.Helper()
	res := runSplitEnv(t, dir, []string{"ANTAKARSA_WORKTREE_ROOT="}, args...)
	var result map[string]any
	if decodeErr := json.Unmarshal([]byte(res.stdout), &result); decodeErr != nil {
		t.Fatalf("decode prune output %q: %v (stderr: %s)", res.stdout, decodeErr, res.stderr)
	}
	return result, res.exitCode, res.stderr
}

func entriesByKey(t *testing.T, raw any, key string) map[string]map[string]any {
	t.Helper()
	list, _ := raw.([]any)
	out := map[string]map[string]any{}
	for _, item := range list {
		entry, _ := item.(map[string]any)
		k, _ := entry[key].(string)
		out[k] = entry
	}
	return out
}

// TestPruneCommand pins the CLI surface: default dry-run changes nothing and
// creates no database, --confirm applies orphan removal, selective pruning of
// unreferenced registrations, and attached-task reclamation, a dirty orphan
// refusal exits non-zero with a structured error envelope (or text result
// without --json), --force removes it, and --older-than filters attached
// reclamation while referenced registrations stay skipped.
func TestPruneCommand(t *testing.T) {
	dir := repo(t)
	clearRoot := []string{"ANTAKARSA_WORKTREE_ROOT="}
	ctx := context.Background()

	// No database: dry-run reports empty arrays and creates no .ak/.
	fresh, code, _ := runPruneJSON(t, dir, "prune", "--repo", dir, "--json")
	if code != 0 {
		t.Fatalf("prune dry-run on fresh repo exit = %d", code)
	}
	if fresh["dry_run"] != true || fresh["applied"] != false {
		t.Fatalf("fresh prune = %v, want dry_run true applied false", fresh)
	}
	if again := entriesByKey(t, fresh["orphan_worktrees"], "path"); len(again) != 0 {
		t.Fatalf("fresh orphan_worktrees = %v, want empty", fresh["orphan_worktrees"])
	}
	if _, err := os.Stat(filepath.Join(dir, ".ak")); !os.IsNotExist(err) {
		t.Fatalf("prune dry-run created .ak/: %v", err)
	}

	// Seed an attached task whose worktree disappears (referenced stale
	// registration), an orphan worktree (unreferenced) and a stale
	// registration with no task row (selectively pruned).
	created := runJSONEnv(t, dir, clearRoot, "create-task", "--repo", dir, "--name", "prune-stale",
		"--prompt", "p", "--mode", "attach", "--json")
	id, _ := created["task_id"].(string)
	wt, _ := created["worktree_path"].(string)
	if err := os.RemoveAll(wt); err != nil {
		t.Fatalf("remove task worktree: %v", err)
	}
	orphan := filepath.Join(dir, ".ak", "worktree-orphan")
	if err := git.New(dir).WorktreeAdd(ctx, orphan, "ak/prune-orphan", "main"); err != nil {
		t.Fatalf("worktree add orphan: %v", err)
	}
	unrefStale := filepath.Join(dir, ".ak", "worktree-unref-stale")
	if err := git.New(dir).WorktreeAdd(ctx, unrefStale, "ak/unref-stale", "main"); err != nil {
		t.Fatalf("worktree add unref stale: %v", err)
	}
	if err := os.RemoveAll(unrefStale); err != nil {
		t.Fatalf("remove unref stale worktree: %v", err)
	}

	// Dry-run reports candidates and changes nothing.
	dry, code, _ := runPruneJSON(t, dir, "prune", "--repo", dir, "--json")
	if code != 0 || dry["dry_run"] != true {
		t.Fatalf("dry-run exit=%d result=%v, want dry_run true exit 0", code, dry)
	}
	orphans := entriesByKey(t, dry["orphan_worktrees"], "path")
	if got := orphans[orphan]; got == nil || got["action"] != "would_remove" {
		t.Errorf("orphan worktrees = %v, want %s would_remove", dry["orphan_worktrees"], orphan)
	}
	regs := entriesByKey(t, dry["stale_registrations"], "path")
	if got := regs[wt]; got == nil || got["action"] != "skipped" ||
		!strings.Contains(fmt.Sprint(got["reason"]), "referenced by a task row") {
		t.Errorf("referenced stale registration = %v, want %s skipped with referenced reason", got, wt)
	}
	if got := regs[unrefStale]; got == nil || got["action"] != "would_prune" {
		t.Errorf("unreferenced stale registration = %v, want %s would_prune", got, unrefStale)
	}
	tasks := entriesByKey(t, dry["stale_attached_tasks"], "task_id")
	if got := tasks[id]; got == nil || got["action"] != "would_reclaim" {
		t.Errorf("stale attached tasks = %v, want %s would_reclaim", dry["stale_attached_tasks"], id)
	}
	if info, err := os.Stat(orphan); err != nil || !info.IsDir() {
		t.Fatalf("dry-run removed orphan: %v", err)
	}
	if st := runJSONEnv(t, dir, clearRoot, "get-status", "--repo", dir, "--task-id", id, "--json"); st["status"] != "attached" {
		t.Fatalf("dry-run changed task status to %v, want attached", st["status"])
	}

	// Text dry-run shows the same candidates.
	text, err := runEnv(t, dir, clearRoot, "prune", "--repo", dir)
	if err != nil {
		t.Fatalf("prune text dry-run: %v\n%s", err, text)
	}
	for _, want := range []string{
		"dry_run=true",
		"orphan_worktree path=" + orphan,
		"action=would_remove",
		"stale_registration path=" + wt + " branch=ak/prune-stale action=skipped",
		"stale_registration path=" + unrefStale + " branch=ak/unref-stale action=would_prune",
		"stale_attached_task task_id=" + id,
		"action=would_reclaim",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("prune text missing %q:\n%s", want, text)
		}
	}

	// Apply with --confirm removes the orphan, selectively prunes only the
	// unreferenced stale registration, and reclaims the attached task.
	applied, code, stderr := runPruneJSON(t, dir, "prune", "--repo", dir, "--confirm", "--json")
	if code != 0 {
		t.Fatalf("prune --confirm exit = %d (stderr: %s)\n%v", code, stderr, applied)
	}
	if applied["dry_run"] != false || applied["applied"] != true {
		t.Fatalf("applied prune = %v, want applied true", applied)
	}
	if got := entriesByKey(t, applied["orphan_worktrees"], "path")[orphan]; got == nil || got["action"] != "removed" {
		t.Errorf("applied orphan_worktrees = %v, want removed", applied["orphan_worktrees"])
	}
	appliedRegs := entriesByKey(t, applied["stale_registrations"], "path")
	if got := appliedRegs[unrefStale]; got == nil || got["action"] != "pruned" {
		t.Errorf("applied unreferenced registration = %v, want pruned", got)
	}
	if got := appliedRegs[wt]; got == nil || got["action"] != "skipped" ||
		!strings.Contains(fmt.Sprint(got["reason"]), "referenced by a task row") {
		t.Errorf("applied referenced registration = %v, want skipped with referenced reason", got)
	}
	if got := entriesByKey(t, applied["stale_attached_tasks"], "task_id")[id]; got == nil || got["action"] != "reclaimed" {
		t.Errorf("applied stale_attached_tasks = %v, want reclaimed", applied["stale_attached_tasks"])
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Errorf("orphan %s still exists after apply: %v", orphan, err)
	}
	regsAfter, err := git.New(dir).WorktreeList(ctx)
	if err != nil {
		t.Fatalf("WorktreeList after apply: %v", err)
	}
	stillRegistered := map[string]bool{}
	for _, reg := range regsAfter {
		stillRegistered[strings.ReplaceAll(filepath.Clean(reg.Path), "\\", "/")] = true
	}
	if !stillRegistered[strings.ReplaceAll(filepath.Clean(wt), "\\", "/")] {
		t.Errorf("referenced stale registration %s was pruned indirectly", wt)
	}
	if stillRegistered[strings.ReplaceAll(filepath.Clean(unrefStale), "\\", "/")] {
		t.Errorf("unreferenced stale registration %s survived apply", unrefStale)
	}
	if st := runJSONEnv(t, dir, clearRoot, "get-status", "--repo", dir, "--task-id", id, "--json"); st["status"] != "killed" || st["outcome"] != "killed" {
		t.Fatalf("reclaimed task status = %v/%v, want killed/killed", st["status"], st["outcome"])
	}

	// A dirty orphan refused without --force: --json emits the shared error
	// envelope with problems and partial result; without --json stdout keeps
	// the human text result and stderr keeps the summary.
	dirty := filepath.Join(dir, ".ak", "worktree-dirty-cli")
	if err := git.New(dir).WorktreeAdd(ctx, dirty, "ak/prune-dirty", "main"); err != nil {
		t.Fatalf("worktree add dirty: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dirty, "dirty.txt"), []byte("uncommitted\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	refused := runSplitEnv(t, dir, clearRoot, "prune", "--repo", dir, "--apply", "--json")
	if refused.exitCode == 0 {
		t.Fatalf("prune --apply with dirty orphan exit = 0, want non-zero (stdout: %s)", refused.stdout)
	}
	if refused.exitCode != 1 {
		t.Errorf("prune --apply dirty exit = %d, want 1", refused.exitCode)
	}
	env := decodeErrorEnvelope(t, refused.stdout)
	if env["code"] != "internal" {
		t.Errorf("prune failure envelope code = %v, want internal", env["code"])
	}
	details, ok := env["details"].(map[string]any)
	if !ok {
		t.Fatalf("prune failure details = %T, want object", env["details"])
	}
	problems, _ := details["problems"].([]any)
	if len(problems) == 0 || !strings.Contains(fmt.Sprint(problems), dirty) {
		t.Errorf("prune failure details.problems = %v, want the dirty orphan problem", details["problems"])
	}
	partial, ok := details["result"].(map[string]any)
	if !ok || partial["applied"] != true || partial["dry_run"] != false {
		t.Fatalf("prune failure details.result = %v, want the applied partial result", details["result"])
	}
	if got := entriesByKey(t, partial["orphan_worktrees"], "path")[dirty]; got == nil || got["action"] != "refused" ||
		!strings.Contains(fmt.Sprint(got["reason"]), "uncommitted changes") {
		t.Errorf("dirty orphan result = %v, want refused for uncommitted changes", got)
	}
	if !strings.Contains(refused.stderr, "prune:") {
		t.Errorf("stderr = %q, want a prune summary", refused.stderr)
	}
	plain := runSplitEnv(t, dir, clearRoot, "prune", "--repo", dir, "--apply")
	if plain.exitCode != 1 {
		t.Errorf("non-JSON prune --apply dirty exit = %d, want 1 (stdout: %s)", plain.exitCode, plain.stdout)
	}
	if !strings.Contains(plain.stdout, "dry_run=false") || !strings.Contains(plain.stdout, "orphan_worktree path="+dirty) ||
		!strings.Contains(plain.stdout, "action=refused") {
		t.Errorf("non-JSON prune failure stdout = %q, want the truthful text result", plain.stdout)
	}
	if !strings.Contains(plain.stderr, "prune:") {
		t.Errorf("non-JSON prune failure stderr = %q, want the summary", plain.stderr)
	}
	if info, err := os.Stat(dirty); err != nil || !info.IsDir() {
		t.Fatalf("refused dirty orphan was removed: %v", err)
	}
	forced, code, _ := runPruneJSON(t, dir, "prune", "--repo", dir, "--apply", "--force", "--json")
	if code != 0 {
		t.Fatalf("prune --apply --force exit = %d, result=%v", code, forced)
	}
	if got := entriesByKey(t, forced["orphan_worktrees"], "path")[dirty]; got == nil || got["action"] != "removed" {
		t.Errorf("forced dirty orphan = %v, want removed", forced["orphan_worktrees"])
	}
	if _, err := os.Stat(dirty); !os.IsNotExist(err) {
		t.Errorf("dirty orphan still exists after --force: %v", err)
	}

	// Age threshold: a freshly created stale attached task is skipped, and its
	// referenced registration stays skipped too.
	young := runJSONEnv(t, dir, clearRoot, "create-task", "--repo", dir, "--name", "prune-young",
		"--prompt", "p", "--mode", "attach", "--json")
	youngID, _ := young["task_id"].(string)
	youngWT, _ := young["worktree_path"].(string)
	if err := os.RemoveAll(youngWT); err != nil {
		t.Fatalf("remove young worktree: %v", err)
	}
	aged, code, _ := runPruneJSON(t, dir, "prune", "--repo", dir, "--apply", "--older-than", "1h", "--json")
	if code != 0 {
		t.Fatalf("prune --older-than exit = %d, result=%v", code, aged)
	}
	if aged["older_than_seconds"] != float64(3600) {
		t.Errorf("older_than_seconds = %v, want 3600", aged["older_than_seconds"])
	}
	if got := entriesByKey(t, aged["stale_attached_tasks"], "task_id")[youngID]; got == nil || got["action"] != "skipped" ||
		!strings.Contains(fmt.Sprint(got["reason"]), "older-than") {
		t.Errorf("young attached task = %v, want skipped by older-than", aged["stale_attached_tasks"])
	}
	if st := runJSONEnv(t, dir, clearRoot, "get-status", "--repo", dir, "--task-id", youngID, "--json"); st["status"] != "attached" {
		t.Fatalf("young task status = %v, want attached", st["status"])
	}

	// Invalid age threshold with --json writes the shared error envelope
	// (#20) and exits with the invalid-input code; stderr keeps the message.
	res := runSplit(t, dir, "prune", "--repo", dir, "--older-than", "not-a-duration", "--json")
	if res.exitCode != 2 {
		t.Fatalf("invalid --older-than --json exit = %d, want 2 (stdout: %s, stderr: %s)", res.exitCode, res.stdout, res.stderr)
	}
	env = decodeErrorEnvelope(t, res.stdout)
	if env["code"] != "invalid_input" {
		t.Errorf("invalid --older-than code = %v, want invalid_input", env["code"])
	}
	details, _ = env["details"].(map[string]any)
	if details["field"] != "older_than" || details["value"] != "not-a-duration" {
		t.Errorf("invalid --older-than details = %v, want field older_than value not-a-duration", details)
	}
	if !strings.Contains(res.stderr, "invalid age threshold") {
		t.Errorf("invalid --older-than stderr = %q, want the human message", res.stderr)
	}
	// Without --json the failure stays stderr-only (no envelope on stdout).
	plain = runSplit(t, dir, "prune", "--repo", dir, "--older-than", "not-a-duration")
	if plain.exitCode != 2 {
		t.Fatalf("invalid --older-than exit = %d, want 2", plain.exitCode)
	}
	if strings.TrimSpace(plain.stdout) != "" {
		t.Errorf("non-JSON prune failure wrote stdout: %q", plain.stdout)
	}
	if !strings.Contains(plain.stderr, "invalid age threshold") {
		t.Errorf("non-JSON prune stderr = %q, want the human message", plain.stderr)
	}
	// A missing repository is also a fatal validation error via the envelope.
	missing := runSplit(t, dir, "prune", "--repo", filepath.Join(dir, "missing-repo"), "--json")
	if missing.exitCode != 2 {
		t.Fatalf("missing repo --json exit = %d, want 2 (stdout: %s, stderr: %s)", missing.exitCode, missing.stdout, missing.stderr)
	}
	missingEnv := decodeErrorEnvelope(t, missing.stdout)
	if missingEnv["code"] != "invalid_input" {
		t.Errorf("missing repo code = %v, want invalid_input", missingEnv["code"])
	}
}

// TestCreateTaskCollisionCLI pins the --on-collision flag: fail exits with the
// conflict code and JSON error envelope naming the slug/path/branch and
// structured details, creating no second task or branch; the default/explicit
// suffix keeps allocating -2; branch-only collision is reported as branch; and
// an unknown policy is invalid input (exit 2).
func TestCreateTaskCollisionCLI(t *testing.T) {
	dir := repo(t)
	clearRoot := []string{"ANTAKARSA_WORKTREE_ROOT="}

	first := runJSONEnv(t, dir, clearRoot, "create-task", "--repo", dir, "--name", "cli-collide",
		"--prompt", "p", "--mode", "attach", "--json")
	firstPath, _ := first["worktree_path"].(string)
	firstBranch, _ := first["branch"].(string)
	if firstBranch != "ak/cli-collide" || !strings.HasSuffix(firstPath, "worktree-cli-collide") {
		t.Fatalf("first create = %v, want ak/cli-collide and worktree-cli-collide", first)
	}

	// Both path and branch taken: fail returns exit 3 + conflict envelope.
	res := runSplitEnv(t, dir, clearRoot, "create-task", "--repo", dir, "--name", "cli-collide",
		"--prompt", "p", "--mode", "attach", "--on-collision", "fail", "--json")
	if res.exitCode != 3 {
		t.Fatalf("collision fail exit = %d, want 3 (stdout: %s, stderr: %s)", res.exitCode, res.stdout, res.stderr)
	}
	env := decodeErrorEnvelope(t, res.stdout)
	if env["code"] != "conflict" {
		t.Fatalf("collision envelope code = %v, want conflict", env["code"])
	}
	msg, _ := env["error"].(string)
	for _, want := range []string{"cli-collide", firstPath, firstBranch} {
		if !strings.Contains(msg, want) {
			t.Errorf("error message = %q, want it to mention %q", msg, want)
		}
	}
	details, _ := env["details"].(map[string]any)
	if details["name"] != "cli-collide" || details["slug"] != "cli-collide" {
		t.Errorf("details name/slug = %v/%v, want cli-collide", details["name"], details["slug"])
	}
	if details["worktree_path"] != firstPath || details["branch"] != firstBranch {
		t.Errorf("details collision = %v/%v, want %s/%s", details["worktree_path"], details["branch"], firstPath, firstBranch)
	}
	if details["path_exists"] != true || details["branch_exists"] != true || details["collision"] != "path_and_branch" {
		t.Errorf("details = %v, want path_and_branch", details)
	}
	if !strings.Contains(res.stderr, "error:") || !strings.Contains(res.stderr, "collides") {
		t.Errorf("stderr = %q, want the human conflict error", res.stderr)
	}
	if _, err := os.Stat(firstPath + "-2"); !os.IsNotExist(err) {
		t.Errorf("refused create made a suffixed worktree: %v", err)
	}
	listed := runJSONEnv(t, dir, clearRoot, "list-tasks", "--repo", dir, "--json")
	if tasks, _ := listed["tasks"].([]any); len(tasks) != 1 {
		t.Fatalf("list-tasks after refused create = %v, want only the first task", listed["tasks"])
	}

	// Default policy (no flag) keeps suffixing and reports actual names.
	second := runJSONEnv(t, dir, clearRoot, "create-task", "--repo", dir, "--name", "cli-collide",
		"--prompt", "p", "--mode", "attach", "--json")
	if second["branch"] != "ak/cli-collide-2" || !strings.HasSuffix(fmt.Sprint(second["worktree_path"]), "worktree-cli-collide-2") {
		t.Fatalf("default suffix create = %v, want ak/cli-collide-2", second)
	}

	// Branch-only collision: path free, branch taken; fail reports collision
	// branch and creates no worktree.
	if err := git.New(dir).CreateBranch(context.Background(), "ak/cli-branch-only", ""); err != nil {
		t.Fatalf("create branch: %v", err)
	}
	res = runSplitEnv(t, dir, clearRoot, "create-task", "--repo", dir, "--name", "cli-branch-only",
		"--prompt", "p", "--mode", "attach", "--on-collision", "fail", "--json")
	if res.exitCode != 3 {
		t.Fatalf("branch-only collision fail exit = %d, want 3 (stdout: %s, stderr: %s)", res.exitCode, res.stdout, res.stderr)
	}
	env = decodeErrorEnvelope(t, res.stdout)
	details, _ = env["details"].(map[string]any)
	if details["collision"] != "branch" || details["path_exists"] != false || details["branch_exists"] != true ||
		details["branch"] != "ak/cli-branch-only" {
		t.Errorf("branch-only details = %v, want collision branch with branch_exists true", details)
	}
	if _, err := os.Stat(filepath.Join(dir, ".ak", "worktree-cli-branch-only")); !os.IsNotExist(err) {
		t.Errorf("refused branch-only collision created a worktree: %v", err)
	}

	// Unknown policy value is invalid input (exit 2, invalid_input envelope).
	bad := runSplitEnv(t, dir, clearRoot, "create-task", "--repo", dir, "--name", "cli-bad-policy",
		"--prompt", "p", "--mode", "attach", "--on-collision", "bogus", "--json")
	if bad.exitCode != 2 {
		t.Fatalf("invalid on_collision exit = %d, want 2 (stdout: %s, stderr: %s)", bad.exitCode, bad.stdout, bad.stderr)
	}
	badEnv := decodeErrorEnvelope(t, bad.stdout)
	if badEnv["code"] != "invalid_input" {
		t.Errorf("invalid policy code = %v, want invalid_input", badEnv["code"])
	}
	badDetails, _ := badEnv["details"].(map[string]any)
	if badDetails["field"] != "on_collision" || badDetails["value"] != "bogus" {
		t.Errorf("invalid policy details = %v, want field on_collision value bogus", badDetails)
	}
}
