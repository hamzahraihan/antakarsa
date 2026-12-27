package cli

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/config"
	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/health"
	"github.com/hamzahraihan/antakarsa/internal/mcp"
	"github.com/hamzahraihan/antakarsa/internal/store"
)

func TestSandboxExtraHosts(t *testing.T) {
	cases := []struct {
		name    string
		value   string
		want    []string
		wantErr string
	}{
		{name: "unset", value: "", want: nil},
		{name: "blank", value: "  ", want: nil},
		{
			name:  "two hosts with spaces",
			value: " api.sandbase.ai, 100milionseek.top ",
			want:  []string{"api.sandbase.ai", "100milionseek.top"},
		},
		{name: "empty entry", value: "api.example.com,", wantErr: "empty entry"},
		{name: "scheme is not a hostname", value: "https://api.example.com", wantErr: "not a plain hostname"},
		{name: "port is not a hostname", value: "api.example.com:443", wantErr: "not a plain hostname"},
		{name: "underscore is not a hostname", value: "bad_host", wantErr: "not a plain hostname"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ANTAKARSA_AGENTBOX_EXTRA_HOSTS", tc.value)
			got, err := sandboxExtraHosts()
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("sandboxExtraHosts() = %v, want an error mentioning %q", got, tc.wantErr)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Errorf("error = %q, want it to mention %q", err.Error(), tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("sandboxExtraHosts(): %v", err)
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Errorf("hosts = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMergeNetworkHosts(t *testing.T) {
	got := mergeNetworkHosts(
		[]string{"opencode.ai"},
		[]string{"opencode.ai", "api.sandbase.ai", "API.SANDBASE.AI", "api.anthropic.com"},
	)
	want := "opencode.ai,api.sandbase.ai,api.anthropic.com"
	if strings.Join(got, ",") != want {
		t.Errorf("merged hosts = %v, want %s", got, want)
	}
	if got := mergeNetworkHosts(nil, nil); len(got) != 0 {
		t.Errorf("mergeNetworkHosts(nil, nil) = %v, want empty", got)
	}
}

// TestHandleListTasksWithoutDatabaseIsReadOnly pins that listing tasks in a
// repo where no task has ever run emits the empty list and creates nothing:
// the TUI plugin calls list-tasks passively on load in any repo.
func TestHandleListTasksWithoutDatabaseIsReadOnly(t *testing.T) {
	root := t.TempDir()

	oldStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	os.Stdout = w
	handleListTasks([]string{"--repo", root, "--json"})
	os.Stdout = oldStdout
	if err := w.Close(); err != nil {
		t.Fatalf("close pipe writer: %v", err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read captured stdout: %v", err)
	}
	if err := r.Close(); err != nil {
		t.Errorf("close pipe reader: %v", err)
	}

	if got := strings.TrimSpace(string(out)); got != "{\n  \"tasks\": []\n}" {
		t.Errorf("list-tasks --json = %q, want the empty {tasks: []} shape", got)
	}
	if _, err := os.Stat(filepath.Join(root, ".ak")); !os.IsNotExist(err) {
		t.Errorf("stat .ak after list-tasks: err = %v, want not-exist (no .ak, DB or WAL created)", err)
	}
}

// captureStdout runs fn with os.Stdout redirected to a pipe and returns
// what it wrote, so the RunMCP dispatch can be tested in-process.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	oldStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	os.Stdout = w
	fn()
	os.Stdout = oldStdout
	if err := w.Close(); err != nil {
		t.Fatalf("close pipe writer: %v", err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read captured stdout: %v", err)
	}
	if err := r.Close(); err != nil {
		t.Errorf("close pipe reader: %v", err)
	}
	return string(out)
}

// TestRunMCPVersionMatchesRun pins that the antakarsa-mcp binary reports
// the same --version output as antakarsa: hosts probe both paths with the
// identical command and parse the identical fields.
func TestRunMCPVersionMatchesRun(t *testing.T) {
	plain := captureStdout(t, func() { Run([]string{"--version"}) })
	mcpPlain := captureStdout(t, func() { RunMCP([]string{"--version"}) })
	if mcpPlain != plain {
		t.Errorf("RunMCP --version = %q, want identical to Run --version %q", mcpPlain, plain)
	}
	mcpJSON := captureStdout(t, func() { RunMCP([]string{"--version", "--json"}) })
	runJSON := captureStdout(t, func() { Run([]string{"--version", "--json"}) })
	if mcpJSON != runJSON {
		t.Errorf("RunMCP --version --json = %q, want identical to Run %q", mcpJSON, runJSON)
	}
	if !strings.Contains(mcpJSON, `"contract_version"`) {
		t.Errorf("RunMCP --version --json = %q, want a contract_version field", mcpJSON)
	}
}

// TestRunEventsWithoutDatabaseIsEmpty pins that the events path offered by
// RunMCP is the same read-only stream: in a repo with no database it emits
// nothing and creates nothing, like the console binary.
func TestRunEventsWithoutDatabaseIsEmpty(t *testing.T) {
	root := t.TempDir()
	out := captureStdout(t, func() { RunMCP([]string{"events", "--repo", root, "--json"}) })
	if out != "" {
		t.Errorf("RunMCP events on a fresh repo = %q, want empty", out)
	}
	if _, err := os.Stat(filepath.Join(root, ".ak")); !os.IsNotExist(err) {
		t.Errorf("stat .ak after RunMCP events: err = %v, want not-exist", err)
	}
}

// TestEventsSessionFlagFiltersStream pins the events --session flag: the
// stream carries only the named host session's tasks, while no flag keeps
// the legacy see-all stream.
func TestEventsSessionFlagFiltersStream(t *testing.T) {
	root := t.TempDir()
	ctx := context.Background()
	st, err := store.Open(ctx, health.DefaultDBPath(root))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	for _, tc := range []struct{ id, session, msg string }{
		{"t_cli_a", "sess-a", "alpha-event"},
		{"t_cli_b", "sess-b", "beta-event"},
	} {
		sess := tc.session
		if err := st.Create(ctx, store.Task{
			ID: tc.id, Name: "cli-test", Mode: "attach", Status: "completed",
			RepoRoot: root, WorktreePath: filepath.Join(root, ".ak", "wt-"+tc.id),
			Branch: "ak/" + tc.id, BaseBranch: "main", SessionID: &sess,
		}); err != nil {
			t.Fatalf("Create %s: %v", tc.id, err)
		}
		if err := st.AppendEvent(ctx, tc.id, "log", tc.msg); err != nil {
			t.Fatalf("AppendEvent %s: %v", tc.id, err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	filtered := captureStdout(t, func() {
		Run([]string{"events", "--repo", root, "--json", "--session", "sess-a"})
	})
	if !strings.Contains(filtered, "alpha-event") || strings.Contains(filtered, "beta-event") {
		t.Errorf("events --session sess-a = %q, want only alpha-event", filtered)
	}
	all := captureStdout(t, func() {
		Run([]string{"events", "--repo", root, "--json"})
	})
	if !strings.Contains(all, "alpha-event") || !strings.Contains(all, "beta-event") {
		t.Errorf("events without --session = %q, want both events (legacy see-all)", all)
	}
}

// TestPollDelaySkipsTheIdleSleepAfterAFullBatch pins that a follower that just
// drained a full page reads again immediately: the 1s idle sleep must not cap
// replay at one batch per second.
func TestPollDelaySkipsTheIdleSleepAfterAFullBatch(t *testing.T) {
	if got := pollDelay(eventsBatchLimit, eventsBatchLimit); got != 0 {
		t.Errorf("pollDelay(full batch) = %v, want 0", got)
	}
	for _, batch := range []int{0, 1, eventsBatchLimit - 1} {
		if got := pollDelay(batch, eventsBatchLimit); got != time.Second {
			t.Errorf("pollDelay(%d) = %v, want the 1s idle poll", batch, got)
		}
	}
}

// TestLazyMCPHandlerServesToolsListWithoutWiring pins the cold leg of
// tools/list: discovery is answered from the static schemas, so it neither
// opens the database nor fails on a repo that cannot be wired, while the next
// method that needs the service still wires it.
func TestLazyMCPHandlerServesToolsListWithoutWiring(t *testing.T) {
	blocked := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocked, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	h := &lazyMCPHandler{repo: blocked}

	res, rpcErr := h.Handle(context.Background(), "tools/list", nil)
	if rpcErr != nil {
		t.Fatalf("tools/list: %+v", rpcErr)
	}
	if h.wired != nil || h.inner != nil {
		t.Fatalf("tools/list wired the core: wired=%v inner=%v", h.wired, h.inner)
	}
	result, _ := res.(map[string]any)
	tools, ok := result["tools"].([]any)
	if !ok || len(tools) != len(mcp.ToolNames) {
		t.Fatalf("tools = %v, want %d entries", res, len(mcp.ToolNames))
	}

	if _, rpcErr := h.Handle(context.Background(), "resources/list", nil); rpcErr == nil {
		t.Fatal("resources/list must still wire the core (and fail on an unwireable repo)")
	}
}

// TestRunMCPListTasksMatchesRun pins that the antakarsa-mcp binary offers
// list-tasks with output identical to the console binary: the TUI spawns
// list-tasks on every refresh, and a refusal there would force it back to
// the console binary (a flashing window on a GUI host). On a repo with no
// database both print the empty list and create nothing.
func TestRunMCPListTasksMatchesRun(t *testing.T) {
	root := t.TempDir()
	want := captureStdout(t, func() { Run([]string{"list-tasks", "--repo", root, "--json"}) })
	got := captureStdout(t, func() { RunMCP([]string{"list-tasks", "--repo", root, "--json"}) })
	if got != want {
		t.Errorf("RunMCP list-tasks --json = %q, want identical to Run %q", got, want)
	}
	if !strings.Contains(got, `"tasks": []`) {
		t.Errorf("RunMCP list-tasks --json = %q, want an empty task list", got)
	}
	if _, err := os.Stat(filepath.Join(root, ".ak")); !os.IsNotExist(err) {
		t.Errorf("stat .ak after RunMCP list-tasks: err = %v, want not-exist", err)
	}
}

// TestSandboxPersistentHome pins the per-agent derivation: <root>/sandbox-home/<agent>
// beside the worktree, with path-ish names refused.
func TestSandboxPersistentHome(t *testing.T) {
	wt := filepath.Join("repo", ".ak", "worktree-opencode")
	want := filepath.Join("repo", ".ak", "sandbox-home", "opencode")
	got, err := sandboxPersistentHome(wt, "opencode")
	if err != nil {
		t.Fatalf("sandboxPersistentHome: %v", err)
	}
	if got != want {
		t.Errorf("persistent home = %q, want %q", got, want)
	}
	for _, name := range []string{"", ".", "..", "a/b"} {
		if _, err := sandboxPersistentHome(wt, name); err == nil {
			t.Errorf("sandboxPersistentHome(%q): want an error", name)
		}
	}
}

func ptr[T any](v T) *T { return &v }

// configEnvNames is every environment variable resolveSettings consults.
var configEnvNames = []string{
	"ANTAKARSA_MAX_CONCURRENT",
	"ANTAKARSA_WORKTREE_ROOT",
	"ANTAKARSA_AGENT",
	"ANTAKARSA_SANDBOX",
	"ANTAKARSA_AGENTBOX_BIN",
	"ANTAKARSA_AGENTBOX_ALLOW_MNT",
	"ANTAKARSA_AGENTBOX_EXTRA_HOSTS",
	"ANTAKARSA_SANDBOX_CPUS",
	"ANTAKARSA_SANDBOX_MEMORY_MB",
}

func clearConfigEnv(t *testing.T) {
	t.Helper()
	for _, name := range configEnvNames {
		t.Setenv(name, "")
	}
}

func TestResolveStringPrecedence(t *testing.T) {
	file := "file-value"
	cases := []struct {
		name       string
		flag, env  string
		file       *string
		def        string
		want       string
		wantSource config.Source
	}{
		{"flag wins", "flag-value", "env-value", &file, "default", "flag-value", config.SourceFlag},
		{"env wins over file", "", "env-value", &file, "default", "env-value", config.SourceEnv},
		{"file wins over default", "", "", &file, "default", "file-value", config.SourceFile},
		{"default when nothing is set", "", "", nil, "default", "default", config.SourceDefault},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ANTAKARSA_TEST_VALUE", tc.env)
			got, source := resolveString(tc.flag, "ANTAKARSA_TEST_VALUE", tc.file, tc.def)
			if got != tc.want || source != tc.wantSource {
				t.Errorf("resolveString = (%q, %q), want (%q, %q)", got, source, tc.want, tc.wantSource)
			}
		})
	}
}

func TestResolveIntPrecedence(t *testing.T) {
	cases := []struct {
		name       string
		env        string
		file       *int
		def        int
		want       int
		wantSource config.Source
	}{
		{"env wins", "5", ptr(3), 2, 5, config.SourceEnv},
		{"invalid env falls through to file", "not-a-number", ptr(3), 2, 3, config.SourceFile},
		{"negative env falls through to file", "-1", ptr(3), 2, 3, config.SourceFile},
		{"file wins over default", "", ptr(3), 2, 3, config.SourceFile},
		{"default when nothing is set", "", nil, 2, 2, config.SourceDefault},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ANTAKARSA_TEST_INT", tc.env)
			got, source := resolveInt("ANTAKARSA_TEST_INT", tc.file, tc.def)
			if got != tc.want || source != tc.wantSource {
				t.Errorf("resolveInt = (%d, %q), want (%d, %q)", got, source, tc.want, tc.wantSource)
			}
		})
	}
}

// TestResolveBoolPrecedence pins the presence-preserving bool rule: a false in
// the file beats a default true, and an environment value still beats the file.
func TestResolveBoolPrecedence(t *testing.T) {
	cases := []struct {
		name       string
		flag       bool
		env        string
		file       *bool
		def        bool
		want       bool
		wantSource config.Source
	}{
		{"flag wins", true, "1", ptr(false), false, true, config.SourceFlag},
		{"env wins over file false", false, "1", ptr(false), true, true, config.SourceEnv},
		{"env false wins over file true", false, "0", ptr(true), false, false, config.SourceEnv},
		{"file false beats default true", false, "", ptr(false), true, false, config.SourceFile},
		{"default when nothing is set", false, "", nil, true, true, config.SourceDefault},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ANTAKARSA_TEST_BOOL", tc.env)
			got, source := resolveBool(tc.flag, "ANTAKARSA_TEST_BOOL", tc.file, tc.def)
			if got != tc.want || source != tc.wantSource {
				t.Errorf("resolveBool = (%t, %q), want (%t, %q)", got, source, tc.want, tc.wantSource)
			}
		})
	}
}

func TestResolvePresenceBoolPrecedence(t *testing.T) {
	cases := []struct {
		name       string
		env        string
		file       *bool
		def        bool
		want       bool
		wantSource config.Source
	}{
		{"env presence wins even when false-looking", "0", ptr(false), false, true, config.SourceEnv},
		{"file wins when env is unset", "", ptr(true), false, true, config.SourceFile},
		{"file false beats default true", "", ptr(false), true, false, config.SourceFile},
		{"default when nothing is set", "", nil, true, true, config.SourceDefault},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ANTAKARSA_TEST_PRESENCE", tc.env)
			got, source := resolvePresenceBool("ANTAKARSA_TEST_PRESENCE", tc.file, tc.def)
			if got != tc.want || source != tc.wantSource {
				t.Errorf("resolvePresenceBool = (%t, %q), want (%t, %q)", got, source, tc.want, tc.wantSource)
			}
		})
	}
}

// TestResolveSettingsFromConfigFile pins every key's file value when no flag
// or env var is set.
func TestResolveSettingsFromConfigFile(t *testing.T) {
	clearConfigEnv(t)
	hosts := []string{"api.example.com"}
	cfg := config.Config{
		MaxConcurrent:      ptr(3),
		WorktreeRoot:       ptr("/tmp/worktrees"),
		Agent:              ptr("opencode"),
		Sandbox:            ptr(true),
		AgentboxBin:        ptr("/opt/agentbox"),
		AgentboxAllowMnt:   ptr(true),
		AgentboxExtraHosts: &hosts,
		SandboxCPUSeconds:  ptr(60),
		SandboxMemoryMB:    ptr(1024),
	}
	settings, err := resolveSettings(cfg, "", false)
	if err != nil {
		t.Fatalf("resolveSettings: %v", err)
	}
	if settings.MaxConcurrent != 3 || settings.WorktreeRoot != "/tmp/worktrees" ||
		settings.Agent != "opencode" || !settings.Sandbox ||
		settings.AgentboxBin != "/opt/agentbox" || !settings.AgentboxAllowMnt ||
		strings.Join(settings.AgentboxExtraHosts, ",") != "api.example.com" ||
		settings.SandboxCPUSeconds != 60 || settings.SandboxMemoryMB != 1024 {
		t.Fatalf("settings = %+v, want every value from the file", settings)
	}
	for _, key := range []string{
		config.KeyMaxConcurrent, config.KeyWorktreeRoot, config.KeyAgent,
		config.KeySandbox, config.KeyAgentboxBin, config.KeyAgentboxAllowMnt,
		config.KeyAgentboxExtraHosts, config.KeySandboxCPUSeconds, config.KeySandboxMemoryMB,
	} {
		if settings.Sources[key] != config.SourceFile {
			t.Errorf("source(%s) = %q, want file", key, settings.Sources[key])
		}
	}
}

func TestResolveSettingsEnvBeatsFile(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("ANTAKARSA_MAX_CONCURRENT", "7")
	t.Setenv("ANTAKARSA_WORKTREE_ROOT", "/env/worktrees")
	t.Setenv("ANTAKARSA_AGENT", "gemini")
	t.Setenv("ANTAKARSA_SANDBOX", "1")
	t.Setenv("ANTAKARSA_AGENTBOX_BIN", "/env/agentbox")
	t.Setenv("ANTAKARSA_AGENTBOX_ALLOW_MNT", "0")
	t.Setenv("ANTAKARSA_AGENTBOX_EXTRA_HOSTS", "env.example.com")
	t.Setenv("ANTAKARSA_SANDBOX_CPUS", "90")
	t.Setenv("ANTAKARSA_SANDBOX_MEMORY_MB", "2048")

	hosts := []string{"file.example.com"}
	cfg := config.Config{
		MaxConcurrent:      ptr(3),
		WorktreeRoot:       ptr("/file/worktrees"),
		Agent:              ptr("opencode"),
		Sandbox:            ptr(false),
		AgentboxBin:        ptr("/file/agentbox"),
		AgentboxAllowMnt:   ptr(false),
		AgentboxExtraHosts: &hosts,
		SandboxCPUSeconds:  ptr(60),
		SandboxMemoryMB:    ptr(1024),
	}
	settings, err := resolveSettings(cfg, "", false)
	if err != nil {
		t.Fatalf("resolveSettings: %v", err)
	}
	if settings.MaxConcurrent != 7 || settings.WorktreeRoot != "/env/worktrees" ||
		settings.Agent != "gemini" || !settings.Sandbox ||
		settings.AgentboxBin != "/env/agentbox" || !settings.AgentboxAllowMnt ||
		strings.Join(settings.AgentboxExtraHosts, ",") != "env.example.com" ||
		settings.SandboxCPUSeconds != 90 || settings.SandboxMemoryMB != 2048 {
		t.Fatalf("settings = %+v, want every value from the environment", settings)
	}
	for _, key := range []string{
		config.KeyMaxConcurrent, config.KeyWorktreeRoot, config.KeyAgent,
		config.KeySandbox, config.KeyAgentboxBin, config.KeyAgentboxAllowMnt,
		config.KeyAgentboxExtraHosts, config.KeySandboxCPUSeconds, config.KeySandboxMemoryMB,
	} {
		if settings.Sources[key] != config.SourceEnv {
			t.Errorf("source(%s) = %q, want env", key, settings.Sources[key])
		}
	}
}

func TestResolveSettingsFlagBeatsEnvAndFile(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("ANTAKARSA_AGENT", "gemini")
	t.Setenv("ANTAKARSA_SANDBOX", "")
	cfg := config.Config{Agent: ptr("opencode"), Sandbox: ptr(false)}
	settings, err := resolveSettings(cfg, "claude", true)
	if err != nil {
		t.Fatalf("resolveSettings: %v", err)
	}
	if settings.Agent != "claude" || settings.Sources[config.KeyAgent] != config.SourceFlag {
		t.Errorf("agent = %q from %q, want the flag", settings.Agent, settings.Sources[config.KeyAgent])
	}
	if !settings.Sandbox || settings.Sources[config.KeySandbox] != config.SourceFlag {
		t.Errorf("sandbox = %t from %q, want the flag", settings.Sandbox, settings.Sources[config.KeySandbox])
	}
}

func TestResolveSettingsDefaultsWithoutConfig(t *testing.T) {
	clearConfigEnv(t)
	settings, err := resolveSettings(config.Config{}, "", false)
	if err != nil {
		t.Fatalf("resolveSettings: %v", err)
	}
	if settings.MaxConcurrent != 2 || settings.WorktreeRoot != "" || settings.Agent != "" ||
		settings.Sandbox || settings.AgentboxBin != "" || settings.AgentboxAllowMnt ||
		settings.AgentboxExtraHosts != nil || settings.SandboxCPUSeconds != 0 || settings.SandboxMemoryMB != 0 {
		t.Fatalf("settings = %+v, want every default", settings)
	}
}

func TestResolveSettingsRejectsInvalidEnvHosts(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("ANTAKARSA_AGENTBOX_EXTRA_HOSTS", "https://api.example.com")
	if _, err := resolveSettings(config.Config{}, "", false); err == nil {
		t.Fatal("resolveSettings accepted a non-hostname allowlist entry")
	}
}

// TestPruneProblemsErrorEnvelope pins the failure envelope built when prune
// finishes with refusals or failures: general error code, human message with
// the problems, and details carrying both the problem list and the partial
// result.
func TestPruneProblemsErrorEnvelope(t *testing.T) {
	reason := "worktree has uncommitted changes; pass --force to remove"
	result := contract.PruneResult{
		DryRun:  false,
		Applied: true,
		Force:   false,
		OrphanWorktrees: []contract.PruneOrphanWorktree{{
			Path:   "/repo/.ak/worktree-dirty",
			Name:   "worktree-dirty",
			Root:   "/repo/.ak",
			Action: "refused",
			Reason: &reason,
		}},
		StaleRegistrations: []contract.PruneStaleRegistration{},
		StaleAttachedTasks: []contract.PruneStaleAttachedTask{},
	}
	problems := []string{"orphan /repo/.ak/worktree-dirty: refused: " + reason}
	env := contract.ErrorEnvelopeFor(pruneProblemsError(result, problems))
	if env.OK || env.Code != contract.CodeInternal {
		t.Fatalf("envelope = %+v, want ok false code internal", env)
	}
	if !strings.Contains(env.Error, problems[0]) {
		t.Errorf("envelope.error = %q, want it to include the problem", env.Error)
	}
	details := env.Details
	if details == nil {
		t.Fatal("envelope details are nil")
	}
	gotProblems, ok := details["problems"].([]string)
	if !ok || len(gotProblems) != 1 || gotProblems[0] != problems[0] {
		t.Errorf("details.problems = %v, want %v", details["problems"], problems)
	}
	gotResult, ok := details["result"].(contract.PruneResult)
	if !ok || !gotResult.Applied || len(gotResult.OrphanWorktrees) != 1 {
		t.Errorf("details.result = %#v, want the partial applied result", details["result"])
	}
}

func TestMain(m *testing.M) {
	// Keep config lookups in tests off the real user directory.
	dir, err := os.MkdirTemp("", "antakarsa-cli-config-")
	if err == nil {
		_ = os.Setenv("ANTAKARSA_CONFIG", filepath.Join(dir, "config.json"))
	}
	code := m.Run()
	if dir != "" {
		_ = os.RemoveAll(dir)
	}
	os.Exit(code)
}
