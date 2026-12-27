// Package doctor reports the environment Antakarsa will run in: the chosen
// binary, versions, git, the platform and the agents it can detect.
package doctor

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/agent"
	"github.com/hamzahraihan/antakarsa/internal/config"
	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/git"
	"github.com/hamzahraihan/antakarsa/internal/health"
	"github.com/hamzahraihan/antakarsa/internal/platform"
	"github.com/hamzahraihan/antakarsa/internal/procutil"
	"github.com/hamzahraihan/antakarsa/internal/runner"
)

// AgentInfo is one detected agent and the workspace modes it supports. Attach
// stays false until a Phase 0 check proves the binding for that host.
type AgentInfo struct {
	Name        string `json:"name"`
	Found       bool   `json:"found"`
	Version     string `json:"version,omitempty"`
	Launch      bool   `json:"launch"`
	Attach      bool   `json:"attach"`
	PluginsNone bool   `json:"plugins_none"`
}

// AgentboxInfo reports the sandbox binary doctor found, if any. The version is
// whatever the binary prints for --version; doctor does not interpret it.
// ContractVersion is Antakarsa's frozen agentbox contract version, the one
// the runner will drive the binary with: the binary exposes no contract
// version of its own, so flags_ok is the compatibility evidence and this
// field merely names the expectation. It is reported even when no binary
// was found.
type AgentboxInfo struct {
	Found           bool   `json:"found"`
	Path            string `json:"path,omitempty"`
	Version         string `json:"version,omitempty"`
	ContractVersion int    `json:"contract_version"`
	// FlagsOK is true when the binary's `run --help` advertises every flag the
	// frozen argv layout uses. A missing binary leaves it false.
	FlagsOK bool `json:"flags_ok"`
	// MissingFlags names the flags the help text omits, so a refused launch is
	// explained rather than guessed at.
	MissingFlags []string `json:"missing_flags,omitempty"`
	// FlagsError is set when the help probe itself failed, for example because
	// the binary cannot run.
	FlagsError string `json:"flags_error,omitempty"`
}

// ConfigInfo reports the user config file doctor resolved, without failing
// the report when it is malformed: Error carries the load failure instead.
type ConfigInfo struct {
	Path   string `json:"path"`
	Loaded bool   `json:"loaded"`
	Error  string `json:"error,omitempty"`
}

func configInfo(cfg config.Config, err error) ConfigInfo {
	info := ConfigInfo{Path: cfg.Path, Loaded: cfg.Loaded}
	// Load reports no partial Config on error, but doctor still wants to show
	// which file it tried to read.
	if info.Path == "" {
		if path, pathErr := config.Path(); pathErr == nil {
			info.Path = path
		}
	}
	if err != nil {
		info.Error = err.Error()
	}
	return info
}

// Report is the complete doctor result, shared by text and JSON output.
type Report struct {
	Binary          string       `json:"binary"`
	BinarySource    string       `json:"binary_source"`
	BinaryVersion   string       `json:"binary_version"`
	ContractVersion string       `json:"contract_version"`
	GoVersion       string       `json:"go_version"`
	GitVersion      string       `json:"git_version"`
	Platform        string       `json:"platform"`
	Supported       bool         `json:"supported"`
	Reason          string       `json:"reason,omitempty"`
	CrossBoundary   bool         `json:"cross_boundary"`
	Config          ConfigInfo   `json:"config"`
	Agents          []AgentInfo  `json:"agents"`
	Agentbox        AgentboxInfo `json:"agentbox"`
	// TaskHealth reports stale attached tasks, orphan worktrees and stale git
	// worktree registrations for this repository, collected read-only.
	TaskHealth health.Report `json:"task_health"`
	// AgentsError reports a malformed definition file; the remaining agents
	// are still reported.
	AgentsError string `json:"agents_error,omitempty"`
	// candidates is diagnostic detail behind Text(): every binary the
	// lookup considered, in lookup order, with the versions each one
	// reported. The JSON fields above carry the chosen candidate's
	// probed versions, which is what a consumer comparing against a
	// plugin's supported contract needs.
	candidates []binaryCandidate
}

// binaryCandidate is one place the binary lookup looks, in lookup order:
// the ANTAKARSA_BIN override, the bundled platform package next to the
// running executable, then PATH.
type binaryCandidate struct {
	Source          string
	Path            string
	Found           bool
	BinaryVersion   string
	ContractVersion string
}

// probeBinaryVersions runs `<path> --version --json` and returns the
// versions that binary reports. A candidate that cannot run or does not
// report a contract version is not ok, and the caller falls back to the
// running binary's compiled-in versions.
var probeBinaryVersions = func(ctx context.Context, path string) (binaryVersion, contractVersion string, ok bool) {
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, path, "--version", "--json")
	procutil.HideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return "", "", false
	}
	var v struct {
		BinaryVersion   string `json:"binary_version"`
		ContractVersion string `json:"contract_version"`
	}
	if json.Unmarshal(out, &v) != nil || v.ContractVersion == "" {
		return "", "", false
	}
	return v.BinaryVersion, v.ContractVersion, true
}

// Prober reports an agent's version without executing a real agent in tests.
type Prober func(ctx context.Context, name string) (version string, found bool)

// SandboxProber reports the sandbox binary's path and version without running
// the real tool in tests. binary is ANTAKARSA_AGENTBOX_BIN, or empty for PATH.
type SandboxProber func(ctx context.Context, binary string) (path, version string, found bool)

// FlagProber reports which required flags the sandbox binary's help text omits.
// An empty slice with a nil error means the binary advertises all of them.
type FlagProber func(ctx context.Context, binary string) (missing []string, err error)

// adapterList is the set of adapters doctor reports: the fake agent, the
// built-in adapters, then every definition file.
func adapterList(repoRoot string) ([]agent.Agent, error) {
	adapters := []agent.Agent{&agent.Fake{}}
	adapters = append(adapters, agent.BuiltinAdapters()...)
	defs, err := agent.LoadAllDefinitions(repoRoot)
	if err != nil {
		return adapters, err
	}
	return append(adapters, defs...), nil
}

// Collect builds a Report. Cross-boundary setups are flagged, not silently
// accepted; a native unsupported platform is reported but still usable.
func Collect(ctx context.Context, repoRoot string, prober Prober) Report {
	return CollectWithOptions(ctx, repoRoot, prober, nil, nil)
}

// probeConcurrency bounds how many doctor probes run at once. The binary
// candidates, the sandbox binary and every agent are independent probes, so
// doctor does not pay their timeouts one after another.
const probeConcurrency = 8

// probeGroup runs probes concurrently under one shared bound and waits for
// all of them. Every probe writes only its own result slot, so the report is
// deterministic regardless of which probe finishes first.
type probeGroup struct {
	sem chan struct{}
	wg  sync.WaitGroup
}

func newProbeGroup(limit int) *probeGroup {
	return &probeGroup{sem: make(chan struct{}, limit)}
}

// run starts fn once a slot is free. It must be called from the goroutine
// that later calls wait, never from inside a running probe: a probe waiting
// for slots while holding one could starve the group.
func (g *probeGroup) run(fn func()) {
	g.wg.Add(1)
	g.sem <- struct{}{}
	go func() {
		defer g.wg.Done()
		defer func() { <-g.sem }()
		fn()
	}()
}

func (g *probeGroup) wait() { g.wg.Wait() }

// CollectWithOptions is Collect with seams for the sandbox binary and flag
// probes.
func CollectWithOptions(ctx context.Context, repoRoot string, prober Prober, sandbox SandboxProber, flags FlagProber) Report {
	candidates := binaryCandidates()
	configFile, configErr := config.LoadDefault()
	report := Report{
		Binary:          "antakarsa",
		BinarySource:    "fallback",
		BinaryVersion:   contract.BinaryVersion,
		ContractVersion: contract.ContractVersion,
		GoVersion:       runtime.Version(),
		GitVersion:      "unknown",
		Platform:        runtime.GOOS,
		Supported:       runtime.GOOS == "linux" || runtime.GOOS == "darwin",
		Config:          configInfo(configFile, configErr),
		Agents:          []AgentInfo{},
		Agentbox:        AgentboxInfo{ContractVersion: runner.AgentboxContractVersion},
		candidates:      candidates,
	}
	if !report.Supported {
		report.Reason = "native " + runtime.GOOS + " is not a supported setup; use Linux, macOS or WSL2"
	}
	if refused, detail := platform.CrossBoundary(repoRoot); refused {
		report.CrossBoundary = true
		report.Reason = platform.Reason(detail)
	}

	if maj, min, err := git.New(repoRoot).Version(ctx); err == nil {
		report.GitVersion = fmt.Sprintf("%d.%d", maj, min)
	}
	if prober == nil {
		prober = defaultProber
	}
	adapters := mustAdapters(repoRoot, &report)
	agents := make([]AgentInfo, len(adapters))
	probeCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	group := newProbeGroup(probeConcurrency)
	for i := range candidates {
		if !candidates[i].Found {
			continue
		}
		group.run(func() {
			if binaryVersion, contractVersion, ok := probeBinaryVersions(ctx, candidates[i].Path); ok {
				candidates[i].BinaryVersion = binaryVersion
				candidates[i].ContractVersion = contractVersion
			}
		})
	}
	group.run(func() {
		report.Agentbox = probeAgentbox(ctx, agentboxBinary(configFile), sandbox, flags)
	})
	for i, a := range adapters {
		group.run(func() { agents[i] = probeAgent(probeCtx, a, prober) })
	}
	group.wait()
	report.Agents = agents

	chosen, hasChosen := chooseBinary(candidates)
	if hasChosen {
		report.Binary, report.BinarySource = chosen.Path, chosen.Source
		if chosen.ContractVersion != "" {
			report.ContractVersion = chosen.ContractVersion
			if chosen.BinaryVersion != "" {
				report.BinaryVersion = chosen.BinaryVersion
			}
		}
	}
	report.TaskHealth = health.Collect(ctx, health.Options{
		RepoRoot:     repoRoot,
		WorktreeRoot: configuredWorktreeRoot(configFile),
	})
	return report
}

// configuredWorktreeRoot resolves the configured fallback worktree root the
// way the CLI does: ANTAKARSA_WORKTREE_ROOT wins over the config file, and an
// unset value leaves health to scan only the default <repo>/.ak root.
func configuredWorktreeRoot(cfg config.Config) string {
	if env := strings.TrimSpace(os.Getenv("ANTAKARSA_WORKTREE_ROOT")); env != "" {
		return env
	}
	if cfg.WorktreeRoot != nil {
		return strings.TrimSpace(*cfg.WorktreeRoot)
	}
	return ""
}

// probeAgent reports one adapter's presence and version, and the workspace
// modes it supports once it is actually present.
func probeAgent(ctx context.Context, a agent.Agent, prober Prober) AgentInfo {
	info := AgentInfo{
		Name:        a.Name(),
		Launch:      false,
		Attach:      false,
		PluginsNone: agent.ValidateRequest(a, agent.Request{AgentPlugins: agent.PluginsNone}) == nil,
	}
	if prober != nil {
		info.Version, info.Found = prober(ctx, a.Name())
	} else if detected, _ := a.Detect(ctx); detected.Found {
		info.Found, info.Version = true, detected.Version
	}
	// A mode is only reported for an agent that is actually present.
	info.Launch = info.Found
	return info
}

// mustAdapters is adapterList with the load error recorded on the report.
func mustAdapters(repoRoot string, report *Report) []agent.Agent {
	adapters, err := adapterList(repoRoot)
	if err != nil {
		report.AgentsError = err.Error()
	}
	return adapters
}

// defaultProber resolves an adapter's binary exactly the way a launch does, so
// doctor and a task agree about what will run. A path Antakarsa refuses, such as
// a Windows batch shim it cannot start with arguments, is reported as not found
// instead of as a present agent that would fail every task.
func defaultProber(ctx context.Context, name string) (string, bool) {
	path, err := agent.LookupBinary(name)
	if err != nil {
		return "", false
	}
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, path, "--version")
	procutil.HideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return "", true
	}
	return strings.TrimSpace(string(out)), true
}

// agentboxBinary resolves the sandbox binary: ANTAKARSA_AGENTBOX_BIN, then the
// config file's agentbox_bin, then empty (PATH).
func agentboxBinary(cfg config.Config) string {
	if binary := strings.TrimSpace(os.Getenv("ANTAKARSA_AGENTBOX_BIN")); binary != "" {
		return binary
	}
	if cfg.AgentboxBin != nil {
		return strings.TrimSpace(*cfg.AgentboxBin)
	}
	return ""
}

// probeAgentbox reports the sandbox binary named by agentboxBinary or found on
// PATH. A missing binary is reported, not treated as an error: the sandbox is
// opt-in and a task without it runs through the Direct runner.
func probeAgentbox(ctx context.Context, binary string, prober SandboxProber, flags FlagProber) AgentboxInfo {
	binary = strings.TrimSpace(binary)
	if prober != nil {
		path, version, found := prober(ctx, binary)
		info := AgentboxInfo{Found: found, Path: path, Version: version, ContractVersion: runner.AgentboxContractVersion}
		if found {
			target := path
			if target == "" {
				target = binary
			}
			info.MissingFlags, info.FlagsOK, info.FlagsError = probeFlags(ctx, target, flags)
		}
		return info
	}
	info := AgentboxInfo{ContractVersion: runner.AgentboxContractVersion}
	if binary == "" {
		path, err := exec.LookPath("agentbox")
		if err != nil {
			return info
		}
		binary = path
	} else if _, err := os.Stat(binary); err != nil {
		// An explicit path that does not exist is reported with the path so the
		// user can see what the launch would have used.
		info.Path = binary
		return info
	}
	info.Found = true
	info.Path = binary
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, binary, "--version")
	procutil.HideWindow(cmd)
	out, err := cmd.Output()
	if err == nil {
		info.Version = strings.TrimSpace(string(out))
	}
	info.MissingFlags, info.FlagsOK, info.FlagsError = probeFlags(ctx, binary, flags)
	return info
}

// probeFlags reports the required flags the binary's help text omits. A probe
// that cannot run reports the error and fails the check; it never passes by
// default.
func probeFlags(ctx context.Context, binary string, flags FlagProber) ([]string, bool, string) {
	var (
		missing []string
		err     error
	)
	if flags != nil {
		missing, err = flags(ctx, binary)
	} else {
		missing, err = runner.ProbeFlags(ctx, binary)
	}
	if err != nil {
		return nil, false, err.Error()
	}
	return missing, len(missing) == 0, ""
}

// binaryCandidates lists every place the binary lookup looks, in lookup
// order. Only existence is checked here; the version probes are independent
// of each other and run through the caller's probe group. A candidate that
// does not exist keeps empty versions: probing is only evidence about a
// binary that is actually there.
func binaryCandidates() []binaryCandidate {
	var candidates []binaryCandidate
	appendCandidate := func(source, path string, found bool) {
		candidates = append(candidates, binaryCandidate{Source: source, Path: path, Found: found})
	}
	if override := strings.TrimSpace(os.Getenv("ANTAKARSA_BIN")); override != "" {
		_, err := os.Stat(override)
		appendCandidate("override", override, err == nil)
	}
	if exe, err := os.Executable(); err == nil {
		name := "antakarsa"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		bundled := filepath.Join(filepath.Dir(exe), "bin", runtime.GOOS+"-"+runtime.GOARCH, name)
		_, err := os.Stat(bundled)
		appendCandidate("bundled", bundled, err == nil)
	}
	if path, err := exec.LookPath("antakarsa"); err == nil {
		appendCandidate("path", path, true)
	}
	return candidates
}

// chooseBinary returns the candidate the lookup uses: an explicit
// ANTAKARSA_BIN wins even when the file is missing, so a misconfigured
// override is reported as configured instead of silently falling through
// to PATH; otherwise the first candidate that exists wins.
func chooseBinary(candidates []binaryCandidate) (binaryCandidate, bool) {
	for _, c := range candidates {
		if c.Source == "override" || c.Found {
			return c, true
		}
	}
	return binaryCandidate{}, false
}

// Text renders every field in a stable, readable form.
func (r Report) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "binary=%s\n", r.Binary)
	fmt.Fprintf(&b, "binary_source=%s\n", r.BinarySource)
	fmt.Fprintf(&b, "config_path=%s\n", r.Config.Path)
	fmt.Fprintf(&b, "config_loaded=%t\n", r.Config.Loaded)
	if r.Config.Error != "" {
		fmt.Fprintf(&b, "config_error=%q\n", r.Config.Error)
	}
	for _, c := range r.candidates {
		fmt.Fprintf(&b, "binary_candidate=%s path=%s found=%t", c.Source, c.Path, c.Found)
		if c.ContractVersion != "" {
			fmt.Fprintf(&b, " contract_version=%s binary_version=%s", c.ContractVersion, c.BinaryVersion)
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "binary_version=%s\n", r.BinaryVersion)
	fmt.Fprintf(&b, "contract_version=%s\n", r.ContractVersion)
	fmt.Fprintf(&b, "go_version=%s\n", r.GoVersion)
	fmt.Fprintf(&b, "git_version=%s\n", r.GitVersion)
	fmt.Fprintf(&b, "platform=%s\n", r.Platform)
	fmt.Fprintf(&b, "supported=%t\n", r.Supported)
	fmt.Fprintf(&b, "cross_boundary=%t\n", r.CrossBoundary)
	fmt.Fprintf(&b, "agentbox_found=%t\n", r.Agentbox.Found)
	fmt.Fprintf(&b, "agentbox_contract_version=%d\n", r.Agentbox.ContractVersion)
	if r.Agentbox.Path != "" {
		fmt.Fprintf(&b, "agentbox_path=%s\n", r.Agentbox.Path)
	}
	if r.Agentbox.Version != "" {
		fmt.Fprintf(&b, "agentbox_version=%q\n", r.Agentbox.Version)
	}
	if r.Agentbox.Found {
		fmt.Fprintf(&b, "agentbox_flags_ok=%t\n", r.Agentbox.FlagsOK)
		if len(r.Agentbox.MissingFlags) > 0 {
			fmt.Fprintf(&b, "agentbox_missing_flags=%s\n", strings.Join(r.Agentbox.MissingFlags, ","))
		}
		if r.Agentbox.FlagsError != "" {
			fmt.Fprintf(&b, "agentbox_flags_error=%q\n", r.Agentbox.FlagsError)
		}
	}
	if r.Reason != "" {
		fmt.Fprintf(&b, "reason=%s\n", r.Reason)
	}
	if r.AgentsError != "" {
		fmt.Fprintf(&b, "agents_error=%s\n", r.AgentsError)
	}
	for _, agent := range r.Agents {
		fmt.Fprintf(&b, "agent=%s found=%t version=%q launch=%t attach=%t plugins_none=%t\n",
			agent.Name, agent.Found, agent.Version, agent.Launch, agent.Attach, agent.PluginsNone)
	}
	fmt.Fprintf(&b, "task_health_stale_attached_tasks=%d\n", len(r.TaskHealth.StaleAttachedTasks))
	for _, t := range r.TaskHealth.StaleAttachedTasks {
		fmt.Fprintf(&b, "task_health_stale_attached_task=%s name=%s age_seconds=%d worktree_exists=%t branch_exists=%t branch_merged=%t worktree_path=%s branch=%s reasons=%s\n",
			t.TaskID, t.Name, t.AgeSeconds, t.WorktreeExists, t.BranchExists, t.BranchMerged,
			t.WorktreePath, t.Branch, strings.Join(t.Reasons, ","))
	}
	fmt.Fprintf(&b, "task_health_orphan_worktrees=%d\n", len(r.TaskHealth.OrphanWorktrees))
	for _, o := range r.TaskHealth.OrphanWorktrees {
		fmt.Fprintf(&b, "task_health_orphan_worktree=%s root=%s\n", o.Path, o.Root)
	}
	fmt.Fprintf(&b, "task_health_stale_registrations=%d\n", len(r.TaskHealth.StaleRegistrations))
	for _, s := range r.TaskHealth.StaleRegistrations {
		fmt.Fprintf(&b, "task_health_stale_registration=%s branch=%s\n", s.Path, s.Branch)
	}
	if len(r.TaskHealth.Warnings) > 0 {
		fmt.Fprintf(&b, "task_health_warnings=%s\n", strings.Join(r.TaskHealth.Warnings, "; "))
	}
	return b.String()
}
