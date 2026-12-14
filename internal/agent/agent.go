// Package agent defines the abstract Agent interface and the scripted fake
// agent. Core code only ever sees our own Event type, never agent-specific
// output.
package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Event is one parsed line of agent output.
type Event struct {
	Type      string  `json:"type"`
	Subtype   string  `json:"subtype,omitempty"`
	Message   string  `json:"message,omitempty"`
	SessionID string  `json:"session_id,omitempty"`
	Path      string  `json:"path,omitempty"`
	TokensIn  int64   `json:"tokens_in,omitempty"`
	TokensOut int64   `json:"tokens_out,omitempty"`
	CostUSD   float64 `json:"cost_usd,omitempty"`
	// UsageCumulative reports how the usage fields above aggregate within
	// one invocation: true = usage fields are whole-run cumulative totals
	// (take latest); false/absent = per-event deltas (sum within invocation).
	// Internal semantics only; parsers set it.
	UsageCumulative bool `json:"usage_cumulative,omitempty"`
	// BackgroundJobs is the number of background jobs an event reports
	// outstanding (e.g. OpenCode background_wait). Zero for other events.
	BackgroundJobs int `json:"background_jobs,omitempty"`
}

// Command describes how to start an agent process. Path and Args are used
// verbatim with os/exec, never through a shell.
type Command struct {
	Path string
	Args []string
	Dir  string
	Env  []string
	// Stdin, when set, is connected to the child's standard input.
	Stdin io.Reader
	// Cleanup releases resources created for the command (for example a
	// temporary script file). The runner calls it after the process exits.
	Cleanup func() error
}

// Request is what the core asks an agent to do.
type Request struct {
	Prompt         string
	WorkDir        string
	PermissionMode string
	Model          string
	ExtraArgs      []string
	// AgentPlugins is "inherit" (the default) or "none". An adapter that
	// cannot start without host plugins rejects "none" with a clear error.
	AgentPlugins string
	// ResumeSessionID, when non-empty, asks the adapter to continue the
	// agent session with this ID (see Agent.Resume). Empty is a fresh run
	// and leaves argv byte-identical to a run without resume support.
	ResumeSessionID string
}

// DetectInfo reports whether an agent is available and which modes it supports.
type DetectInfo struct {
	Name    string
	Found   bool
	Version string
	Path    string
	Launch  bool
	Attach  bool
	// PluginsNone reports whether the adapter can start without host plugins.
	PluginsNone bool
}

// Profile is an agent's sandbox profile. Only a sandbox runner enforces it; the
// Direct runner ignores it. It is data so the same shape can come from a file.
type Profile struct {
	ReadOnlyPaths []string `json:"read_only_paths,omitempty"`
	WritablePaths []string `json:"writable_paths,omitempty"`
	Env           []string `json:"env,omitempty"`
	NetworkHosts  []string `json:"network_hosts,omitempty"`
}

// Agent is the interface every supported agent implements.
type Agent interface {
	// Name is the stable adapter name used in results and the database.
	Name() string
	// Detect reports whether the agent is installed and usable.
	Detect(ctx context.Context) (DetectInfo, error)
	// BuildCommand returns the process to start for a request.
	BuildCommand(ctx context.Context, req Request) (Command, error)
	// ParseEvent turns one output line into an Event. The bool is false when
	// the line carries no event and should be ignored.
	ParseEvent(line []byte) (Event, bool)
	// Resume reports the arguments needed to resume a session, if supported.
	Resume(sessionID string) (args []string, ok bool)
	// SandboxProfile returns the profile a sandbox runner must enforce.
	SandboxProfile() Profile
}

// Plugin modes accepted by Request.AgentPlugins.
const (
	// PluginsInherit is the default: the child loads the user's agent
	// configuration and plugins.
	PluginsInherit = "inherit"
	// PluginsNone runs the child without host plugins, for adapters that
	// support it and for cost-sensitive tasks.
	PluginsNone = "none"
)

// ParsePlugins normalises an agent_plugins value. An empty value means inherit.
func ParsePlugins(value string) (string, error) {
	switch value {
	case "", PluginsInherit:
		return PluginsInherit, nil
	case PluginsNone:
		return PluginsNone, nil
	default:
		return "", fmt.Errorf("invalid agent_plugins %q", value)
	}
}

// PluginsNoneError is the one message an adapter returns when it cannot start
// without host plugins.
func PluginsNoneError(name string) error {
	return fmt.Errorf("agent %s cannot disable host plugins; use agent_plugins=inherit", name)
}

// ResumeUnsupportedError is the one message an adapter returns when it is
// asked to resume a session through BuildCommand but its Resume reports no
// resume support.
func ResumeUnsupportedError(name, sessionID string) error {
	return fmt.Errorf("agent %s cannot resume session %q", name, sessionID)
}

// Validator is implemented by agents that accept a configuration the default
// rule would reject, for example an adapter that can disable host plugins.
type Validator interface {
	ValidateRequest(req Request) error
}

// ValidateRequest applies the default configuration rule, letting an adapter
// override it through Validator. It contains no agent-specific knowledge.
func ValidateRequest(a Agent, req Request) error {
	if v, ok := a.(Validator); ok {
		return v.ValidateRequest(req)
	}
	if req.AgentPlugins == PluginsNone {
		return PluginsNoneError(a.Name())
	}
	return nil
}

// Tracker observes parsed events for one task. It is used by agents whose
// completion rule reads the event stream rather than only the process exit.
type Tracker interface {
	// Observe reports whether ev settles the run and, if it does, whether it
	// settled as a success.
	Observe(ev Event) (settled bool, success bool)
}

// PendingTracker is an optional interface a Tracker may also implement.
// Pending reports whether background work the tracker knows about may still
// be running (for example an orchestrator's subagents) even though the main
// agent process has exited. The supervisor polls it after process exit and,
// while it reports pending, delays its commit decision for a bounded grace
// period. Implementations must be safe for concurrent use: the supervisor
// polls Pending from its own goroutine while Observe may be called from the
// runner's stdout and stderr line-writer goroutines, so the tracker owns
// synchronisation of its state (a stateless tracker simply returns false).
type PendingTracker interface {
	Pending() bool
}

// TrackerFactory is implemented by agents whose completion rule is not only
// process exit. NewTracker is called once per task; a nil tracker means the
// agent completes on process exit alone.
type TrackerFactory interface {
	NewTracker() Tracker
}

// Script is the program the fake agent follows.
type Script struct {
	Files    []FileOp `json:"files,omitempty"`
	Events   []Event  `json:"events,omitempty"`
	SleepMS  int      `json:"sleep_ms,omitempty"`
	ExitCode int      `json:"exit_code,omitempty"`
	Stderr   string   `json:"stderr,omitempty"`
}

// FileOp writes a file relative to the agent's working directory.
type FileOp struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// RunScript executes a script. It is the fake agent's whole behaviour and is
// shared by the CLI subcommand and the test helper so both exercise the same
// code. Files are written only inside workDir.
func RunScript(script Script, workDir string, stdout, stderr io.Writer) int {
	absWork, err := filepath.Abs(workDir)
	if err != nil {
		fmt.Fprintf(stderr, "fake agent: resolve workdir: %v\n", err)
		return 2
	}
	for _, f := range script.Files {
		target, err := containedPath(absWork, f.Path)
		if err != nil {
			fmt.Fprintf(stderr, "fake agent: %v\n", err)
			return 2
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			fmt.Fprintf(stderr, "fake agent: create dir for %s: %v\n", f.Path, err)
			return 2
		}
		if err := os.WriteFile(target, []byte(f.Content), 0o644); err != nil {
			fmt.Fprintf(stderr, "fake agent: write %s: %v\n", f.Path, err)
			return 2
		}
	}

	enc := json.NewEncoder(stdout)
	for _, ev := range script.Events {
		if err := enc.Encode(ev); err != nil {
			fmt.Fprintf(stderr, "fake agent: emit event: %v\n", err)
			return 2
		}
	}
	if script.SleepMS > 0 {
		time.Sleep(time.Duration(script.SleepMS) * time.Millisecond)
	}
	if script.Stderr != "" {
		fmt.Fprint(stderr, script.Stderr)
	}
	return script.ExitCode
}

// containedPath joins rel to root and refuses anything that escapes root.
func containedPath(root, rel string) (string, error) {
	if rel == "" {
		return "", fmt.Errorf("empty file path")
	}
	if filepath.IsAbs(rel) {
		return "", fmt.Errorf("absolute file path %q is not allowed", rel)
	}
	joined := filepath.Join(root, rel)
	back, err := filepath.Rel(root, joined)
	if err != nil {
		return "", fmt.Errorf("relative path for %q: %w", rel, err)
	}
	if back == ".." || strings.HasPrefix(back, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("file path %q escapes the working directory", rel)
	}
	return joined, nil
}

// DecodeScript reads a script from JSON.
func DecodeScript(r io.Reader) (Script, error) {
	var s Script
	dec := json.NewDecoder(r)
	if err := dec.Decode(&s); err != nil {
		return Script{}, fmt.Errorf("decode script: %w", err)
	}
	return s, nil
}
