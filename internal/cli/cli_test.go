package cli

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/mcp"
	"github.com/hamzahraihan/antakarsa/internal/store"
	"github.com/hamzahraihan/antakarsa/internal/worktree"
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
	st, err := store.Open(ctx, filepath.Join(root, worktree.DefaultRoot, defaultDBName))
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
