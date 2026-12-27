// Package cli is the shared command entrypoint behind both binaries:
// cmd/antakarsa (the console binary, every command) and cmd/antakarsa-mcp
// (the GUI-subsystem binary hosts spawn for MCP, events and task lists, so
// no console window is allocated for it). The split is only in which
// commands each binary offers; the implementations are identical.
package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"

	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/agent"
	"github.com/hamzahraihan/antakarsa/internal/config"
	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/doctor"
	"github.com/hamzahraihan/antakarsa/internal/git"
	"github.com/hamzahraihan/antakarsa/internal/health"
	"github.com/hamzahraihan/antakarsa/internal/mcp"
	"github.com/hamzahraihan/antakarsa/internal/procutil"
	"github.com/hamzahraihan/antakarsa/internal/prune"
	"github.com/hamzahraihan/antakarsa/internal/runner"
	"github.com/hamzahraihan/antakarsa/internal/store"
	"github.com/hamzahraihan/antakarsa/internal/task"
)

// Run is the antakarsa console binary's entrypoint: args is os.Args[1:].
func Run(args []string) {
	if len(args) < 1 {
		usage()
		os.Exit(contract.ExitUsage)
	}
	switch args[0] {
	case "--version":
		handleVersion(args[1:])
	case "version":
		handleVersion(args[1:])
	case "doctor":
		handleDoctor(args[1:])
	case "prune":
		handlePrune(args[1:])
	case "mcp":
		handleMCP(args[1:])
	case "create-task":
		handleCreateTask(args[1:])
	case "list-tasks":
		handleListTasks(args[1:])
	case "session-status":
		handleSessionStatus(args[1:])
	case "get-status":
		handleGetStatus(args[1:])
	case "wait":
		handleWait(args[1:])
	case "get-diff":
		handleGetDiff(args[1:])
	case "check-conflicts":
		handleCheckConflicts(args[1:])
	case "merge-task":
		handleMergeTask(args[1:])
	case "kill-task":
		handleKillTask(args[1:])
	case "resume-task":
		handleResumeTask(args[1:])
	case "events":
		handleEvents(args[1:])
	case "__fake-agent":
		handleFakeAgent(args[1:])
	case "__supervise":
		handleSupervise(args[1:])
	default:
		if hasJSONFlag(args[1:]) {
			printJSON(contract.ErrorEnvelopeFor(contract.Wrap(contract.ErrInvalidInput, "unknown command %q", args[0])))
		}
		fmt.Fprintf(os.Stderr, "unknown command %q\n", args[0])
		usage()
		os.Exit(contract.ExitUsage)
	}
}

// RunMCP is the antakarsa-mcp binary's entrypoint: args is os.Args[1:].
// With no subcommand it serves MCP, exactly like the "mcp" subcommand, so
// a host may register either form. It also offers "events" and
// "list-tasks" with the same flags and "--version"/"version" with output
// identical to antakarsa, because hosts spawn those things: list-tasks is
// what the TUI spawns on every refresh, so the GUI sibling must answer it
// or that refresh spawns the console binary and flashes a window. The
// internal __supervise and
// __fake-agent subcommands are offered too: a task launched through this
// binary's MCP server spawns its supervisor (and the fake agent, when
// selected) from os.Executable(), which is this binary. Every other
// antakarsa command is refused: this binary exists to be spawned by
// hosts without allocating a console window (windowsgui builds).
func RunMCP(args []string) {
	if len(args) < 1 {
		handleMCP(nil)
		return
	}
	switch args[0] {
	case "--version", "version":
		handleVersion(args[1:])
	case "mcp":
		handleMCP(args[1:])
	case "events":
		handleEvents(args[1:])
	case "list-tasks":
		handleListTasks(args[1:])
	case "__fake-agent":
		handleFakeAgent(args[1:])
	case "__supervise":
		handleSupervise(args[1:])
	default:
		if hasJSONFlag(args[1:]) {
			printJSON(contract.ErrorEnvelopeFor(contract.Wrap(contract.ErrInvalidInput, "unknown command %q", args[0])))
		}
		fmt.Fprintf(os.Stderr, "unknown command %q\n", args[0])
		fmt.Fprintln(os.Stderr, "usage: antakarsa-mcp [mcp|events|list-tasks|--version] [flags]")
		os.Exit(contract.ExitUsage)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: antakarsa <command> [flags]")
	fmt.Fprintln(os.Stderr, "commands: create-task list-tasks session-status get-status wait get-diff check-conflicts merge-task kill-task resume-task events doctor prune mcp version")
}

func handleVersion(args []string) {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	jsonOut := fs.Bool("json", false, "emit JSON")
	parseFlags(fs, args)
	res := contract.VersionResult{
		BinaryVersion:   contract.BinaryVersion,
		ContractVersion: contract.ContractVersion,
	}
	if *jsonOut {
		printJSON(res)
	} else {
		fmt.Printf("antakarsa %s (contract %s)\n", contract.BinaryVersion, contract.ContractVersion)
	}
}

func handleDoctor(args []string) {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	jsonOut := fs.Bool("json", false, "emit JSON")
	repo := fs.String("repo", ".", "repository root")
	parseFlags(fs, args)

	report := doctor.Collect(context.Background(), *repo, nil)
	if report.CrossBoundary {
		if *jsonOut {
			printJSON(contract.Envelope{OK: false, Error: report.Reason, Code: contract.CodeCrossBoundary})
		}
		fmt.Fprintln(os.Stderr, "error:", report.Reason)
		os.Exit(contract.ExitError)
	}
	if !report.Supported && report.Reason != "" {
		fmt.Fprintln(os.Stderr, "warning:", report.Reason)
	}
	if *jsonOut {
		printJSON(report)
	} else {
		fmt.Print(report.Text())
	}
}

// handlePrune reports and (with --confirm or --apply) reclaims the orphan
// worktrees, stale registrations and stale attached tasks doctor reports. The
// default is a read-only dry-run; --force permits removing dirty or unmerged
// orphan worktrees; --older-than (alias --max-age) restricts attached-task
// reclamation to tasks at least that old.
func handlePrune(args []string) {
	fs := flag.NewFlagSet("prune", flag.ContinueOnError)
	repo := fs.String("repo", ".", "repository root")
	var apply bool
	fs.BoolVar(&apply, "confirm", false, "apply the pruning (default is dry-run)")
	fs.BoolVar(&apply, "apply", false, "apply the pruning (alias of --confirm)")
	force := fs.Bool("force", false, "remove dirty or unmerged orphan worktrees")
	var olderThanValue string
	fs.StringVar(&olderThanValue, "older-than", "", "only reclaim stale attached tasks at least this old (duration, e.g. 24h)")
	fs.StringVar(&olderThanValue, "max-age", "", "alias of --older-than")
	jsonOut := fs.Bool("json", false, "emit JSON")
	parseFlags(fs, args)

	olderThan, err := parseAgeThreshold(olderThanValue)
	if err != nil {
		failWithJSON(err, *jsonOut)
	}
	cfg, _ := config.LoadDefault()
	res, err := prune.Run(context.Background(), prune.Options{
		RepoRoot:     *repo,
		WorktreeRoot: config.ConfiguredWorktreeRoot(cfg),
		Apply:        apply,
		Force:        *force,
		OlderThan:    olderThan,
	})
	if err != nil {
		failWithJSON(err, *jsonOut)
	}
	problems := prune.Problems(res)
	if *jsonOut {
		if len(problems) > 0 {
			printJSON(contract.ErrorEnvelopeFor(pruneProblemsError(res, problems)))
		} else {
			printJSON(res)
		}
	} else {
		fmt.Print(prune.Text(res))
	}
	if len(problems) > 0 {
		fmt.Fprintln(os.Stderr, "prune:", strings.Join(problems, "; "))
		os.Exit(contract.ExitError)
	}
}

// pruneProblemsError builds the failure reported when a prune run finished
// with per-item refusals or failures. The envelope carries the human summary
// lines and the partial result so callers can inspect what was and was not
// done; the CLI exits with the general-error code.
func pruneProblemsError(res contract.PruneResult, problems []string) error {
	return contract.WithDetails(
		fmt.Errorf("prune completed with problems: %s", strings.Join(problems, "; ")),
		map[string]any{"problems": problems, "result": res},
	)
}

func parseAgeThreshold(value string) (time.Duration, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(value)
	if err != nil {
		return 0, contract.WithDetails(
			contract.Wrap(contract.ErrInvalidInput,
				"invalid age threshold %q: use a positive duration such as 24h", value),
			map[string]any{"field": "older_than", "value": value})
	}
	if d <= 0 {
		return 0, contract.WithDetails(
			contract.Wrap(contract.ErrInvalidInput, "age threshold must be positive, got %q", value),
			map[string]any{"field": "older_than", "value": value})
	}
	return d, nil
}

// lazyMCPHandler initialises the core only on the first tool or resource call,
// so the MCP handshake is answered before any database or git work begins.
// Its fields are guarded by mu: mcp.Server dispatches requests concurrently, so
// two first calls (say resources/list and tools/call) arrive at the same time.
type lazyMCPHandler struct {
	repo    string
	session string
	agent   string
	sandbox bool
	// wireFn builds the store and service. It is a field so tests can count
	// how often the lazy init runs; nil means the real wire.
	wireFn func(repoRoot, sessionID, agentName string, sandbox bool) (*wired, error)

	mu      sync.Mutex
	inner   mcp.MethodHandler
	wired   *wired
	wireErr error
}

func (l *lazyMCPHandler) Handle(ctx context.Context, method string, params json.RawMessage) (any, *mcp.Error) {
	// Check and set under one lock: without it, two concurrent first calls
	// both see inner == nil and both run wire(), opening two stores (one of
	// them leaked) and racing on these fields.
	l.mu.Lock()
	if l.inner == nil {
		// tools/list comes from the static schema catalog, so a host's
		// discovery call does not open the database: wiring waits for the
		// first method that actually needs the service.
		if method == "tools/list" {
			l.mu.Unlock()
			return mcp.ListTools(), nil
		}
		fn := l.wireFn
		if fn == nil {
			fn = wire
		}
		w, err := fn(l.repo, l.session, l.agent, l.sandbox)
		if err != nil {
			// Remember the failure for this call only: inner stays nil, so
			// the next call retries, exactly as before.
			l.wireErr = err
		} else {
			l.wired = w
			l.inner = mcp.NewHandler(w.service)
			l.wireErr = nil
		}
	}
	inner, wireErr := l.inner, l.wireErr
	l.mu.Unlock()
	if inner == nil {
		return nil, &mcp.Error{Code: -32603, Message: wireErr.Error()}
	}
	return inner.Handle(ctx, method, params)
}

func (l *lazyMCPHandler) Close() {
	l.mu.Lock()
	w := l.wired
	l.mu.Unlock()
	if w != nil && w.store != nil {
		_ = w.store.Close()
	}
}

func handleMCP(args []string) {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	repo := fs.String("repo", ".", "repository root")
	session := fs.String("session", "", "session id")
	agentName := fs.String("agent", "", "agent adapter name (default fake, or ANTAKARSA_AGENT)")
	sandbox := fs.Bool("sandbox", false, "run launched agents in the Agentbox sandbox (ANTAKARSA_AGENTBOX_BIN or agentbox on PATH)")
	parseFlags(fs, args)

	h := &lazyMCPHandler{repo: *repo, session: *session, agent: *agentName, sandbox: *sandbox}
	defer h.Close()
	srv := mcp.New(h, os.Stderr)
	if err := srv.Serve(context.Background(), os.Stdin, os.Stdout); err != nil {
		fail(err)
	}
}

type wired struct {
	repoRoot string
	store    *store.Store
	git      *git.Client
	service  *task.Service
	dbPath   string
}

func wire(repoRoot string, sessionID string, agentName string, sandbox bool) (*wired, error) {
	abs, err := resolveRepoRoot(repoRoot)
	if err != nil {
		return nil, err
	}
	dbPath := health.DefaultDBPath(abs)
	dbDir := filepath.Dir(dbPath)
	if err := os.MkdirAll(dbDir, 0o700); err != nil {
		return nil, err
	}
	svc, st, err := buildService(abs, dbPath, sessionID, agentName, sandbox)
	if err != nil {
		return nil, err
	}
	// Startup reconcile (row 10), exactly once per wire() call — which is
	// exactly once per CLI command process, and once per MCP server process
	// (the lazy handler wires on its first non-discovery call and caches
	// the result). It is a running-only indexed scan plus stale-reservation
	// cleanup, so running it on every invocation is cheap, and it is
	// idempotent and race-safe against concurrent processes (tasks are
	// finished conditionally). Paths that must not mutate state do not gain
	// a reconcile beyond what they already do through wire(): doctor never
	// calls wire() (it only collects a report), __supervise builds its
	// service directly and supervises one named task, and events streams
	// the store directly without creating a database. A reconcile failure
	// fails the wiring loudly, like every other wire() error.
	if _, err := svc.Reconcile(context.Background()); err != nil {
		_ = st.Close()
		return nil, fmt.Errorf("reconcile tasks at startup: %w", err)
	}
	return &wired{repoRoot: abs, store: st, git: git.New(abs), service: svc, dbPath: dbPath}, nil
}

// resolveRepoRoot makes the repository path absolute and resolves symlinks, so
// every command and every recorded task path agree on one spelling.
func resolveRepoRoot(repoRoot string) (string, error) {
	abs, err := filepath.Abs(repoRoot)
	if err != nil {
		return "", err
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		abs = r
	}
	return abs, nil
}

// lookupAgent resolves a named adapter through the registry. It never falls
// back: an empty or fake name means the scripted fake agent, and an unknown
// name is an error naming the available adapters.
func lookupAgent(repoRoot, name string) (agent.Agent, error) {
	if name == "" || name == agent.FakeName {
		return &agent.Fake{Script: defaultFakeScript()}, nil
	}
	reg, err := agent.LoadRegistry(repoRoot)
	if err != nil {
		return nil, err
	}
	a, ok := reg.Get(name)
	if !ok {
		available := append([]string{agent.FakeName}, reg.Available()...)
		return nil, contract.Wrap(contract.ErrInvalidInput,
			"unknown agent %q; available: %s", name, strings.Join(available, ", "))
	}
	return a, nil
}

// runtimeSettings is the effective configuration for one command after
// precedence is applied per key: CLI flag > environment > config file >
// built-in default. Sources records which layer won, for diagnostics.
type runtimeSettings struct {
	MaxConcurrent      int
	WorktreeRoot       string
	Agent              string
	Sandbox            bool
	AgentboxBin        string
	AgentboxAllowMnt   bool
	AgentboxExtraHosts []string
	SandboxCPUSeconds  int
	SandboxMemoryMB    int
	Sources            map[string]config.Source
}

// loadConfig resolves and loads the user config file. A missing file yields
// every default.
func loadConfig() (config.Config, error) {
	path, err := config.Path()
	if err != nil {
		return config.Config{}, err
	}
	return config.Load(path)
}

// resolveSettings applies the precedence for every key the CLI consumes from
// the config file. agentFlag and sandboxFlag are the command's own flags; the
// other keys have no wire-level flag (create-task's --worktree-root is a
// per-task override applied later, above this default).
func resolveSettings(cfg config.Config, agentFlag string, sandboxFlag bool) (runtimeSettings, error) {
	s := runtimeSettings{Sources: make(map[string]config.Source, len(config.Keys))}
	var source config.Source

	s.MaxConcurrent, source = resolveInt("ANTAKARSA_MAX_CONCURRENT", cfg.MaxConcurrent, 2)
	s.Sources[config.KeyMaxConcurrent] = source
	if s.MaxConcurrent <= 0 {
		s.MaxConcurrent = 2
	}
	s.WorktreeRoot, source = resolveString("", "ANTAKARSA_WORKTREE_ROOT", cfg.WorktreeRoot, "")
	s.Sources[config.KeyWorktreeRoot] = source
	s.Agent, source = resolveString(agentFlag, "ANTAKARSA_AGENT", cfg.Agent, "")
	s.Sources[config.KeyAgent] = source
	s.Sandbox, source = resolveBool(sandboxFlag, "ANTAKARSA_SANDBOX", cfg.Sandbox, false)
	s.Sources[config.KeySandbox] = source
	s.AgentboxBin, source = resolveString("", "ANTAKARSA_AGENTBOX_BIN", cfg.AgentboxBin, "")
	s.Sources[config.KeyAgentboxBin] = source
	s.AgentboxAllowMnt, source = resolvePresenceBool("ANTAKARSA_AGENTBOX_ALLOW_MNT", cfg.AgentboxAllowMnt, false)
	s.Sources[config.KeyAgentboxAllowMnt] = source
	s.SandboxCPUSeconds, source = resolveInt("ANTAKARSA_SANDBOX_CPUS", cfg.SandboxCPUSeconds, 0)
	s.Sources[config.KeySandboxCPUSeconds] = source
	s.SandboxMemoryMB, source = resolveInt("ANTAKARSA_SANDBOX_MEMORY_MB", cfg.SandboxMemoryMB, 0)
	s.Sources[config.KeySandboxMemoryMB] = source

	hosts, source, err := resolveExtraHosts(cfg.AgentboxExtraHosts)
	if err != nil {
		return runtimeSettings{}, err
	}
	s.AgentboxExtraHosts = hosts
	s.Sources[config.KeyAgentboxExtraHosts] = source
	return s, nil
}

// resolveString applies flag > env > file > default. An empty flag or env
// value means "not set".
func resolveString(flagVal, envName string, fileVal *string, def string) (string, config.Source) {
	if v := strings.TrimSpace(flagVal); v != "" {
		return v, config.SourceFlag
	}
	if v := strings.TrimSpace(os.Getenv(envName)); v != "" {
		return v, config.SourceEnv
	}
	if fileVal != nil {
		return strings.TrimSpace(*fileVal), config.SourceFile
	}
	return def, config.SourceDefault
}

// resolveInt applies env > file > default. An unset, unparsable or negative
// environment value counts as not set, matching the old envInt.
func resolveInt(envName string, fileVal *int, def int) (int, config.Source) {
	if n, ok := envInt(envName); ok {
		return n, config.SourceEnv
	}
	if fileVal != nil {
		return *fileVal, config.SourceFile
	}
	return def, config.SourceDefault
}

// resolveBool applies flag > env > file > default. A non-empty env value is
// truthy only when it is 1 or true, like ANTAKARSA_SANDBOX always was.
func resolveBool(flagSet bool, envName string, fileVal *bool, def bool) (bool, config.Source) {
	if flagSet {
		return true, config.SourceFlag
	}
	if v := os.Getenv(envName); v != "" {
		return v == "1" || strings.EqualFold(v, "true"), config.SourceEnv
	}
	if fileVal != nil {
		return *fileVal, config.SourceFile
	}
	return def, config.SourceDefault
}

// resolvePresenceBool applies env presence > file > default, for switches
// where any non-empty env value (even "0") meant enabled.
func resolvePresenceBool(envName string, fileVal *bool, def bool) (bool, config.Source) {
	if os.Getenv(envName) != "" {
		return true, config.SourceEnv
	}
	if fileVal != nil {
		return *fileVal, config.SourceFile
	}
	return def, config.SourceDefault
}

// resolveExtraHosts applies env > file > default for the extra sandbox hosts.
func resolveExtraHosts(fileVal *[]string) ([]string, config.Source, error) {
	if strings.TrimSpace(os.Getenv("ANTAKARSA_AGENTBOX_EXTRA_HOSTS")) != "" {
		hosts, err := sandboxExtraHosts()
		if err != nil {
			return nil, "", err
		}
		return hosts, config.SourceEnv, nil
	}
	if fileVal != nil {
		return append([]string(nil), (*fileVal)...), config.SourceFile, nil
	}
	return nil, config.SourceDefault, nil
}

// buildService resolves the agent and wires the core around one database.
func buildService(repoRoot, dbPath, sessionID, agentName string, sandboxFlag bool) (*task.Service, *store.Store, error) {
	fileConfig, err := loadConfig()
	if err != nil {
		return nil, nil, err
	}
	settings, err := resolveSettings(fileConfig, agentName, sandboxFlag)
	if err != nil {
		return nil, nil, err
	}
	st, err := store.Open(context.Background(), dbPath)
	if err != nil {
		return nil, nil, err
	}
	g := git.New(repoRoot)
	a, err := lookupAgent(repoRoot, settings.Agent)
	if err != nil {
		_ = st.Close()
		return nil, nil, err
	}

	// Sandbox request: a true flag, ANTAKARSA_SANDBOX=1 (or true), or the
	// config file's sandbox switch moves the runner from the default Direct
	// to a per-task Agentbox that confines each child to its worktree, mounts
	// the adapter's read-only paths, allows only the adapter's writable paths
	// and network hosts, and reports blocked actions in
	// get_status.violations. The Agentbox binary is looked up from
	// ANTAKARSA_AGENTBOX_BIN, the config file, or PATH; when it is missing a
	// sandboxed launch fails before it starts the child, which is the honest
	// outcome - the runner never falls back to Direct when the user asked for
	// a sandbox.
	taskConfig := task.Config{
		SessionID: sessionID,
		// Row-7 session scoping: the wiring session (the --session flag, or
		// the MCP server process's startup session) confines this service's
		// reads to its own tasks. Empty stays legacy see-all.
		SessionScope:        sessionID,
		MaxConcurrent:       settings.MaxConcurrent,
		WorktreeRootDefault: settings.WorktreeRoot,
		ResolveAgent: func(name string) (agent.Agent, error) {
			return lookupAgent(repoRoot, name)
		},
		LaunchSupervisor: func(taskID string) error {
			return spawnSupervisor(repoRoot, dbPath, taskID, a.Name(), settings.Sandbox)
		},
		SandboxCPUSeconds:  settings.SandboxCPUSeconds,
		SandboxMemoryBytes: int64(settings.SandboxMemoryMB) << 20,
	}
	if settings.Sandbox {
		taskConfig.RunnerFor = agentboxRunnerFor(settings, repoRoot)
	}

	svc := task.New(repoRoot, st, g, a, runner.Direct{}, taskConfig)
	return svc, st, nil
}

// agentboxRunnerFor builds the RunnerFor callback for a sandboxed launch.
// It constructs a fresh Agentbox runner per task so the SandboxSpec's
// Worktree field is filled with that task's path, not a stale one.
func agentboxRunnerFor(settings runtimeSettings, repoRoot string) func(agent.Agent, string, runner.Limits) runner.Runner {
	return func(a agent.Agent, worktree string, limits runner.Limits) runner.Runner {
		sb, err := runner.NewAgentboxCLI(settings.AgentboxBin)
		if err != nil {
			// Refuse the launch rather than silently run unsandboxed:
			// the user asked for a sandbox and the binary is missing.
			// The Agentbox runner's own nil-sandbox refusal would give
			// the same error, but surfacing it here names the cause.
			return runner.RefusingRunner{Reason: "sandbox requested but agentbox is unavailable: " + err.Error()}
		}
		profile := a.SandboxProfile()
		profile.NetworkHosts = mergeNetworkHosts(profile.NetworkHosts, settings.AgentboxExtraHosts)
		persistentHome, err := sandboxPersistentHome(worktree, a.Name())
		if err != nil {
			// Without a trustworthy home path the launch would silently
			// run with an ephemeral HOME; refuse instead, like above.
			return runner.RefusingRunner{Reason: "sandbox requested but the agent name cannot name a persistent sandbox home: " + err.Error()}
		}
		return runner.Agentbox{
			Sandbox: sb,
			Profile: profile,
			Spec: runner.SandboxSpec{
				Worktree:       worktree,
				CommonGitDir:   commonGitDir(repoRoot),
				MainTree:       repoRoot,
				Home:           homeDir(),
				PersistentHome: persistentHome,
				// Opt-in for WSL: agentbox hides /mnt unless told otherwise,
				// and the runner refuses a hidden worktree, repo or home.
				AllowMnt: settings.AgentboxAllowMnt,
				Limits:   limits,
			},
		}
	}
}

// sandboxPersistentHome derives the persistent sandbox HOME for an agent:
// a per-agent directory beside the worktree (<root>/sandbox-home/<agent>),
// so sequential tasks of the same agent keep their sandbox state while the
// directory stays under the same ignore-checked root as the worktree. The
// home is per agent, not per task: a per-task home could never be read
// back. It is never removed by task cleanup — persistence is its point;
// the user reclaims space by removing .ak. The agent name must be a
// single path element, or a crafted name could escape the sandbox-home
// root.
func sandboxPersistentHome(worktree, name string) (string, error) {
	if name == "" || name == "." || name == ".." || name != filepath.Base(name) {
		return "", fmt.Errorf("%q is not a plain agent name", name)
	}
	return filepath.Join(filepath.Dir(worktree), "sandbox-home", name), nil
}

// sandboxExtraHosts parses ANTAKARSA_AGENTBOX_EXTRA_HOSTS, a comma-separated
// list of plain hostnames added to every sandboxed profile's network hosts
// for the launch. It exists for hosts a shipped profile cannot know — the
// custom provider endpoints in a user's own agent configuration. An empty
// entry or anything that is not a plain hostname (scheme, port, path) is an
// error: the value is operator configuration, and guessing at a mistyped
// allowlist would silently run with the wrong egress policy.
func sandboxExtraHosts() ([]string, error) {
	raw := strings.TrimSpace(os.Getenv("ANTAKARSA_AGENTBOX_EXTRA_HOSTS"))
	if raw == "" {
		return nil, nil
	}
	var hosts []string
	for _, part := range strings.Split(raw, ",") {
		host := strings.TrimSpace(part)
		if host == "" {
			return nil, fmt.Errorf("empty entry in %q", raw)
		}
		if !validExtraHost(host) {
			return nil, fmt.Errorf("%q is not a plain hostname (no scheme, port or path)", host)
		}
		hosts = append(hosts, host)
	}
	return hosts, nil
}

// mergeNetworkHosts returns base followed by any extra hosts not already
// present, compared case-insensitively because DNS names are.
func mergeNetworkHosts(base, extra []string) []string {
	out := append([]string(nil), base...)
	seen := make(map[string]bool, len(out)+len(extra))
	for _, host := range out {
		seen[strings.ToLower(host)] = true
	}
	for _, host := range extra {
		key := strings.ToLower(host)
		if !seen[key] {
			seen[key] = true
			out = append(out, host)
		}
	}
	return out
}

// validExtraHost mirrors the runner's proxy-config host rule: agentbox
// matches exact hostnames, and the value must not be able to break out of
// the generated config quoting.
func validExtraHost(host string) bool {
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

// envInt reads a non-negative integer from the environment. An unset,
// unparsable or negative value means "not set".
func envInt(name string) (int, bool) {
	n, err := strconv.Atoi(strings.TrimSpace(os.Getenv(name)))
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func homeDir() string {
	home, _ := os.UserHomeDir()
	return home
}

// commonGitDir returns the path of the repository's common git directory.
// A linked worktree has its own .git file pointing back to the main
// repository; the runner hands the directory to the sandbox as a
// read-only mount so the child can read history but not rewrite refs.
func commonGitDir(repoRoot string) string {
	cmd := exec.Command("git", "-C", repoRoot, "rev-parse", "--git-common-dir")
	procutil.HideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return filepath.Join(repoRoot, ".git")
	}
	rel := strings.TrimSpace(string(out))
	if rel == "" {
		return filepath.Join(repoRoot, ".git")
	}
	if !filepath.IsAbs(rel) {
		rel = filepath.Join(repoRoot, rel)
	}
	return rel
}

func defaultFakeScript() agent.Script {
	return agent.Script{
		Files:    []agent.FileOp{{Path: "result.txt", Content: "done\n"}},
		ExitCode: 0,
	}
}

func spawnSupervisor(repoRoot, dbPath, taskID, agentName string, sandbox bool) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	args := []string{"__supervise", "--repo", repoRoot, "--db", dbPath, "--agent", agentName}
	if sandbox {
		args = append(args, "--sandbox")
	}
	args = append(args, taskID)
	cmd := exec.Command(exe, args...)
	cmd.Stdout = nil
	cmd.Stderr = nil
	// Detach the supervisor from this process's session/console: it
	// must survive the launcher (a CLI create-task exits at once, and
	// a session teardown — e.g. WSL2 ending the launching shell —
	// otherwise kills it mid-task, leaving the row frozen in
	// `running` with nobody left to settle it).
	cmd.SysProcAttr = detachAttr()
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func handleCreateTask(args []string) {
	fs := flag.NewFlagSet("create-task", flag.ContinueOnError)
	repo := fs.String("repo", ".", "repository root")
	name := fs.String("name", "", "task name")
	prompt := fs.String("prompt", "", "prompt passed to the agent verbatim")
	mode := fs.String("mode", "launch", "workspace mode: launch or attach")
	timeout := fs.Float64("timeout", 0, "timeout in seconds")
	worktreeRoot := fs.String("worktree-root", "", "worktree root override")
	hostRoot := fs.String("host-root", "", "host binding root")
	session := fs.String("session", "", "session id")
	agentName := fs.String("agent", "", "agent adapter name (default fake, or ANTAKARSA_AGENT)")
	agentPlugins := fs.String("agent-plugins", "inherit", "host plugins: inherit or none")
	onCollision := fs.String("on-collision", "suffix", "worktree/branch name collision policy: suffix or fail")
	sandbox := fs.Bool("sandbox", false, "run launched agents in the Agentbox sandbox")
	jsonOut := fs.Bool("json", false, "emit JSON")
	parseFlags(fs, args)

	w, err := wire(*repo, *session, *agentName, *sandbox)
	if err != nil {
		failWithJSON(err, *jsonOut)
	}
	defer w.store.Close()

	res, err := w.service.Create(context.Background(), contract.CreateTaskArgs{
		Name:         *name,
		Prompt:       *prompt,
		Mode:         contract.Mode(*mode),
		WorktreeRoot: *worktreeRoot,
		HostRoot:     *hostRoot,
		Timeout:      *timeout,
		AgentPlugins: *agentPlugins,
		Agent:        *agentName,
		OnCollision:  *onCollision,
	})
	if err != nil {
		failWithJSON(err, *jsonOut)
	}
	if *jsonOut {
		printJSON(res)
	} else {
		fmt.Printf("created %s (%s) %s\n", res.TaskID, res.Mode, res.WorktreePath)
	}
}

func handleListTasks(args []string) {
	fs := flag.NewFlagSet("list-tasks", flag.ContinueOnError)
	repo := fs.String("repo", ".", "repository root")
	status := fs.String("status", "", "filter by status")
	limit := fs.Int("limit", 0, "page size (must be > 0); omit with --cursor for every row")
	cursor := fs.String("cursor", "", "pagination cursor from a previous response's next_cursor")
	jsonOut := fs.Bool("json", false, "emit JSON")
	parseFlags(fs, args)
	root, err := resolveRepoRoot(*repo)
	if err != nil {
		failWithJSON(err, *jsonOut)
	}
	dbPath := health.DefaultDBPath(root)
	if _, err := os.Stat(dbPath); os.IsNotExist(err) {
		// No task has ever run here, so the list is empty rather than an
		// error, and viewing it must not create .ak/ or the database.
		if *jsonOut {
			printJSON(contract.ListTasksResult{Tasks: []contract.TaskSummary{}})
		}
		return
	}
	w, err := wire(*repo, "", agent.FakeName, false)
	if err != nil {
		failWithJSON(err, *jsonOut)
	}
	defer w.store.Close()
	res, err := w.service.ListTasks(context.Background(), contract.ListTasksArgs{
		Status: *status,
		Limit:  *limit,
		Cursor: *cursor,
	})
	if err != nil {
		failWithJSON(err, *jsonOut)
	}
	if *jsonOut {
		printJSON(res)
	} else {
		for _, t := range res.Tasks {
			fmt.Printf("%s %s %s %s\n", t.TaskID, t.Status, t.Branch, t.WorktreePath)
		}
		if res.NextCursor != "" {
			fmt.Printf("next_cursor: %s\n", res.NextCursor)
		}
	}
}

// handleSessionStatus reports the active slots of one session bucket in this
// repository's store: the same tasks and reservations the create/resume limit
// check counts, the configured limit and the remaining slots. A repository with
// no database yet reports an empty bucket without creating .ak/ or the
// database, matching list-tasks.
func handleSessionStatus(args []string) {
	fs := flag.NewFlagSet("session-status", flag.ContinueOnError)
	repo := fs.String("repo", ".", "repository root")
	session := fs.String("session", "", "session id (empty = default session bucket)")
	jsonOut := fs.Bool("json", false, "emit JSON")
	parseFlags(fs, args)
	root, err := resolveRepoRoot(*repo)
	if err != nil {
		failWithJSON(err, *jsonOut)
	}
	dbPath := health.DefaultDBPath(root)
	if _, statErr := os.Stat(dbPath); os.IsNotExist(statErr) {
		label := task.SessionLabel(*session)
		limit := task.DefaultMaxTasksPerSession
		renderSessionStatus(contract.SessionStatusResult{
			Session:     label,
			Limit:       limit,
			ActiveCount: 0,
			Remaining:   limit,
			ActiveTasks: []contract.SessionActiveTask{},
		}, *jsonOut)
		return
	}
	w, err := wire(*repo, *session, agent.FakeName, false)
	if err != nil {
		failWithJSON(err, *jsonOut)
	}
	defer w.store.Close()
	res, err := w.service.SessionStatus(context.Background(), contract.SessionStatusArgs{})
	if err != nil {
		failWithJSON(err, *jsonOut)
	}
	renderSessionStatus(res, *jsonOut)
}

func renderSessionStatus(res contract.SessionStatusResult, jsonOut bool) {
	if jsonOut {
		printJSON(res)
		return
	}
	fmt.Printf("session=%s active=%d limit=%d remaining=%d\n",
		res.Session, res.ActiveCount, res.Limit, res.Remaining)
	for _, t := range res.ActiveTasks {
		name := "-"
		if t.Name != nil {
			name = *t.Name
		}
		fmt.Printf("%s %s %s %s %s\n", t.TaskID, t.Kind, t.Status, t.Mode, name)
	}
}

func handleGetStatus(args []string) {
	fs := flag.NewFlagSet("get-status", flag.ContinueOnError)
	repo := fs.String("repo", ".", "repository root")
	id := fs.String("task-id", "", "task id")
	jsonOut := fs.Bool("json", false, "emit JSON")
	parseFlags(fs, args)
	w, err := wire(*repo, "", agent.FakeName, false)
	if err != nil {
		failWithJSON(err, *jsonOut)
	}
	defer w.store.Close()
	res, err := w.service.Status(context.Background(), *id)
	if err != nil {
		failWithJSON(err, *jsonOut)
	}
	if *jsonOut {
		printJSON(res)
	} else {
		fmt.Printf("%s %s %s\n", res.TaskID, res.Status, res.Outcome)
	}
}

func handleWait(args []string) {
	fs := flag.NewFlagSet("wait", flag.ContinueOnError)
	repo := fs.String("repo", ".", "repository root")
	ids := fs.String("task-ids", "", "comma-separated task ids")
	timeout := fs.Float64("timeout", 60, "timeout in seconds")
	jsonOut := fs.Bool("json", false, "emit JSON")
	parseFlags(fs, args)
	w, err := wire(*repo, "", agent.FakeName, false)
	if err != nil {
		failWithJSON(err, *jsonOut)
	}
	defer w.store.Close()
	list := []string{}
	for _, s := range strings.Split(*ids, ",") {
		s = strings.TrimSpace(s)
		if s != "" {
			list = append(list, s)
		}
	}
	res, err := w.service.Wait(context.Background(), list, time.Duration(*timeout*float64(time.Second)))
	if err != nil {
		failWithJSON(err, *jsonOut)
	}
	if *jsonOut {
		printJSON(res)
	} else {
		fmt.Printf("%s finished=%v pending=%v\n", res.Outcome, res.Finished, res.Pending)
	}
}

func handleGetDiff(args []string) {
	fs := flag.NewFlagSet("get-diff", flag.ContinueOnError)
	repo := fs.String("repo", ".", "repository root")
	id := fs.String("task-id", "", "task id")
	stat := fs.Bool("stat", false, "include stat")
	jsonOut := fs.Bool("json", false, "emit JSON")
	parseFlags(fs, args)
	w, err := wire(*repo, "", agent.FakeName, false)
	if err != nil {
		failWithJSON(err, *jsonOut)
	}
	defer w.store.Close()
	res, err := w.service.Diff(context.Background(), contract.GetDiffArgs{TaskID: *id, Stat: *stat})
	if err != nil {
		failWithJSON(err, *jsonOut)
	}
	if *jsonOut {
		printJSON(res)
	} else {
		fmt.Print(res.Diff)
	}
}

func handleCheckConflicts(args []string) {
	fs := flag.NewFlagSet("check-conflicts", flag.ContinueOnError)
	repo := fs.String("repo", ".", "repository root")
	id := fs.String("task-id", "", "task id")
	jsonOut := fs.Bool("json", false, "emit JSON")
	parseFlags(fs, args)
	w, err := wire(*repo, "", agent.FakeName, false)
	if err != nil {
		failWithJSON(err, *jsonOut)
	}
	defer w.store.Close()
	res, err := w.service.CheckConflicts(context.Background(), *id)
	if err != nil {
		failWithJSON(err, *jsonOut)
	}
	if *jsonOut {
		printJSON(res)
	} else {
		fmt.Printf("conflicted=%v %v\n", res.Conflicted, res.Conflicts)
	}
}

func handleMergeTask(args []string) {
	fs := flag.NewFlagSet("merge-task", flag.ContinueOnError)
	repo := fs.String("repo", ".", "repository root")
	id := fs.String("task-id", "", "task id")
	confirm := fs.Bool("confirm", false, "confirm merge")
	refreshBase := fs.Bool("refresh-base", false, "fast-forward a checked-out base branch")
	jsonOut := fs.Bool("json", false, "emit JSON")
	parseFlags(fs, args)
	w, err := wire(*repo, "", agent.FakeName, false)
	if err != nil {
		failWithJSON(err, *jsonOut)
	}
	defer w.store.Close()
	res, err := w.service.Merge(context.Background(), contract.MergeTaskArgs{TaskID: *id, Confirm: *confirm, RefreshBase: *refreshBase})
	if err != nil {
		failWithJSON(err, *jsonOut)
	}
	if *jsonOut {
		printJSON(res)
	} else {
		fmt.Printf("merged=%v commit=%s\n", res.Merged, res.Commit)
	}
}

func handleKillTask(args []string) {
	fs := flag.NewFlagSet("kill-task", flag.ContinueOnError)
	repo := fs.String("repo", ".", "repository root")
	id := fs.String("task-id", "", "task id")
	confirm := fs.Bool("confirm", false, "confirm kill")
	force := fs.Bool("force", false, "force removal")
	jsonOut := fs.Bool("json", false, "emit JSON")
	parseFlags(fs, args)
	w, err := wire(*repo, "", agent.FakeName, false)
	if err != nil {
		failWithJSON(err, *jsonOut)
	}
	defer w.store.Close()
	res, err := w.service.Kill(context.Background(), contract.KillTaskArgs{TaskID: *id, Confirm: *confirm, Force: *force})
	if err != nil {
		failWithJSON(err, *jsonOut)
	}
	if *jsonOut {
		printJSON(res)
	} else {
		fmt.Printf("removed=%v worktree_removed=%v branch_deleted=%v status=%s\n",
			res.Removed, res.WorktreeRemoved, res.BranchDeleted, res.Status)
	}
}

func handleResumeTask(args []string) {
	fs := flag.NewFlagSet("resume-task", flag.ContinueOnError)
	repo := fs.String("repo", ".", "repository root")
	id := fs.String("task-id", "", "task id")
	prompt := fs.String("prompt", "", "prompt passed to the agent verbatim, replacing the stored prompt")
	timeout := fs.Float64("timeout", 0, "timeout in seconds (0 reuses the task's stored timeout)")
	jsonOut := fs.Bool("json", false, "emit JSON")
	parseFlags(fs, args)
	w, err := wire(*repo, "", agent.FakeName, false)
	if err != nil {
		failWithJSON(err, *jsonOut)
	}
	defer w.store.Close()
	res, err := w.service.Resume(context.Background(), *id, *prompt, *timeout)
	if err != nil {
		failWithJSON(err, *jsonOut)
	}
	if *jsonOut {
		printJSON(res)
	} else {
		fmt.Printf("resumed %s (%s) %s\n", res.TaskID, res.Mode, res.WorktreePath)
	}
}

// eventsBatchLimit is one page of the event stream. A full page means more
// events may be waiting, so a follower drains it without the idle sleep.
const eventsBatchLimit = 200

// pollDelay is how long a follower waits before reading again: none right
// after a full batch, one second when the stream was idle. The sleep only
// saves idle wakeups; it must never cap replay throughput.
func pollDelay(batchLen, limit int) time.Duration {
	if batchLen >= limit {
		return 0
	}
	return time.Second
}

func handleEvents(args []string) {
	fs := flag.NewFlagSet("events", flag.ContinueOnError)
	repo := fs.String("repo", ".", "repository root")
	taskID := fs.String("task-id", "", "only events for this task")
	session := fs.String("session", "", "only events for tasks in this host session (empty = all sessions)")
	since := fs.Int64("since", 0, "only events with an id greater than this")
	fromEnd := fs.Bool("from-end", false, "start after the newest event instead of the beginning")
	follow := fs.Bool("follow", false, "keep streaming new events until interrupted")
	jsonOut := fs.Bool("json", false, "emit one JSON object per line")
	parseFlags(fs, args)
	if *fromEnd && *since != 0 {
		failWithJSONLine(contract.Wrap(contract.ErrInvalidInput,
			"events accepts --from-end or --since, not both"), *jsonOut)
	}

	root, err := resolveRepoRoot(*repo)
	if err != nil {
		failWithJSON(err, *jsonOut)
	}
	dbPath := health.DefaultDBPath(root)
	if _, err := os.Stat(dbPath); os.IsNotExist(err) {
		// No task has ever run here, so the stream is empty rather than an error.
		return
	}

	ctx := context.Background()
	if *follow {
		var stop context.CancelFunc
		ctx, stop = signal.NotifyContext(ctx, os.Interrupt)
		defer stop()
	}
	st, err := store.Open(ctx, dbPath)
	if err != nil {
		failWithJSON(err, *jsonOut)
	}
	defer st.Close()

	cursor := *since
	if *fromEnd {
		cursor, err = st.LastEventID(ctx)
		if err != nil {
			failWithJSON(err, *jsonOut)
		}
	}
	for {
		events, err := st.EventsAfterForSession(ctx, cursor, *taskID, *session, eventsBatchLimit)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			failWithJSON(err, *jsonOut)
		}
		for _, e := range events {
			printEvent(e, *jsonOut)
			cursor = e.ID
		}
		if !*follow {
			return
		}
		if delay := pollDelay(len(events), eventsBatchLimit); delay > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay): // 1s poll: followers idle-wake 4x less; toast latency stays ≤1s
			}
		}
	}
}

// printEvent writes one stream record. JSON mode is NDJSON: a host reads
// objects as they arrive instead of waiting for an array to close.
func printEvent(e store.Event, jsonOut bool) {
	if !jsonOut {
		fmt.Printf("%d %s %s %s\n", e.ID, e.At.Format(time.RFC3339), e.Kind, e.Message)
		return
	}
	record := contract.EventRecord{
		ID:      e.ID,
		TaskID:  e.TaskID,
		Seq:     e.Seq,
		At:      e.At.UTC().Format(time.RFC3339Nano),
		Kind:    e.Kind,
		Message: e.Message,
	}
	line, err := json.Marshal(record)
	if err != nil {
		failWithJSONLine(err, jsonOut)
	}
	fmt.Println(string(line))
}

func handleFakeAgent(args []string) {
	fs := flag.NewFlagSet("fake-agent", flag.ContinueOnError)
	script := fs.String("script", "", "script path")
	workdir := fs.String("workdir", "", "working directory")
	parseFlags(fs, args)
	wd := *workdir
	if wd == "" {
		wd, _ = os.Getwd()
	}
	code := agent.RunScriptFile(*script, wd, os.Stdout, os.Stderr)
	os.Exit(code)
}

func handleSupervise(args []string) {
	fs := flag.NewFlagSet("supervise", flag.ContinueOnError)
	repo := fs.String("repo", ".", "repository root")
	db := fs.String("db", "", "db path")
	agentName := fs.String("agent", agent.FakeName, "agent adapter name")
	sandbox := fs.Bool("sandbox", false, "run launched agents in the Agentbox sandbox")
	parseFlags(fs, args)
	if len(fs.Args()) < 1 {
		fmt.Fprintln(os.Stderr, "supervise requires task id")
		os.Exit(contract.ExitUsage)
	}
	taskID := fs.Args()[0]

	abs, _ := filepath.Abs(*repo)
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		abs = r
	}
	svc, st, err := buildService(abs, *db, "", *agentName, *sandbox)
	if err != nil {
		fail(err)
	}
	defer st.Close()
	if err := svc.Supervise(context.Background(), taskID); err != nil {
		fail(err)
	}
}

// hasJSONFlag reports whether args ask for JSON output. It is read before flag
// parsing succeeds so a usage error can still write a JSON error envelope, and
// before --json is seen when it appears after the bad flag.
func hasJSONFlag(args []string) bool {
	for _, arg := range args {
		switch arg {
		case "--json", "-json", "--json=true", "-json=true":
			return true
		}
	}
	return false
}

// parseFlags parses command flags. Usage errors become invalid-input failures,
// which write the --json error envelope when JSON output was requested and
// still explain the problem on stderr; -h keeps its usual success exit.
func parseFlags(fs *flag.FlagSet, args []string) {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(contract.ExitOK)
		}
		failWithJSON(contract.Wrap(contract.ErrInvalidInput, "%v", err), hasJSONFlag(args))
	}
}

func fail(err error) {
	failWithJSON(err, false)
}

// failWithJSON reports a failure with the CLI's usual stderr message and exit
// code, and first writes the machine-readable error envelope to stdout when
// the command was run with --json.
func failWithJSON(err error, jsonOut bool) {
	if jsonOut {
		printJSON(contract.ErrorEnvelopeFor(err))
	}
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(contract.ExitCodeFor(err))
}

// failWithJSONLine is failWithJSON for the NDJSON events stream: the error
// envelope is one compact line so a reader parsing objects line by line can
// consume it like any other record.
func failWithJSONLine(err error, jsonOut bool) {
	if jsonOut {
		b, marshalErr := json.Marshal(contract.ErrorEnvelopeFor(err))
		if marshalErr != nil {
			b, _ = json.Marshal(contract.Envelope{OK: false, Error: err.Error(), Code: contract.CodeInternal})
		}
		fmt.Println(string(b))
	}
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(contract.ExitCodeFor(err))
}

func printJSON(v any) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(contract.ExitError)
	}
	fmt.Println(string(b))
}

// ensure exec import used
var _ = exec.Command

// avoid unused import sql
var _ = sql.Open
