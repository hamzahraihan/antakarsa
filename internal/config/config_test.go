package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/hamzahraihan/antakarsa/internal/contract"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadMissingFileReturnsDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load(missing): %v", err)
	}
	if cfg.Loaded {
		t.Fatal("a missing file must not report as loaded")
	}
	if cfg.Path != path {
		t.Errorf("path = %q, want %q", cfg.Path, path)
	}
	if cfg.MaxConcurrent != nil || cfg.WorktreeRoot != nil || cfg.Agent != nil ||
		cfg.Sandbox != nil || cfg.AgentboxBin != nil || cfg.AgentboxAllowMnt != nil ||
		cfg.AgentboxExtraHosts != nil || cfg.SandboxCPUSeconds != nil ||
		cfg.SandboxMemoryMB != nil || cfg.AgentsDir != nil {
		t.Fatalf("missing file left a key set: %+v", cfg)
	}
	for _, key := range Keys {
		if got := cfg.Source(key); got != SourceDefault {
			t.Errorf("source(%s) = %q, want default", key, got)
		}
	}
}

func TestLoadValidFile(t *testing.T) {
	path := writeConfig(t, `{
		"max_concurrent": 4,
		"worktree_root": "/tmp/worktrees",
		"agent": "opencode",
		"sandbox": false,
		"agentbox_bin": "/opt/agentbox",
		"agentbox_allow_mnt": true,
		"agentbox_extra_hosts": ["api.example.com", "cdn.example.com"],
		"sandbox_cpus": 120,
		"sandbox_memory_mb": 2048,
		"agents_dir": "/home/me/.config/antakarsa/agents"
	}`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.Loaded {
		t.Fatal("loaded file must report as loaded")
	}
	if cfg.MaxConcurrent == nil || *cfg.MaxConcurrent != 4 {
		t.Errorf("max_concurrent = %v, want 4", cfg.MaxConcurrent)
	}
	if cfg.WorktreeRoot == nil || *cfg.WorktreeRoot != "/tmp/worktrees" {
		t.Errorf("worktree_root = %v", cfg.WorktreeRoot)
	}
	if cfg.Agent == nil || *cfg.Agent != "opencode" {
		t.Errorf("agent = %v", cfg.Agent)
	}
	if cfg.Sandbox == nil || *cfg.Sandbox {
		t.Errorf("sandbox = %v, want explicit false", cfg.Sandbox)
	}
	if cfg.AgentboxBin == nil || *cfg.AgentboxBin != "/opt/agentbox" {
		t.Errorf("agentbox_bin = %v", cfg.AgentboxBin)
	}
	if cfg.AgentboxAllowMnt == nil || !*cfg.AgentboxAllowMnt {
		t.Errorf("agentbox_allow_mnt = %v", cfg.AgentboxAllowMnt)
	}
	if cfg.AgentboxExtraHosts == nil || strings.Join(*cfg.AgentboxExtraHosts, ",") != "api.example.com,cdn.example.com" {
		t.Errorf("agentbox_extra_hosts = %v", cfg.AgentboxExtraHosts)
	}
	if cfg.SandboxCPUSeconds == nil || *cfg.SandboxCPUSeconds != 120 {
		t.Errorf("sandbox_cpus = %v", cfg.SandboxCPUSeconds)
	}
	if cfg.SandboxMemoryMB == nil || *cfg.SandboxMemoryMB != 2048 {
		t.Errorf("sandbox_memory_mb = %v", cfg.SandboxMemoryMB)
	}
	if cfg.AgentsDir == nil || *cfg.AgentsDir != "/home/me/.config/antakarsa/agents" {
		t.Errorf("agents_dir = %v", cfg.AgentsDir)
	}
	for _, key := range Keys {
		if got := cfg.Source(key); got != SourceFile {
			t.Errorf("source(%s) = %q, want file", key, got)
		}
	}
}

func TestLoadPartialFileLeavesOtherKeysDefault(t *testing.T) {
	cfg, err := Load(writeConfig(t, `{"agent": "claude"}`))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Agent == nil || *cfg.Agent != "claude" {
		t.Fatalf("agent = %v", cfg.Agent)
	}
	if cfg.MaxConcurrent != nil {
		t.Fatalf("max_concurrent = %v, want unset", cfg.MaxConcurrent)
	}
	if cfg.Source(KeyAgent) != SourceFile || cfg.Source(KeyMaxConcurrent) != SourceDefault {
		t.Fatalf("sources = %v", cfg.Sources)
	}
}

func TestLoadUnknownKeyNamesFileAndKey(t *testing.T) {
	path := writeConfig(t, `{"bogus": true}`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("Load accepted an unknown key")
	}
	for _, want := range []string{path, `"bogus"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
}

func TestLoadMalformedJSON(t *testing.T) {
	path := writeConfig(t, `{"max_concurrent":`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("Load accepted malformed JSON")
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("error %q does not name the file", err)
	}
}

func TestLoadEmptyFileIsAnError(t *testing.T) {
	path := writeConfig(t, "")
	if _, err := Load(path); err == nil {
		t.Fatal("Load accepted an empty file")
	}
}

func TestLoadWrongTypeNamesFileAndKey(t *testing.T) {
	cases := []struct {
		name string
		body string
		key  string
	}{
		{"string for int", `{"max_concurrent": "3"}`, KeyMaxConcurrent},
		{"fraction for int", `{"max_concurrent": 1.5}`, KeyMaxConcurrent},
		{"string for bool", `{"sandbox": "yes"}`, KeySandbox},
		{"string for hosts", `{"agentbox_extra_hosts": "api.example.com"}`, KeyAgentboxExtraHosts},
		{"null for int", `{"max_concurrent": null}`, KeyMaxConcurrent},
		{"number for string", `{"agent": 3}`, KeyAgent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeConfig(t, tc.body)
			_, err := Load(path)
			if err == nil {
				t.Fatal("Load accepted a wrong type")
			}
			for _, want := range []string{path, tc.key} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not name %q", err, want)
				}
			}
		})
	}
}

func TestLoadRejectsBadValues(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"zero max concurrent", `{"max_concurrent": 0}`, "at least 1"},
		{"negative cpus", `{"sandbox_cpus": -1}`, "negative"},
		{"negative memory", `{"sandbox_memory_mb": -1}`, "negative"},
		{"host with scheme", `{"agentbox_extra_hosts": ["https://api.example.com"]}`, "plain hostname"},
		{"host with port", `{"agentbox_extra_hosts": ["api.example.com:443"]}`, "plain hostname"},
		{"empty host", `{"agentbox_extra_hosts": [""]}`, "plain hostname"},
		{"top level array", `[]`, "JSON object"},
		{"trailing document", `{} {}`, "trailing"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeConfig(t, tc.body))
			if err == nil {
				t.Fatal("Load accepted an invalid config")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not mention %q", err, tc.want)
			}
		})
	}
}

func TestPathHonoursTheOverride(t *testing.T) {
	override := filepath.Join(t.TempDir(), "custom.json")
	t.Setenv(EnvPath, override)
	got, err := Path()
	if err != nil {
		t.Fatalf("Path: %v", err)
	}
	if got != override {
		t.Errorf("Path = %q, want %q", got, override)
	}
}

// TestPathKeepsWindowsStyleOverride pins that an override is not cleaned or
// re-joined, so a Windows path keeps its separators on any host.
func TestPathKeepsWindowsStyleOverride(t *testing.T) {
	windows := `C:\Users\me\AppData\Roaming\antakarsa\config.json`
	t.Setenv(EnvPath, windows)
	got, err := Path()
	if err != nil {
		t.Fatalf("Path: %v", err)
	}
	if got != windows {
		t.Errorf("Path = %q, want the override verbatim %q", got, windows)
	}
}

func TestPathDefaultsUnderUserConfigDir(t *testing.T) {
	t.Setenv(EnvPath, "")
	dir := t.TempDir()
	switch runtime.GOOS {
	case "windows":
		t.Setenv("APPDATA", dir)
	case "darwin":
		t.Setenv("HOME", dir)
	default:
		t.Setenv("XDG_CONFIG_HOME", dir)
	}
	base := dir
	if runtime.GOOS == "darwin" {
		base = filepath.Join(dir, "Library", "Application Support")
	}
	want := filepath.Join(base, "antakarsa", "config.json")
	got, err := Path()
	if err != nil {
		t.Fatalf("Path: %v", err)
	}
	if got != want {
		t.Errorf("Path = %q, want %q", got, want)
	}
}

// TestLoadedFileMatchesSchema keeps schemas/config.json and the loader in step:
// a file the loader accepts validates, and an unknown key fails both.
func TestLoadedFileMatchesSchema(t *testing.T) {
	valid := `{"max_concurrent": 2, "sandbox": false, "agentbox_extra_hosts": ["api.example.com"]}`
	if err := contract.ValidateArgs("config", []byte(valid)); err != nil {
		t.Fatalf("schemas/config.json rejected a valid config: %v", err)
	}
	if _, err := Load(writeConfig(t, valid)); err != nil {
		t.Fatalf("Load rejected a schema-valid config: %v", err)
	}
	unknown := `{"bogus": 1}`
	if err := contract.ValidateArgs("config", []byte(unknown)); err == nil {
		t.Fatal("schemas/config.json accepted an unknown key")
	}
	if _, err := Load(writeConfig(t, unknown)); err == nil {
		t.Fatal("Load accepted an unknown key")
	}
}
