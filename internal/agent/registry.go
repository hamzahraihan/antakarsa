package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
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
	return []Agent{NewClaude(""), NewGemini(""), NewOmo(""), NewOpenCode("")}
}

// DefinitionsDir returns the directory generic adapter definitions are read
// from: ANTAKARSA_AGENTS_DIR when set, otherwise <repoRoot>/agents.
func DefinitionsDir(repoRoot string) string {
	if dir := strings.TrimSpace(os.Getenv("ANTAKARSA_AGENTS_DIR")); dir != "" {
		return dir
	}
	return filepath.Join(repoRoot, "agents")
}

// LoadRegistry builds a registry from the built-in adapters plus every generic
// definition in DefinitionsDir(repoRoot). A malformed definition is an error;
// a missing directory is not.
func LoadRegistry(repoRoot string) (*Registry, error) {
	reg := NewRegistry()
	for _, a := range BuiltinAdapters() {
		if err := reg.Register(a); err != nil {
			return nil, err
		}
	}
	defs, err := LoadDefinitions(DefinitionsDir(repoRoot))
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
