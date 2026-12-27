package doctor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/runner"
	"github.com/hamzahraihan/antakarsa/internal/store"
)

func fakeProber(ctx context.Context, name string) (string, bool) {
	if name == "claude" {
		return "1.0.127", true
	}
	return "", false
}

func TestCollectReportsVersionsAndAdapters(t *testing.T) {
	report := Collect(context.Background(), t.TempDir(), fakeProber)
	if report.BinaryVersion == "" || report.ContractVersion == "" || report.GoVersion == "" {
		t.Fatalf("versions missing: %+v", report)
	}
	if report.ContractVersion != contract.ContractVersion {
		t.Fatalf("contract version: %s", report.ContractVersion)
	}
	if report.Platform == "" {
		t.Fatal("platform missing")
	}
	if report.AgentsError != "" {
		t.Fatalf("unexpected adapter load error: %s", report.AgentsError)
	}

	got := make([]string, 0, len(report.Agents))
	found := 0
	for _, a := range report.Agents {
		got = append(got, a.Name)
		if a.Attach {
			t.Fatalf("attach must stay unverified for %s", a.Name)
		}
		if a.Found {
			found++
			if a.Name != "claude" || a.Version != "1.0.127" || !a.Launch {
				t.Fatalf("unexpected detected agent: %+v", a)
			}
		}
	}
	if names := strings.Join(got, ","); names != "fake,claude,gemini,opencode" {
		t.Fatalf("adapters = %q, want fake,claude,gemini,opencode", names)
	}
	if found != 1 {
		t.Fatalf("want one detected agent, got %d", found)
	}
	// No built-in (and not the fake, whose Detect does not claim it either)
	// claims plugins-none support: the sole built-in claimant was removed
	// in 1.14.0, so plugins-none is now generic-only.
	for _, a := range report.Agents {
		if a.PluginsNone {
			t.Fatalf("%s claims it can run without host plugins", a.Name)
		}
	}
}

func TestCollectListsDataFileAgent(t *testing.T) {
	dir := t.TempDir()
	agentsDir := filepath.Join(dir, "agents")
	if err := os.MkdirAll(agentsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	def := `{"name":"testagent","binary":"testagent-bin","args":["run","{workdir}","{prompt}"]}`
	if err := os.WriteFile(filepath.Join(agentsDir, "testagent.json"), []byte(def), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANTAKARSA_AGENTS_DIR", agentsDir)
	t.Setenv("ANTAKARSA_ALLOW_REPO_AGENTS", "")

	report := Collect(context.Background(), dir, fakeProber)
	if len(report.Agents) != 5 {
		t.Fatalf("adapters = %d, want 5: %+v", len(report.Agents), report.Agents)
	}
	if report.Agents[4].Name != "testagent" {
		t.Fatalf("data-file agent = %+v", report.Agents[4])
	}
	for _, a := range report.Agents {
		if a.Launch != a.Found {
			t.Fatalf("%s: launch=%v found=%v, want a mode only for a detected agent", a.Name, a.Launch, a.Found)
		}
	}
	if !strings.Contains(report.Text(), "agent=testagent") {
		t.Fatalf("text does not list the data-file agent: %s", report.Text())
	}
}

func TestCollectRecordsMalformedDefinition(t *testing.T) {
	dir := t.TempDir()
	agentsDir := filepath.Join(dir, "agents")
	if err := os.MkdirAll(agentsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentsDir, "bad.json"), []byte(`{"name":"broken"`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANTAKARSA_AGENTS_DIR", agentsDir)
	t.Setenv("ANTAKARSA_ALLOW_REPO_AGENTS", "")

	report := Collect(context.Background(), dir, fakeProber)
	if report.AgentsError == "" || !strings.Contains(report.AgentsError, "bad.json") {
		t.Fatalf("agents error = %q, want it to name the file", report.AgentsError)
	}
	if len(report.Agents) != 4 {
		t.Fatalf("built-in adapters were lost: %+v", report.Agents)
	}
	if !strings.Contains(report.Text(), "agents_error=") {
		t.Fatalf("text does not report the adapter error: %s", report.Text())
	}
}

func TestCollectReportsConfigFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"max_concurrent": 3}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANTAKARSA_CONFIG", path)

	report := Collect(context.Background(), t.TempDir(), fakeProber)
	if report.Config.Path != path || !report.Config.Loaded || report.Config.Error != "" {
		t.Fatalf("config = %+v, want the loaded file at %s", report.Config, path)
	}
	text := report.Text()
	if !strings.Contains(text, "config_path="+path) || !strings.Contains(text, "config_loaded=true") {
		t.Fatalf("text does not report the config: %s", text)
	}
	if err := contract.ValidateResult("doctor", report); err != nil {
		t.Fatalf("doctor report does not match schemas/doctor.json: %v", err)
	}
}

func TestCollectReportsMissingConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	t.Setenv("ANTAKARSA_CONFIG", path)

	report := Collect(context.Background(), t.TempDir(), fakeProber)
	if report.Config.Path != path || report.Config.Loaded || report.Config.Error != "" {
		t.Fatalf("config = %+v, want the missing file reported without an error", report.Config)
	}
	if !strings.Contains(report.Text(), "config_loaded=false") {
		t.Fatalf("text does not report the missing config: %s", report.Text())
	}
}

func TestCollectReportsMalformedConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"max_concurrent":`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANTAKARSA_CONFIG", path)

	report := Collect(context.Background(), t.TempDir(), fakeProber)
	if report.Config.Path != path || report.Config.Loaded {
		t.Fatalf("config = %+v, want the malformed file not loaded", report.Config)
	}
	if !strings.Contains(report.Config.Error, path) {
		t.Fatalf("config error = %q, want it to name the file", report.Config.Error)
	}
	if !strings.Contains(report.Text(), `config_error="`) {
		t.Fatalf("text does not report the config error: %s", report.Text())
	}
}

func TestBinarySourceReportsTheOverride(t *testing.T) {
	t.Setenv("ANTAKARSA_BIN", `C:\tools\antakarsa.exe`)

	report := Collect(context.Background(), t.TempDir(), fakeProber)
	if report.Binary != `C:\tools\antakarsa.exe` {
		t.Fatalf("binary = %q, want the override", report.Binary)
	}
	if report.BinarySource != "override" {
		t.Fatalf("binary source = %q, want override", report.BinarySource)
	}
	if !strings.Contains(report.Text(), "binary_source=override") {
		t.Fatalf("text does not report the source: %s", report.Text())
	}
}

func TestReportValidatesAgainstSchema(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	bad := []byte(`{"name":`)
	if err := os.WriteFile(filepath.Join(dir, "agents", "bad.json"), bad, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANTAKARSA_AGENTS_DIR", filepath.Join(dir, "agents"))
	t.Setenv("ANTAKARSA_ALLOW_REPO_AGENTS", "")
	report := Collect(context.Background(), dir, fakeProber)
	if report.AgentsError == "" {
		t.Fatal("expected a malformed definition to be reported")
	}
	if err := contract.ValidateResult("doctor", report); err != nil {
		t.Fatalf("doctor report does not match schemas/doctor.json: %v", err)
	}
}

// TestCollectTaskHealthAbsentDatabase pins the read-only rule: doctor on a
// repository with no task database reports empty task-health arrays, does not
// create .ak/ or the database, and renders the task-health fields in text.
func TestCollectTaskHealthAbsentDatabase(t *testing.T) {
	t.Setenv("ANTAKARSA_WORKTREE_ROOT", "")
	dir := t.TempDir()
	report := Collect(context.Background(), dir, fakeProber)
	th := report.TaskHealth
	if th.StaleAttachedTasks == nil || th.OrphanWorktrees == nil || th.StaleRegistrations == nil {
		t.Fatalf("task_health arrays must be non-nil: %+v", th)
	}
	if len(th.StaleAttachedTasks) != 0 || len(th.OrphanWorktrees) != 0 || len(th.StaleRegistrations) != 0 {
		t.Fatalf("task health without a database = %+v, want no findings", th)
	}
	if _, err := os.Stat(filepath.Join(dir, ".ak")); !os.IsNotExist(err) {
		t.Fatalf("doctor created .ak/: err = %v, want not-exist", err)
	}
	if err := contract.ValidateResult("doctor", report); err != nil {
		t.Fatalf("report with empty task_health does not match schema: %v", err)
	}
	text := report.Text()
	for _, want := range []string{
		"task_health_stale_attached_tasks=0",
		"task_health_orphan_worktrees=0",
		"task_health_stale_registrations=0",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("text missing %q:\n%s", want, text)
		}
	}
}

// TestCollectTaskHealthReportsStaleAttachedAndOrphans pins that doctor carries
// stale attached tasks and orphan worktree directories in both the report and
// its text rendering.
func TestCollectTaskHealthReportsStaleAttachedAndOrphans(t *testing.T) {
	t.Setenv("ANTAKARSA_WORKTREE_ROOT", "")
	dir := t.TempDir()
	dbPath := filepath.Join(dir, ".ak", "antakarsa.db")
	st, err := store.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	created := time.Now().UTC().Add(-2 * time.Hour)
	if err := st.Create(context.Background(), store.Task{
		ID: "t_stale_attach", Name: "stale-attach", Title: "stale-attach", Prompt: "p",
		Mode: "attach", Status: string(contract.StatusAttached), Outcome: "unknown", Agent: "fake",
		RepoRoot: dir, WorktreePath: filepath.Join(dir, ".ak", "worktree-gone"),
		Branch: "ak/gone", BaseBranch: "main", CreatedAt: created,
	}); err != nil {
		t.Fatalf("Create stale task: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close store: %v", err)
	}
	orphan := filepath.Join(dir, ".ak", "worktree-orphan")
	if err := os.MkdirAll(orphan, 0o755); err != nil {
		t.Fatal(err)
	}

	report := Collect(context.Background(), dir, fakeProber)
	th := report.TaskHealth
	if len(th.StaleAttachedTasks) != 1 {
		t.Fatalf("stale attached tasks = %+v, want one", th.StaleAttachedTasks)
	}
	stale := th.StaleAttachedTasks[0]
	if stale.TaskID != "t_stale_attach" || stale.Name != "stale-attach" || stale.WorktreeExists ||
		stale.BranchExists || stale.BranchMerged || stale.AgeSeconds < 7000 {
		t.Fatalf("stale attached task = %+v, want missing worktree and branch with age", stale)
	}
	if got := strings.Join(stale.Reasons, ","); got != "worktree missing,branch missing" {
		t.Errorf("reasons = %q, want worktree missing,branch missing", got)
	}
	if len(th.OrphanWorktrees) != 1 || th.OrphanWorktrees[0].Path != orphan {
		t.Fatalf("orphan worktrees = %+v, want %s", th.OrphanWorktrees, orphan)
	}
	if err := contract.ValidateResult("doctor", report); err != nil {
		t.Fatalf("report with findings does not match schema: %v", err)
	}
	text := report.Text()
	for _, want := range []string{
		"task_health_stale_attached_tasks=1",
		"task_health_stale_attached_task=t_stale_attach name=stale-attach",
		"worktree_exists=false branch_exists=false branch_merged=false",
		"task_health_orphan_worktrees=1",
		"task_health_orphan_worktree=" + orphan,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("text missing %q:\n%s", want, text)
		}
	}
}

func TestBinaryLookupHonoursOverride(t *testing.T) {
	t.Setenv("ANTAKARSA_BIN", "/opt/antakarsa/custom")
	report := Collect(context.Background(), t.TempDir(), fakeProber)
	if report.Binary != "/opt/antakarsa/custom" {
		t.Fatalf("binary override ignored: %s", report.Binary)
	}
}

func TestTextContainsEveryField(t *testing.T) {
	report := Collect(context.Background(), t.TempDir(), fakeProber)
	text := report.Text()
	for _, field := range []string{"binary=", "binary_source=", "config_path=", "config_loaded=", "binary_version=", "contract_version=", "go_version=", "git_version=", "platform=", "supported=", "cross_boundary=", "agentbox_found=", "agentbox_contract_version=", "agent=claude", "plugins_none="} {
		if !strings.Contains(text, field) {
			t.Fatalf("text missing %s: %s", field, text)
		}
	}
}

func TestCollectReportsAgentbox(t *testing.T) {
	t.Setenv("ANTAKARSA_AGENTBOX_BIN", "/opt/agentbox")
	var sandboxBinary, flagBinary string
	report := CollectWithOptions(context.Background(), t.TempDir(), fakeProber,
		func(_ context.Context, binary string) (string, string, bool) {
			sandboxBinary = binary
			return binary, "0.4.2", true
		},
		func(_ context.Context, binary string) ([]string, error) {
			flagBinary = binary
			return nil, nil
		})
	if sandboxBinary != "/opt/agentbox" {
		t.Fatalf("prober got binary %q, want the override", sandboxBinary)
	}
	if flagBinary != "/opt/agentbox" {
		t.Fatalf("flag prober got binary %q, want the probed path", flagBinary)
	}
	if !report.Agentbox.Found || report.Agentbox.Path != "/opt/agentbox" || report.Agentbox.Version != "0.4.2" {
		t.Fatalf("agentbox = %+v, want the probed binary", report.Agentbox)
	}
	if !report.Agentbox.FlagsOK || len(report.Agentbox.MissingFlags) != 0 {
		t.Fatalf("agentbox flags = %+v, want all required flags advertised", report.Agentbox)
	}
	if report.Agentbox.ContractVersion != runner.AgentboxContractVersion {
		t.Fatalf("agentbox contract version = %d, want the runner's %d", report.Agentbox.ContractVersion, runner.AgentboxContractVersion)
	}
	text := report.Text()
	for _, field := range []string{"agentbox_found=true", "agentbox_path=/opt/agentbox", `agentbox_version="0.4.2"`, "agentbox_flags_ok=true", fmt.Sprintf("agentbox_contract_version=%d", runner.AgentboxContractVersion)} {
		if !strings.Contains(text, field) {
			t.Fatalf("text missing %q: %s", field, text)
		}
	}
}

func TestCollectReportsMissingAgentboxFlags(t *testing.T) {
	t.Setenv("ANTAKARSA_AGENTBOX_BIN", "/opt/agentbox")
	report := CollectWithOptions(context.Background(), t.TempDir(), fakeProber,
		func(context.Context, string) (string, string, bool) { return "/opt/agentbox", "0.4.2", true },
		func(context.Context, string) ([]string, error) {
			return []string{"--memory-limit"}, nil
		})
	if report.Agentbox.FlagsOK {
		t.Fatalf("agentbox flags = %+v, want the missing flag reported", report.Agentbox)
	}
	if len(report.Agentbox.MissingFlags) != 1 || report.Agentbox.MissingFlags[0] != "--memory-limit" {
		t.Fatalf("missing flags = %v, want [--memory-limit]", report.Agentbox.MissingFlags)
	}
	if text := report.Text(); !strings.Contains(text, "agentbox_flags_ok=false") ||
		!strings.Contains(text, "agentbox_missing_flags=--memory-limit") {
		t.Fatalf("text does not explain the flag mismatch: %s", text)
	}
}

func TestCollectReportsAFlagProbeFailure(t *testing.T) {
	t.Setenv("ANTAKARSA_AGENTBOX_BIN", "/opt/agentbox")
	report := CollectWithOptions(context.Background(), t.TempDir(), fakeProber,
		func(context.Context, string) (string, string, bool) { return "/opt/agentbox", "0.4.2", true },
		func(context.Context, string) ([]string, error) { return nil, errors.New("boom") })
	if report.Agentbox.FlagsOK {
		t.Fatalf("agentbox flags = %+v, want a failed check to report false", report.Agentbox)
	}
	if !strings.Contains(report.Agentbox.FlagsError, "boom") {
		t.Fatalf("flags error = %q, want the probe failure", report.Agentbox.FlagsError)
	}
	if text := report.Text(); !strings.Contains(text, `agentbox_flags_error="`) {
		t.Fatalf("text does not explain the failed check: %s", text)
	}
}

func TestCollectReportsAMissingAgentbox(t *testing.T) {
	report := CollectWithOptions(context.Background(), t.TempDir(), fakeProber,
		func(context.Context, string) (string, string, bool) { return "", "", false }, nil)
	if report.Agentbox.Found || report.Agentbox.Path != "" || report.Agentbox.Version != "" {
		t.Fatalf("agentbox = %+v, want not found", report.Agentbox)
	}
	if report.Agentbox.ContractVersion != runner.AgentboxContractVersion {
		t.Fatalf("agentbox contract version = %d, want %d even when not found", report.Agentbox.ContractVersion, runner.AgentboxContractVersion)
	}
	if text := report.Text(); !strings.Contains(text, "agentbox_found=false") {
		t.Fatalf("text missing the agentbox line: %s", text)
	}
}

func TestBinarySourceIsOneOfTheKnownValues(t *testing.T) {
	report := Collect(context.Background(), t.TempDir(), fakeProber)
	known := map[string]bool{"override": true, "bundled": true, "path": true, "fallback": true}
	if !known[report.BinarySource] {
		t.Fatalf("binary source = %q, want one of override, bundled, path, fallback", report.BinarySource)
	}
}

// TestMain makes binary probing deterministic: no test executes a real
// antakarsa found on PATH. Tests that need probed versions stub
// probeBinaryVersions themselves (see stubBinaryProber).
func TestMain(m *testing.M) {
	// Keep the config lookup off the real user directory: a missing file under
	// a throwaway directory is every default.
	dir, err := os.MkdirTemp("", "antakarsa-doctor-config-")
	if err == nil {
		_ = os.Setenv("ANTAKARSA_CONFIG", filepath.Join(dir, "config.json"))
	}
	probeBinaryVersions = func(ctx context.Context, path string) (string, string, bool) {
		return "", "", false
	}
	code := m.Run()
	if dir != "" {
		_ = os.RemoveAll(dir)
	}
	os.Exit(code)
}

func stubBinaryProber(t *testing.T, fn func(ctx context.Context, path string) (string, string, bool)) {
	t.Helper()
	orig := probeBinaryVersions
	probeBinaryVersions = fn
	t.Cleanup(func() { probeBinaryVersions = orig })
}

func overrideFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "antakarsa.exe")
	if err := os.WriteFile(path, []byte("fake"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANTAKARSA_BIN", path)
	return path
}

// The versions doctor reports must be the chosen binary's own, probed via
// --version --json: reporting the running binary's compiled-in contract
// masked a stale bundled or PATH binary behind a fresh one.
func TestCollectProbesTheChosenBinary(t *testing.T) {
	override := overrideFile(t)
	stubBinaryProber(t, func(ctx context.Context, path string) (string, string, bool) {
		if path == override {
			return "0.2.0", "9.9.9", true
		}
		return "", "", false
	})

	report := Collect(context.Background(), t.TempDir(), fakeProber)
	if report.ContractVersion != "9.9.9" || report.BinaryVersion != "0.2.0" {
		t.Fatalf("versions = binary %q contract %q, want the chosen binary's probed 0.2.0/9.9.9", report.BinaryVersion, report.ContractVersion)
	}
	want := "binary_candidate=override path=" + override + " found=true contract_version=9.9.9 binary_version=0.2.0"
	if !strings.Contains(report.Text(), want) {
		t.Fatalf("text missing %q:\n%s", want, report.Text())
	}
}

func TestCollectFallsBackToCompiledVersionsWhenProbeFails(t *testing.T) {
	overrideFile(t)
	stubBinaryProber(t, func(ctx context.Context, path string) (string, string, bool) {
		return "", "", false
	})

	report := Collect(context.Background(), t.TempDir(), fakeProber)
	if report.ContractVersion != contract.ContractVersion || report.BinaryVersion != contract.BinaryVersion {
		t.Fatalf("versions = binary %q contract %q, want compiled-in fallback %q/%q", report.BinaryVersion, report.ContractVersion, contract.BinaryVersion, contract.ContractVersion)
	}
	if strings.Contains(report.Text(), "binary_candidate=override path="+report.Binary+" found=true contract_version=") {
		t.Fatalf("unprobed candidate must not report versions:\n%s", report.Text())
	}
}

// Probes are independent, so doctor must not pay their timeouts one after
// another: every adapter probe sleeps here, and the whole collection stays
// near one delay instead of their sum. The reported order still follows the
// adapter list, not completion order.
func TestCollectProbesAgentsConcurrently(t *testing.T) {
	const delay = 2 * time.Second
	slowProber := func(context.Context, string) (string, bool) {
		time.Sleep(delay)
		return "", false
	}
	fastSandbox := func(context.Context, string) (string, string, bool) { return "", "", false }

	start := time.Now()
	report := CollectWithOptions(context.Background(), t.TempDir(), slowProber, fastSandbox, nil)
	elapsed := time.Since(start)

	names := make([]string, 0, len(report.Agents))
	for _, a := range report.Agents {
		names = append(names, a.Name)
	}
	if got := strings.Join(names, ","); got != "fake,claude,gemini,opencode" {
		t.Fatalf("adapters = %q, want the adapter list order", got)
	}
	// Four serial probes would take 4×delay; even two delays means the probes
	// did not run concurrently.
	if elapsed >= 2*delay {
		t.Fatalf("probing took %v for %d agents at %v each, want them concurrent", elapsed, len(report.Agents), delay)
	}
}
