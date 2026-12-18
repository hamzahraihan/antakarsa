package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/hamzahraihan/antakarsa/internal/agent"
	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/git"
	"github.com/hamzahraihan/antakarsa/internal/runner"
	"github.com/hamzahraihan/antakarsa/internal/store"
	"github.com/hamzahraihan/antakarsa/internal/task"
)

// ListTools answers tools/list without a task service, so a host can
// discover the tools before the core is wired. It must still carry every
// advertised tool, in ToolNames order, with both schema halves.
func TestListToolsNeedsNoService(t *testing.T) {
	res := ListTools()
	tools, ok := res["tools"].([]any)
	if !ok {
		t.Fatalf("tools = %T, want a list", res["tools"])
	}
	if len(tools) != len(ToolNames) {
		t.Fatalf("tools = %d, want %d: one per ToolNames entry", len(tools), len(ToolNames))
	}
	for i, name := range ToolNames {
		tool, ok := tools[i].(map[string]any)
		if !ok {
			t.Fatalf("tool %d = %T, want an object", i, tools[i])
		}
		if tool["name"] != name {
			t.Errorf("tool %d name = %v, want %s (list order)", i, tool["name"], name)
		}
		if _, ok := tool["description"]; !ok {
			t.Errorf("%s: missing description", name)
		}
		input, ok := tool["inputSchema"].(map[string]any)
		if !ok {
			t.Fatalf("%s: inputSchema = %T, want an object", name, tool["inputSchema"])
		}
		if input["type"] != "object" {
			t.Errorf("%s: inputSchema.type = %v, want object", name, input["type"])
		}
		if _, ok := tool["outputSchema"].(map[string]any); !ok {
			t.Errorf("%s: outputSchema = %T, want an object", name, tool["outputSchema"])
		}
	}
}

// The handler's tools/list is the same static result, so serving it before or
// after wiring cannot change what a host sees.
// TestResumeTaskRoundTrip drives resume_task through the handler over a real
// repo: a completed launch task with a recorded agent session resumes and
// returns the create-shaped result, running.
func TestResumeTaskRoundTrip(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-b", "main")
	run("config", "user.name", "Antakarsa Test")
	run("config", "user.email", "test@antakarsa.invalid")
	run("config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("initial\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "README.md")
	run("commit", "-m", "initial")

	st, err := store.Open(ctx, filepath.Join(dir, ".ak", "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	fake := &agent.Fake{ResumeFunc: func(sessionID string) ([]string, bool) {
		return []string{"--resume", sessionID}, sessionID != ""
	}}
	svc := task.New(dir, st, git.New(dir), fake, runner.Direct{}, task.Config{
		LaunchSupervisor: func(string) error { return nil },
	})
	h := NewHandler(svc)

	out, rpcErr := h.Handle(ctx, "tools/call", json.RawMessage(`{"name":"create_task","arguments":{"name":"resume-mcp","prompt":"first","mode":"launch","timeout":30}}`))
	if rpcErr != nil {
		t.Fatalf("create_task rpc error: %+v", rpcErr)
	}
	created, ok := out.(map[string]any)["structuredContent"].(contract.CreateTaskResult)
	if !ok {
		t.Fatalf("create_task result = %T, want CreateTaskResult", out)
	}
	if err := st.SetAgentSessionID(ctx, created.TaskID, "sess-1"); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkStatus(ctx, created.TaskID, string(contract.StatusCompleted)); err != nil {
		t.Fatal(err)
	}

	out, rpcErr = h.Handle(ctx, "tools/call", json.RawMessage(`{"name":"resume_task","arguments":{"task_id":"`+created.TaskID+`","prompt":"second prompt"}}`))
	if rpcErr != nil {
		t.Fatalf("resume_task rpc error: %+v", rpcErr)
	}
	res, ok := out.(map[string]any)["structuredContent"].(contract.ResumeTaskResult)
	if !ok {
		t.Fatalf("resume_task result = %T, want ResumeTaskResult", out)
	}
	if res.TaskID != created.TaskID || res.Status != contract.StatusRunning || res.Branch != created.Branch {
		t.Fatalf("resume result = %+v, want the same task running on %s", res, created.Branch)
	}
	if res.Timeout == nil || *res.Timeout != 30 {
		t.Fatalf("resume timeout = %v, want the stored 30 reused", res.Timeout)
	}
	taskRow, err := st.Get(ctx, created.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if taskRow.Prompt != "second prompt" || taskRow.Status != string(contract.StatusRunning) {
		t.Fatalf("stored task = status %s prompt %q, want running with the new prompt", taskRow.Status, taskRow.Prompt)
	}
}

// singleEncoded only changes how a tool result is marshalled: the response a
// host receives must stay byte-identical, with both content text and
// structuredContent present and correct.
func TestSingleEncodedEncodesIdentically(t *testing.T) {
	result, rpcErr := toolResult(contract.GetDiffResult{
		TaskID: "t-1",
		Branch: "feature",
		Diff:   "diff --git a/x b/x\n+\"quoted\" <tag> & \u2028\n",
	}, nil)
	if rpcErr != nil {
		t.Fatalf("toolResult: %+v", rpcErr)
	}
	id := json.RawMessage(`1`)
	before, err := json.Marshal(Response{JSONRPC: "2.0", ID: id, Result: result})
	if err != nil {
		t.Fatal(err)
	}
	after, err := json.Marshal(Response{JSONRPC: "2.0", ID: id, Result: singleEncoded(result)})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("single-encoded response changed the wire shape:\nbefore: %s\nafter:  %s", before, after)
	}
}

func TestHandleToolsListMatchesListTools(t *testing.T) {
	res, rpcErr := (&Handler{}).Handle(t.Context(), "tools/list", nil)
	if rpcErr != nil {
		t.Fatalf("tools/list: %+v", rpcErr)
	}
	got, _ := res.(map[string]any)
	want := ListTools()
	gotTools, _ := got["tools"].([]any)
	wantTools, _ := want["tools"].([]any)
	if len(gotTools) != len(wantTools) {
		t.Fatalf("tools/list = %d tools, want %d", len(gotTools), len(wantTools))
	}
	for i := range wantTools {
		g, _ := gotTools[i].(map[string]any)
		w, _ := wantTools[i].(map[string]any)
		if g["name"] != w["name"] {
			t.Errorf("tool %d = %v, want %v", i, g["name"], w["name"])
		}
	}
}
