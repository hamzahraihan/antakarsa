package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// omoAdapter drives native omo in headless mode.
//
// Completion rule: process exit. The headless CLI is documented as `omo -p
// --mode json` with the prompt on stdin, and it is reported to finish only
// after its background agents and todos are done. That report is unverified;
// the adapter therefore trusts the exit code alone and the task timeout covers
// a child that never exits.
type omoAdapter struct {
	binaryPath string
}

// NewOmo returns the native omo adapter. An empty binaryPath means the binary
// is looked up in PATH.
func NewOmo(binaryPath string) Agent {
	return &omoAdapter{binaryPath: binaryPath}
}

// Name implements Agent.
func (o *omoAdapter) Name() string { return "omo" }

// Detect implements Agent.
func (o *omoAdapter) Detect(ctx context.Context) (DetectInfo, error) {
	info := DetectInfo{Name: "omo", Launch: true, PluginsNone: true}
	path, err := resolveAgentBinary("omo", o.binaryPath)
	if err != nil {
		return info, nil
	}
	info.Found = true
	info.Path = path
	info.Version = probeAgentVersion(ctx, path, "--version")
	return info, nil
}

// BuildCommand implements Agent. The prompt is written to stdin unchanged, so
// orchestrator keywords survive byte for byte.
func (o *omoAdapter) BuildCommand(_ context.Context, req Request) (Command, error) {
	path, err := resolveAgentBinary("omo", o.binaryPath)
	if err != nil {
		return Command{}, err
	}
	args := []string{"-p", "--mode", "json"}
	if req.AgentPlugins == PluginsNone {
		// --no-extensions is a top-level option (usage:
		// "OmO [options] [--] [@files...] [messages...]"), so it sits
		// with the other options, after the base argv and before any
		// caller ExtraArgs, mirroring the generic adapter. The prompt
		// is on stdin, so there is no positional argument to precede.
		args = append(args, "--no-extensions")
	}
	args = append(args, req.ExtraArgs...)
	return Command{
		Path:  path,
		Args:  args,
		Dir:   req.WorkDir,
		Env:   os.Environ(),
		Stdin: strings.NewReader(req.Prompt),
	}, nil
}

// ValidateRequest implements Validator: omo can disable extension discovery
// with --no-extensions, so agent_plugins=none is always accepted (mirroring
// generic.go, where a definition with plugins_none_args is accepted).
func (o *omoAdapter) ValidateRequest(Request) error { return nil }

// ParseEvent implements Agent. The headless JSON event shape is not pinned by
// upstream documentation, so this parser accepts the plausible field names and
// keeps unknown shapes as raw events instead of dropping output.
func (o *omoAdapter) ParseEvent(line []byte) (Event, bool) {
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
		Message:   firstJSONString(obj, "message", "text", "content"),
	}
	if ev.Message == "" {
		ev.Message = string(trimmed)
	}
	return ev, true
}

// Resume implements Agent. Resuming an omo session is not supported here.
func (o *omoAdapter) Resume(string) ([]string, bool) { return nil, false }

// SandboxProfile implements Agent. It is a draft for the sandbox runner; the
// Direct runner ignores it.
//
// The one config both omo editions read is ~/.omo/omo.jsonc (ROADMAP.md), so
// that file is seeded read-only when present — with the same check claude
// applies to ~/.claude.json, because a host that has never run omo has no
// config yet and must not be refused for it. No writable path may overlap a
// read-only one (the runner refuses both an ancestor and a descendant
// writable path), so ~/.omo itself cannot stay writable: it would contain
// the read-only omo.jsonc. The writable entries are therefore the narrowest
// paths the repo evidences: ~/.omo/agent (the per-agent config directory
// docs/host-matrix.md names, e.g. ~/.omo/agent/mcp.json) and ~/.cache/omo
// (the cache dir the previous draft, docs/agents/adapters.md and
// agents/omo-data.json all name).
//
// Uncertainty, recorded as opencode.go does for its narrowing: the repo does
// not enumerate which other subdirectories a headless omo run writes under
// ~/.omo. Writes to a home-relative path the profile does not list still
// land in the sandbox HOME copy (agentbox makes that HOME writable by
// omission), so an unlisted subdir degrades host-bind protection rather than
// breaking the run — but the profile governs protection of the host tree,
// and only a real agentbox omo run can verify this list is complete. No Env
// or NetworkHosts are declared: the repo evidences no omo auth env var or
// network host, and guessing either would widen the sandbox on speculation.
func (o *omoAdapter) SandboxProfile() Profile {
	home, _ := os.UserHomeDir()
	if home == "" {
		return Profile{}
	}
	var readOnly []string
	if info, err := os.Stat(filepath.Join(home, ".omo", "omo.jsonc")); err == nil && !info.IsDir() {
		readOnly = append(readOnly, filepath.Join(home, ".omo", "omo.jsonc"))
	}
	return Profile{
		ReadOnlyPaths: readOnly,
		WritablePaths: []string{
			filepath.Join(home, ".omo", "agent"),
			filepath.Join(home, ".cache", "omo"),
		},
	}
}

func jsonString(obj map[string]json.RawMessage, field string) string {
	raw, ok := obj[field]
	if !ok {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	return s
}

func firstJSONString(obj map[string]json.RawMessage, fields ...string) string {
	for _, field := range fields {
		if s := jsonString(obj, field); s != "" {
			return s
		}
	}
	return ""
}
