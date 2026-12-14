package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

// opencodeAdapter drives OpenCode v2 in headless mode.
//
// Completion rule: process exit only. `opencode run` executes the prompt
// against a session and exits when the run is over; exit 0 is success, any
// other exit is a failure. No event settles success or failure: in the real
// capture (opencode v2.5.1, run2.ndjson) step_finish with reason "stop" fires
// per-step, mid-run, before background work completes, so it is never a
// settle signal. The main process itself waits for background subagents: a
// background_wait event (no part, jobs outstanding) sits between a
// step_finish(stop) and the next step_start, which resumes with a new
// messageID. The pending tracker (NewTracker) therefore never settles; it
// only records that a background_wait with jobs outstanding has not yet been
// followed by step_start, so the supervisor delays its commit decision if
// the process nonetheless exits while that wait is outstanding. V2 is the
// only supported major version; the plugin and doctor refuse v1.
//
// ParseEvent accepts the captured `run --format json` shapes (sessionID,
// step_finish tokens/cost, part-less background_wait jobs) plus the legacy
// synthetic shapes, and falls back to a raw line for everything else.
type opencodeAdapter struct {
	binaryPath string
}

// NewOpenCode returns the OpenCode v2 adapter. An empty binaryPath means the
// binary is looked up in PATH.
func NewOpenCode(binaryPath string) Agent {
	return &opencodeAdapter{binaryPath: binaryPath}
}

// Name implements Agent.
func (o *opencodeAdapter) Name() string { return "opencode" }

// Detect implements Agent.
func (o *opencodeAdapter) Detect(ctx context.Context) (DetectInfo, error) {
	info := DetectInfo{Name: "opencode", Launch: true}
	path, err := resolveAgentBinary("opencode", o.binaryPath)
	if err != nil {
		return info, nil
	}
	info.Found = true
	info.Path = path
	info.Version = probeAgentVersion(ctx, path, "--version")
	return info, nil
}

// BuildCommand implements Agent. The prompt is the last argv element, byte for
// byte, so orchestrator keywords such as "ulw" reach the child unchanged. The
// "--" terminator keeps a prompt that begins with "-" from being read as a
// flag.
func (o *opencodeAdapter) BuildCommand(_ context.Context, req Request) (Command, error) {
	if req.AgentPlugins == PluginsNone {
		return Command{}, PluginsNoneError("opencode")
	}
	path, err := resolveAgentBinary("opencode", o.binaryPath)
	if err != nil {
		return Command{}, err
	}
	args := []string{"run", "--format", "json"}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	args = append(args, req.ExtraArgs...)
	if req.ResumeSessionID != "" {
		resumeArgs, ok := o.Resume(req.ResumeSessionID)
		if !ok {
			return Command{}, ResumeUnsupportedError("opencode", req.ResumeSessionID)
		}
		args = append(args, resumeArgs...)
	}
	args = append(args, "--", req.Prompt)
	return Command{Path: path, Args: args, Dir: req.WorkDir, Env: os.Environ()}, nil
}

// ParseEvent implements Agent for `run --format json`. It never fails:
// anything it cannot decode becomes a raw line, which the supervisor already
// records as task output. Real captures (opencode v2.5.1) use sessionID and
// put per-step usage on step_finish parts; legacy synthetic lines use
// session_id. Both are accepted, sessionID first.
func (o *opencodeAdapter) ParseEvent(line []byte) (Event, bool) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return Event{}, false
	}
	var parsed struct {
		Type       string `json:"type"`
		Subtype    string `json:"subtype"`
		SessionID  string `json:"sessionID"`
		SessionID2 string `json:"session_id"`
		Text       string `json:"text"`
		Message    string `json:"message"`
		// background_wait carries jobs at the top level and no part.
		Jobs []struct {
			ID    string `json:"id"`
			Kind  string `json:"kind"`
			Title string `json:"title"`
		} `json:"jobs"`
		Part struct {
			Type   string  `json:"type"`
			Text   string  `json:"text"`
			Cost   float64 `json:"cost"`
			Tokens struct {
				Input  int64 `json:"input"`
				Output int64 `json:"output"`
			} `json:"tokens"`
		} `json:"part"`
	}
	if err := json.Unmarshal(trimmed, &parsed); err != nil || parsed.Type == "" {
		return Event{Type: "raw", Message: string(trimmed)}, true
	}
	ev := Event{Type: parsed.Type, Subtype: parsed.Subtype}
	if parsed.SessionID != "" {
		ev.SessionID = parsed.SessionID
	} else {
		ev.SessionID = parsed.SessionID2
	}
	// step_finish values are PER-STEP (part.cost, part.tokens.input/output
	// for that one step), not cumulative like claude's result usage, so
	// UsageCumulative stays false here: supervise sums per-step values
	// within an invocation (see supervise's usage aggregation).
	if parsed.Type == "step_finish" || parsed.Part.Type == "step-finish" {
		ev.TokensIn = parsed.Part.Tokens.Input
		ev.TokensOut = parsed.Part.Tokens.Output
		ev.CostUSD = parsed.Part.Cost
	}
	if parsed.Type == "background_wait" {
		ev.BackgroundJobs = len(parsed.Jobs)
	}
	switch {
	case parsed.Part.Type == "text" && parsed.Part.Text != "":
		ev.Message = parsed.Part.Text
	case parsed.Text != "":
		ev.Message = parsed.Text
	default:
		ev.Message = parsed.Message
	}
	return ev, true
}

// NewTracker implements TrackerFactory. OpenCode completion stays
// process-exit based (see adapter comment): this tracker NEVER settles an
// event as success or failure. It only tracks pending background work from
// the evidenced sequence step_finish(stop) -> background_wait(jobs>0) ->
// step_start: background_wait with jobs sets pending, the next step_start
// (which resumes the main agent after the wait) clears it, and every other
// event (step_finish, text, tool_use, ...) leaves it unchanged. Mutex-guarded
// because Observe and Pending are called from different goroutines.
func (o *opencodeAdapter) NewTracker() Tracker {
	return &opencodeTracker{}
}

type opencodeTracker struct {
	mu      sync.Mutex
	pending bool
}

var (
	_ TrackerFactory = (*opencodeAdapter)(nil)
	_ PendingTracker = (*opencodeTracker)(nil)
	_ Tracker        = (*opencodeTracker)(nil)
)

// Observe implements Tracker. It never settles: success/failure remain
// determined by the process exit code.
func (t *opencodeTracker) Observe(ev Event) (bool, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case ev.Type == "background_wait" && ev.BackgroundJobs > 0:
		t.pending = true
	case ev.Type == "step_start":
		t.pending = false
	}
	return false, false
}

// Pending implements PendingTracker.
func (t *opencodeTracker) Pending() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.pending
}

// Resume implements Agent.
func (o *opencodeAdapter) Resume(sessionID string) ([]string, bool) {
	if sessionID == "" {
		return nil, false
	}
	return []string{"--session", sessionID}, true
}

// SandboxProfile implements Agent. It is a draft for the sandbox runner; the
// Direct runner ignores it. OpenCode keeps its configuration, data, state and
// cache under separate directories, and the credential store lives inside the
// data directory.
//
// No writable path may overlap a read-only one (the runner refuses both an
// ancestor and a descendant writable path), so the writable config and cache
// entries name specific subdirectories that are siblings of the read-only
// file/directory rather than their parents: ~/.config/opencode itself would
// contain the read-only opencode.json, and ~/.cache/opencode itself would
// contain the read-only seeded npm tree. The repo's evidence runs do not
// enumerate which subdirectories a headless run writes under those parents
// (the 2026-12-08 run completed with no writable profile paths at all inside
// agentbox's writable sandbox HOME, and the 2026-12-09/10 runs used the
// parent directories without isolating a subpath need), so the subpaths
// below are the narrowest defensible ones, not a verified list: the global
// extension directories under the config dir (skills, commands, plugins —
// the project-level analogue, .opencode/plugins/, is the name the repo
// already documents) and the download directories under the cache dir
// (packages, bin). A real agentbox OpenCode run must verify that a headless
// run needs no other subpath (for example a cache-root models file, a
// config-root plugin install, or state a plugin drops at the config root)
// before this list is treated as complete.
func (o *opencodeAdapter) SandboxProfile() Profile {
	home, _ := os.UserHomeDir()
	if home == "" {
		return Profile{}
	}
	readOnly := []string{filepath.Join(home, ".config", "opencode", "opencode.json")}
	// Downloaded plugin packages are resolved from the npm cache. Seeding
	// that directory into the sandbox HOME lets plugins load under the
	// sandbox without network access to the npm registry. The check here,
	// rather than a refusal at launch, because a host that has never run
	// opencode has no cache yet and must not be refused for it.
	if info, err := os.Stat(filepath.Join(home, ".cache", "opencode", "npm")); err == nil && info.IsDir() {
		readOnly = append(readOnly, filepath.Join(home, ".cache", "opencode", "npm"))
	}
	return Profile{
		ReadOnlyPaths: readOnly,
		WritablePaths: []string{
			filepath.Join(home, ".config", "opencode", "skills"),
			filepath.Join(home, ".config", "opencode", "commands"),
			filepath.Join(home, ".config", "opencode", "plugins"),
			filepath.Join(home, ".local", "share", "opencode"),
			filepath.Join(home, ".local", "state", "opencode"),
			filepath.Join(home, ".cache", "opencode", "packages"),
			filepath.Join(home, ".cache", "opencode", "bin"),
		},
		// opencode.ai serves the model catalog and the built-in providers'
		// models; a run that names its model needs little else. Custom
		// providers configured by the user keep their own hosts, which a
		// shipped profile cannot know: add them for a sandboxed launch with
		// ANTAKARSA_AGENTBOX_EXTRA_HOSTS, or put them in a data-file profile.
		NetworkHosts: []string{"opencode.ai"},
	}
}
