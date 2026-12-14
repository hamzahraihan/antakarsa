package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
)

// geminiAdapter drives the Gemini CLI in headless mode.
//
// Completion rule: process exit. `gemini -p` runs one prompt and exits; the
// documented exit codes are 0 for success, 1 for a general error, 42 for an
// input error and 53 when the turn limit is exceeded, so any non-zero exit is a
// failure. The task timeout covers a child that never exits.
//
// The stream-json record shape is only partly documented (init, message,
// tool_use, tool_result, error, result), so ParseEvent reads the fields it can
// recognise and keeps everything else as a raw line. Completion never depends
// on parsing the output.
type geminiAdapter struct {
	binaryPath string
}

// NewGemini returns the Gemini CLI adapter. An empty binaryPath means the
// binary is looked up in PATH.
func NewGemini(binaryPath string) Agent {
	return &geminiAdapter{binaryPath: binaryPath}
}

// Name implements Agent.
func (g *geminiAdapter) Name() string { return "gemini" }

// Detect implements Agent.
func (g *geminiAdapter) Detect(ctx context.Context) (DetectInfo, error) {
	info := DetectInfo{Name: "gemini", Launch: true}
	path, err := resolveAgentBinary("gemini", g.binaryPath)
	if err != nil {
		return info, nil
	}
	info.Found = true
	info.Path = path
	info.Version = probeAgentVersion(ctx, path, "--version")
	return info, nil
}

// BuildCommand implements Agent. The prompt is one argv element,
// `--prompt=<prompt>`, so it arrives byte for byte and a prompt beginning with
// "-" is never mistaken for a flag.
//
// --skip-trust is always passed: the working directory is a worktree
// Antakarsa just created, and an untrusted folder silently downgrades every
// approval mode to "default", which a headless run cannot answer. Trust is
// scoped to this session and does not approve any action by itself; the
// approval mode stays an explicit per-task value.
func (g *geminiAdapter) BuildCommand(_ context.Context, req Request) (Command, error) {
	if req.AgentPlugins == PluginsNone {
		return Command{}, PluginsNoneError("gemini")
	}
	path, err := resolveAgentBinary("gemini", g.binaryPath)
	if err != nil {
		return Command{}, err
	}
	args := []string{"--prompt=" + req.Prompt, "--output-format", "stream-json", "--skip-trust"}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	if req.PermissionMode != "" {
		args = append(args, "--approval-mode", req.PermissionMode)
	}
	args = append(args, req.ExtraArgs...)
	return Command{Path: path, Args: args, Dir: req.WorkDir, Env: os.Environ()}, nil
}

// ParseEvent implements Agent for `--output-format stream-json`.
func (g *geminiAdapter) ParseEvent(line []byte) (Event, bool) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return Event{}, false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return Event{Type: "raw", Message: string(trimmed)}, true
	}
	typ := jsonString(obj, "type")
	if typ == "" {
		return Event{Type: "raw", Message: string(trimmed)}, true
	}
	ev := Event{
		Type:      typ,
		Subtype:   jsonString(obj, "subtype"),
		SessionID: firstJSONString(obj, "session_id", "sessionId", "sessionID"),
		Message:   firstJSONString(obj, "content", "message", "output", "text"),
	}
	if ev.Message == "" {
		ev.Message = string(trimmed)
	}
	return ev, true
}

// Resume implements Agent. The installed CLI resumes by "latest" or a session
// index, not by session id, so there is nothing to pass a stored id to.
func (g *geminiAdapter) Resume(string) ([]string, bool) { return nil, false }

// SandboxProfile implements Agent. It is a draft for the sandbox runner; the
// Direct runner ignores it. The Gemini CLI keeps its settings and credentials
// under ~/.gemini.
//
// Unlike claude/opencode, there is no read-only path to list as a sibling of
// the writable tree: the only in-repo evidence is that settings and
// credentials live inside ~/.gemini itself (see above and
// docs/agents/adapters.md), with no credential filename and no writable
// subdirectory named anywhere in the repo. Naming one would be invented
// rather than evidenced, and listing ~/.gemini itself read-only is refused
// as the host home tree cannot be seeded wholesale. So the credential is
// deliberately left unlisted: inside the sandbox it lives in the sandbox
// HOME copy, which agentbox makes writable by omission (writes under the
// home-relative path land in the ephemeral or persistent sandbox HOME, per
// the runner's contract), while this profile governs host-side protection —
// the host's real ~/.gemini is never bound writable, and writes never reach
// it. What the sandbox HOME copy lets the child do (for example refresh a
// token it owns inside the sandbox) cannot touch the host original.
//
// This must be revisited once a real sandboxed gemini run (or other in-repo
// evidence) names the credential file and the subdirectories a headless run
// writes: then the credential can be seeded read-only and the writable list
// narrowed to its siblings, as claude and opencode do. No Env or
// NetworkHosts are declared: the repo evidences no gemini env var name or
// network host, and guessing either would widen the sandbox on speculation.
func (g *geminiAdapter) SandboxProfile() Profile {
	home, _ := os.UserHomeDir()
	if home == "" {
		return Profile{}
	}
	return Profile{
		WritablePaths: []string{filepath.Join(home, ".gemini")},
	}
}
