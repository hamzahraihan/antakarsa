package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testDefinition(t *testing.T, bin string) Definition {
	t.Helper()
	return Definition{
		Name:   "testagent",
		Binary: bin,
		Args:   []string{"run", "{workdir}/out", "{prompt}"},
	}
}

func mustGeneric(t *testing.T, def Definition) Agent {
	t.Helper()
	a, err := NewGeneric(def)
	if err != nil {
		t.Fatalf("NewGeneric: %v", err)
	}
	return a
}

func TestGenericValidation(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "bin")
	tests := []struct {
		name string
		def  Definition
		want string
	}{
		{"missing name", Definition{Binary: bin, Args: []string{"{prompt}"}}, "name is required"},
		{"hostile name", Definition{Name: "../x", Binary: bin, Args: []string{"{prompt}"}}, "name may contain only"},
		{"missing binary", Definition{Name: "a", Args: []string{"{prompt}"}}, "binary is required"},
		{"missing args", Definition{Name: "a", Binary: bin}, "args is required"},
		{"bad delivery", Definition{Name: "a", Binary: bin, Args: []string{"{prompt}"}, PromptDelivery: "pipe"}, "prompt_delivery"},
		{"bad completion", Definition{Name: "a", Binary: bin, Args: []string{"{prompt}"}, Completion: CompletionRule{Mode: "poll"}}, "completion mode"},
		{"events without types", Definition{Name: "a", Binary: bin, Args: []string{"{prompt}"}, Completion: CompletionRule{Mode: "events"}}, "needs a success or failure"},
		{"unknown placeholder", Definition{Name: "a", Binary: bin, Args: []string{"{prompt}", "{model}"}}, "unknown placeholder {model}"},
		{"argument without prompt", Definition{Name: "a", Binary: bin, Args: []string{"{workdir}"}}, "needs a {prompt}"},
		{"stdin with prompt", Definition{Name: "a", Binary: bin, Args: []string{"{prompt}"}, PromptDelivery: "stdin"}, "forbids the {prompt}"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewGeneric(tc.def)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

func TestGenericBuildCommandSubstitutesAndKeepsPrompt(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "bin")
	def := testDefinition(t, bin)
	prompt := "use antakarsa, ulw add auth\n  'quoted' and ünïcode\n"
	work := t.TempDir()

	cmd, err := mustGeneric(t, def).BuildCommand(context.Background(), Request{Prompt: prompt, WorkDir: work})
	if err != nil {
		t.Fatalf("BuildCommand: %v", err)
	}
	want := []string{"run", work + "/out", prompt}
	if len(cmd.Args) != len(want) {
		t.Fatalf("Args = %v, want %v", cmd.Args, want)
	}
	for i := range want {
		if cmd.Args[i] != want[i] {
			t.Fatalf("Args[%d] = %q, want %q", i, cmd.Args[i], want[i])
		}
	}
	if cmd.Path != bin || cmd.Dir != work {
		t.Errorf("Path/Dir = %q/%q, want %q/%q", cmd.Path, cmd.Dir, bin, work)
	}
	if cmd.Stdin != nil {
		t.Error("argument delivery must not use stdin")
	}
}

func TestGenericStdinDeliveryPipesPromptVerbatim(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "bin")
	def := Definition{Name: "pipe", Binary: bin, Args: []string{"--json"}, PromptDelivery: "stdin"}
	prompt := "ulw line one\nline two\n"

	cmd, err := mustGeneric(t, def).BuildCommand(context.Background(), Request{Prompt: prompt, WorkDir: t.TempDir()})
	if err != nil {
		t.Fatalf("BuildCommand: %v", err)
	}
	if got := strings.Join(cmd.Args, " "); got != "--json" {
		t.Fatalf("Args = %q", got)
	}
	if got := readStdin(t, cmd); got != prompt {
		t.Fatalf("stdin = %q, want %q", got, prompt)
	}
}

func TestGenericPluginsNone(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "bin")
	without := testDefinition(t, bin)
	a := mustGeneric(t, without)
	if err := ValidateRequest(a, Request{AgentPlugins: "none"}); err == nil {
		t.Fatal("ValidateRequest accepted none without plugins_none_args")
	}
	if _, err := a.BuildCommand(context.Background(), Request{Prompt: "p", WorkDir: t.TempDir(), AgentPlugins: "none"}); err == nil {
		t.Fatal("BuildCommand accepted none without plugins_none_args")
	}

	with := testDefinition(t, bin)
	with.PluginsNoneArgs = []string{"--no-plugins"}
	a = mustGeneric(t, with)
	if err := ValidateRequest(a, Request{AgentPlugins: "none"}); err != nil {
		t.Fatalf("ValidateRequest: %v", err)
	}
	info, err := a.Detect(context.Background())
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	if !info.PluginsNone {
		t.Errorf("DetectInfo.PluginsNone = false, want true: %+v", info)
	}
	cmd, err := a.BuildCommand(context.Background(), Request{Prompt: "p", WorkDir: t.TempDir(), AgentPlugins: "none"})
	if err != nil {
		t.Fatalf("BuildCommand: %v", err)
	}
	if cmd.Args[len(cmd.Args)-1] != "--no-plugins" {
		t.Fatalf("Args = %v, want plugins-none args appended", cmd.Args)
	}
}

func TestGenericParseEventUsesEventMap(t *testing.T) {
	def := Definition{
		Name:   "mapped",
		Binary: filepath.Join(t.TempDir(), "bin"),
		Args:   []string{"{prompt}"},
		Events: &EventMap{
			TypeField:      "event",
			MessageField:   "text",
			SessionIDField: "sid",
			Types:          map[string]string{"finished": "done"},
		},
	}
	a := mustGeneric(t, def)

	ev, ok := a.ParseEvent([]byte(`{"event":"finished","text":"complete","sid":"s-3"}`))
	if !ok || ev.Type != "done" || ev.Message != "complete" || ev.SessionID != "s-3" {
		t.Fatalf("event = %+v ok=%v", ev, ok)
	}

	ev, ok = a.ParseEvent([]byte(`{"event":"progress"}`))
	if !ok || ev.Type != "progress" {
		t.Fatalf("unmapped type = %+v ok=%v", ev, ok)
	}

	ev, ok = a.ParseEvent([]byte(`not json`))
	if !ok || ev.Type != "raw" || ev.Message != "not json" {
		t.Fatalf("raw = %+v ok=%v", ev, ok)
	}
}

func TestGenericTrackerOnlyInEventsMode(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "bin")
	exitDef := testDefinition(t, bin)
	factory, ok := mustGeneric(t, exitDef).(TrackerFactory)
	if !ok {
		t.Fatal("generic adapter does not implement TrackerFactory")
	}
	if tracker := factory.NewTracker(); tracker != nil {
		t.Fatal("exit completion returned a tracker")
	}

	eventDef := testDefinition(t, bin)
	eventDef.Completion = CompletionRule{Mode: "events", Success: []string{"done"}, Failure: []string{"error"}}
	factory = mustGeneric(t, eventDef).(TrackerFactory)
	tracker := factory.NewTracker()
	if tracker == nil {
		t.Fatal("events completion returned no tracker")
	}
	if settled, success := tracker.Observe(Event{Type: "log"}); settled {
		t.Fatalf("log settled the run (success=%v)", success)
	}
	if settled, success := tracker.Observe(Event{Type: "done"}); !settled || !success {
		t.Fatalf("done = settled %v success %v, want true/true", settled, success)
	}
	if settled, success := tracker.Observe(Event{Type: "error"}); !settled || success {
		t.Fatalf("error = settled %v success %v, want true/false", settled, success)
	}
}

func TestLoadDefinitions(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(t.TempDir(), "bin")
	write := func(name string, def map[string]any) {
		t.Helper()
		data, err := json.Marshal(def)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("b.json", map[string]any{"name": "second", "binary": bin, "args": []string{"{prompt}"}})
	write("a.json", map[string]any{"name": "first", "binary": bin, "args": []string{"--run", "{workdir}", "{prompt}"}})
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("ignored"), 0o644); err != nil {
		t.Fatal(err)
	}

	agents, err := LoadDefinitions(dir)
	if err != nil {
		t.Fatalf("LoadDefinitions: %v", err)
	}
	if len(agents) != 2 || agents[0].Name() != "first" || agents[1].Name() != "second" {
		t.Fatalf("agents = %v, want first then second", names(agents))
	}

	if agents, err := LoadDefinitions(filepath.Join(t.TempDir(), "missing")); err != nil || agents != nil {
		t.Fatalf("missing directory = %v, %v; want nil, nil", agents, err)
	}

	if err := os.WriteFile(filepath.Join(dir, "c.json"), []byte(`{"name":"broken"`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadDefinitions(dir); err == nil || !strings.Contains(err.Error(), "c.json") {
		t.Fatalf("malformed file error = %v, want it to name c.json", err)
	}

	if err := os.WriteFile(filepath.Join(dir, "c.json"), []byte(`{"name":"extra","binary":"x","args":["{prompt}"],"surprise":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadDefinitions(dir); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("unknown field error = %v", err)
	}
}

func names(agents []Agent) []string {
	out := make([]string, 0, len(agents))
	for _, a := range agents {
		out = append(out, a.Name())
	}
	return out
}

func TestRegistryRejectsDuplicatesAndEmptyNames(t *testing.T) {
	reg := NewRegistry()
	bin := filepath.Join(t.TempDir(), "bin")
	if err := reg.Register(mustGeneric(t, testDefinition(t, bin))); err != nil {
		t.Fatalf("Register: %v", err)
	}
	duplicate := testDefinition(t, bin)
	if err := reg.Register(mustGeneric(t, duplicate)); err == nil {
		t.Fatal("duplicate name was accepted")
	}
	if err := reg.Register(&Fake{}); err != nil {
		t.Fatalf("Register fake: %v", err)
	}
	if got := reg.Available(); len(got) != 2 || got[0] != "fake" || got[1] != "testagent" {
		t.Fatalf("Available = %v, want sorted [fake testagent]", got)
	}
	if _, ok := reg.Get("missing"); ok {
		t.Fatal("Get returned an unregistered adapter")
	}
}

func TestLoadRegistryReadsDefinitionsDir(t *testing.T) {
	repo := t.TempDir()
	bin := filepath.Join(t.TempDir(), "bin")
	defs := filepath.Join(repo, "agents")
	if err := os.MkdirAll(defs, 0o755); err != nil {
		t.Fatal(err)
	}
	data := []byte(`{"name":"third","binary":"` + strings.ReplaceAll(bin, `\`, `\\`) + `","args":["{prompt}"]}`)
	if err := os.WriteFile(filepath.Join(defs, "third.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}

	reg, err := LoadRegistry(repo)
	if err != nil {
		t.Fatalf("LoadRegistry: %v", err)
	}
	if got := strings.Join(reg.Available(), ","); got != "claude,gemini,omo,opencode,third" {
		t.Fatalf("Available = %q, want claude,gemini,omo,opencode,third", got)
	}
	if _, ok := reg.Get("third"); !ok {
		t.Fatal("data-file agent is not registered")
	}

	defs2 := filepath.Join(t.TempDir(), "agents")
	if err := os.MkdirAll(defs2, 0o755); err != nil {
		t.Fatal(err)
	}
	shadow := []byte(`{"name":"claude","binary":"x","args":["{prompt}"]}`)
	if err := os.WriteFile(filepath.Join(defs2, "claude.json"), shadow, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadRegistry(filepath.Join(filepath.Dir(defs2), "repo")); err != nil {
		// The repo path does not exist, so no agents directory is found.
		t.Fatalf("LoadRegistry with a missing dir: %v", err)
	}
	t.Setenv("ANTAKARSA_AGENTS_DIR", defs2)
	if _, err := LoadRegistry(t.TempDir()); err == nil || !strings.Contains(err.Error(), "registered twice") {
		t.Fatalf("shadowing built-in error = %v", err)
	}
}

func TestShippedAgentDefinitionsLoadAndCarryProfiles(t *testing.T) {
	// The repo's agents/ directory ships claude-data.json and omo-data.json,
	// which are data-file equivalents of the built-in adapters. Their sandbox
	// profiles are inert until the agentbox binary is available.
	repo := t.TempDir()
	// Copy the repo's agents/ into a temp dir so the test is hermetic.
	src := filepath.Join("..", "..", "agents")
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Skipf("agents/ directory not found: %v", err)
	}
	dst := filepath.Join(repo, "agents")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(src, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, e.Name()), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	reg, err := LoadRegistry(repo)
	if err != nil {
		t.Fatalf("LoadRegistry: %v", err)
	}
	want := "claude,claude-data,gemini,omo,omo-data,opencode"
	if got := strings.Join(reg.Available(), ","); got != want {
		t.Fatalf("Available = %q, want %q", got, want)
	}
	for _, name := range []string{"claude-data", "omo-data"} {
		a, ok := reg.Get(name)
		if !ok {
			t.Fatalf("%s is not registered", name)
		}
		p := a.SandboxProfile()
		if len(p.WritablePaths) == 0 && len(p.ReadOnlyPaths) == 0 && len(p.Env) == 0 && len(p.NetworkHosts) == 0 {
			t.Fatalf("%s has an empty sandbox profile; the data file ships one", name)
		}
	}
}

func FuzzGenericDefinition(f *testing.F) {
	for _, seed := range []string{
		`{"name":"a","binary":"b","args":["{prompt}"]}`,
		`{"name":"a","binary":"b","args":["{workdir}"]}`,
		`{"name":"-bad","binary":"","args":[]}`,
		`{}`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var def Definition
		// A definition file is untrusted input: malformed JSON is rejected by
		// LoadDefinitions and must never panic here.
		_ = json.Unmarshal(data, &def)
		_, _ = NewGeneric(def)
	})
}
