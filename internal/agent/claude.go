package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// claudeAdapter drives Claude Code in headless mode.
//
// Completion rule: early-settle success on the evidenced result-success
// event (Type "result", Subtype "success"; see the ParseEvent fixtures in
// adapters_test.go), with process exit as fallback. `claude -p` prints one
// stream-json line per event and exits after the final result event; exit 0
// is success, any other exit is a failure. No failure shape is evidenced
// in-repo, so failures settle via exit code, not the tracker. Antakarsa
// never passes a permission-bypass flag.
type claudeAdapter struct {
	binaryPath string
}

// NewClaude returns the Claude Code adapter. An empty binaryPath means the
// binary is looked up in PATH.
func NewClaude(binaryPath string) Agent {
	return &claudeAdapter{binaryPath: binaryPath}
}

// Name implements Agent.
func (c *claudeAdapter) Name() string { return "claude" }

// Detect implements Agent.
func (c *claudeAdapter) Detect(ctx context.Context) (DetectInfo, error) {
	info := DetectInfo{Name: "claude", Launch: true}
	path, err := resolveAgentBinary("claude", c.binaryPath)
	if err != nil {
		return info, nil
	}
	info.Found = true
	info.Path = path
	info.Version = probeAgentVersion(ctx, path, "--version")
	return info, nil
}

// BuildCommand implements Agent. The prompt is one argv element, byte for
// byte, so orchestrator keywords such as "ulw" reach the child unchanged.
func (c *claudeAdapter) BuildCommand(_ context.Context, req Request) (Command, error) {
	if req.AgentPlugins == PluginsNone {
		return Command{}, PluginsNoneError("claude")
	}
	path, err := resolveAgentBinary("claude", c.binaryPath)
	if err != nil {
		return Command{}, err
	}
	args := []string{"-p", req.Prompt, "--output-format", "stream-json", "--verbose"}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	if req.PermissionMode != "" {
		args = append(args, "--permission-mode", req.PermissionMode)
	}
	args = append(args, req.ExtraArgs...)
	if req.ResumeSessionID != "" {
		resumeArgs, ok := c.Resume(req.ResumeSessionID)
		if !ok {
			return Command{}, ResumeUnsupportedError("claude", req.ResumeSessionID)
		}
		args = append(args, resumeArgs...)
	}
	return Command{Path: path, Args: args, Dir: req.WorkDir, Env: os.Environ()}, nil
}

// ParseEvent implements Agent for `--output-format stream-json`.
func (c *claudeAdapter) ParseEvent(line []byte) (Event, bool) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return Event{}, false
	}
	var parsed struct {
		Type      string `json:"type"`
		Subtype   string `json:"subtype"`
		SessionID string `json:"session_id"`
		Result    string `json:"result"`
		Usage     struct {
			InputTokens  int64 `json:"input_tokens"`
			OutputTokens int64 `json:"output_tokens"`
		} `json:"usage"`
		TotalCostUSD float64 `json:"total_cost_usd"`
		Message      struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal(trimmed, &parsed); err != nil || parsed.Type == "" {
		return Event{Type: "raw", Message: string(trimmed)}, true
	}
	ev := Event{Type: parsed.Type, Subtype: parsed.Subtype, SessionID: parsed.SessionID,
		TokensIn: parsed.Usage.InputTokens, TokensOut: parsed.Usage.OutputTokens,
		CostUSD: parsed.TotalCostUSD}
	if ev.TokensIn != 0 || ev.TokensOut != 0 || ev.CostUSD != 0 {
		ev.UsageCumulative = true
	}
	if parsed.Result != "" {
		ev.Message = parsed.Result
	} else {
		var parts []string
		for _, part := range parsed.Message.Content {
			if part.Type == "text" && part.Text != "" {
				parts = append(parts, part.Text)
			}
		}
		ev.Message = strings.Join(parts, "\n")
	}
	return ev, true
}

// NewTracker implements TrackerFactory. It settles success only on the
// evidenced result-success shape that ParseEvent surfaces from the fixture
// `{"type":"result","subtype":"success",...}`: Type "result" with Subtype
// "success". No other event settles; failures keep flowing through exit
// codes because no failure shape is evidenced in-repo. Observe is called
// concurrently from the stdout and stderr goroutines, so the tracker is
// mutex-guarded and latches on the first settle.
func (c *claudeAdapter) NewTracker() Tracker {
	return &claudeTracker{}
}

type claudeTracker struct {
	mu      sync.Mutex
	settled bool
}

func (t *claudeTracker) Observe(ev Event) (bool, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.settled {
		return false, false
	}
	if ev.Type == "result" && ev.Subtype == "success" {
		t.settled = true
		return true, true
	}
	return false, false
}

// Resume implements Agent.
func (c *claudeAdapter) Resume(sessionID string) ([]string, bool) {
	if sessionID == "" {
		return nil, false
	}
	return []string{"--resume", sessionID}, true
}

// SandboxProfile implements Agent. It is a draft for the sandbox runner; the
// Direct runner ignores it.
func (c *claudeAdapter) SandboxProfile() Profile {
	home, _ := os.UserHomeDir()
	if home == "" {
		return Profile{}
	}
	var readOnly []string
	// The config file is seeded into the sandbox HOME when present. The
	// check here, rather than a refusal at launch, because a host that has
	// never run Claude Code has no config yet and must not be refused for
	// it — the API key arrives through the profile's env names instead.
	if info, err := os.Stat(filepath.Join(home, ".claude.json")); err == nil && !info.IsDir() {
		readOnly = append(readOnly, filepath.Join(home, ".claude.json"))
	}
	return Profile{
		ReadOnlyPaths: readOnly,
		WritablePaths: []string{filepath.Join(home, ".claude"), filepath.Join(home, ".cache", "claude")},
		Env:           []string{"ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL", "ANTHROPIC_MODEL"},
		NetworkHosts:  []string{"api.anthropic.com"},
	}
}
