package agent

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func stubBinary(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "agent-binary")
}

func readStdin(t *testing.T, cmd Command) string {
	t.Helper()
	if cmd.Stdin == nil {
		t.Fatal("Stdin is nil")
	}
	data, err := io.ReadAll(cmd.Stdin)
	if err != nil {
		t.Fatalf("read stdin: %v", err)
	}
	return string(data)
}

func TestClaudeBuildCommandPinsFlagsAndPrompt(t *testing.T) {
	ctx := context.Background()
	bin := stubBinary(t)
	prompt := "  use antakarsa, ulw add auth\n\ttabs, 'quotes' and unicode ✓\n"
	work := t.TempDir()

	cmd, err := NewClaude(bin).BuildCommand(ctx, Request{Prompt: prompt, WorkDir: work})
	if err != nil {
		t.Fatalf("BuildCommand: %v", err)
	}
	want := []string{"-p", prompt, "--output-format", "stream-json", "--verbose"}
	if cmd.Path != bin {
		t.Errorf("Path = %q, want %q", cmd.Path, bin)
	}
	if len(cmd.Args) != len(want) {
		t.Fatalf("Args = %v, want %v", cmd.Args, want)
	}
	for i := range want {
		if cmd.Args[i] != want[i] {
			t.Fatalf("Args[%d] = %q, want %q", i, cmd.Args[i], want[i])
		}
	}
	if cmd.Args[1] != prompt {
		t.Fatalf("prompt was rewritten: %q", cmd.Args[1])
	}
	if cmd.Dir != work {
		t.Errorf("Dir = %q, want %q", cmd.Dir, work)
	}
	if cmd.Stdin != nil {
		t.Error("claude takes the prompt as an argument, not on stdin")
	}
	for _, arg := range cmd.Args {
		if strings.Contains(arg, "dangerously") || arg == "--permission-mode" {
			t.Fatalf("default command carries a permission flag: %v", cmd.Args)
		}
	}
}

func TestClaudeBuildCommandHonoursOptionalSettings(t *testing.T) {
	cmd, err := NewClaude(stubBinary(t)).BuildCommand(context.Background(), Request{
		Prompt:         "p",
		WorkDir:        t.TempDir(),
		Model:          "opus",
		PermissionMode: "plan",
		ExtraArgs:      []string{"--max-turns", "3"},
	})
	if err != nil {
		t.Fatalf("BuildCommand: %v", err)
	}
	joined := strings.Join(cmd.Args, " ")
	for _, want := range []string{"--model opus", "--permission-mode plan", "--max-turns 3"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("Args = %v, want %q", cmd.Args, want)
		}
	}
}

func TestClaudeBuildCommandResumeSplice(t *testing.T) {
	bin := stubBinary(t)
	req := Request{
		Prompt:         "p",
		WorkDir:        t.TempDir(),
		Model:          "opus",
		PermissionMode: "plan",
		ExtraArgs:      []string{"--max-turns", "3"},
	}
	resumed := req
	resumed.ResumeSessionID = "sess-9"
	cmd, err := NewClaude(bin).BuildCommand(context.Background(), resumed)
	if err != nil {
		t.Fatalf("BuildCommand with resume: %v", err)
	}
	want := []string{"-p", "p", "--output-format", "stream-json", "--verbose", "--model", "opus", "--permission-mode", "plan", "--max-turns", "3", "--resume", "sess-9"}
	if got := strings.Join(cmd.Args, " "); got != strings.Join(want, " ") {
		t.Fatalf("Args = %q, want %q", got, want)
	}
	// An empty resume id leaves argv byte-identical to today.
	fresh, err := NewClaude(bin).BuildCommand(context.Background(), req)
	if err != nil {
		t.Fatalf("BuildCommand without resume: %v", err)
	}
	wantFresh := []string{"-p", "p", "--output-format", "stream-json", "--verbose", "--model", "opus", "--permission-mode", "plan", "--max-turns", "3"}
	if got := strings.Join(fresh.Args, " "); got != strings.Join(wantFresh, " ") {
		t.Fatalf("fresh Args = %q, want %q", got, wantFresh)
	}
}

func TestFakeResumeScriptable(t *testing.T) {
	f := &Fake{}
	if args, ok := f.Resume("sess-1"); ok || args != nil {
		t.Fatalf("default Resume = %v, %v; want nil, false", args, ok)
	}
	f.ResumeFunc = func(sessionID string) ([]string, bool) {
		return []string{"--resume", sessionID}, sessionID != ""
	}
	args, ok := f.Resume("sess-1")
	if !ok || len(args) != 2 || args[0] != "--resume" || args[1] != "sess-1" {
		t.Fatalf("scripted Resume = %v, %v", args, ok)
	}
	if _, ok := f.Resume(""); ok {
		t.Error("scripted Resume accepted an empty session id")
	}
}

func TestClaudeRejectsPluginsNone(t *testing.T) {
	_, err := NewClaude(stubBinary(t)).BuildCommand(context.Background(), Request{
		Prompt: "p", WorkDir: t.TempDir(), AgentPlugins: "none",
	})
	if err == nil || !strings.Contains(err.Error(), "cannot disable host plugins") {
		t.Fatalf("error = %v, want the plugins-none rejection", err)
	}
	if err := ValidateRequest(NewClaude(stubBinary(t)), Request{AgentPlugins: "none"}); err == nil {
		t.Fatal("ValidateRequest accepted agent_plugins=none for claude")
	}
}

func TestClaudeParseEvent(t *testing.T) {
	c := NewClaude(stubBinary(t))

	ev, ok := c.ParseEvent([]byte(`{"type":"system","subtype":"init","session_id":"s-1"}`))
	if !ok || ev.Type != "system" || ev.Subtype != "init" || ev.SessionID != "s-1" {
		t.Fatalf("system event = %+v ok=%v", ev, ok)
	}

	ev, ok = c.ParseEvent([]byte(`{"type":"assistant","message":{"content":[{"type":"text","text":"one"},{"type":"tool_use"},{"type":"text","text":"two"}]}}`))
	if !ok || ev.Message != "one\ntwo" {
		t.Fatalf("assistant event = %+v ok=%v", ev, ok)
	}

	ev, ok = c.ParseEvent([]byte(`{"type":"result","subtype":"success","result":"all done"}`))
	if !ok || ev.Message != "all done" {
		t.Fatalf("result event = %+v ok=%v", ev, ok)
	}

	ev, ok = c.ParseEvent([]byte(`plain output`))
	if !ok || ev.Type != "raw" || ev.Message != "plain output" {
		t.Fatalf("raw event = %+v ok=%v", ev, ok)
	}

	if _, ok := c.ParseEvent([]byte(" \r\n")); ok {
		t.Error("blank line should be ignored")
	}
}

func TestClaudeParseEventUsage(t *testing.T) {
	c := NewClaude(stubBinary(t))

	ev, ok := c.ParseEvent([]byte(`{"type":"result","subtype":"success","result":"done","usage":{"input_tokens":123,"output_tokens":45},"total_cost_usd":0.0123}`))
	if !ok || ev.TokensIn != 123 || ev.TokensOut != 45 || ev.CostUSD != 0.0123 {
		t.Fatalf("result event with usage = %+v ok=%v", ev, ok)
	}
	if !ev.UsageCumulative {
		t.Fatalf("result event with usage = %+v, want UsageCumulative true (whole-run cumulative)", ev)
	}

	ev, ok = c.ParseEvent([]byte(`{"type":"result","subtype":"success","result":"done"}`))
	if !ok || ev.TokensIn != 0 || ev.TokensOut != 0 || ev.CostUSD != 0 {
		t.Fatalf("result event without usage = %+v ok=%v", ev, ok)
	}
	if ev.UsageCumulative {
		t.Fatalf("result event without usage = %+v, want UsageCumulative false when usage absent", ev)
	}
	data, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}
	if strings.Contains(string(data), "tokens_in") || strings.Contains(string(data), "tokens_out") || strings.Contains(string(data), "cost_usd") {
		t.Fatalf("zero usage should be omitted from JSON, got %s", data)
	}
}

func TestClaudeResume(t *testing.T) {
	args, ok := NewClaude(stubBinary(t)).Resume("sess-9")
	if !ok || len(args) != 2 || args[0] != "--resume" || args[1] != "sess-9" {
		t.Fatalf("Resume = %v, %v", args, ok)
	}
	if _, ok := NewClaude(stubBinary(t)).Resume(""); ok {
		t.Error("Resume accepted an empty session id")
	}
}

func TestClaudeDetectMissingBinary(t *testing.T) {
	t.Setenv("PATH", "")
	info, err := NewClaude("").Detect(context.Background())
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	if info.Found {
		t.Fatalf("missing claude reported as found: %+v", info)
	}
	if !info.Launch || info.Attach {
		t.Fatalf("modes = launch %v attach %v, want true/false", info.Launch, info.Attach)
	}
}

func TestOmoBuildCommandPipesPromptVerbatim(t *testing.T) {
	bin := stubBinary(t)
	prompt := "use antakarsa, ulw add auth\n  keep 'quotes'\r\n"
	work := t.TempDir()

	cmd, err := NewOmo(bin).BuildCommand(context.Background(), Request{Prompt: prompt, WorkDir: work})
	if err != nil {
		t.Fatalf("BuildCommand: %v", err)
	}
	if cmd.Path != bin {
		t.Errorf("Path = %q, want %q", cmd.Path, bin)
	}
	if got, want := strings.Join(cmd.Args, " "), "-p --mode json"; got != want {
		t.Fatalf("Args = %q, want %q", got, want)
	}
	if cmd.Dir != work {
		t.Errorf("Dir = %q, want %q", cmd.Dir, work)
	}
	if got := readStdin(t, cmd); got != prompt {
		t.Fatalf("stdin = %q, want %q", got, prompt)
	}
}

func TestOmoPluginsNone(t *testing.T) {
	bin := stubBinary(t)
	work := t.TempDir()
	if err := ValidateRequest(NewOmo(bin), Request{AgentPlugins: "none"}); err != nil {
		t.Fatalf("ValidateRequest rejected agent_plugins=none for omo: %v", err)
	}
	info, err := NewOmo(bin).Detect(context.Background())
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	if !info.PluginsNone {
		t.Errorf("DetectInfo.PluginsNone = false, want true: %+v", info)
	}

	cmd, err := NewOmo(bin).BuildCommand(context.Background(), Request{
		Prompt: "p", WorkDir: work, AgentPlugins: "none", ExtraArgs: []string{"--verbose"},
	})
	if err != nil {
		t.Fatalf("BuildCommand: %v", err)
	}
	// --no-extensions exactly once, after the base options and before ExtraArgs.
	if got, want := strings.Join(cmd.Args, " "), "-p --mode json --no-extensions --verbose"; got != want {
		t.Fatalf("Args = %q, want %q", got, want)
	}
	if n := strings.Count(strings.Join(cmd.Args, " "), "--no-extensions"); n != 1 {
		t.Fatalf("Args = %v, want --no-extensions exactly once", cmd.Args)
	}

	// Inherit (and the empty default) argv is unchanged byte for byte.
	for _, plugins := range []string{"", PluginsInherit} {
		cmd, err := NewOmo(bin).BuildCommand(context.Background(), Request{
			Prompt: "p", WorkDir: work, AgentPlugins: plugins, ExtraArgs: []string{"--verbose"},
		})
		if err != nil {
			t.Fatalf("BuildCommand(%q): %v", plugins, err)
		}
		if got, want := strings.Join(cmd.Args, " "), "-p --mode json --verbose"; got != want {
			t.Fatalf("Args(%q) = %q, want %q", plugins, got, want)
		}
	}
}

func TestOmoParseEvent(t *testing.T) {
	o := NewOmo(stubBinary(t))

	ev, ok := o.ParseEvent([]byte(`{"type":"message","sessionId":"s-2","message":"hello"}`))
	if !ok || ev.Type != "message" || ev.SessionID != "s-2" || ev.Message != "hello" {
		t.Fatalf("event = %+v ok=%v", ev, ok)
	}

	ev, ok = o.ParseEvent([]byte(`{"type":"log","content":"text output"}`))
	if !ok || ev.Message != "text output" {
		t.Fatalf("content event = %+v ok=%v", ev, ok)
	}

	ev, ok = o.ParseEvent([]byte(`{"no_type":true}`))
	if !ok || ev.Type != "raw" {
		t.Fatalf("typeless event = %+v ok=%v", ev, ok)
	}

	if _, ok := o.ParseEvent(nil); ok {
		t.Error("empty line should be ignored")
	}
}

func TestOmoResumeUnsupported(t *testing.T) {
	if args, ok := NewOmo(stubBinary(t)).Resume("sess-1"); ok || args != nil {
		t.Fatalf("Resume = %v, %v; want nil, false", args, ok)
	}
}

func TestOpenCodeBuildCommandPinsFlagsAndPrompt(t *testing.T) {
	bin := stubBinary(t)
	prompt := "  use antakarsa, ulw add auth\n\ttabs, 'quotes' and unicode ✓\n"
	work := t.TempDir()

	cmd, err := NewOpenCode(bin).BuildCommand(context.Background(), Request{Prompt: prompt, WorkDir: work})
	if err != nil {
		t.Fatalf("BuildCommand: %v", err)
	}
	want := []string{"run", "--format", "json", "--", prompt}
	if cmd.Path != bin {
		t.Errorf("Path = %q, want %q", cmd.Path, bin)
	}
	if len(cmd.Args) != len(want) {
		t.Fatalf("Args = %v, want %v", cmd.Args, want)
	}
	for i := range want {
		if cmd.Args[i] != want[i] {
			t.Fatalf("Args[%d] = %q, want %q", i, cmd.Args[i], want[i])
		}
	}
	if cmd.Dir != work {
		t.Errorf("Dir = %q, want %q", cmd.Dir, work)
	}
	if cmd.Stdin != nil {
		t.Error("opencode takes the prompt as an argument, not on stdin")
	}
}

func TestOpenCodeBuildCommandHonoursOptionalSettings(t *testing.T) {
	cmd, err := NewOpenCode(stubBinary(t)).BuildCommand(context.Background(), Request{
		Prompt:    "p",
		WorkDir:   t.TempDir(),
		Model:     "anthropic/claude#high",
		ExtraArgs: []string{"--agent", "build"},
	})
	if err != nil {
		t.Fatalf("BuildCommand: %v", err)
	}
	joined := strings.Join(cmd.Args, " ")
	for _, want := range []string{"--model anthropic/claude#high", "--agent build"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("Args = %v, want %q", cmd.Args, want)
		}
	}
	if strings.Contains(joined, "dangerously") {
		t.Fatalf("default command carries a permission bypass: %v", cmd.Args)
	}
}

func TestOpenCodeBuildCommandResumeSplice(t *testing.T) {
	bin := stubBinary(t)
	req := Request{
		Prompt:    "p",
		WorkDir:   t.TempDir(),
		Model:     "anthropic/claude#high",
		ExtraArgs: []string{"--agent", "build"},
	}
	resumed := req
	resumed.ResumeSessionID = "sess-9"
	cmd, err := NewOpenCode(bin).BuildCommand(context.Background(), resumed)
	if err != nil {
		t.Fatalf("BuildCommand with resume: %v", err)
	}
	// Resume args sit before the "--" prompt separator, exactly once.
	want := []string{"run", "--format", "json", "--model", "anthropic/claude#high", "--agent", "build", "--session", "sess-9", "--", "p"}
	if got := strings.Join(cmd.Args, " "); got != strings.Join(want, " ") {
		t.Fatalf("Args = %q, want %q", got, want)
	}
	if n := strings.Count(strings.Join(cmd.Args, " "), "--session sess-9"); n != 1 {
		t.Fatalf("Args = %v, want the resume session exactly once", cmd.Args)
	}
	// An empty resume id leaves argv byte-identical to today.
	fresh, err := NewOpenCode(bin).BuildCommand(context.Background(), req)
	if err != nil {
		t.Fatalf("BuildCommand without resume: %v", err)
	}
	wantFresh := []string{"run", "--format", "json", "--model", "anthropic/claude#high", "--agent", "build", "--", "p"}
	if got := strings.Join(fresh.Args, " "); got != strings.Join(wantFresh, " ") {
		t.Fatalf("fresh Args = %q, want %q", got, wantFresh)
	}
}

func TestOpenCodeRejectsPluginsNone(t *testing.T) {
	_, err := NewOpenCode(stubBinary(t)).BuildCommand(context.Background(), Request{
		Prompt: "p", WorkDir: t.TempDir(), AgentPlugins: "none",
	})
	if err == nil || !strings.Contains(err.Error(), "cannot disable host plugins") {
		t.Fatalf("error = %v, want the plugins-none rejection", err)
	}
	if err := ValidateRequest(NewOpenCode(stubBinary(t)), Request{AgentPlugins: "none"}); err == nil {
		t.Fatal("ValidateRequest accepted agent_plugins=none for opencode")
	}
}

func TestOpenCodeParseEvent(t *testing.T) {
	o := NewOpenCode(stubBinary(t))

	ev, ok := o.ParseEvent([]byte(`{"type":"text","session_id":"s-1","part":{"type":"text","text":"hi"}}`))
	if !ok || ev.Type != "text" || ev.SessionID != "s-1" || ev.Message != "hi" {
		t.Fatalf("part event = %+v ok=%v", ev, ok)
	}

	ev, ok = o.ParseEvent([]byte(`{"type":"assistant","message":"done"}`))
	if !ok || ev.Message != "done" {
		t.Fatalf("message event = %+v ok=%v", ev, ok)
	}

	ev, ok = o.ParseEvent([]byte(`plain output`))
	if !ok || ev.Type != "raw" || ev.Message != "plain output" {
		t.Fatalf("raw event = %+v ok=%v", ev, ok)
	}

	if _, ok := o.ParseEvent([]byte(" \r\n")); ok {
		t.Error("blank line should be ignored")
	}
	if _, ok := o.ParseEvent(nil); ok {
		t.Error("nil line should be ignored")
	}
}

func TestOpenCodeResume(t *testing.T) {
	args, ok := NewOpenCode(stubBinary(t)).Resume("sess-9")
	if !ok || len(args) != 2 || args[0] != "--session" || args[1] != "sess-9" {
		t.Fatalf("Resume = %v, %v", args, ok)
	}
	if _, ok := NewOpenCode(stubBinary(t)).Resume(""); ok {
		t.Error("Resume accepted an empty session id")
	}
}

func TestOpenCodeDetectMissingBinary(t *testing.T) {
	t.Setenv("PATH", "")
	info, err := NewOpenCode("").Detect(context.Background())
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	if info.Found {
		t.Fatalf("missing opencode reported as found: %+v", info)
	}
	if !info.Launch || info.Attach {
		t.Fatalf("modes = launch %v attach %v, want true/false", info.Launch, info.Attach)
	}
}

func TestOpenCodeSandboxProfile(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		t.Skip("no home directory to expand ~")
	}
	p := NewOpenCode(stubBinary(t)).SandboxProfile()
	wantReadOnly := []string{filepath.Join(home, ".config", "opencode", "opencode.json")}
	// The npm plugin cache joins the read-only paths only where one exists
	// on this host; a fresh install has none and must not be refused.
	if info, err := os.Stat(filepath.Join(home, ".cache", "opencode", "npm")); err == nil && info.IsDir() {
		wantReadOnly = append(wantReadOnly, filepath.Join(home, ".cache", "opencode", "npm"))
	}
	if strings.Join(p.ReadOnlyPaths, ",") != strings.Join(wantReadOnly, ",") {
		t.Fatalf("read_only_paths = %v, want %v", p.ReadOnlyPaths, wantReadOnly)
	}
	// Writable paths are siblings of the read-only paths, never ancestors
	// of them: ~/.config/opencode would contain the read-only
	// opencode.json and ~/.cache/opencode would contain the read-only
	// seeded npm tree, and the runner refuses a writable/read-only overlap
	// in either direction.
	want := []string{
		filepath.Join(home, ".config", "opencode", "skills"),
		filepath.Join(home, ".config", "opencode", "commands"),
		filepath.Join(home, ".config", "opencode", "plugins"),
		filepath.Join(home, ".local", "share", "opencode"),
		filepath.Join(home, ".local", "state", "opencode"),
		filepath.Join(home, ".cache", "opencode", "packages"),
		filepath.Join(home, ".cache", "opencode", "bin"),
	}
	if strings.Join(p.WritablePaths, ",") != strings.Join(want, ",") {
		t.Fatalf("writable_paths = %v, want %v", p.WritablePaths, want)
	}
	within := func(root, path string) bool {
		rel, err := filepath.Rel(root, path)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
	for _, writable := range p.WritablePaths {
		for _, readOnly := range p.ReadOnlyPaths {
			if within(writable, readOnly) || within(readOnly, writable) {
				t.Fatalf("writable path %q overlaps read-only path %q", writable, readOnly)
			}
		}
	}
	if len(p.Env) != 0 {
		t.Fatalf("profile adds env: %v", p.Env)
	}
	if strings.Join(p.NetworkHosts, ",") != "opencode.ai" {
		t.Fatalf("network_hosts = %v, want [opencode.ai]", p.NetworkHosts)
	}
}

// assertProfileNoOverlap fails if any writable path is an ancestor of,
// descendant of, or equal to any read-only path (the runner's row16 rule).
func assertProfileNoOverlap(t *testing.T, p Profile) {
	t.Helper()
	within := func(root, path string) bool {
		rel, err := filepath.Rel(root, path)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
	for _, writable := range p.WritablePaths {
		for _, readOnly := range p.ReadOnlyPaths {
			if within(writable, readOnly) || within(readOnly, writable) {
				t.Fatalf("writable path %q overlaps read-only path %q", writable, readOnly)
			}
		}
	}
}

func TestGeminiSandboxProfile(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		t.Skip("no home directory to expand ~")
	}
	p := NewGemini(stubBinary(t)).SandboxProfile()
	// No read-only sibling is evidenced in-repo: settings and credentials
	// live inside ~/.gemini itself, so no credential file is seeded and
	// ~/.gemini stays the single writable home-relative path (see
	// gemini.go). The profile must still be non-empty.
	if len(p.ReadOnlyPaths) != 0 {
		t.Fatalf("read_only_paths = %v, want none (no in-repo-evidenced credential file)", p.ReadOnlyPaths)
	}
	want := []string{filepath.Join(home, ".gemini")}
	if strings.Join(p.WritablePaths, ",") != strings.Join(want, ",") {
		t.Fatalf("writable_paths = %v, want %v", p.WritablePaths, want)
	}
	assertProfileNoOverlap(t, p)
	if len(p.Env) != 0 {
		t.Fatalf("profile adds env: %v", p.Env)
	}
	if len(p.NetworkHosts) != 0 {
		t.Fatalf("profile adds network hosts: %v", p.NetworkHosts)
	}
}

func TestOmoSandboxProfile(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		t.Skip("no home directory to expand ~")
	}
	p := NewOmo(stubBinary(t)).SandboxProfile()
	// ~/.omo/omo.jsonc (the config both editions read, per ROADMAP.md) is
	// seeded read-only only where one exists on this host, mirroring
	// claude's ~/.claude.json check: a host that has never run omo must not
	// be refused for having no config.
	var wantReadOnly []string
	if info, err := os.Stat(filepath.Join(home, ".omo", "omo.jsonc")); err == nil && !info.IsDir() {
		wantReadOnly = append(wantReadOnly, filepath.Join(home, ".omo", "omo.jsonc"))
	}
	if strings.Join(p.ReadOnlyPaths, ",") != strings.Join(wantReadOnly, ",") {
		t.Fatalf("read_only_paths = %v, want %v", p.ReadOnlyPaths, wantReadOnly)
	}
	// ~/.omo itself would contain the read-only omo.jsonc and the runner
	// refuses an ancestor writable path, so the writable list names the
	// evidenced subdir ~/.omo/agent plus the cache dir ~/.cache/omo.
	want := []string{
		filepath.Join(home, ".omo", "agent"),
		filepath.Join(home, ".cache", "omo"),
	}
	if strings.Join(p.WritablePaths, ",") != strings.Join(want, ",") {
		t.Fatalf("writable_paths = %v, want %v", p.WritablePaths, want)
	}
	assertProfileNoOverlap(t, p)
	if len(p.Env) != 0 {
		t.Fatalf("profile adds env: %v", p.Env)
	}
	if len(p.NetworkHosts) != 0 {
		t.Fatalf("profile adds network hosts: %v", p.NetworkHosts)
	}
}

func TestGeminiBuildCommandPinsFlagsAndPrompt(t *testing.T) {
	bin := stubBinary(t)
	prompt := "  use antakarsa, ulw add auth\n\ttabs, 'quotes' and unicode ✓\n"
	work := t.TempDir()

	cmd, err := NewGemini(bin).BuildCommand(context.Background(), Request{Prompt: prompt, WorkDir: work})
	if err != nil {
		t.Fatalf("BuildCommand: %v", err)
	}
	want := []string{"--prompt=" + prompt, "--output-format", "stream-json", "--skip-trust"}
	if cmd.Path != bin {
		t.Errorf("Path = %q, want %q", cmd.Path, bin)
	}
	if len(cmd.Args) != len(want) {
		t.Fatalf("Args = %v, want %v", cmd.Args, want)
	}
	for i := range want {
		if cmd.Args[i] != want[i] {
			t.Fatalf("Args[%d] = %q, want %q", i, cmd.Args[i], want[i])
		}
	}
	if cmd.Dir != work {
		t.Errorf("Dir = %q, want %q", cmd.Dir, work)
	}
	if cmd.Stdin != nil {
		t.Error("gemini takes the prompt as an argument, not on stdin")
	}
}

func TestGeminiBuildCommandHonoursOptionalSettings(t *testing.T) {
	cmd, err := NewGemini(stubBinary(t)).BuildCommand(context.Background(), Request{
		Prompt:         "p",
		WorkDir:        t.TempDir(),
		Model:          "gemini-2.5-pro",
		PermissionMode: "auto_edit",
		ExtraArgs:      []string{"--include-directories", "."},
	})
	if err != nil {
		t.Fatalf("BuildCommand: %v", err)
	}
	joined := strings.Join(cmd.Args, " ")
	for _, want := range []string{"--model gemini-2.5-pro", "--approval-mode auto_edit", "--include-directories ."} {
		if !strings.Contains(joined, want) {
			t.Fatalf("Args = %v, want %q", cmd.Args, want)
		}
	}
	if strings.Contains(joined, "--approval-mode") && strings.Contains(joined, "yolo") {
		t.Fatalf("default command carries a permission bypass: %v", cmd.Args)
	}
}

func TestGeminiRejectsPluginsNone(t *testing.T) {
	_, err := NewGemini(stubBinary(t)).BuildCommand(context.Background(), Request{
		Prompt: "p", WorkDir: t.TempDir(), AgentPlugins: "none",
	})
	if err == nil || !strings.Contains(err.Error(), "cannot disable host plugins") {
		t.Fatalf("error = %v, want the plugins-none rejection", err)
	}
	if err := ValidateRequest(NewGemini(stubBinary(t)), Request{AgentPlugins: "none"}); err == nil {
		t.Fatal("ValidateRequest accepted agent_plugins=none for gemini")
	}
}

func TestGeminiParseEvent(t *testing.T) {
	g := NewGemini(stubBinary(t))

	ev, ok := g.ParseEvent([]byte(`{"type":"init","session_id":"s-3","model":"gemini-2.5-pro"}`))
	if !ok || ev.Type != "init" || ev.SessionID != "s-3" {
		t.Fatalf("init event = %+v ok=%v", ev, ok)
	}

	ev, ok = g.ParseEvent([]byte(`{"type":"message","role":"assistant","content":"hello"}`))
	if !ok || ev.Type != "message" || ev.Message != "hello" {
		t.Fatalf("message event = %+v ok=%v", ev, ok)
	}

	ev, ok = g.ParseEvent([]byte(`{"type":"tool_use","tool_name":"write_file"}`))
	if !ok || ev.Type != "tool_use" {
		t.Fatalf("tool_use event = %+v ok=%v", ev, ok)
	}

	ev, ok = g.ParseEvent([]byte(`plain output`))
	if !ok || ev.Type != "raw" || ev.Message != "plain output" {
		t.Fatalf("raw event = %+v ok=%v", ev, ok)
	}

	if _, ok := g.ParseEvent([]byte(" \r\n")); ok {
		t.Error("blank line should be ignored")
	}
	if _, ok := g.ParseEvent(nil); ok {
		t.Error("nil line should be ignored")
	}
}

func TestGeminiResumeUnsupported(t *testing.T) {
	if args, ok := NewGemini(stubBinary(t)).Resume("sess-1"); ok || args != nil {
		t.Fatalf("Resume = %v, %v; want nil, false", args, ok)
	}
}

func TestGeminiDetectMissingBinary(t *testing.T) {
	t.Setenv("PATH", "")
	info, err := NewGemini("").Detect(context.Background())
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	if info.Found {
		t.Fatalf("missing gemini reported as found: %+v", info)
	}
	if !info.Launch || info.Attach {
		t.Fatalf("modes = launch %v attach %v, want true/false", info.Launch, info.Attach)
	}
}

func FuzzAdapterParseEvent(f *testing.F) {
	generic, err := NewGeneric(Definition{
		Name:   "fuzz",
		Binary: "bin",
		Args:   []string{"{prompt}"},
		Events: &EventMap{Types: map[string]string{"finished": "done"}},
	})
	if err != nil {
		f.Fatalf("NewGeneric: %v", err)
	}
	adapters := []Agent{NewClaude("bin"), NewGemini("bin"), NewOmo("bin"), NewOpenCode("bin"), generic}
	for _, seed := range []string{`{"type":"result","result":"ok"}`, `{"type":""}`, `not json`, `{"message":{"content":"text"}}`, `{"type":"done","message":"m"}`} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, line string) {
		for _, a := range adapters {
			ev, ok := a.ParseEvent([]byte(line))
			if !ok && strings.TrimSpace(line) != "" {
				t.Fatalf("%s dropped a non-empty line: %q", a.Name(), line)
			}
			if ok && ev.Type == "" {
				t.Fatalf("%s parsed an event with no type: %+v", a.Name(), ev)
			}
		}
	})
}

func TestClaudeTrackerSettlesOnlyOnResultSuccess(t *testing.T) {
	c := NewClaude(stubBinary(t))
	factory, ok := c.(TrackerFactory)
	if !ok {
		t.Fatal("claude adapter does not implement TrackerFactory")
	}
	tracker := factory.NewTracker()
	if tracker == nil {
		t.Fatal("claude NewTracker returned nil")
	}
	observe := func(line string) (bool, bool) {
		t.Helper()
		ev, ok := c.ParseEvent([]byte(line))
		if !ok {
			t.Fatalf("ParseEvent dropped line %q", line)
		}
		return tracker.Observe(ev)
	}
	// Fixture lines from TestClaudeParseEvent above, driven through the real
	// ParseEvent: no settle before the result-success event. The result line
	// without a subtype is the fuzz seed in FuzzAdapterParseEvent; it must
	// not settle either, because only Type "result" + Subtype "success" is
	// evidenced as success.
	noSettle := []string{
		`{"type":"system","subtype":"init","session_id":"s-1"}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"one"},{"type":"tool_use"},{"type":"text","text":"two"}]}}`,
		`plain output`,
		`{"type":"result","result":"ok"}`,
	}
	for _, line := range noSettle {
		if settled, success := observe(line); settled || success {
			t.Fatalf("Observe(%s) = settled %v success %v, want no settle", line, settled, success)
		}
	}
	if settled, success := observe(`{"type":"result","subtype":"success","result":"all done"}`); !settled || !success {
		t.Fatalf("result-success Observe = settled %v success %v, want settle success", settled, success)
	}
	// Latched: a later result-success does not settle a second time.
	if settled, success := observe(`{"type":"result","subtype":"success","result":"done"}`); settled || success {
		t.Fatalf("second result-success Observe = settled %v success %v, want no settle (latched)", settled, success)
	}

	// The usage-bearing result-success fixture also settles, on a fresh tracker.
	fresh := factory.NewTracker()
	ev, ok := c.ParseEvent([]byte(`{"type":"result","subtype":"success","result":"done","usage":{"input_tokens":123,"output_tokens":45},"total_cost_usd":0.0123}`))
	if !ok {
		t.Fatal("ParseEvent dropped result-success usage fixture")
	}
	if settled, success := fresh.Observe(ev); !settled || !success {
		t.Fatalf("usage result-success Observe = settled %v success %v, want settle success", settled, success)
	}
}

func TestClaudeTrackerConcurrentObserve(t *testing.T) {
	c := NewClaude(stubBinary(t))
	factory, ok := c.(TrackerFactory)
	if !ok {
		t.Fatal("claude adapter does not implement TrackerFactory")
	}
	tracker := factory.NewTracker()
	if tracker == nil {
		t.Fatal("claude NewTracker returned nil")
	}
	events := make([]Event, 0, 3)
	for _, line := range []string{
		`{"type":"system","subtype":"init","session_id":"s-1"}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use"}]}}`,
		`{"type":"result","subtype":"success","result":"all done"}`,
	} {
		ev, ok := c.ParseEvent([]byte(line))
		if !ok {
			t.Fatalf("ParseEvent dropped line %q", line)
		}
		events = append(events, ev)
	}
	// supervise.go calls Observe concurrently from stdout and stderr
	// goroutines; exactly one call may settle, as a success.
	var settles atomic.Int32
	var successes atomic.Int32
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				for _, ev := range events {
					if settled, success := tracker.Observe(ev); settled {
						settles.Add(1)
						if success {
							successes.Add(1)
						}
					}
				}
			}
		}()
	}
	wg.Wait()
	if got := settles.Load(); got != 1 {
		t.Fatalf("settles = %d, want exactly 1", got)
	}
	if got := successes.Load(); got != 1 {
		t.Fatalf("successes = %d, want exactly 1", got)
	}
}

// Fixtures below are distilled from the REAL capture
// G:\Temp\opencode\ak-capture\run2.ndjson (opencode v2.5.1, model
// opencode/big-pickle): field names preserved exactly, long text payloads
// trimmed. One step_finish line substitutes a non-zero cost (real cost was 0
// on the free model) and is labelled where used, so the cost mapping is
// observable. Session id is the capture's "ses_d8b347a51ffeFGGjJ8ZmGHTnb9".

func TestOpenCodeParseEventRealCaptureShapes(t *testing.T) {
	o := NewOpenCode(stubBinary(t))

	// Real step_start line 1: sessionID (not session_id).
	ev, ok := o.ParseEvent([]byte(`{"type":"step_start","timestamp":1797255953948,"sessionID":"ses_d8b347a51ffeFGGjJ8ZmGHTnb9","part":{"id":"prt_274cd7e1a001XABjP4Lc1uEYqE","sessionID":"ses_d8b347a51ffeFGGjJ8ZmGHTnb9","messageID":"msg_274cd6f740011TKDIa4yul8iKI","type":"step-start"}}`))
	if !ok || ev.Type != "step_start" || ev.SessionID != "ses_d8b347a51ffeFGGjJ8ZmGHTnb9" {
		t.Fatalf("real step_start = %+v ok=%v", ev, ok)
	}

	// Legacy synthetic session_id still populates SessionID (existing tests).
	ev, ok = o.ParseEvent([]byte(`{"type":"text","session_id":"s-1","part":{"type":"text","text":"hi"}}`))
	if !ok || ev.SessionID != "s-1" || ev.Message != "hi" {
		t.Fatalf("synthetic session_id event = %+v ok=%v", ev, ok)
	}

	// Real step_finish line 6 (reason=stop): per-step tokens (input/output).
	ev, ok = o.ParseEvent([]byte(`{"type":"step_finish","timestamp":1797255964195,"sessionID":"ses_d8b347a51ffeFGGjJ8ZmGHTnb9","part":{"id":"prt_274cda623001l6ZMpASeYYdOu0","sessionID":"ses_d8b347a51ffeFGGjJ8ZmGHTnb9","messageID":"msg_274cd979f001IA1rgDN05x2oPt","type":"step-finish","reason":"stop","cost":0,"tokens":{"input":492,"output":42,"reasoning":26,"cache":{"read":14848,"write":0}}}}`))
	if !ok || ev.SessionID != "ses_d8b347a51ffeFGGjJ8ZmGHTnb9" || ev.TokensIn != 492 || ev.TokensOut != 42 || ev.CostUSD != 0 {
		t.Fatalf("real step_finish = %+v ok=%v, want tokens 492/42 cost 0 (free model)", ev, ok)
	}
	if ev.UsageCumulative {
		t.Fatalf("real step_finish = %+v, want UsageCumulative false (per-step deltas, summed by supervise)", ev)
	}

	// Same real line 6 shape with cost substituted (0.0025) to prove the
	// part.cost -> CostUSD mapping, which the free-model capture cannot show.
	ev, ok = o.ParseEvent([]byte(`{"type":"step_finish","timestamp":1797255964195,"sessionID":"ses_d8b347a51ffeFGGjJ8ZmGHTnb9","part":{"id":"prt_274cda623001l6ZMpASeYYdOu0","sessionID":"ses_d8b347a51ffeFGGjJ8ZmGHTnb9","messageID":"msg_274cd979f001IA1rgDN05x2oPt","type":"step-finish","reason":"stop","cost":0.0025,"tokens":{"input":492,"output":42,"reasoning":26,"cache":{"read":14848,"write":0}}}}`))
	if !ok || ev.TokensIn != 492 || ev.TokensOut != 42 || ev.CostUSD != 0.0025 {
		t.Fatalf("step_finish cost-substituted = %+v ok=%v", ev, ok)
	}

	// Real background_wait line 7: no part at all, one subagent job.
	ev, ok = o.ParseEvent([]byte(`{"type":"background_wait","timestamp":1797255965170,"sessionID":"ses_d8b347a51ffeFGGjJ8ZmGHTnb9","jobs":[{"id":"ses_d8b327c23ffeJbi8H1tim71nq6","kind":"subagent","title":"Say hi"}]}`))
	if !ok || ev.Type != "background_wait" || ev.SessionID != "ses_d8b347a51ffeFGGjJ8ZmGHTnb9" || ev.BackgroundJobs != 1 {
		t.Fatalf("real background_wait = %+v ok=%v, want BackgroundJobs 1", ev, ok)
	}
}

func TestOpenCodeTrackerReplaysRun2NeverSettles(t *testing.T) {
	o := NewOpenCode(stubBinary(t))
	factory, ok := o.(TrackerFactory)
	if !ok {
		t.Fatal("opencode adapter does not implement TrackerFactory")
	}
	tracker := factory.NewTracker()
	if tracker == nil {
		t.Fatal("opencode NewTracker returned nil")
	}
	pending, ok := tracker.(PendingTracker)
	if !ok {
		t.Fatal("opencode tracker does not implement PendingTracker")
	}

	// run2.ndjson in order (lines 1-10), long text/output trimmed only.
	steps := []struct {
		line        string
		wantPending bool
	}{
		{`{"type":"step_start","timestamp":1797255953948,"sessionID":"ses_d8b347a51ffeFGGjJ8ZmGHTnb9","part":{"id":"prt_274cd7e1a001XABjP4Lc1uEYqE","sessionID":"ses_d8b347a51ffeFGGjJ8ZmGHTnb9","messageID":"msg_274cd6f740011TKDIa4yul8iKI","type":"step-start"}}`, false},
		{`{"type":"tool_use","timestamp":1797255960447,"sessionID":"ses_d8b347a51ffeFGGjJ8ZmGHTnb9","part":{"partID":"prt_274cd8076001lTPNjBG23hPWTI","sessionID":"ses_d8b347a51ffeFGGjJ8ZmGHTnb9","messageID":"msg_274cd6f740011TKDIa4yul8iKI","type":"tool","tool":"subagent","state":{"status":"completed","metadata":{"metadata":{"sessionID":"ses_d8b327c23ffeJbi8H1tim71nq6","status":"running"}}}}}`, false},
		{`{"type":"step_finish","timestamp":1797255960449,"sessionID":"ses_d8b347a51ffeFGGjJ8ZmGHTnb9","part":{"id":"prt_274cd9781001K1UOxs6MnkN8RA","sessionID":"ses_d8b347a51ffeFGGjJ8ZmGHTnb9","messageID":"msg_274cd6f740011TKDIa4yul8iKI","type":"step-finish","reason":"tool-calls","cost":0,"tokens":{"input":15023,"output":31,"reasoning":151,"cache":{"read":0,"write":0}}}}`, false},
		{`{"type":"step_start","timestamp":1797255963047,"sessionID":"ses_d8b347a51ffeFGGjJ8ZmGHTnb9","part":{"id":"prt_274cda1a7001xyxZBpzfde0qXz","sessionID":"ses_d8b347a51ffeFGGjJ8ZmGHTnb9","messageID":"msg_274cd979f001IA1rgDN05x2oPt","type":"step-start"}}`, false},
		{`{"type":"text","timestamp":1797255964180,"sessionID":"ses_d8b347a51ffeFGGjJ8ZmGHTnb9","part":{"id":"prt_274cda343001hp0tl8awABkbSJ","sessionID":"ses_d8b347a51ffeFGGjJ8ZmGHTnb9","messageID":"msg_274cd979f001IA1rgDN05x2oPt","type":"text","text":"Delegated the trivial subtask to a subagent."}}`, false},
		// step_finish reason=stop MID-RUN, before background_wait: never settles.
		{`{"type":"step_finish","timestamp":1797255964195,"sessionID":"ses_d8b347a51ffeFGGjJ8ZmGHTnb9","part":{"id":"prt_274cda623001l6ZMpASeYYdOu0","sessionID":"ses_d8b347a51ffeFGGjJ8ZmGHTnb9","messageID":"msg_274cd979f001IA1rgDN05x2oPt","type":"step-finish","reason":"stop","cost":0,"tokens":{"input":492,"output":42,"reasoning":26,"cache":{"read":14848,"write":0}}}}`, false},
		{`{"type":"background_wait","timestamp":1797255965170,"sessionID":"ses_d8b347a51ffeFGGjJ8ZmGHTnb9","jobs":[{"id":"ses_d8b327c23ffeJbi8H1tim71nq6","kind":"subagent","title":"Say hi"}]}`, true},
		// New step_start (new messageID) resumes after the wait: clears pending.
		{`{"type":"step_start","timestamp":1797255971646,"sessionID":"ses_d8b347a51ffeFGGjJ8ZmGHTnb9","part":{"id":"prt_274cdc33e001LMhocAcqL7NphM","sessionID":"ses_d8b347a51ffeFGGjJ8ZmGHTnb9","messageID":"msg_274cdaeb4001sfZf2LRVlduetE","type":"step-start"}}`, false},
		{`{"type":"text","timestamp":1797255972038,"sessionID":"ses_d8b347a51ffeFGGjJ8ZmGHTnb9","part":{"id":"prt_274cdc34b002BVDbDLa4fn3ECp","sessionID":"ses_d8b347a51ffeFGGjJ8ZmGHTnb9","messageID":"msg_274cdaeb4001sfZf2LRVlduetE","type":"text","text":"Done"}}`, false},
		// Final step_finish reason=stop: still never settles (exit code decides).
		{`{"type":"step_finish","timestamp":1797255972046,"sessionID":"ses_d8b347a51ffeFGGjJ8ZmGHTnb9","part":{"id":"prt_274cdc4ce001IedALTnVTteQd5","sessionID":"ses_d8b347a51ffeFGGjJ8ZmGHTnb9","messageID":"msg_274cdaeb4001sfZf2LRVlduetE","type":"step-finish","reason":"stop","cost":0,"tokens":{"input":620,"output":10,"reasoning":18,"cache":{"read":14848,"write":0}}}}`, false},
	}
	for i, step := range steps {
		ev, ok := o.ParseEvent([]byte(step.line))
		if !ok {
			t.Fatalf("step %d: ParseEvent dropped line", i)
		}
		if settled, success := tracker.Observe(ev); settled || success {
			t.Fatalf("step %d (%s): Observe = settled %v success %v, want never settle", i, ev.Type, settled, success)
		}
		if got := pending.Pending(); got != step.wantPending {
			t.Fatalf("step %d (%s): Pending = %v, want %v", i, ev.Type, got, step.wantPending)
		}
	}
}

func TestOpenCodeTrackerConcurrentObserve(t *testing.T) {
	o := NewOpenCode(stubBinary(t))
	factory := o.(TrackerFactory)
	tracker := factory.NewTracker()
	pending := tracker.(PendingTracker)
	events := []Event{
		{Type: "background_wait", BackgroundJobs: 1},
		{Type: "step_finish"},
		{Type: "step_start"},
		{Type: "tool_use"},
		{Type: "text"},
	}
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				for _, ev := range events {
					if settled, success := tracker.Observe(ev); settled || success {
						t.Errorf("Observe(%s) settled %v/%v, want never", ev.Type, settled, success)
					}
					_ = pending.Pending()
				}
			}
		}()
	}
	wg.Wait()
}
