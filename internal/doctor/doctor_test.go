package doctor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hamzahraihan/antakarsa/internal/contract"
)

func fakeProber(ctx context.Context, name string) (string, bool) {
	if name == "claude" {
		return "1.0.127", true
	}
	return "", false
}

func TestCollectReportsVersionsAndAdapters(t *testing.T) {
	report := Collect(context.Background(), t.TempDir(), fakeProber)
	if report.BinaryVersion == "" || report.ContractVersion == "" || report.GoVersion == "" {
		t.Fatalf("versions missing: %+v", report)
	}
	if report.ContractVersion != "1.8.0" {
		t.Fatalf("contract version: %s", report.ContractVersion)
	}
	if report.Platform == "" {
		t.Fatal("platform missing")
	}
	if report.AgentsError != "" {
		t.Fatalf("unexpected adapter load error: %s", report.AgentsError)
	}

	got := make([]string, 0, len(report.Agents))
	found := 0
	for _, a := range report.Agents {
		got = append(got, a.Name)
		if a.Attach {
			t.Fatalf("attach must stay unverified for %s", a.Name)
		}
		if a.Found {
			found++
			if a.Name != "claude" || a.Version != "1.0.127" || !a.Launch {
				t.Fatalf("unexpected detected agent: %+v", a)
			}
		}
	}
	if names := strings.Join(got, ","); names != "fake,claude,omo" {
		t.Fatalf("adapters = %q, want fake,claude,omo", names)
	}
	if found != 1 {
		t.Fatalf("want one detected agent, got %d", found)
	}
	for _, a := range report.Agents {
		if a.PluginsNone {
			t.Fatalf("%s claims it can run without host plugins", a.Name)
		}
	}
}

func TestCollectListsDataFileAgent(t *testing.T) {
	dir := t.TempDir()
	agentsDir := filepath.Join(dir, "agents")
	if err := os.MkdirAll(agentsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	def := `{"name":"testagent","binary":"testagent-bin","args":["run","{workdir}","{prompt}"]}`
	if err := os.WriteFile(filepath.Join(agentsDir, "testagent.json"), []byte(def), 0o644); err != nil {
		t.Fatal(err)
	}

	report := Collect(context.Background(), dir, fakeProber)
	if len(report.Agents) != 4 {
		t.Fatalf("adapters = %d, want 4: %+v", len(report.Agents), report.Agents)
	}
	if report.Agents[3].Name != "testagent" {
		t.Fatalf("data-file agent = %+v", report.Agents[3])
	}
	for _, a := range report.Agents {
		if a.Launch != a.Found {
			t.Fatalf("%s: launch=%v found=%v, want a mode only for a detected agent", a.Name, a.Launch, a.Found)
		}
	}
	if !strings.Contains(report.Text(), "agent=testagent") {
		t.Fatalf("text does not list the data-file agent: %s", report.Text())
	}
}

func TestCollectRecordsMalformedDefinition(t *testing.T) {
	dir := t.TempDir()
	agentsDir := filepath.Join(dir, "agents")
	if err := os.MkdirAll(agentsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentsDir, "bad.json"), []byte(`{"name":"broken"`), 0o644); err != nil {
		t.Fatal(err)
	}

	report := Collect(context.Background(), dir, fakeProber)
	if report.AgentsError == "" || !strings.Contains(report.AgentsError, "bad.json") {
		t.Fatalf("agents error = %q, want it to name the file", report.AgentsError)
	}
	if len(report.Agents) != 3 {
		t.Fatalf("built-in adapters were lost: %+v", report.Agents)
	}
	if !strings.Contains(report.Text(), "agents_error=") {
		t.Fatalf("text does not report the adapter error: %s", report.Text())
	}
}

func TestBinarySourceReportsTheOverride(t *testing.T) {
	t.Setenv("ANTAKARSA_BIN", `C:\tools\antakarsa.exe`)

	report := Collect(context.Background(), t.TempDir(), fakeProber)
	if report.Binary != `C:\tools\antakarsa.exe` {
		t.Fatalf("binary = %q, want the override", report.Binary)
	}
	if report.BinarySource != "override" {
		t.Fatalf("binary source = %q, want override", report.BinarySource)
	}
	if !strings.Contains(report.Text(), "binary_source=override") {
		t.Fatalf("text does not report the source: %s", report.Text())
	}
}

func TestReportValidatesAgainstSchema(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	bad := []byte(`{"name":`)
	if err := os.WriteFile(filepath.Join(dir, "agents", "bad.json"), bad, 0o644); err != nil {
		t.Fatal(err)
	}
	report := Collect(context.Background(), dir, fakeProber)
	if report.AgentsError == "" {
		t.Fatal("expected a malformed definition to be reported")
	}
	if err := contract.ValidateResult("doctor", report); err != nil {
		t.Fatalf("doctor report does not match schemas/doctor.json: %v", err)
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
	for _, field := range []string{"binary=", "binary_source=", "binary_version=", "contract_version=", "go_version=", "git_version=", "platform=", "supported=", "cross_boundary=", "agentbox_found=", "agent=claude", "plugins_none="} {
		if !strings.Contains(text, field) {
			t.Fatalf("text missing %s: %s", field, text)
		}
	}
}

func TestCollectReportsAgentbox(t *testing.T) {
	t.Setenv("ANTAKARSA_AGENTBOX_BIN", "/opt/agentbox")
	report := CollectWithOptions(context.Background(), t.TempDir(), fakeProber,
		func(_ context.Context, binary string) (string, string, bool) {
			if binary != "/opt/agentbox" {
				t.Fatalf("prober got binary %q, want the override", binary)
			}
			return binary, "0.4.2", true
		})
	if !report.Agentbox.Found || report.Agentbox.Path != "/opt/agentbox" || report.Agentbox.Version != "0.4.2" {
		t.Fatalf("agentbox = %+v, want the probed binary", report.Agentbox)
	}
	text := report.Text()
	for _, field := range []string{"agentbox_found=true", "agentbox_path=/opt/agentbox", `agentbox_version="0.4.2"`} {
		if !strings.Contains(text, field) {
			t.Fatalf("text missing %q: %s", field, text)
		}
	}
}

func TestCollectReportsAMissingAgentbox(t *testing.T) {
	report := CollectWithOptions(context.Background(), t.TempDir(), fakeProber,
		func(context.Context, string) (string, string, bool) { return "", "", false })
	if report.Agentbox.Found || report.Agentbox.Path != "" || report.Agentbox.Version != "" {
		t.Fatalf("agentbox = %+v, want not found", report.Agentbox)
	}
	if text := report.Text(); !strings.Contains(text, "agentbox_found=false") {
		t.Fatalf("text missing the agentbox line: %s", text)
	}
}

func TestBinarySourceIsOneOfTheKnownValues(t *testing.T) {
	report := Collect(context.Background(), t.TempDir(), fakeProber)
	known := map[string]bool{"override": true, "bundled": true, "path": true, "fallback": true}
	if !known[report.BinarySource] {
		t.Fatalf("binary source = %q, want one of override, bundled, path, fallback", report.BinarySource)
	}
}

func TestIsWSLPathRecognisesCrossBoundaryRoots(t *testing.T) {
	crossBoundary := []string{
		`//wsl$/Ubuntu/home/dev/repo`,
		`//WSL.LOCALHOST/Ubuntu/home/dev/repo`,
		`/mnt/c/go-projects/antakarsa`,
	}
	for _, path := range crossBoundary {
		if !isWSLPath(path) {
			t.Fatalf("%s should be treated as a WSL path", path)
		}
	}
	native := []string{
		`C:\go-projects\antakarsa`,
		`/home/dev/repo`,
		`/mntx/repo`,
	}
	for _, path := range native {
		if isWSLPath(path) {
			t.Fatalf("%s should not be treated as a WSL path", path)
		}
	}
}
