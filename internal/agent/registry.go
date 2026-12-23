package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/hamzahraihan/antakarsa/internal/config"
)

// Registry resolves a stable adapter name to an Agent. Built-in adapters are
// registered in code; every other agent comes from a definition file.
type Registry struct {
	order  []string
	byName map[string]Agent
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{byName: map[string]Agent{}}
}

// Register adds an adapter under its Name. A duplicate name is an error so a
// data file can never silently shadow a built-in adapter.
func (r *Registry) Register(a Agent) error {
	name := strings.TrimSpace(a.Name())
	if name == "" {
		return fmt.Errorf("agent adapter has an empty name")
	}
	if _, exists := r.byName[name]; exists {
		return fmt.Errorf("agent %q is registered twice", name)
	}
	r.byName[name] = a
	r.order = append(r.order, name)
	sort.Strings(r.order)
	return nil
}

// Get returns the adapter registered under name.
func (r *Registry) Get(name string) (Agent, bool) {
	a, ok := r.byName[name]
	return a, ok
}

// Agents returns every registered adapter in name order.
func (r *Registry) Agents() []Agent {
	out := make([]Agent, 0, len(r.order))
	for _, name := range r.order {
		out = append(out, r.byName[name])
	}
	return out
}

// Available returns the registered names in name order.
func (r *Registry) Available() []string {
	return append([]string{}, r.order...)
}

// BuiltinAdapters returns the adapters compiled into the binary. The fake
// agent is not a built-in: callers register it with the script they want.
func BuiltinAdapters() []Agent {
	return []Agent{NewClaude(""), NewGemini(""), NewOpenCode("")}
}

// DefinitionsDir returns the primary directory generic adapter definitions
// are read from: ANTAKARSA_AGENTS_DIR when set, then the agents_dir key of the
// user config file, then the user-scoped <UserConfigDir>/antakarsa/agents.
// Definitions are code-adjacent configuration - a definition names a program
// to run - so the default source is the user's own config, never the
// repository being worked on. The repo's agents/ directory is loaded only on
// explicit opt-in; see DefinitionsDirs.
func DefinitionsDir(repoRoot string) (string, error) {
	if dir := strings.TrimSpace(os.Getenv("ANTAKARSA_AGENTS_DIR")); dir != "" {
		return dir, nil
	}
	cfg, err := config.LoadDefault()
	if err != nil {
		return "", err
	}
	if cfg.AgentsDir != nil {
		if dir := strings.TrimSpace(*cfg.AgentsDir); dir != "" {
			return dir, nil
		}
	}
	configDir, err := os.UserConfigDir()
	if err != nil || configDir == "" {
		return "", nil
	}
	return filepath.Join(configDir, "antakarsa", "agents"), nil
}

// DefinitionsDirs returns every directory generic definitions are read from,
// in precedence order: the user-scoped directory (DefinitionsDir) first, then
// - only when ANTAKARSA_ALLOW_REPO_AGENTS is exactly "1" - the repository's
// own <repoRoot>/agents. A definition in an earlier directory shadows one of
// the same name in a later directory. Without the opt-in, a definition file
// planted in a cloned repo is never loaded, let alone executed.
func DefinitionsDirs(repoRoot string) ([]string, error) {
	var dirs []string
	primary, err := DefinitionsDir(repoRoot)
	if err != nil {
		return nil, err
	}
	if primary != "" {
		dirs = append(dirs, primary)
	}
	if os.Getenv("ANTAKARSA_ALLOW_REPO_AGENTS") == "1" && strings.TrimSpace(repoRoot) != "" {
		repoDir := filepath.Join(repoRoot, "agents")
		if !sameDefinitionsDir(primary, repoDir) {
			dirs = append(dirs, repoDir)
		}
	}
	return dirs, nil
}

func sameDefinitionsDir(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	abs := func(p string) string {
		if resolved, err := filepath.EvalSymlinks(p); err == nil {
			p = resolved
		}
		if out, err := filepath.Abs(p); err == nil {
			return filepath.Clean(out)
		}
		return filepath.Clean(p)
	}
	return abs(a) == abs(b)
}

// LoadAllDefinitions loads generic definitions from DefinitionsDirs(repoRoot)
// in precedence order. A definition from an earlier (user-scoped) directory
// shadows one of the same name in a later (repo) directory instead of
// colliding with it. A missing directory is not an error; a malformed
// definition is.
func LoadAllDefinitions(repoRoot string) ([]Agent, error) {
	var out []Agent
	shadowed := map[string]bool{}
	dirs, err := DefinitionsDirs(repoRoot)
	if err != nil {
		return nil, err
	}
	for _, dir := range dirs {
		defs, err := LoadDefinitions(dir)
		if err != nil {
			return nil, err
		}
		for _, a := range defs {
			if shadowed[a.Name()] {
				continue
			}
			out = append(out, a)
		}
		for _, a := range defs {
			shadowed[a.Name()] = true
		}
	}
	return out, nil
}

// LoadRegistry builds a registry from the built-in adapters plus every generic
// definition in DefinitionsDirs(repoRoot). A malformed definition is an error;
// a missing directory is not. A data file that names a built-in adapter is
// still an error ("registered twice"); shadowing applies only between
// definition directories.
func LoadRegistry(repoRoot string) (*Registry, error) {
	reg := NewRegistry()
	for _, a := range BuiltinAdapters() {
		if err := reg.Register(a); err != nil {
			return nil, err
		}
	}
	defs, err := LoadAllDefinitions(repoRoot)
	if err != nil {
		return nil, err
	}
	for _, a := range defs {
		if err := reg.Register(a); err != nil {
			return nil, err
		}
	}
	return reg, nil
}
