package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
)

// opencodeAdapter drives OpenCode v2 in headless mode.
//
// Completion rule: process exit. `opencode run` executes the prompt against a
// session and exits when the run is over; exit 0 is success, any other exit is
// a failure. V2 is the only supported major version; the plugin and doctor
// refuse v1.
//
// The `run --format json` record shape is not documented and has not been
// captured yet, so ParseEvent accepts the shapes it can recognise and falls
// back to a raw line for everything else. Completion never depends on parsing
// the output.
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

// ParseEvent implements Agent for `run --format json`. The record shape is not
// yet verified, so it reads the fields most likely to exist and never fails:
// anything it cannot decode becomes a raw line, which the supervisor already
// records as task output.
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
		Part       struct {
			Type string `json:"type"`
			Text string `json:"text"`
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
