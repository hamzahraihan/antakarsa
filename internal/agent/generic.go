package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Definition is a generic adapter described by a JSON file in the agents
// directory. It exists so an agent can be added without a Go change.
type Definition struct {
	// Name is the adapter name used in results and the database.
	Name string `json:"name"`
	// Binary is the program to start: a plain program name looked up in PATH.
	// A path is never accepted from a definition file; point the adapter at a
	// full path with ANTAKARSA_AGENT_BIN_<NAME> instead.
	Binary string `json:"binary"`
	// VersionArgs are the arguments that print the agent version. Defaults to
	// --version.
	VersionArgs []string `json:"version_args,omitempty"`
	// Args is argv[1:] for the child. {workdir} and {prompt} are replaced.
	Args []string `json:"args"`
	// PromptDelivery is "argument" (the default) or "stdin".
	PromptDelivery string `json:"prompt_delivery,omitempty"`
	// PluginsNoneArgs are appended when the task asks for agent_plugins=none.
	// An adapter that cannot start without host plugins leaves this empty, and
	// requesting none is rejected.
	PluginsNoneArgs []string `json:"plugins_none_args,omitempty"`
	// Completion decides what ends the run.
	Completion CompletionRule `json:"completion,omitempty"`
	// Events maps the agent's JSON lines to our events.
	Events *EventMap `json:"events,omitempty"`
	// Sandbox is the profile a sandbox runner would enforce; the Direct runner
	// ignores it.
	Sandbox *Profile `json:"sandbox,omitempty"`
}

// CompletionRule is a definition's completion configuration.
type CompletionRule struct {
	// Mode is "exit" (the default) or "events".
	Mode string `json:"mode,omitempty"`
	// Success and Failure are our event types that settle a run in events mode.
	Success []string `json:"success,omitempty"`
	Failure []string `json:"failure,omitempty"`
}

// EventMap tells the generic adapter how to read one JSON line.
type EventMap struct {
	// TypeField defaults to "type".
	TypeField string `json:"type_field,omitempty"`
	// MessageField and SessionIDField are optional field names.
	MessageField   string `json:"message_field,omitempty"`
	SessionIDField string `json:"session_id_field,omitempty"`
	// Types maps a raw type to one of our event types.
	Types map[string]string `json:"types,omitempty"`
}

// Generic is an agent driven entirely by a Definition.
type Generic struct {
	def Definition
}

// NewGeneric validates def and returns the adapter.
func NewGeneric(def Definition) (Agent, error) {
	def.Name = strings.TrimSpace(def.Name)
	def.Binary = strings.TrimSpace(def.Binary)
	if def.Name == "" {
		return nil, fmt.Errorf("generic agent: name is required")
	}
	if !validAgentName(def.Name) {
		return nil, fmt.Errorf("generic agent %q: name may contain only letters, digits, '.', '_' and '-'", def.Name)
	}
	if def.Binary == "" {
		return nil, fmt.Errorf("generic agent %s: binary is required", def.Name)
	}
	if err := validatePlainBinary(def.Name, def.Binary); err != nil {
		return nil, err
	}
	if len(def.Args) == 0 {
		return nil, fmt.Errorf("generic agent %s: args is required", def.Name)
	}
	switch def.PromptDelivery {
	case "", "argument", "stdin":
	default:
		return nil, fmt.Errorf("generic agent %s: prompt_delivery must be argument or stdin, got %q", def.Name, def.PromptDelivery)
	}
	switch def.Completion.Mode {
	case "", "exit":
	case "events":
		if len(def.Completion.Success) == 0 && len(def.Completion.Failure) == 0 {
			return nil, fmt.Errorf("generic agent %s: completion mode events needs a success or failure event type", def.Name)
		}
	default:
		return nil, fmt.Errorf("generic agent %s: completion mode must be exit or events, got %q", def.Name, def.Completion.Mode)
	}
	promptArgs := 0
	for _, arg := range def.Args {
		for _, ph := range placeholders(arg) {
			switch ph {
			case "workdir":
			case "prompt":
				promptArgs++
			default:
				return nil, fmt.Errorf("generic agent %s: unknown placeholder {%s} in args", def.Name, ph)
			}
		}
	}
	if def.Delivery() == "stdin" {
		if promptArgs > 0 {
			return nil, fmt.Errorf("generic agent %s: prompt_delivery stdin forbids the {prompt} placeholder", def.Name)
		}
	} else if promptArgs == 0 {
		return nil, fmt.Errorf("generic agent %s: prompt_delivery argument needs a {prompt} placeholder in args", def.Name)
	}
	return &Generic{def: def}, nil
}

var placeholderPattern = regexp.MustCompile(`\{([a-zA-Z_][a-zA-Z0-9_]*)\}`)

func placeholders(s string) []string {
	matches := placeholderPattern.FindAllStringSubmatch(s, -1)
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		out = append(out, m[1])
	}
	return out
}

var agentNamePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)

func validAgentName(name string) bool {
	return agentNamePattern.MatchString(name)
}

// plainBinaryPattern matches a bare program name: no path separators, no
// drive or leading slash, no leading dash and no shell metacharacters or
// whitespace. A definition file must never name a program by path — that is
// what let a repo-supplied definition point at /bin/sh. The per-agent
// ANTAKARSA_AGENT_BIN_<NAME> override, controlled by the user running
// Antakarsa rather than by the definition, remains the way to use a full path.
var plainBinaryPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)

func validatePlainBinary(agentName, binary string) error {
	if !plainBinaryPattern.MatchString(binary) {
		return fmt.Errorf("generic agent %s: binary %q must be a plain program name (no absolute or relative path, path separator, leading dash, or shell metacharacters); set %s to run a program by full path",
			agentName, binary, EnvBinaryOverride(agentName))
	}
	return nil
}

// resolveBinary returns the program to run for this definition. The
// user-controlled ANTAKARSA_AGENT_BIN_<NAME> override wins and may be a full
// path; otherwise the definition's plain binary name is used (already
// validated by NewGeneric, re-checked here so a hand-built definition cannot
// smuggle a path past validation).
func (g *Generic) resolveBinary() (string, error) {
	if override := strings.TrimSpace(os.Getenv(EnvBinaryOverride(g.def.Name))); override != "" {
		return LookupBinary(g.def.Name)
	}
	if err := validatePlainBinary(g.def.Name, g.def.Binary); err != nil {
		return "", err
	}
	return resolveAgentBinary(g.def.Name, g.def.Binary)
}

// Delivery returns the effective prompt delivery mode.
func (d Definition) Delivery() string {
	if d.PromptDelivery == "" {
		return "argument"
	}
	return d.PromptDelivery
}

// Name implements Agent.
func (g *Generic) Name() string { return g.def.Name }

// Detect implements Agent. A missing binary is reported, not returned as an
// error, so one absent agent cannot fail the others.
func (g *Generic) Detect(ctx context.Context) (DetectInfo, error) {
	info := DetectInfo{Name: g.def.Name, Launch: true, PluginsNone: len(g.def.PluginsNoneArgs) > 0}
	path, err := g.resolveBinary()
	if err != nil {
		return info, nil
	}
	info.Found = true
	info.Path = path

	args := g.def.VersionArgs
	if len(args) == 0 {
		args = []string{"--version"}
	}
	info.Version = probeAgentVersion(ctx, path, args...)
	return info, nil
}

// BuildCommand implements Agent. The prompt is passed byte for byte, either as
// one argv element or on stdin.
func (g *Generic) BuildCommand(ctx context.Context, req Request) (Command, error) {
	path, err := g.resolveBinary()
	if err != nil {
		return Command{}, err
	}
	plugins, err := ParsePlugins(req.AgentPlugins)
	if err != nil {
		return Command{}, err
	}
	if plugins == PluginsNone && len(g.def.PluginsNoneArgs) == 0 {
		return Command{}, PluginsNoneError(g.def.Name)
	}
	delivery := g.def.Delivery()
	args := make([]string, 0, len(g.def.Args)+len(g.def.PluginsNoneArgs)+len(req.ExtraArgs))
	for _, arg := range g.def.Args {
		arg = strings.ReplaceAll(arg, "{workdir}", req.WorkDir)
		if delivery == "argument" {
			arg = strings.ReplaceAll(arg, "{prompt}", req.Prompt)
		}
		args = append(args, arg)
	}
	if plugins == PluginsNone {
		args = append(args, g.def.PluginsNoneArgs...)
	}
	args = append(args, req.ExtraArgs...)

	cmd := Command{Path: path, Args: args, Dir: req.WorkDir, Env: os.Environ()}
	if delivery == "stdin" {
		cmd.Stdin = strings.NewReader(req.Prompt)
	}
	return cmd, nil
}

// ParseEvent implements Agent using the definition's Events map.
func (g *Generic) ParseEvent(line []byte) (Event, bool) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return Event{}, false
	}
	ev := Event{Type: "raw", Message: string(trimmed)}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return ev, true
	}
	var raw string
	if err := g.rawString(obj, g.typeField(), &raw); err != nil || raw == "" {
		return ev, true
	}
	ev = Event{Type: raw}
	if m := g.def.Events; m != nil {
		if mapped, ok := m.Types[raw]; ok && mapped != "" {
			ev.Type = mapped
		}
		if m.MessageField != "" {
			_ = g.rawString(obj, m.MessageField, &ev.Message)
		}
		if m.SessionIDField != "" {
			_ = g.rawString(obj, m.SessionIDField, &ev.SessionID)
		}
	}
	return ev, true
}

func (g *Generic) typeField() string {
	if g.def.Events != nil && g.def.Events.TypeField != "" {
		return g.def.Events.TypeField
	}
	return "type"
}

func (g *Generic) rawString(obj map[string]json.RawMessage, field string, out *string) error {
	raw, ok := obj[field]
	if !ok {
		return fmt.Errorf("field %q is absent", field)
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return fmt.Errorf("field %q is not a string: %w", field, err)
	}
	*out = s
	return nil
}

// Resume implements Agent. A generic definition cannot know how to resume.
func (g *Generic) Resume(string) ([]string, bool) { return nil, false }

// SandboxProfile implements Agent.
func (g *Generic) SandboxProfile() Profile {
	if g.def.Sandbox == nil {
		return Profile{}
	}
	return *g.def.Sandbox
}

// ValidateRequest implements Validator: a definition that has plugin-free
// arguments can run without host plugins.
func (g *Generic) ValidateRequest(req Request) error {
	if req.AgentPlugins == PluginsNone && len(g.def.PluginsNoneArgs) == 0 {
		return PluginsNoneError(g.def.Name)
	}
	return nil
}

// NewTracker implements TrackerFactory. It returns nil unless the definition
// completes on events, which means process exit alone ends the run.
func (g *Generic) NewTracker() Tracker {
	if g.def.Completion.Mode != "events" {
		return nil
	}
	t := &eventTracker{success: map[string]bool{}, failure: map[string]bool{}}
	for _, typ := range g.def.Completion.Success {
		t.success[typ] = true
	}
	for _, typ := range g.def.Completion.Failure {
		t.failure[typ] = true
	}
	return t
}

type eventTracker struct {
	success map[string]bool
	failure map[string]bool
}

func (t *eventTracker) Observe(ev Event) (bool, bool) {
	if t.success[ev.Type] {
		return true, true
	}
	if t.failure[ev.Type] {
		return true, false
	}
	return false, false
}

// Pending implements PendingTracker. The events tracker is stateless apart
// from its read-only type maps, settles only on a terminal event, and knows
// of no background work that outlives the process, so it is never pending
// and the supervisor never delays its commit decision for it.
func (t *eventTracker) Pending() bool { return false }

// LoadDefinitions reads every *.json definition in dir, sorted by file name.
// A missing directory is not an error; a malformed file is.
func LoadDefinitions(dir string) ([]Agent, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read agents directory: %w", err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.Strings(names)

	agents := make([]Agent, 0, len(names))
	for _, name := range names {
		path := filepath.Join(dir, name)
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read agent definition %s: %w", path, err)
		}
		var def Definition
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&def); err != nil {
			return nil, fmt.Errorf("parse agent definition %s: %w", path, err)
		}
		a, err := NewGeneric(def)
		if err != nil {
			return nil, fmt.Errorf("agent definition %s: %w", path, err)
		}
		agents = append(agents, a)
	}
	return agents, nil
}
