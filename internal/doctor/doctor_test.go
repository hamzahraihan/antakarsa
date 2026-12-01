package doctor

import (
	"context"
	"strings"
	"testing"
)

func fakeProber(ctx context.Context, name string) (string, bool) {
	if name == "claude" {
		return "1.0.127", true
	}
	return "", false
}

func TestCollectReportsVersionsAndAgents(t *testing.T) {
	report := Collect(context.Background(), t.TempDir(), fakeProber)
	if report.BinaryVersion == "" || report.ContractVersion == "" || report.GoVersion == "" {
		t.Fatalf("versions missing: %+v", report)
	}
	if report.ContractVersion != "1.2.0" {
		t.Fatalf("contract version: %s", report.ContractVersion)
	}
	if report.Platform == "" {
		t.Fatal("platform missing")
	}
	if len(report.Agents) != 8 {
		t.Fatalf("want 8 probed agents, got %d", len(report.Agents))
	}
	found := 0
	for _, agent := range report.Agents {
		if agent.Attach {
			t.Fatalf("attach must stay unverified for %s", agent.Name)
		}
		if agent.Found {
			found++
			if agent.Name != "claude" || agent.Version != "1.0.127" || !agent.Launch {
				t.Fatalf("unexpected detected agent: %+v", agent)
			}
		}
	}
	if found != 1 {
		t.Fatalf("want one detected agent, got %d", found)
	}
}

func TestBinaryLookupHonoursOverride(t *testing.T) {
	t.Setenv("ANTAKARSA_BIN", "/opt/antakarsa/custom")
	report := Collect(context.Background(), t.TempDir(), fakeProber)
	if report.Binary != "/opt/antakarsa/custom" {
		t.Fatalf("binary override ignored: %s", report.Binary)
	}
}

func TestTextContainsEveryField(t *testing.T) {
	report := Collect(context.Background(), t.TempDir(), fakeProber)
	text := report.Text()
	for _, field := range []string{"binary=", "binary_version=", "contract_version=", "go_version=", "git_version=", "platform=", "supported=", "cross_boundary=", "agent=claude"} {
		if !strings.Contains(text, field) {
			t.Fatalf("text missing %s: %s", field, text)
		}
	}
}
