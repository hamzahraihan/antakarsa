package mcp_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var testBinary string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "antakarsa-mcp-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	name := "antakarsa"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	testBinary = filepath.Join(dir, name)
	cmd := exec.Command("go", "build", "-o", testBinary, "../../cmd/antakarsa")
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "build:", err)
		_ = os.RemoveAll(dir)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

type client struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
	stderr bytes.Buffer
	nextID int64
}

func start(t *testing.T, repo string) *client {
	t.Helper()
	return startWithSession(t, repo, "")
}

func startWithSession(t *testing.T, repo, session string) *client {
	t.Helper()
	args := []string{"mcp", "--repo", repo}
	if session != "" {
		args = append(args, "--session", session)
	}
	cmd := exec.Command(testBinary, args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	c := &client{cmd: cmd, stdin: stdin, stdout: bufio.NewReader(stdout)}
	cmd.Stderr = &c.stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		done := make(chan struct{})
		go func() {
			_ = cmd.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
	})
	return c
}

func (c *client) send(t *testing.T, v map[string]any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.stdin.Write(append(raw, '\n')); err != nil {
		t.Fatal(err)
	}
	return raw
}

func (c *client) read(t *testing.T) map[string]any {
	t.Helper()
	type result struct {
		line []byte
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		line, err := c.stdout.ReadBytes('\n')
		ch <- result{line, err}
	}()
	select {
	case got := <-ch:
		if got.err != nil {
			t.Fatalf("read response: %v (stderr: %s)", got.err, c.stderr.String())
		}
		var msg map[string]any
		if err := json.Unmarshal(bytes.TrimSpace(got.line), &msg); err != nil {
			t.Fatalf("stdout is not JSON-RPC: %s (%v)", got.line, err)
		}
		if msg["jsonrpc"] != "2.0" {
			t.Fatalf("unexpected jsonrpc field: %v", msg["jsonrpc"])
		}
		return msg
	// 30s (not 10s) guards against full-suite parallel-load scheduling; the lifecycle test is ~10s isolated.
	case <-time.After(30 * time.Second):
		t.Fatal("timed out waiting for JSON-RPC response")
		return nil
	}
}

func (c *client) call(t *testing.T, method string, params any) map[string]any {
	t.Helper()
	id := atomic.AddInt64(&c.nextID, 1)
	c.send(t, map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	for {
		msg := c.read(t)
		if rpcID, ok := msg["id"].(float64); ok && int64(rpcID) == id {
			return msg
		}
		t.Fatalf("response id mismatch: got %v want %d", msg["id"], id)
	}
}

func (c *client) notify(t *testing.T, method string, params any) {
	t.Helper()
	c.send(t, map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

func newRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run("init", "-q")
	run("config", "user.name", "antakarsa-test")
	run("config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("init\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "README.md")
	run("commit", "-q", "-m", "init")
	return dir
}

func resultMap(t *testing.T, response map[string]any) map[string]any {
	t.Helper()
	if response["error"] != nil {
		t.Fatalf("unexpected JSON-RPC error: %v", response["error"])
	}
	result, ok := response["result"].(map[string]any)
	if !ok {
		t.Fatalf("result is not an object: %v", response["result"])
	}
	return result
}

func toolMap(t *testing.T, response map[string]any, wantError bool) map[string]any {
	t.Helper()
	result := resultMap(t, response)
	if got, _ := result["isError"].(bool); got != wantError {
		t.Fatalf("isError=%t want %t: %v", got, wantError, result)
	}
	return result
}

func structured(t *testing.T, response map[string]any) map[string]any {
	t.Helper()
	result := toolMap(t, response, false)
	obj, ok := result["structuredContent"].(map[string]any)
	if !ok {
		t.Fatalf("structuredContent missing: %v", result)
	}
	return obj
}

func TestHandshakeAndProtocolErrors(t *testing.T) {
	c := start(t, newRepo(t))
	init := resultMap(t, c.call(t, "initialize", map[string]any{"protocolVersion": "2025-06-18"}))
	if init["protocolVersion"] != "2025-06-18" {
		t.Fatalf("protocol version not echoed: %v", init["protocolVersion"])
	}
	caps, ok := init["capabilities"].(map[string]any)
	if !ok || caps["tools"] == nil || caps["resources"] == nil {
		t.Fatalf("capabilities missing tools/resources: %v", init["capabilities"])
	}
	info, ok := init["serverInfo"].(map[string]any)
	if !ok || info["name"] != "antakarsa" || info["version"] == "" {
		t.Fatalf("serverInfo invalid: %v", init["serverInfo"])
	}
	if ping := resultMap(t, c.call(t, "ping", map[string]any{})); len(ping) != 0 {
		t.Fatalf("ping result not empty: %v", ping)
	}
	c.notify(t, "notifications/initialized", map[string]any{})
	// Some hosts (for example OpenCode) send a discovery initialize probe
	// before the real one, so a repeated initialize must be idempotent.
	second := resultMap(t, c.call(t, "initialize", map[string]any{}))
	if second["protocolVersion"] != "2025-06-18" {
		t.Fatalf("second initialize should be accepted: %v", second)
	}
	unknown := c.call(t, "no/such/method", map[string]any{})
	if unknown["error"] == nil {
		t.Fatal("unknown method should fail")
	}
	if _, err := c.stdin.Write([]byte("{\"jsonrpc\":\"2.0\",\"id\":999,\"method\":\"ping\",\"params\":{bad}\n")); err != nil {
		t.Fatal(err)
	}
	parse := c.read(t)
	if parse["error"] == nil {
		t.Fatalf("malformed JSON should produce a parse error: %v", parse)
	}
	if after := resultMap(t, c.call(t, "ping", map[string]any{})); len(after) != 0 {
		t.Fatalf("server did not survive malformed input: %v", after)
	}
}

func TestEightToolsLifecycle(t *testing.T) {
	c := start(t, newRepo(t))
	resultMap(t, c.call(t, "initialize", map[string]any{}))

	list := resultMap(t, c.call(t, "tools/list", map[string]any{}))
	tools, _ := list["tools"].([]any)
	if len(tools) != 10 {
		t.Fatalf("want 10 tools, got %d", len(tools))
	}
	names := map[string]bool{}
	for _, raw := range tools {
		tool, _ := raw.(map[string]any)
		name, _ := tool["name"].(string)
		names[name] = true
		if tool["inputSchema"] == nil || tool["outputSchema"] == nil {
			t.Fatalf("tool %s missing schemas: %v", name, tool)
		}
	}
	for _, want := range []string{"create_task", "list_tasks", "session_status", "get_status", "wait", "get_diff", "check_conflicts", "merge_task", "kill_task", "resume_task"} {
		if !names[want] {
			t.Fatalf("tool %s missing", want)
		}
	}

	created := structured(t, c.call(t, "tools/call", map[string]any{
		"name": "create_task",
		"arguments": map[string]any{
			"name": "issue-2-test", "prompt": "do work", "mode": "launch", "timeout": 30,
		},
	}))
	id, _ := created["task_id"].(string)
	if id == "" || created["worktree_path"] == "" || created["branch"] == "" {
		t.Fatalf("create_task result incomplete: %v", created)
	}
	if created["status"] != "running" && created["status"] != "attached" {
		t.Fatalf("unexpected status: %v", created["status"])
	}

	waited := structured(t, c.call(t, "tools/call", map[string]any{
		"name": "wait", "arguments": map[string]any{"task_ids": []string{id}, "timeout": 30},
	}))
	if waited["outcome"] != "finished" {
		t.Fatalf("wait outcome: %v", waited["outcome"])
	}

	status := structured(t, c.call(t, "tools/call", map[string]any{
		"name": "get_status", "arguments": map[string]any{"task_id": id},
	}))
	if status["task_id"] != id {
		t.Fatalf("get_status mismatch: %v", status)
	}

	diff := structured(t, c.call(t, "tools/call", map[string]any{
		"name": "get_diff", "arguments": map[string]any{"task_id": id, "stat": true},
	}))
	if !strings.Contains(fmt.Sprint(diff["diff"]), "result.txt") {
		t.Fatalf("diff missing fake agent output: %v", diff["diff"])
	}

	conflicts := structured(t, c.call(t, "tools/call", map[string]any{
		"name": "check_conflicts", "arguments": map[string]any{"task_id": id},
	}))
	if conflicts["conflicted"] != false {
		t.Fatalf("unexpected conflict: %v", conflicts)
	}

	merged := structured(t, c.call(t, "tools/call", map[string]any{
		"name": "merge_task", "arguments": map[string]any{"task_id": id, "confirm": true, "refresh_base": true},
	}))
	if merged["merged"] != true {
		t.Fatalf("merge failed: %v", merged)
	}
	if merged["warning"] != nil {
		t.Fatalf("clean refresh returned a warning: %v", merged)
	}

	listed := structured(t, c.call(t, "tools/call", map[string]any{
		"name": "list_tasks", "arguments": map[string]any{},
	}))
	if listed["tasks"] == nil {
		t.Fatalf("list_tasks missing tasks: %v", listed)
	}

	attached := structured(t, c.call(t, "tools/call", map[string]any{
		"name": "create_task", "arguments": map[string]any{
			"name": "issue-2-attach", "prompt": "do work", "mode": "attach",
		},
	}))
	if attached["status"] != "attached" || attached["pid"] != nil {
		t.Fatalf("attach result wrong: %v", attached)
	}
}

// writeTestAgent installs a definition-file adapter that writes generic.txt,
// so a test can tell it apart from the default fake agent (result.txt).
func writeTestAgent(t *testing.T, repo string) {
	t.Helper()
	scriptPath := filepath.Join(t.TempDir(), "testagent-script.json")
	script := `{"files":[{"path":"generic.txt","content":"generic\n"}],"events":[{"type":"log","message":"scripted"}]}`
	if err := os.WriteFile(scriptPath, []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	def, err := json.Marshal(map[string]any{
		"name":            "testagent",
		"binary":          filepath.Base(testBinary),
		"args":            []string{"__fake-agent", "--script", scriptPath},
		"prompt_delivery": "stdin",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "agents", "testagent.json"), def, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCreateTaskSelectsAgentPerTask(t *testing.T) {
	t.Setenv("ANTAKARSA_ALLOW_REPO_AGENTS", "1")
	t.Setenv("ANTAKARSA_AGENT_BIN_TESTAGENT", testBinary)
	repo := newRepo(t)
	writeTestAgent(t, repo)
	c := start(t, repo)
	resultMap(t, c.call(t, "initialize", map[string]any{}))

	created := structured(t, c.call(t, "tools/call", map[string]any{
		"name": "create_task",
		"arguments": map[string]any{
			"name": "per-task-agent", "prompt": "p", "mode": "launch", "timeout": 30,
			"agent": "testagent",
		},
	}))
	id, _ := created["task_id"].(string)
	if id == "" {
		t.Fatalf("create_task result incomplete: %v", created)
	}
	waited := structured(t, c.call(t, "tools/call", map[string]any{
		"name": "wait", "arguments": map[string]any{"task_ids": []string{id}, "timeout": 30},
	}))
	if waited["outcome"] != "finished" {
		t.Fatalf("wait outcome: %v", waited["outcome"])
	}
	status := structured(t, c.call(t, "tools/call", map[string]any{
		"name": "get_status", "arguments": map[string]any{"task_id": id},
	}))
	if status["status"] != "completed" || status["outcome"] != "clean_exit" {
		t.Fatalf("status = %v/%v, want completed/clean_exit", status["status"], status["outcome"])
	}
	wt, _ := status["worktree_path"].(string)
	data, err := os.ReadFile(filepath.Join(wt, "generic.txt"))
	if err != nil {
		t.Fatalf("per-task agent did not run: %v", err)
	}
	if string(data) != "generic\n" {
		t.Fatalf("generic.txt = %q", data)
	}
}

func TestCreateTaskRejectsUnknownAgent(t *testing.T) {
	repo := newRepo(t)
	c := start(t, repo)
	resultMap(t, c.call(t, "initialize", map[string]any{}))

	result := toolMap(t, c.call(t, "tools/call", map[string]any{
		"name": "create_task",
		"arguments": map[string]any{
			"name": "unknown-agent", "prompt": "p", "mode": "launch", "agent": "no-such-agent",
		},
	}), true)
	if !strings.Contains(fmt.Sprint(result["content"]), "unknown agent") {
		t.Fatalf("error does not name the unknown agent: %v", result)
	}
	matches, err := filepath.Glob(filepath.Join(repo, ".ak", "worktree-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 0 {
		t.Fatalf("worktree created for an unknown agent: %v", matches)
	}
}

func TestHostileArgumentsAreToolErrors(t *testing.T) {
	c := start(t, newRepo(t))
	resultMap(t, c.call(t, "initialize", map[string]any{}))
	cases := []map[string]any{
		{"name": "create_task", "arguments": map[string]any{"name": "../escape", "prompt": "x", "mode": "launch", "extra": true}},
		{"name": "merge_task", "arguments": map[string]any{"task_id": "missing", "confirm": false}},
		{"name": "wait", "arguments": map[string]any{"task_ids": []string{}, "timeout": -1}},
		{"name": "get_status", "arguments": map[string]any{"task_id": 42}},
	}
	for _, args := range cases {
		toolMap(t, c.call(t, "tools/call", args), true)
	}
	if after := resultMap(t, c.call(t, "tools/list", map[string]any{})); after["tools"] == nil {
		t.Fatal("server did not survive hostile arguments")
	}
}

// structuredError asserts a tool-level failure carries both readable text and
// the documented structured envelope, and returns structuredContent.
func structuredError(t *testing.T, response map[string]any, wantCode string) map[string]any {
	t.Helper()
	result := toolMap(t, response, true)
	content, ok := result["content"].([]any)
	if !ok || len(content) != 1 {
		t.Fatalf("error content = %T %v, want one text block", result["content"], result["content"])
	}
	text, _ := content[0].(map[string]any)["text"].(string)
	if strings.TrimSpace(text) == "" {
		t.Fatal("error content text is empty")
	}
	sc, ok := result["structuredContent"].(map[string]any)
	if !ok {
		t.Fatalf("structuredContent = %T, want an envelope object: %v", result["structuredContent"], result)
	}
	if sc["ok"] != false {
		t.Errorf("structuredContent.ok = %v, want false", sc["ok"])
	}
	if msg, _ := sc["error"].(string); msg == "" || !strings.Contains(text, msg) {
		t.Errorf("structuredContent.error = %v, want a non-empty message reflected in the text %q", sc["error"], text)
	}
	if sc["code"] != wantCode {
		t.Errorf("structuredContent.code = %v, want %s", sc["code"], wantCode)
	}
	if _, present := sc["details"]; !present {
		t.Errorf("structuredContent has no details field: %v", sc)
	}
	return sc
}

func TestToolErrorsCarryStructuredEnvelopes(t *testing.T) {
	repo := newRepo(t)
	c := start(t, repo)
	resultMap(t, c.call(t, "initialize", map[string]any{}))

	// Invalid argument (wrong type rejected by the tool schema).
	sc := structuredError(t, c.call(t, "tools/call", map[string]any{
		"name": "get_status", "arguments": map[string]any{"task_id": 42},
	}), "invalid_input")
	if sc["details"] != nil {
		t.Errorf("invalid argument details = %v, want null", sc["details"])
	}

	// Missing task: not_found with the requested id in details.
	sc = structuredError(t, c.call(t, "tools/call", map[string]any{
		"name": "get_status", "arguments": map[string]any{"task_id": "t_missing"},
	}), "not_found")
	details, _ := sc["details"].(map[string]any)
	if details["task_id"] != "t_missing" {
		t.Errorf("missing task details = %v, want task_id t_missing", sc["details"])
	}

	// Confirmation failure: the schema requires confirm:true, so no confirm
	// reaches the tool as an invalid-input tool error, not a protocol error.
	sc = structuredError(t, c.call(t, "tools/call", map[string]any{
		"name": "kill_task", "arguments": map[string]any{"task_id": "t_missing", "confirm": false},
	}), "invalid_input")
	if sc["ok"] != false {
		t.Errorf("confirmation refusal envelope = %v", sc)
	}

	// Dirty worktree refusal: kill an attached worktree without force.
	created := structured(t, c.call(t, "tools/call", map[string]any{
		"name": "create_task", "arguments": map[string]any{
			"name": "error-envelope", "prompt": "p", "mode": "attach",
		},
	}))
	id, _ := created["task_id"].(string)
	wt, _ := created["worktree_path"].(string)
	branch, _ := created["branch"].(string)
	if err := os.WriteFile(filepath.Join(wt, "dirty.txt"), []byte("uncommitted\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sc = structuredError(t, c.call(t, "tools/call", map[string]any{
		"name": "kill_task", "arguments": map[string]any{"task_id": id, "confirm": true},
	}), "dirty_worktree")
	details, _ = sc["details"].(map[string]any)
	if details["task_id"] != id || details["worktree_path"] != wt || details["branch"] != branch {
		t.Errorf("dirty refusal details = %v, want task_id %s worktree_path %s branch %s", sc["details"], id, wt, branch)
	}
	if details["status"] != "killed" || details["removed"] != false ||
		details["worktree_removed"] != false || details["branch_deleted"] != false {
		t.Errorf("dirty refusal details = %v, want status killed and all removal flags false", details)
	}
	reason, _ := details["reason"].(string)
	if !strings.Contains(reason, "uncommitted changes") || !strings.Contains(fmt.Sprint(sc["error"]), reason) {
		t.Errorf("dirty refusal reason = %q, error = %v, want human refusal reason", reason, sc["error"])
	}
	reasons, _ := details["reasons"].([]any)
	foundUncommitted := false
	for _, raw := range reasons {
		if s, _ := raw.(string); strings.Contains(s, "uncommitted changes") {
			foundUncommitted = true
		}
	}
	if !foundUncommitted {
		t.Errorf("dirty refusal reasons = %v, want uncommitted changes", details["reasons"])
	}
	if _, err := os.Stat(wt); err != nil {
		t.Errorf("worktree was removed despite the refusal: %v", err)
	}

	// Tool errors never tore down the protocol stream.
	if after := resultMap(t, c.call(t, "tools/list", map[string]any{})); after["tools"] == nil {
		t.Fatal("server did not survive tool errors")
	}
}

// TestSessionStatusToolFreeSlotsAndNamedSession covers session_status over
// MCP on a fresh bucket: an empty active list, limit and remaining slots, and
// separate buckets for a named session and the default session.
func TestSessionStatusToolFreeSlotsAndNamedSession(t *testing.T) {
	repo := newRepo(t)
	c := startWithSession(t, repo, "sess-mcp")
	resultMap(t, c.call(t, "initialize", map[string]any{}))

	status := structured(t, c.call(t, "tools/call", map[string]any{
		"name": "session_status", "arguments": map[string]any{},
	}))
	if status["session"] != "sess-mcp" || status["limit"] != float64(8) ||
		status["active_count"] != float64(0) || status["remaining"] != float64(8) {
		t.Fatalf("empty session_status = %v, want sess-mcp limit 8 active 0 remaining 8", status)
	}
	active, ok := status["active_tasks"].([]any)
	if !ok || len(active) != 0 {
		t.Fatalf("empty active_tasks = %#v, want an empty array", status["active_tasks"])
	}

	created := structured(t, c.call(t, "tools/call", map[string]any{
		"name": "create_task", "arguments": map[string]any{
			"name": "mcp-session-task", "prompt": "p", "mode": "attach",
		},
	}))
	id, _ := created["task_id"].(string)
	repoRoot, _ := created["repo_root"].(string)
	status = structured(t, c.call(t, "tools/call", map[string]any{
		"name": "session_status", "arguments": map[string]any{},
	}))
	if status["active_count"] != float64(1) || status["remaining"] != float64(7) {
		t.Fatalf("session_status after create = %v, want active 1 remaining 7", status)
	}
	entries, _ := status["active_tasks"].([]any)
	if len(entries) != 1 {
		t.Fatalf("active_tasks after create = %v, want 1 entry", status["active_tasks"])
	}
	entry, _ := entries[0].(map[string]any)
	if entry["task_id"] != id || entry["kind"] != "task" || entry["name"] != "mcp-session-task" ||
		entry["repo_root"] != repoRoot || entry["mode"] != "attach" || entry["status"] != "attached" ||
		entry["created_at"] == "" || entry["created_at"] == nil {
		t.Fatalf("active entry = %v, want the attached task %s", entry, id)
	}

	// A server on the default session sees an empty default bucket, not the
	// named session's task.
	other := start(t, repo)
	resultMap(t, other.call(t, "initialize", map[string]any{}))
	def := structured(t, other.call(t, "tools/call", map[string]any{
		"name": "session_status", "arguments": map[string]any{},
	}))
	if def["session"] != "(default)" || def["active_count"] != float64(0) || def["remaining"] != float64(8) {
		t.Fatalf("default session_status = %v, want (default) active 0 remaining 8", def)
	}
}

// TestSessionLimitErrorOverMCP fills the default session bucket to its limit
// with attach tasks and checks that the next create_task is a tool-level error
// with code session_task_limit and details naming every occupant, while
// session_status agrees with the refusal count.
func TestSessionLimitErrorOverMCP(t *testing.T) {
	repo := newRepo(t)
	c := start(t, repo)
	resultMap(t, c.call(t, "initialize", map[string]any{}))

	ids := make([]string, 0, 8)
	for i := 0; i < 8; i++ {
		created := structured(t, c.call(t, "tools/call", map[string]any{
			"name": "create_task", "arguments": map[string]any{
				"name": fmt.Sprintf("slot-%d", i), "prompt": "p", "mode": "attach",
			},
		}))
		id, _ := created["task_id"].(string)
		if id == "" {
			t.Fatalf("create slot-%d returned no task id: %v", i, created)
		}
		ids = append(ids, id)
	}

	status := structured(t, c.call(t, "tools/call", map[string]any{
		"name": "session_status", "arguments": map[string]any{},
	}))
	if status["session"] != "(default)" || status["limit"] != float64(8) ||
		status["active_count"] != float64(8) || status["remaining"] != float64(0) {
		t.Fatalf("full session_status = %v, want (default) limit 8 active 8 remaining 0", status)
	}
	listed, _ := status["active_tasks"].([]any)
	if len(listed) != 8 {
		t.Fatalf("full active_tasks = %d entries, want 8", len(listed))
	}

	sc := structuredError(t, c.call(t, "tools/call", map[string]any{
		"name": "create_task", "arguments": map[string]any{
			"name": "over-limit", "prompt": "p", "mode": "attach",
		},
	}), "session_task_limit")
	details, _ := sc["details"].(map[string]any)
	if details["session"] != "(default)" || details["limit"] != float64(8) ||
		details["active_count"] != float64(8) || details["remaining"] != float64(0) {
		t.Fatalf("limit details = %v, want (default) limit 8 active 8 remaining 0", details)
	}
	if details["limit_kind"] != "session" {
		t.Errorf("limit_kind = %v, want session", details["limit_kind"])
	}
	occupants, _ := details["active_tasks"].([]any)
	if len(occupants) != 8 {
		t.Fatalf("limit active_tasks = %d entries, want 8", len(occupants))
	}
	seen := map[string]bool{}
	for _, raw := range occupants {
		entry, _ := raw.(map[string]any)
		id, _ := entry["task_id"].(string)
		seen[id] = true
		if entry["kind"] != "task" || entry["status"] != "attached" ||
			entry["name"] == nil || entry["repo_root"] == nil || entry["created_at"] == nil {
			t.Errorf("limit occupant = %v, want an attached task with all fields", entry)
		}
	}
	for _, id := range ids {
		if !seen[id] {
			t.Errorf("created task %s missing from refusal occupants", id)
		}
	}
	if code, _ := sc["code"].(string); code != "session_task_limit" {
		t.Errorf("code = %q, want session_task_limit", code)
	}
}

// TestCreateTaskCollisionPolicyOverMCP pins the on_collision argument over
// MCP: fail refuses a taken slug with a structured conflict error naming the
// path and branch, suffix keeps the numeric suffix behavior, and an unknown
// policy is an invalid-input tool error.
func TestCreateTaskCollisionPolicyOverMCP(t *testing.T) {
	repo := newRepo(t)
	c := start(t, repo)
	resultMap(t, c.call(t, "initialize", map[string]any{}))

	first := structured(t, c.call(t, "tools/call", map[string]any{
		"name": "create_task", "arguments": map[string]any{
			"name": "mcp-collision", "prompt": "p", "mode": "attach",
		},
	}))
	firstID, _ := first["task_id"].(string)
	firstPath, _ := first["worktree_path"].(string)
	firstBranch, _ := first["branch"].(string)
	if firstID == "" || firstBranch != "ak/mcp-collision" {
		t.Fatalf("first create_task = %v, want ak/mcp-collision", first)
	}

	sc := structuredError(t, c.call(t, "tools/call", map[string]any{
		"name": "create_task", "arguments": map[string]any{
			"name": "mcp-collision", "prompt": "p", "mode": "attach", "on_collision": "fail",
		},
	}), "conflict")
	details, ok := sc["details"].(map[string]any)
	if !ok {
		t.Fatalf("conflict details = %T, want object", sc["details"])
	}
	if details["name"] != "mcp-collision" || details["slug"] != "mcp-collision" {
		t.Errorf("details name/slug = %v/%v, want mcp-collision", details["name"], details["slug"])
	}
	if details["worktree_path"] != firstPath || details["branch"] != firstBranch {
		t.Errorf("details collision = %v/%v, want %s/%s", details["worktree_path"], details["branch"], firstPath, firstBranch)
	}
	if details["path_exists"] != true || details["branch_exists"] != true || details["collision"] != "path_and_branch" {
		t.Errorf("details = %v, want path_and_branch", details)
	}
	msg, _ := sc["error"].(string)
	if !strings.Contains(msg, "mcp-collision") || !strings.Contains(msg, firstPath) || !strings.Contains(msg, firstBranch) {
		t.Errorf("error message = %q, want slug, path and branch named", msg)
	}

	// The refused call created no second task row.
	listed := structured(t, c.call(t, "tools/call", map[string]any{
		"name": "list_tasks", "arguments": map[string]any{},
	}))
	if tasks, _ := listed["tasks"].([]any); len(tasks) != 1 {
		t.Fatalf("list_tasks after refused create = %v, want only the first task", listed["tasks"])
	}

	// suffix (default and explicit) still allocates the next numeric name.
	suffixed := structured(t, c.call(t, "tools/call", map[string]any{
		"name": "create_task", "arguments": map[string]any{
			"name": "mcp-collision", "prompt": "p", "mode": "attach", "on_collision": "suffix",
		},
	}))
	if suffixed["branch"] != "ak/mcp-collision-2" || !strings.HasSuffix(fmt.Sprint(suffixed["worktree_path"]), "worktree-mcp-collision-2") {
		t.Fatalf("suffix create_task = %v, want ak/mcp-collision-2 and worktree-mcp-collision-2", suffixed)
	}

	// Unknown policy value is rejected by the schema as invalid input.
	bad := structuredError(t, c.call(t, "tools/call", map[string]any{
		"name": "create_task", "arguments": map[string]any{
			"name": "mcp-collision", "prompt": "p", "mode": "attach", "on_collision": "bogus",
		},
	}), "invalid_input")
	if bad["details"] != nil {
		t.Errorf("invalid on_collision details = %v, want null (schema validation)", bad["details"])
	}
}

func TestTaskLogResources(t *testing.T) {
	c := start(t, newRepo(t))
	resultMap(t, c.call(t, "initialize", map[string]any{}))
	created := structured(t, c.call(t, "tools/call", map[string]any{
		"name": "create_task", "arguments": map[string]any{
			"name": "issue-2-resource", "prompt": "logs", "mode": "launch", "timeout": 30,
		},
	}))
	id, _ := created["task_id"].(string)
	listed := resultMap(t, c.call(t, "resources/list", map[string]any{}))
	resources, _ := listed["resources"].([]any)
	want := "antakarsa://task/" + id + "/log"
	found := false
	for _, raw := range resources {
		resource, _ := raw.(map[string]any)
		if resource["uri"] == want {
			found = true
		}
	}
	if !found {
		t.Fatalf("resource %s not listed: %v", want, resources)
	}
	read := resultMap(t, c.call(t, "resources/read", map[string]any{"uri": want}))
	contents, _ := read["contents"].([]any)
	if len(contents) != 1 {
		t.Fatalf("unexpected contents: %v", read["contents"])
	}
	entry, _ := contents[0].(map[string]any)
	if entry["mimeType"] != "text/plain" {
		t.Fatalf("unexpected mime type: %v", entry["mimeType"])
	}
	bad := c.call(t, "resources/read", map[string]any{"uri": "antakarsa://task/../../etc/passwd/log"})
	if bad["error"] == nil {
		t.Fatal("traversal URI should be refused")
	}
	// Let the launched task settle before t.TempDir removes the repo;
	// otherwise the supervisor can still be writing under .ak.
	waited := structured(t, c.call(t, "tools/call", map[string]any{
		"name": "wait", "arguments": map[string]any{"task_ids": []string{id}, "timeout": 30},
	}))
	if waited["outcome"] != "finished" {
		t.Fatalf("wait outcome: %v", waited["outcome"])
	}
}

func TestHandshakeIsFastAndStdoutIsClean(t *testing.T) {
	fastest := time.Hour
	for attempt := 0; attempt < 3; attempt++ {
		c := start(t, newRepo(t))
		startTime := time.Now()
		response := c.call(t, "initialize", map[string]any{})
		elapsed := time.Since(startTime)
		if response["error"] != nil {
			t.Fatalf("initialize failed: %v", response["error"])
		}
		if elapsed < fastest {
			fastest = elapsed
		}
	}
	if fastest > 250*time.Millisecond {
		t.Fatalf("fastest of 3 handshakes took %s (want <250ms)", fastest)
	}
}
