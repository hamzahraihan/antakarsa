package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"strconv"
	"strings"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/agent"
	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/doctor"
	"github.com/hamzahraihan/antakarsa/internal/git"
	"github.com/hamzahraihan/antakarsa/internal/mcp"
	"github.com/hamzahraihan/antakarsa/internal/runner"
	"github.com/hamzahraihan/antakarsa/internal/store"
	"github.com/hamzahraihan/antakarsa/internal/task"
	"github.com/hamzahraihan/antakarsa/internal/worktree"
)

const defaultDBName = "antakarsa.db"

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(contract.ExitUsage)
	}
	switch os.Args[1] {
	case "--version":
		handleVersion(os.Args[2:])
	case "version":
		handleVersion(os.Args[2:])
	case "doctor":
		handleDoctor(os.Args[2:])
	case "mcp":
		handleMCP(os.Args[2:])
	case "create-task":
		handleCreateTask(os.Args[2:])
	case "list-tasks":
		handleListTasks(os.Args[2:])
	case "get-status":
		handleGetStatus(os.Args[2:])
	case "wait":
		handleWait(os.Args[2:])
	case "get-diff":
		handleGetDiff(os.Args[2:])
	case "check-conflicts":
		handleCheckConflicts(os.Args[2:])
	case "merge-task":
		handleMergeTask(os.Args[2:])
	case "kill-task":
		handleKillTask(os.Args[2:])
	case "__fake-agent":
		handleFakeAgent(os.Args[2:])
	case "__supervise":
		handleSupervise(os.Args[2:])
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", os.Args[1])
		usage()
		os.Exit(contract.ExitUsage)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: antakarsa <command> [flags]")
	fmt.Fprintln(os.Stderr, "commands: create-task list-tasks get-status wait get-diff check-conflicts merge-task kill-task doctor mcp version")
}

func handleVersion(args []string) {
	fs := flag.NewFlagSet("version", flag.ExitOnError)
	jsonOut := fs.Bool("json", false, "emit JSON")
	_ = fs.Parse(args)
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
	fs := flag.NewFlagSet("doctor", flag.ExitOnError)
	jsonOut := fs.Bool("json", false, "emit JSON")
	repo := fs.String("repo", ".", "repository root")
	_ = fs.Parse(args)

	report := doctor.Collect(context.Background(), *repo, nil)
	if report.CrossBoundary {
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

// lazyMCPHandler initialises the core only on the first tool or resource call,
// so the MCP handshake is answered before any database or git work begins.
type lazyMCPHandler struct {
	repo    string
	session string
	agent   string
	inner   mcp.MethodHandler
	wired   *wired
}

func (l *lazyMCPHandler) Handle(ctx context.Context, method string, params json.RawMessage) (any, *mcp.Error) {
	if l.inner == nil {
		w, err := wire(l.repo, l.session, l.agent)
		if err != nil {
			return nil, &mcp.Error{Code: -32603, Message: err.Error()}
		}
		l.wired = w
		l.inner = mcp.NewHandler(w.service)
	}
	return l.inner.Handle(ctx, method, params)
}

func (l *lazyMCPHandler) Close() {
	if l.wired != nil && l.wired.store != nil {
		_ = l.wired.store.Close()
	}
}

func handleMCP(args []string) {
	fs := flag.NewFlagSet("mcp", flag.ExitOnError)
	repo := fs.String("repo", ".", "repository root")
	session := fs.String("session", "", "session id")
	agentName := fs.String("agent", "", "agent adapter name (default fake, or ANTAKARSA_AGENT)")
	_ = fs.Parse(args)

	h := &lazyMCPHandler{repo: *repo, session: *session, agent: *agentName}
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

func wire(repoRoot string, sessionID string, agentName string) (*wired, error) {
	abs, err := filepath.Abs(repoRoot)
	if err != nil {
		return nil, err
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		abs = r
	}
	dbDir := filepath.Join(abs, worktree.DefaultRoot)
	if err := os.MkdirAll(dbDir, 0o755); err != nil {
		return nil, err
	}
	dbPath := filepath.Join(dbDir, defaultDBName)
	svc, st, err := buildService(abs, dbPath, sessionID, agentName)
	if err != nil {
		return nil, err
	}
	return &wired{repoRoot: abs, store: st, git: git.New(abs), service: svc, dbPath: dbPath}, nil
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

// selectAgent resolves the adapter for one command: the explicit name, then
// ANTAKARSA_AGENT, then the fake agent. Built-in and definition-file adapters
// share one registry, so a data file never shadows a built-in.
func selectAgent(repoRoot, name string) (agent.Agent, error) {
	if strings.TrimSpace(name) == "" {
		name = strings.TrimSpace(os.Getenv("ANTAKARSA_AGENT"))
	}
	return lookupAgent(repoRoot, name)
}

// buildService resolves the agent and wires the core around one database.
func buildService(repoRoot, dbPath, sessionID, agentName string) (*task.Service, *store.Store, error) {
	st, err := store.Open(context.Background(), dbPath)
	if err != nil {
		return nil, nil, err
	}
	g := git.New(repoRoot)
	a, err := selectAgent(repoRoot, agentName)
	if err != nil {
		_ = st.Close()
		return nil, nil, err
	}

	maxConc := 2
	if v := os.Getenv("ANTAKARSA_MAX_CONCURRENT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			maxConc = n
		}
	}
	svc := task.New(repoRoot, st, g, a, runner.Direct{}, task.Config{
		SessionID:     sessionID,
		MaxConcurrent: maxConc,
		ResolveAgent: func(name string) (agent.Agent, error) {
			return lookupAgent(repoRoot, name)
		},
		LaunchSupervisor: func(taskID string) error {
			return spawnSupervisor(repoRoot, dbPath, taskID, a.Name())
		},
	})
	return svc, st, nil
}

func defaultFakeScript() agent.Script {
	return agent.Script{
		Files:    []agent.FileOp{{Path: "result.txt", Content: "done\n"}},
		ExitCode: 0,
	}
}

func spawnSupervisor(repoRoot, dbPath, taskID, agentName string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, "__supervise", "--repo", repoRoot, "--db", dbPath, "--agent", agentName, taskID)
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func handleCreateTask(args []string) {
	fs := flag.NewFlagSet("create-task", flag.ExitOnError)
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
	jsonOut := fs.Bool("json", false, "emit JSON")
	_ = fs.Parse(args)

	w, err := wire(*repo, *session, *agentName)
	if err != nil {
		fail(err)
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
	})
	if err != nil {
		fail(err)
	}
	if *jsonOut {
		printJSON(res)
	} else {
		fmt.Printf("created %s (%s) %s\n", res.TaskID, res.Mode, res.WorktreePath)
	}
}

func handleListTasks(args []string) {
	fs := flag.NewFlagSet("list-tasks", flag.ExitOnError)
	repo := fs.String("repo", ".", "repository root")
	status := fs.String("status", "", "filter by status")
	jsonOut := fs.Bool("json", false, "emit JSON")
	_ = fs.Parse(args)
	w, err := wire(*repo, "", agent.FakeName)
	if err != nil {
		fail(err)
	}
	defer w.store.Close()
	res, err := w.service.List(context.Background(), *status)
	if err != nil {
		fail(err)
	}
	if *jsonOut {
		printJSON(res)
	} else {
		for _, t := range res.Tasks {
			fmt.Printf("%s %s %s %s\n", t.TaskID, t.Status, t.Branch, t.WorktreePath)
		}
	}
}

func handleGetStatus(args []string) {
	fs := flag.NewFlagSet("get-status", flag.ExitOnError)
	repo := fs.String("repo", ".", "repository root")
	id := fs.String("task-id", "", "task id")
	jsonOut := fs.Bool("json", false, "emit JSON")
	_ = fs.Parse(args)
	w, err := wire(*repo, "", agent.FakeName)
	if err != nil {
		fail(err)
	}
	defer w.store.Close()
	res, err := w.service.Status(context.Background(), *id)
	if err != nil {
		fail(err)
	}
	if *jsonOut {
		printJSON(res)
	} else {
		fmt.Printf("%s %s %s\n", res.TaskID, res.Status, res.Outcome)
	}
}

func handleWait(args []string) {
	fs := flag.NewFlagSet("wait", flag.ExitOnError)
	repo := fs.String("repo", ".", "repository root")
	ids := fs.String("task-ids", "", "comma-separated task ids")
	timeout := fs.Float64("timeout", 60, "timeout in seconds")
	jsonOut := fs.Bool("json", false, "emit JSON")
	_ = fs.Parse(args)
	w, err := wire(*repo, "", agent.FakeName)
	if err != nil {
		fail(err)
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
		fail(err)
	}
	if *jsonOut {
		printJSON(res)
	} else {
		fmt.Printf("%s finished=%v pending=%v\n", res.Outcome, res.Finished, res.Pending)
	}
}

func handleGetDiff(args []string) {
	fs := flag.NewFlagSet("get-diff", flag.ExitOnError)
	repo := fs.String("repo", ".", "repository root")
	id := fs.String("task-id", "", "task id")
	stat := fs.Bool("stat", false, "include stat")
	jsonOut := fs.Bool("json", false, "emit JSON")
	_ = fs.Parse(args)
	w, err := wire(*repo, "", agent.FakeName)
	if err != nil {
		fail(err)
	}
	defer w.store.Close()
	res, err := w.service.Diff(context.Background(), contract.GetDiffArgs{TaskID: *id, Stat: *stat})
	if err != nil {
		fail(err)
	}
	if *jsonOut {
		printJSON(res)
	} else {
		fmt.Print(res.Diff)
	}
}

func handleCheckConflicts(args []string) {
	fs := flag.NewFlagSet("check-conflicts", flag.ExitOnError)
	repo := fs.String("repo", ".", "repository root")
	id := fs.String("task-id", "", "task id")
	jsonOut := fs.Bool("json", false, "emit JSON")
	_ = fs.Parse(args)
	w, err := wire(*repo, "", agent.FakeName)
	if err != nil {
		fail(err)
	}
	defer w.store.Close()
	res, err := w.service.CheckConflicts(context.Background(), *id)
	if err != nil {
		fail(err)
	}
	if *jsonOut {
		printJSON(res)
	} else {
		fmt.Printf("conflicted=%v %v\n", res.Conflicted, res.Conflicts)
	}
}

func handleMergeTask(args []string) {
	fs := flag.NewFlagSet("merge-task", flag.ExitOnError)
	repo := fs.String("repo", ".", "repository root")
	id := fs.String("task-id", "", "task id")
	confirm := fs.Bool("confirm", false, "confirm merge")
	refreshBase := fs.Bool("refresh-base", false, "fast-forward a checked-out base branch")
	jsonOut := fs.Bool("json", false, "emit JSON")
	_ = fs.Parse(args)
	w, err := wire(*repo, "", agent.FakeName)
	if err != nil {
		fail(err)
	}
	defer w.store.Close()
	res, err := w.service.Merge(context.Background(), contract.MergeTaskArgs{TaskID: *id, Confirm: *confirm, RefreshBase: *refreshBase})
	if err != nil {
		fail(err)
	}
	if *jsonOut {
		printJSON(res)
	} else {
		fmt.Printf("merged=%v commit=%s\n", res.Merged, res.Commit)
	}
}

func handleKillTask(args []string) {
	fs := flag.NewFlagSet("kill-task", flag.ExitOnError)
	repo := fs.String("repo", ".", "repository root")
	id := fs.String("task-id", "", "task id")
	confirm := fs.Bool("confirm", false, "confirm kill")
	force := fs.Bool("force", false, "force removal")
	jsonOut := fs.Bool("json", false, "emit JSON")
	_ = fs.Parse(args)
	w, err := wire(*repo, "", agent.FakeName)
	if err != nil {
		fail(err)
	}
	defer w.store.Close()
	res, err := w.service.Kill(context.Background(), contract.KillTaskArgs{TaskID: *id, Confirm: *confirm, Force: *force})
	if err != nil {
		fail(err)
	}
	if *jsonOut {
		printJSON(res)
	} else {
		fmt.Printf("removed=%v status=%s\n", res.Removed, res.Status)
	}
}

func handleFakeAgent(args []string) {
	fs := flag.NewFlagSet("fake-agent", flag.ExitOnError)
	script := fs.String("script", "", "script path")
	workdir := fs.String("workdir", "", "working directory")
	_ = fs.Parse(args)
	wd := *workdir
	if wd == "" {
		wd, _ = os.Getwd()
	}
	code := agent.RunScriptFile(*script, wd, os.Stdout, os.Stderr)
	os.Exit(code)
}

func handleSupervise(args []string) {
	fs := flag.NewFlagSet("supervise", flag.ExitOnError)
	repo := fs.String("repo", ".", "repository root")
	db := fs.String("db", "", "db path")
	agentName := fs.String("agent", agent.FakeName, "agent adapter name")
	_ = fs.Parse(args)
	if len(fs.Args()) < 1 {
		fmt.Fprintln(os.Stderr, "supervise requires task id")
		os.Exit(contract.ExitUsage)
	}
	taskID := fs.Args()[0]

	abs, _ := filepath.Abs(*repo)
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		abs = r
	}
	svc, st, err := buildService(abs, *db, "", *agentName)
	if err != nil {
		fail(err)
	}
	defer st.Close()
	if err := svc.Supervise(context.Background(), taskID); err != nil {
		fail(err)
	}
}

func fail(err error) {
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
