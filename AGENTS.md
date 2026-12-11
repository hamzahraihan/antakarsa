# AGENTS.md

Antakarsa gives every AI coding task its own git worktree and branch, and brings the result back safely. It does not care which agent or orchestrator does the work. Claude Code, Codex, OpenCode (with or without oh-my-openagent), native omo, oh-my-pi, Pi and others all work inside a workspace that Antakarsa creates, guards and merges. Other agents drive it through an MCP server, plus thin plugins and skills. It has no UI of its own. The core is Go; the host-agent plugins are TypeScript. Read this before changing anything. Build order, and the checks that must pass before a host or behaviour is claimed as supported, are in ROADMAP.md.

Detail that only some tasks need lives behind pointers in `docs/` (`host-matrix.md`, `agents/adapters.md`, `agentbox-contract.md`, `development.md`); this file keeps the layout, the workspace-mode and contract invariants, and the hard safety rules that apply to every change. Review-time judgement rules live in `CODING_STANDARDS.md`, read at review rather than during implementation.

## The idea

A user tells their agent something like "use antakarsa, ulw add auth". The agent calls our tools, Antakarsa creates a worktree and branch, and the work happens there, orchestrator and all. When it is done, the agent reviews the diff, checks conflicts and merges, with confirmation.

- **Antakarsa owns the workspace, not the work.** Orchestrators (oh-my-openagent, oh-my-pi `task`, Claude Code subagents, anything else) are opaque to us. The core contains no code for a specific orchestrator or agent. Their names appear only in adapters, shipped agent definitions, docs and tests, never in core logic.
- **Prompts are passed through verbatim.** Orchestrator keywords such as `ulw` are never parsed, stripped or rewritten. There is no natural-language parsing in Antakarsa.
- **Two ways to work in a workspace** (see "Workspace modes"): `launch`, where Antakarsa starts an agent session inside the worktree, and `attach`, where the host's own session moves into it. `launch` works for every agent. `attach` is a per-host optimisation that is only enabled once it is verified.

## Layout

```
cmd/antakarsa/        entry point only: the CLI and the `antakarsa mcp` stdio MCP server
internal/             all logic, as Go packages: git, worktree, task, store, agent, runner, mcp, contract
packages/             TypeScript shims and host bindings: opencode-v2-plugin (OpenCode v2 only), pi-plugin
claude-plugin/        markdown + JSON config (skills, MCP registration, hooks), no code
skills/               SKILL.md files that teach host agents when and how to call our tools
agents/               data files: generic agent definitions and sandbox profiles (see "Agents as data and sandbox profiles")
schemas/              JSON Schema for MCP tools and --json output: the source of truth
docs/                 mcp-tools.md, json-schema.md, host-matrix.md, development.md
```

Hosts without a plugin system (for example Codex, until a binding is verified) get skills and docs only. Add a package or config directory for a host only when its binding is verified.

## Checks

`.github/workflows/ci.yml` and the `package.json` scripts are the source of truth for the exact commands; `docs/development.md` lists them for local use. Before reporting a task done, run every check that covers the files you changed: Go changes need build, vet, staticcheck, gofmt and the tests, with `-race` whenever you touched concurrent or process-handling code; changes to `packages/` need typecheck, lint and tests. Release binaries are built with `CGO_ENABLED=0`.

## Workspace modes

`create_task` takes a `mode`. Both modes create the worktree and branch, record the task in SQLite, and return immediately with the task ID, `worktree_path`, `branch`, `repo_root` and `mode`.

- **`launch` (default, the universal baseline).** Antakarsa starts an agent through its adapter and the `Runner`, in headless mode, with its working directory set to the worktree. The prompt goes in verbatim. This works for every agent that has a headless mode, so every host can use it, including with an orchestrator: the launched session loads the user's agent configuration, so the agent's own plugins and subagents work inside the worktree (for opencode, the working directory is verified; see `docs/host-matrix.md`). `launch` can start the same agent as the host or a different one.
- **`attach`.** Antakarsa launches nothing. The task gets status `attached`, and the host session works in the worktree through its host binding (see below). The user's original prompt, `ulw` included, simply continues in the moved session. An attached task has no process that Antakarsa supervises, so it has no timeout and no PID. It stays listed by `list_tasks` until it is merged or killed.
- **Fallback rule.** If the host's binding does not support `attach` (or the host is not known), skills must use `launch`. A host agent never fakes `attach` by editing files in the worktree with absolute paths and nothing else.
- `get_status`, `get_diff`, `check_conflicts`, `merge_task` and `kill_task` behave the same in both modes. `wait` only has something to wait for in `launch` mode.
- Safety differs by mode, and docs must not blur it (see the safety rules): in `launch` Antakarsa controls the process and sandbox; in `attach` it does not. Only `launch` can be sandboxed, so when the user asks for a sandbox, skills must use `launch`.

## Worktree location

- **Default path: `.ak/worktree-{name}`, inside the project directory** (the repo root). `{name}` is the issue or session name the caller gave. Both modes use the same location.
- `{name}` is validated and slugged before use: no path separators, no leading dashes, no `.` or `..`, only characters that are safe on every supported platform. If the slug already exists, add a numeric suffix. Never use the raw name as a path.
- **`.ak/` is added to the project's `.gitignore` automatically** the first time Antakarsa creates a worktree there. Rules:
  - Check first with `git check-ignore`, through the `git` module. If `.ak/` is already ignored by any rule, do nothing.
  - Otherwise append one `.ak/` line to the repo-root `.gitignore`, creating the file if it does not exist. Append only: never rewrite, reorder or delete existing lines, and keep the file's line endings.
  - Antakarsa never stages or commits this change. It is an uncommitted edit to the user's main working tree, so say so in the `create_task` result and in the docs, and never treat it as a task change.
  - If `.gitignore` cannot be written, continue without it and report a warning. Do not fail the task, and do not fall back to editing any other tracked file.
- The location can be overridden by an explicit config value. A path outside the project directory is allowed only through that override, and Antakarsa then does not touch `.gitignore`.
- A host binding may request a different root when its host only accepts worktrees in its own directory (see `docs/host-matrix.md`). Such a root is also checked for being ignored, and handled by the same rules.
- Worktree paths are always built with `path/filepath`, resolved with symlinks evaluated (`filepath.EvalSymlinks`), and checked to be inside the chosen root (`filepath.Rel`) before any create, delete or merge operation.

## Host bindings

A **host binding** is the host-specific code that makes a host session work inside a workspace and keeps it from writing outside it. It lives in the host's shim or plugin config.

- A binding may only apply what the core gave it: switch or map the working directory to `worktree_path`, install write guards for the main tree where the host supports them, and register hooks. It makes no decisions and interprets no results. Where to work, what is allowed and whether a merge may happen are decided in the core.
- Mapping paths is allowed in a binding only as a plain prefix mapping from `repo_root` to `worktree_path`, with the paths taken from the core's result. Anything more goes in the core.
- **Subagent inheritance must be verified per host.** A bound session's subagents (oh-my-openagent background agents, omp `task`, Claude Code subagents) must work in the same worktree, or be blocked from writing to the main tree. If that cannot be guaranteed, the host is `launch` only.
- A host may only enter worktrees in a location it accepts. The worktree location is chosen by the core (see "Worktree location"), and a binding may ask for a host-specific root when its host requires one.
- Hosts that only offer a user-typed slash command for changing directory cannot `attach`, because the agent cannot run it. They stay `launch` only, and the skill may tell the user the command to run if they want to follow along.

Candidate mechanisms and verified status per host live in `docs/host-matrix.md` ("Candidate attach mechanisms" and the status table). **Nothing there is verified until a test or a documented manual check proves it** — record results there and do not claim support before then.

## OpenCode v2

OpenCode v2 is the only supported version, and the worked example / first target (opencode is the host used day to day, while the core stays general; Phase 0 results are in `docs/host-matrix.md`). There is exactly one plugin package (`packages/opencode-v2-plugin`) and one adapter file (`internal/agent/opencode.go`); the v1 plugin and adapter were removed with the plan change.

- **Only OpenCode v2 is in scope.** Write and test the plugin and the adapter against the v2 plugin API and the v2 headless CLI only. **Do not build v1 support as a side effect:** no v1 code paths, feature flags or compatibility branches inside `opencode-v2-plugin` or the OpenCode adapter.
- **Detect the version and fail clearly.** The adapter's `detect` reports the installed OpenCode version; the plugin checks the host's major version at startup and refuses anything but v2 with a message naming the detected version. `antakarsa doctor` shows the same information. Core code must not branch on the OpenCode version. Cover the check with a test for v2 (accepted) and any other major (refused).
- Docs and skills must say "OpenCode v2" wherever they mention OpenCode support.

## Orchestrators

Host agents may bring their own orchestration (oh-my-openagent/OmO, oh-my-pi `task`, Claude Code subagents, others). Antakarsa touches them in two ways only: as a **host** (it calls our MCP tools) and as a **child** (we launch it headless). Any tool that can call MCP tools can be a host, and any tool with a headless mode can be a child; do not add special cases for a specific orchestrator in the core. Host-side rules are in `docs/agents/adapters.md` ("Orchestrators calling Antakarsa as host"); child-side completion, plugin and cost rules are in the same file ("Completion, timeouts and blocked actions", "Host plugins and subagents"). Invariants that stay here:

- A child runs as the user normally runs the agent (default `agent_plugins: inherit`; per-task `none` runs without host plugins — how to turn plugins off is adapter flag knowledge, and an adapter that cannot must say so in `detect`/`doctor` and reject the config clearly).
- A child must never load Antakarsa's own MCP server, whatever plugins or global config it loads. `ANTAKARSA_DEPTH` stays the guard.
- A child's own subagents multiply cost and do not count against our concurrency cap; the core counts one task as one agent process. Docs must say so.
- Antakarsa owns the worktree and, in `launch` mode, the commit. Never make `.git` metadata writable to make a plugin work. The adapter decides completion from the process exit and our `AgentEvent` stream, and every task has a timeout and a hang path.

## Agents as data and sandbox profiles

- Besides the built-in adapters, a `generic` adapter is configured by a data file in `agents/`: the argv template, prompt delivery (argument or stdin, always verbatim), completion (process exit by default), and an optional mapping from JSON lines to `AgentEvent`. A user can add any headless CLI agent or orchestrator without touching Go code; built-in adapters are code only where an agent's event format needs it. Fields and examples: `docs/agents/adapters.md`, "The generic adapter (no Go change)".
- Every agent has a **sandbox profile**, also data: read-only paths (auth file, config, the repo's common git directory), writable paths (the agent's own state, cache and memory directories), environment variables to pass, and network hosts. Only the `Agentbox` runner enforces it; the `Direct` runner ignores it; `Agentbox` refuses to start an agent that has no profile.
- A profile never makes the home directory, the main working tree, or git hooks and config writable. Credentials are mounted read-only, one file at a time, and network egress is limited to the hosts the profile names. Each adapter documents how it decides completion and what happens when the child tries something the sandbox blocks, so a blocked action cannot trap the agent in a retry loop. Profile mechanics: `docs/agents/adapters.md` and `docs/agentbox-contract.md`.

## Architecture rules

- **All logic lives in the Go packages under `internal/`.** `cmd/antakarsa` (the CLI and the `antakarsa mcp` server) is a thin front-end over them. TypeScript shims and skills contain no logic beyond what "Host bindings" allows.
- There is no TUI and no natural-language parsing. The host agent interprets the user's request and calls our tools with structured arguments.
- MCP tools: `create_task`, `list_tasks`, `get_status`, `wait`, `get_diff`, `check_conflicts`, `merge_task`, `kill_task`. Task logs are MCP resources.
- **Tool calls never block on agent work.** `create_task` returns a task ID immediately, in both modes. `wait` takes a timeout and returns when any listed task finishes or the timeout is reached.
- Agents are integrated through the abstract `Agent` interface (`detect`, `build_command`, `parse_event`, `resume`, `sandbox_profile`). Core code only sees our own `AgentEvent` type, never agent-specific output. Each built-in adapter (Claude Code, Gemini CLI, native omo, OpenCode v2) is one file, driven in its headless mode, and any other agent (for example Codex, oh-my-pi/Pi or Copilot CLI) uses the `generic` adapter. Agent flags change between releases, so keep all flag knowledge inside the adapter or its data file and cover it with a test.
- A `Runner` interface decides how the agent process starts: `Direct`, or `Agentbox` (wraps the command in an agentbox sandbox confined to the task's worktree and the agent's sandbox profile). Core code must not assume which runner is in use. `attach` mode has no runner.
- State is persisted in SQLite. The database is the source of truth for tasks, mode, PIDs, session IDs and status (`attached` is a status). Do not keep task state only in memory.
- Git operations go through the `git` module, which shells out to the `git` binary with argv arrays. Nowhere else may run git.
- Every CLI command supports `--json`.
- When running as `antakarsa mcp`, stdout carries the MCP protocol and nothing else. Logs go to stderr.

## The contract (schemas, versions, shims)

- `schemas/` is the single source of truth for MCP tool arguments and `--json` output. The Go side validates against it; TypeScript types are generated from it (`npm run gen-types`). Never hand-write a type that duplicates a schema.
- **A change to a tool, argument or output must update, in the same change:** `schemas/`, `docs/mcp-tools.md`, the tables at the bottom of each `skills/*/SKILL.md`, and the contract version. This includes `mode`, the `attached` status and the `agent_plugins` value.
- The binary and every package share one release version. `antakarsa --version --json` also reports the contract version. Shims declare the contract versions they support, check at startup, and fail with a clear message on a mismatch.
- A shim may only: locate the binary, register the MCP server (command `antakarsa`, argument `mcp`), check versions (the contract version and, for host plugins, the host agent's supported version, such as OpenCode v2), apply a host binding, and pass data through. If you are about to add decision-making or result interpretation to a shim, put it in the core instead.
- Binary lookup order: `ANTAKARSA_BIN`, then the bundled platform package, then `PATH`. `antakarsa doctor` prints the chosen binary, versions, git version, and detected agents with their versions and which modes each supports.
- Supported setups for now: Linux, macOS, or everything inside WSL2 (agent, plugin, binary and repo in the same environment). Detect cross-boundary setups, such as Windows Node with a WSL repo, and refuse with a clear message.

## Hard safety rules

- **Never delete a worktree or branch that has uncommitted changes or unmerged commits** unless the caller passed an explicit force flag. Check first, every time. An `attached` worktree may be a live session's working directory, so removing one always needs the force flag.
- Never run `checkout`, `reset`, `clean` or `stash` in the user's main working tree as a side effect of task operations. The one allowed main-tree write is opt-in: only when `merge_task` receives `refresh_base: true` may it fast-forward the checked-out base branch, after the gate produces a clean merge commit, so its ref, index and files move together. It never forces that fast-forward; when git refuses because local changes would be overwritten, it advances the ref only and returns a warning naming the stale checkout. Without `refresh_base`, merging never touches a working tree. Every other operation works on the task's worktree.
- **In `launch` mode, agents do not commit by default.** The agent edits files; Antakarsa stages and commits from outside the agent's sandbox after its checks pass. Never make `.git` hooks or config writable to a launched agent.
- **Git in a sandboxed launch.** The worktree is writable. The repo's common git directory is readable but not writable, so `status`, `diff` and `log` work, while commits, branch changes and edits to hooks or config are blocked. Antakarsa commits from outside the sandbox.
- **In `attach` mode, Antakarsa cannot confine the host.** The host session may commit, change git config or write outside the worktree. Do not describe `attach` as sandboxed, and never offer it when the user asks for a sandbox. Rely on what we can enforce: host write guards where a binding supports them, and the merge gate. `merge_task` treats every commit on a task branch as untrusted. It runs the same checks, requires the diff against the base branch to be reviewable through `get_diff`, and refuses when checks fail.
- **Treat all inputs as untrusted:** MCP tool arguments, issue text, agent output and logs. Validate worktree names and task titles (no path separators, no leading dashes). Never build shell strings: no `sh -c` or `bash -c`. Spawn with `os/exec` and an argv slice.
- **Recursion and cost guards:** enforce a global concurrency cap and a per-session task limit in the core. The default cap is low (2). Launched agents must not load Antakarsa's own MCP server; set `ANTAKARSA_DEPTH` in their environment and refuse to create tasks when it is above zero.
- `merge_task`, `kill_task` and worktree removal are destructive. Require an explicit confirmation argument for calls that arrive over MCP, and refuse when checks fail.
- Do not pass permission-bypass flags to agents by default. Permission mode is an explicit per-task config value.
- Keep MCP server startup fast. The server answers the MCP handshake before any other initialisation, and its startup time is measured in tests. Some agents wait for MCP servers to load before their first turn in headless mode, and at least one has been reported to drop servers that connect slowly.
- Release downloads must be published with SHA-256 checksums, and anything fetched at install time must be verified against them.

## Go, testing and TypeScript rules

Full rules: `docs/development.md`. Non-negotiables: new behaviour needs a test and bug fixes a regression test that fails without the fix; tests never call real agents, real models or the network, and never touch the real repo or the user's home directory (use `t.TempDir()` repos, the fake agent and the fake host).

## Working style

- Make small, focused changes. One task, one branch, one concern.
- **One session, one worktree.** A session doing multi-step work runs in its own `.ak/worktree-*` checkout, and a branch another session may have committed to is never reset or force-updated.
- If a task conflicts with these rules, stop and say so instead of working around them. Examples: OpenCode v1 support inside the v2 plugin, orchestrator-specific or agent-specific logic in the core, or claiming a host supports `attach` before it is verified.
- Do not refactor unrelated code, rename public items, or add dependencies without stating the reason in the commit message.
- Do not edit this file unless the task is to edit it.

## Agent skills

### Issue tracker

Issues and specs for this repo live in GitHub Issues (`hamzahraihan/antakarsa`), managed with the `gh` CLI. See `docs/agents/issue-tracker.md`.

### Triage labels

The five canonical triage roles map to `needs-triage`, `needs-info`, `ready-for-agent`, `ready-for-human`, and `wontfix`. See `docs/agents/triage-labels.md`.

### Domain docs

Single-context repo: `docs/adr/` for decisions; a root `GLOSSARY.md` is created lazily by `/domain-modeling` when terms are resolved — none exists yet, and its absence is not a gap to flag. See `docs/agents/domain.md`.
