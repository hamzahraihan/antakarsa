// Package config loads Antakarsa's optional user configuration file.
//
// The file is JSON, lives at <UserConfigDir>/antakarsa/config.json, and
// ANTAKARSA_CONFIG overrides that location when set. Every key is optional: a
// missing file means every default. An unknown key or a wrongly typed value is
// an error naming the file and the key rather than being silently ignored.
// schemas/config.json is the source of truth for the accepted shape.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// EnvPath is the environment variable that overrides the config file path.
const EnvPath = "ANTAKARSA_CONFIG"

// Source names where an effective value came from. The config file itself only
// produces SourceFile or SourceDefault; the CLI layers SourceFlag and SourceEnv
// on top according to precedence.
type Source string

const (
	SourceDefault Source = "default"
	SourceFile    Source = "file"
	SourceEnv     Source = "env"
	SourceFlag    Source = "flag"
)

// The known config keys, which are also the JSON object keys in the file.
const (
	KeyMaxConcurrent      = "max_concurrent"
	KeyWorktreeRoot       = "worktree_root"
	KeyAgent              = "agent"
	KeySandbox            = "sandbox"
	KeyAgentboxBin        = "agentbox_bin"
	KeyAgentboxAllowMnt   = "agentbox_allow_mnt"
	KeyAgentboxExtraHosts = "agentbox_extra_hosts"
	KeySandboxCPUSeconds  = "sandbox_cpus"
	KeySandboxMemoryMB    = "sandbox_memory_mb"
	KeyAgentsDir          = "agents_dir"
)

// Keys lists every known key in sorted order, for error messages.
var Keys = []string{
	KeyAgent,
	KeyAgentboxAllowMnt,
	KeyAgentboxBin,
	KeyAgentboxExtraHosts,
	KeyAgentsDir,
	KeyMaxConcurrent,
	KeySandbox,
	KeySandboxCPUSeconds,
	KeySandboxMemoryMB,
	KeyWorktreeRoot,
}

// Config is the parsed user configuration file. Pointer fields preserve the
// difference between "unset" and an explicit false or zero, so a value in the
// file can override a non-zero built-in default and still lose to a flag or an
// environment variable.
type Config struct {
	// Path is the resolved file location.
	Path string
	// Loaded is true when the file existed and parsed.
	Loaded bool

	MaxConcurrent      *int
	WorktreeRoot       *string
	Agent              *string
	Sandbox            *bool
	AgentboxBin        *string
	AgentboxAllowMnt   *bool
	AgentboxExtraHosts *[]string
	SandboxCPUSeconds  *int
	SandboxMemoryMB    *int
	AgentsDir          *string

	// Sources records, per key, whether the value came from the file or is the
	// built-in default.
	Sources map[string]Source
}

// Source reports where key's value came from in the loaded file.
func (c Config) Source(key string) Source {
	if source, ok := c.Sources[key]; ok {
		return source
	}
	return SourceDefault
}

// Path resolves the config file location: ANTAKARSA_CONFIG when set, otherwise
// <UserConfigDir>/antakarsa/config.json. The override is returned exactly as
// given so a Windows-style path keeps its separators.
func Path() (string, error) {
	if override := strings.TrimSpace(os.Getenv(EnvPath)); override != "" {
		return override, nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve user config directory: %w", err)
	}
	return filepath.Join(dir, "antakarsa", "config.json"), nil
}

// ConfiguredWorktreeRoot resolves the fallback worktree root used when a
// create call passes no worktree_root or host_root: ANTAKARSA_WORKTREE_ROOT
// wins over the config file's worktree_root; empty means only the default
// <repo>/.ak root applies. Doctor and prune share this selection so their
// health scans see the same roots.
func ConfiguredWorktreeRoot(cfg Config) string {
	if env := strings.TrimSpace(os.Getenv("ANTAKARSA_WORKTREE_ROOT")); env != "" {
		return env
	}
	if cfg.WorktreeRoot != nil {
		return strings.TrimSpace(*cfg.WorktreeRoot)
	}
	return ""
}

// LoadDefault resolves Path and loads it.
func LoadDefault() (Config, error) {
	path, err := Path()
	if err != nil {
		return Config{}, err
	}
	return Load(path)
}

// Load reads the config file at path. A missing file is not an error: every
// key keeps its default. Malformed JSON, an unknown key or a wrongly typed
// value is an error naming the file and, where known, the key.
func Load(path string) (Config, error) {
	cfg := Config{Path: path, Sources: make(map[string]Source, len(Keys))}
	for _, key := range Keys {
		cfg.Sources[key] = SourceDefault
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return Config{}, fmt.Errorf("read config file %s: %w", path, err)
	}
	cfg.Loaded = true
	if err := cfg.parse(data); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// parse decodes one JSON object and fills the fields it names.
func (c *Config) parse(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var root any
	if err := dec.Decode(&root); err != nil {
		return fmt.Errorf("parse config file %s: %w", c.Path, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return fmt.Errorf("parse config file %s: trailing JSON after the config object", c.Path)
	}
	obj, ok := root.(map[string]any)
	if !ok {
		return fmt.Errorf("parse config file %s: top level must be a JSON object", c.Path)
	}

	keys := make([]string, 0, len(obj))
	for key := range obj {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if !knownKey(key) {
			return fmt.Errorf("%s: unknown key %q (known keys: %s)", c.Path, key, strings.Join(Keys, ", "))
		}
	}

	if raw, ok := obj[KeyMaxConcurrent]; ok {
		n, err := decodeKey[int](c.Path, KeyMaxConcurrent, "an integer", raw)
		if err != nil {
			return err
		}
		if n < 1 {
			return fmt.Errorf("%s: key %q: must be at least 1, got %d", c.Path, KeyMaxConcurrent, n)
		}
		c.MaxConcurrent = &n
		c.Sources[KeyMaxConcurrent] = SourceFile
	}
	if raw, ok := obj[KeyWorktreeRoot]; ok {
		v, err := decodeKey[string](c.Path, KeyWorktreeRoot, "a string", raw)
		if err != nil {
			return err
		}
		c.WorktreeRoot = &v
		c.Sources[KeyWorktreeRoot] = SourceFile
	}
	if raw, ok := obj[KeyAgent]; ok {
		v, err := decodeKey[string](c.Path, KeyAgent, "a string", raw)
		if err != nil {
			return err
		}
		c.Agent = &v
		c.Sources[KeyAgent] = SourceFile
	}
	if raw, ok := obj[KeySandbox]; ok {
		v, err := decodeKey[bool](c.Path, KeySandbox, "a boolean", raw)
		if err != nil {
			return err
		}
		c.Sandbox = &v
		c.Sources[KeySandbox] = SourceFile
	}
	if raw, ok := obj[KeyAgentboxBin]; ok {
		v, err := decodeKey[string](c.Path, KeyAgentboxBin, "a string", raw)
		if err != nil {
			return err
		}
		c.AgentboxBin = &v
		c.Sources[KeyAgentboxBin] = SourceFile
	}
	if raw, ok := obj[KeyAgentboxAllowMnt]; ok {
		v, err := decodeKey[bool](c.Path, KeyAgentboxAllowMnt, "a boolean", raw)
		if err != nil {
			return err
		}
		c.AgentboxAllowMnt = &v
		c.Sources[KeyAgentboxAllowMnt] = SourceFile
	}
	if raw, ok := obj[KeyAgentboxExtraHosts]; ok {
		hosts, err := decodeKey[[]string](c.Path, KeyAgentboxExtraHosts, "an array of hostnames", raw)
		if err != nil {
			return err
		}
		for _, host := range hosts {
			if !validHostname(host) {
				return fmt.Errorf("%s: key %q: %q is not a plain hostname (no scheme, port or path)", c.Path, KeyAgentboxExtraHosts, host)
			}
		}
		c.AgentboxExtraHosts = &hosts
		c.Sources[KeyAgentboxExtraHosts] = SourceFile
	}
	if raw, ok := obj[KeySandboxCPUSeconds]; ok {
		n, err := decodeKey[int](c.Path, KeySandboxCPUSeconds, "an integer", raw)
		if err != nil {
			return err
		}
		if n < 0 {
			return fmt.Errorf("%s: key %q: must not be negative, got %d", c.Path, KeySandboxCPUSeconds, n)
		}
		c.SandboxCPUSeconds = &n
		c.Sources[KeySandboxCPUSeconds] = SourceFile
	}
	if raw, ok := obj[KeySandboxMemoryMB]; ok {
		n, err := decodeKey[int](c.Path, KeySandboxMemoryMB, "an integer", raw)
		if err != nil {
			return err
		}
		if n < 0 {
			return fmt.Errorf("%s: key %q: must not be negative, got %d", c.Path, KeySandboxMemoryMB, n)
		}
		c.SandboxMemoryMB = &n
		c.Sources[KeySandboxMemoryMB] = SourceFile
	}
	if raw, ok := obj[KeyAgentsDir]; ok {
		v, err := decodeKey[string](c.Path, KeyAgentsDir, "a string", raw)
		if err != nil {
			return err
		}
		c.AgentsDir = &v
		c.Sources[KeyAgentsDir] = SourceFile
	}
	return nil
}

func knownKey(key string) bool {
	for _, known := range Keys {
		if key == known {
			return true
		}
	}
	return false
}

// decodeKey turns one already-decoded JSON value back into its typed form. A
// null is rejected as the wrong type instead of decoding to a zero value.
func decodeKey[T any](path, key, want string, raw any) (T, error) {
	var out T
	if raw == nil {
		return out, fmt.Errorf("%s: key %q: expected %s, got null", path, key, want)
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return out, fmt.Errorf("%s: key %q: %w", path, key, err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return out, fmt.Errorf("%s: key %q: expected %s: %w", path, key, want, err)
	}
	return out, nil
}

// validHostname mirrors the sandbox's proxy-config host rule: an exact DNS
// name, with no scheme, port or path.
func validHostname(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	for _, r := range host {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.', r == '-':
		default:
			return false
		}
	}
	return true
}
