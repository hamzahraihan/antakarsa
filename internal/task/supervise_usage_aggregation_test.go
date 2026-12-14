package task

import (
	"context"
	"math"
	"testing"

	"github.com/hamzahraihan/antakarsa/internal/agent"
	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/git"
	"github.com/hamzahraihan/antakarsa/internal/runner"
)

// TestSuperviseSumsPerStepUsage pins the delta semantics: per-step usage
// events (UsageCumulative false, as opencode's step_finish reports) are
// summed within an invocation, not taken as a latest snapshot.
func TestSuperviseSumsPerStepUsage(t *testing.T) {
	dir, st := newTestRepo(t)
	fake := &agent.Fake{Script: agent.Script{
		Files: []agent.FileOp{{Path: "result.txt", Content: "done\n"}},
		Events: []agent.Event{
			{Type: "step_finish", TokensIn: 10, TokensOut: 3, CostUSD: 0.10},
			{Type: "step_finish", TokensIn: 7, TokensOut: 2, CostUSD: 0.05},
		},
	}}
	svc := New(dir, st, git.New(dir), fake, runner.Direct{}, Config{LaunchSupervisor: noSupervisor})

	res, err := launch(t, svc, "usage-deltas", contract.CreateTaskArgs{Prompt: "p"})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	status, err := svc.Status(context.Background(), res.TaskID)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if status.TokensIn == nil || *status.TokensIn != 17 {
		t.Fatalf("TokensIn = %v, want summed per-step 17 (not latest 7)", status.TokensIn)
	}
	if status.TokensOut == nil || *status.TokensOut != 5 {
		t.Fatalf("TokensOut = %v, want summed per-step 5 (not latest 2)", status.TokensOut)
	}
	if status.CostUSD == nil || math.Abs(*status.CostUSD-0.15) > 1e-9 {
		t.Fatalf("CostUSD = %v, want summed per-step 0.15 (not latest 0.05)", status.CostUSD)
	}
}

// TestSuperviseCumulativeWinsOverDeltas pins the mixed-shape rule: when a
// run reports both cumulative and delta usage, the latest cumulative
// snapshot wins and the deltas are ignored. A single adapter cannot
// produce this (claude reports cumulative, opencode per-step deltas), so
// it is a defensive precedence rather than an expected path.
func TestSuperviseCumulativeWinsOverDeltas(t *testing.T) {
	dir, st := newTestRepo(t)
	fake := &agent.Fake{Script: agent.Script{
		Files: []agent.FileOp{{Path: "result.txt", Content: "done\n"}},
		Events: []agent.Event{
			{Type: "step_finish", TokensIn: 10, TokensOut: 3, CostUSD: 0.10},
			{Type: "result", Subtype: "success", TokensIn: 30, TokensOut: 12, CostUSD: 1.25, UsageCumulative: true},
			{Type: "step_finish", TokensIn: 7, TokensOut: 2, CostUSD: 0.05},
		},
	}}
	svc := New(dir, st, git.New(dir), fake, runner.Direct{}, Config{LaunchSupervisor: noSupervisor})

	res, err := launch(t, svc, "usage-mixed", contract.CreateTaskArgs{Prompt: "p"})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	status, err := svc.Status(context.Background(), res.TaskID)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if status.TokensIn == nil || *status.TokensIn != 30 {
		t.Fatalf("TokensIn = %v, want cumulative latest 30 (not delta sum 17)", status.TokensIn)
	}
	if status.TokensOut == nil || *status.TokensOut != 12 {
		t.Fatalf("TokensOut = %v, want cumulative latest 12 (not delta sum 5)", status.TokensOut)
	}
	if status.CostUSD == nil || math.Abs(*status.CostUSD-1.25) > 1e-9 {
		t.Fatalf("CostUSD = %v, want cumulative latest 1.25 (not delta sum 0.15)", status.CostUSD)
	}
}
