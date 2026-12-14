package task

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/hamzahraihan/antakarsa/internal/agent"
	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/git"
	"github.com/hamzahraihan/antakarsa/internal/runner"
)

// TestSuperviseRecordsLatestUsageSnapshot pins the snapshot semantics: when
// an adapter reports usage more than once in a run, the latest report wins
// (whole-invocation cumulative), it is not summed per line, and get_status
// exposes it.
func TestSuperviseRecordsLatestUsageSnapshot(t *testing.T) {
	dir, st := newTestRepo(t)
	fake := &agent.Fake{Script: agent.Script{
		Files: []agent.FileOp{{Path: "result.txt", Content: "done\n"}},
		Events: []agent.Event{
			{Type: "result", Subtype: "success", TokensIn: 10, TokensOut: 5, CostUSD: 0.5, UsageCumulative: true},
			{Type: "result", Subtype: "success", TokensIn: 30, TokensOut: 12, CostUSD: 1.25, UsageCumulative: true},
		},
	}}
	svc := New(dir, st, git.New(dir), fake, runner.Direct{}, Config{LaunchSupervisor: noSupervisor})

	res, err := launch(t, svc, "usage-snapshot", contract.CreateTaskArgs{Prompt: "p"})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	status, err := svc.Status(context.Background(), res.TaskID)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if status.TokensIn == nil || *status.TokensIn != 30 {
		t.Fatalf("TokensIn = %v, want latest snapshot 30 (not the sum 40)", status.TokensIn)
	}
	if status.TokensOut == nil || *status.TokensOut != 12 {
		t.Fatalf("TokensOut = %v, want latest snapshot 12 (not the sum 17)", status.TokensOut)
	}
	if status.CostUSD == nil || *status.CostUSD != 1.25 {
		t.Fatalf("CostUSD = %v, want latest snapshot 1.25 (not the sum 1.75)", status.CostUSD)
	}
}

// TestSuperviseNoUsageReportsNull pins the never-reported case: a run whose
// adapter reported no usage leaves the fields null in the store and in the
// serialized get_status result (no omitempty).
func TestSuperviseNoUsageReportsNull(t *testing.T) {
	dir, st := newTestRepo(t)
	fake := &agent.Fake{Script: agent.Script{
		Files:  []agent.FileOp{{Path: "result.txt", Content: "done\n"}},
		Events: []agent.Event{{Type: "log", Message: "working"}},
	}}
	svc := New(dir, st, git.New(dir), fake, runner.Direct{}, Config{LaunchSupervisor: noSupervisor})

	res, err := launch(t, svc, "usage-none", contract.CreateTaskArgs{Prompt: "p"})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	status, err := svc.Status(context.Background(), res.TaskID)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if status.TokensIn != nil || status.TokensOut != nil || status.CostUSD != nil {
		t.Fatalf("usage = %v/%v/%v, want all nil when the adapter never reported usage", status.TokensIn, status.TokensOut, status.CostUSD)
	}
	raw, err := json.Marshal(status)
	if err != nil {
		t.Fatalf("Marshal status: %v", err)
	}
	for _, want := range []string{`"tokens_in":null`, `"tokens_out":null`, `"cost_usd":null`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("serialized status %s does not carry %s", raw, want)
		}
	}
}

// TestSuperviseUsageAccumulatesAcrossResume pins the lifetime semantics: a
// resumed run adds its own latest snapshot to the totals from the first run
// (clone of the TestResumeHappyPathSecondCommit pattern).
func TestSuperviseUsageAccumulatesAcrossResume(t *testing.T) {
	dir, st := newTestRepo(t)
	fake := resumableFake()
	fake.Script = agent.Script{
		Files: []agent.FileOp{{Path: "result.txt", Content: "one\n"}},
		Events: []agent.Event{
			{Type: "system", Subtype: "init", SessionID: "sess-1"},
			{Type: "result", Subtype: "success", TokensIn: 10, TokensOut: 5, CostUSD: 0.5, UsageCumulative: true},
		},
	}
	svc := New(dir, st, git.New(dir), fake, runner.Direct{}, Config{LaunchSupervisor: noSupervisor})

	res, err := launch(t, svc, "usage-resume", contract.CreateTaskArgs{Prompt: "first prompt"})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	status, err := svc.Status(context.Background(), res.TaskID)
	if err != nil {
		t.Fatalf("Status after first run: %v", err)
	}
	if status.TokensIn == nil || *status.TokensIn != 10 || status.TokensOut == nil || *status.TokensOut != 5 || status.CostUSD == nil || *status.CostUSD != 0.5 {
		t.Fatalf("usage after first run = %v/%v/%v, want 10/5/0.5", status.TokensIn, status.TokensOut, status.CostUSD)
	}

	fake.Script.Files = []agent.FileOp{{Path: "result.txt", Content: "two\n"}}
	fake.Script.Events = []agent.Event{
		{Type: "system", Subtype: "init", SessionID: "sess-1"},
		{Type: "result", Subtype: "success", TokensIn: 3, TokensOut: 2, CostUSD: 0.25, UsageCumulative: true},
	}
	if _, err := svc.Resume(context.Background(), res.TaskID, "second prompt", 0); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if err := svc.Supervise(context.Background(), res.TaskID); err != nil {
		t.Fatalf("Supervise resumed run: %v", err)
	}
	status, err = svc.Status(context.Background(), res.TaskID)
	if err != nil {
		t.Fatalf("Status after resumed run: %v", err)
	}
	if status.TokensIn == nil || *status.TokensIn != 13 {
		t.Fatalf("TokensIn after resume = %v, want 13 (10 preserved + 3 new)", status.TokensIn)
	}
	if status.TokensOut == nil || *status.TokensOut != 7 {
		t.Fatalf("TokensOut after resume = %v, want 7 (5 preserved + 2 new)", status.TokensOut)
	}
	if status.CostUSD == nil || *status.CostUSD != 0.75 {
		t.Fatalf("CostUSD after resume = %v, want 0.75 (0.5 preserved + 0.25 new)", status.CostUSD)
	}
}
