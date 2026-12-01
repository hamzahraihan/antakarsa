package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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
	info := DetectInfo{Name: "omo", Launch: true}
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
	if req.AgentPlugins == "none" {
		return Command{}, fmt.Errorf("agent omo cannot disable host plugins; use agent_plugins=inherit")
	}
	path, err := resolveAgentBinary("omo", o.binaryPath)
	if err != nil {
		return Command{}, err
	}
	args := []string{"-p", "--mode", "json"}
	args = append(args, req.ExtraArgs...)
	return Command{
		Path:  path,
		Args:  args,
		Dir:   req.WorkDir,
		Env:   os.Environ(),
		Stdin: strings.NewReader(req.Prompt),
	}, nil
}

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
func (o *omoAdapter) SandboxProfile() Profile {
	home, _ := os.UserHomeDir()
	if home == "" {
		return Profile{}
	}
	return Profile{
		WritablePaths: []string{filepath.Join(home, ".omo"), filepath.Join(home, ".cache", "omo")},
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
