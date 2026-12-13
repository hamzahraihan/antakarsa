// Package doctor reports the environment Antakarsa will run in: the chosen
// binary, versions, git, the platform and the agents it can detect.
package doctor

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/agent"
	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/git"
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
	Agents          []AgentInfo  `json:"agents"`
	Agentbox        AgentboxInfo `json:"agentbox"`
	// AgentsError reports a malformed definition file; the remaining agents
	// are still reported.
	AgentsError string `json:"agents_error,omitempty"`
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
	defs, err := agent.LoadDefinitions(agent.DefinitionsDir(repoRoot))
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

// CollectWithOptions is Collect with seams for the sandbox binary and flag
// probes.
func CollectWithOptions(ctx context.Context, repoRoot string, prober Prober, sandbox SandboxProber, flags FlagProber) Report {
	binary, binarySource := locateBinary()
	report := Report{
		Binary:          binary,
		BinarySource:    binarySource,
		BinaryVersion:   contract.BinaryVersion,
		ContractVersion: contract.ContractVersion,
		GoVersion:       runtime.Version(),
		GitVersion:      "unknown",
		Platform:        runtime.GOOS,
		Supported:       runtime.GOOS == "linux" || runtime.GOOS == "darwin",
		Agents:          []AgentInfo{},
		Agentbox:        probeAgentbox(ctx, sandbox, flags),
	}
	if !report.Supported {
		report.Reason = "native " + runtime.GOOS + " is not a supported setup; use Linux, macOS or WSL2"
	}
	if runtime.GOOS == "windows" && (isWSLPath(repoRoot) || os.Getenv("WSL_DISTRO_NAME") != "") {
		report.CrossBoundary = true
		report.Reason = "cross-boundary setup refused: Windows host with a WSL repository; run the binary, plugin and repo in one environment"
	}

	if maj, min, err := git.New(repoRoot).Version(ctx); err == nil {
		report.GitVersion = fmt.Sprintf("%d.%d", maj, min)
	}
	if prober == nil {
		prober = defaultProber
	}
	probeCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	for _, a := range mustAdapters(repoRoot, &report) {
		info := AgentInfo{
			Name:        a.Name(),
			Launch:      false,
			Attach:      false,
			PluginsNone: agent.ValidateRequest(a, agent.Request{AgentPlugins: agent.PluginsNone}) == nil,
		}
		if prober != nil {
			info.Version, info.Found = prober(probeCtx, a.Name())
		} else if detected, _ := a.Detect(probeCtx); detected.Found {
			info.Found, info.Version = true, detected.Version
		}
		// A mode is only reported for an agent that is actually present.
		info.Launch = info.Found
		report.Agents = append(report.Agents, info)
	}
	return report
}

// mustAdapters is adapterList with the load error recorded on the report.
func mustAdapters(repoRoot string, report *Report) []agent.Agent {
	adapters, err := adapterList(repoRoot)
	if err != nil {
		report.AgentsError = err.Error()
	}
	return adapters
}

func isWSLPath(path string) bool {
	lower := strings.ToLower(filepath.ToSlash(path))
	return strings.HasPrefix(lower, "//wsl$/") ||
		strings.HasPrefix(lower, "//wsl.localhost/") ||
		strings.HasPrefix(lower, "/mnt/")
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

// probeAgentbox reports the sandbox binary named by ANTAKARSA_AGENTBOX_BIN or
// found on PATH. A missing binary is reported, not treated as an error: the
// sandbox is opt-in and a task without it runs through the Direct runner.
func probeAgentbox(ctx context.Context, prober SandboxProber, flags FlagProber) AgentboxInfo {
	binary := strings.TrimSpace(os.Getenv("ANTAKARSA_AGENTBOX_BIN"))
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

func locateBinary() (string, string) {
	if override := strings.TrimSpace(os.Getenv("ANTAKARSA_BIN")); override != "" {
		return override, "override"
	}
	exe, err := os.Executable()
	if err == nil {
		name := "antakarsa"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		bundled := filepath.Join(filepath.Dir(exe), "bin", runtime.GOOS+"-"+runtime.GOARCH, name)
		if _, statErr := os.Stat(bundled); statErr == nil {
			return bundled, "bundled"
		}
	}
	if path, err := exec.LookPath("antakarsa"); err == nil {
		return path, "path"
	}
	return "antakarsa", "fallback"
}

// Text renders every field in a stable, readable form.
func (r Report) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "binary=%s\n", r.Binary)
	fmt.Fprintf(&b, "binary_source=%s\n", r.BinarySource)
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
	return b.String()
}
