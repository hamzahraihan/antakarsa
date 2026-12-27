# Antakarsa

**Git worktrees were built for humans. Antakarsa is the worktree lifecycle built for AI agents.**

One Go binary that gives every AI coding task its own git worktree and branch,
supervises the agent working inside it, and brings the result back through a
merge gate. It does not care which agent or orchestrator does the work.

- **Parallel, not serial.** Every task gets its own worktree, branch and SQLite
  record, so two agents can work one repo at once.
- **Supervised, not fire-and-forget.** The child runs headless with a timeout, a
  concurrency cap and a recursion guard, and every step is observable
  ([Task events](#task-events)).
- **A merge gate, not a blind merge.** Review the diff, check conflicts without
  touching a tree, and merge only when the gate passes
  ([Merge gate and safety](#merge-gate-and-safety)).
- **No agent lock-in.** Built-in adapters for Claude Code, Gemini CLI and
  OpenCode v2, a scripted `fake` agent, and any headless CLI through a JSON file.
- **A sandbox when you ask for one.** `--sandbox` runs the agent under
  `agentbox`, confined to the worktree. Opt-in, never a silent default
  ([Sandboxed run](#sandboxed-run-on-linux-or-wsl2)).

## The 30-second version

From a host agent that has the MCP server registered:

```text
you   › use antakarsa, add auth
host  › create_task(name="add-auth", prompt="add auth")   →  t_7be27… · .ak/worktree-add-auth · ak/add-auth
        wait → get_diff → check_conflicts → merge_task(confirm)
```

From a shell, with the scripted `fake` agent (no tokens, no network):

```bash
ANTAKARSA_MAX_CONCURRENT=3 ./antakarsa create-task --name alpha --prompt "change alpha" --json
./antakarsa wait --task-ids <id> --timeout 60 --json
./antakarsa get-diff --task-id <id> --stat --json
./antakarsa merge-task --task-id <id> --confirm --json
```

The full replay is in [docs/demo.md](docs/demo.md).

## The problem

**A worktree is a directory. An agent task is a process.**

`git worktree add` gives you a second checkout and nothing else: no process to
supervise, no record of what happened, no gate before the merge. Running AI
agents on top of it means doing all of this by hand:

- Picking paths and branch names, then remembering which worktree is which.
- Launching the agent, waiting for it, and polling its output yourself.
- Having no record of whether it crashed, timed out, was killed, or what it cost.
- Merging blind, then discovering the conflict in your own working tree.
- Force-deleting a worktree and losing work you meant to keep.
- Relearning each agent's flags, exit codes and event format.
- Hoping the agent does not write to your main tree, your `.git` or your
  credentials.

Antakarsa is that missing lifecycle layer: create, supervise, observe, review,
gate, merge, clean up.

## Traditional `git worktree` vs Antakarsa

| | `git worktree` alone | Antakarsa |
|---|---|---|
| **Setup** | You choose the path and branch, and clean up later | `create-task` slugs the name, creates `.ak/worktree-{name}` and branch `ak/{name}`, records it in SQLite, and appends `.ak/` to `.gitignore` |
| **Launching the agent** | `cd` in and start it yourself, with each agent's own flags | The supervisor launches the adapter headless in the worktree; the prompt is passed verbatim |
| **Tracking state** | Scrollback and memory | SQLite status and outcome (`clean_exit`, `nonzero_exit`, `crashed`, `timed_out`, `killed`), exit code, tokens/cost when the adapter reports them |
| **Parallelism** | As many as you can juggle | Per-task isolation, concurrency cap (default 2), recursion guard |
| **Review and conflict check** | `git diff` by hand; merge and find out | `get-diff` against the base; `check-conflicts` via `git merge-tree`, touching nothing |
| **Merging** | `git merge`, conflicts land in your tree | `merge-task --confirm` after the gate; `--refresh-base` only when asked |
| **Cleanup safety** | `git worktree remove --force` and hope | `kill-task` refuses a dirty, unmerged or attached worktree without `--force`, and reports worktree and branch removal separately |
| **Any-agent support** | Whatever you type | Built-in adapters plus a generic data-file adapter |
| **Sandboxing** | None | Opt-in `agentbox` sandbox (`--sandbox`) |
| **Host / MCP integration** | None | Stdio MCP server with 10 tools, an OpenCode v2 plugin and host skills |

## How it works

1. **Create.** `create-task` (or MCP `create_task`) makes the worktree, branch
   and a SQLite row, then returns immediately with the task ID, path, branch,
   mode and status.
2. **Launch.** A detached supervisor starts the chosen adapter headless with
   its working directory set to the worktree. The prompt goes in byte for byte:
   Orchestrator keywords are never parsed or stripped.
3. **Observe.** `wait` returns when any listed task finishes (the only call
   that blocks on agent work); `events`, `get-status` and task logs (MCP
   resource `antakarsa://task/<task_id>/log`) report what happened
   ([Task events](#task-events)).
4. **Commit.** On a clean exit, Antakarsa stages and commits the agent's
   changes on the task branch from outside the agent process.
5. **Review.** `get-diff` shows the diff against the base branch.
   `check-conflicts` asks `git merge-tree` whether it would merge cleanly,
   without changing any working tree.
6. **Gate.** `merge-task --confirm` merges only through the gate
   ([Merge gate and safety](#merge-gate-and-safety)).
7. **Clean up or continue.** `kill-task --confirm` stops and removes a task
   (`--force` for dirty, unmerged or attached work). `resume-task` continues a
   finished session in the same worktree.

```text
 create-task ─▶ .ak/worktree-{name} · ak/{name} · SQLite row
      ▼
 supervisor ─▶ agent (headless, prompt verbatim, timeout, cap, depth guard)
      ├─ wait / events / get-status / log
      ▼
 get-diff ─▶ check-conflicts ─▶ merge-task --confirm [--refresh-base]
      └─ kill-task --confirm [--force] · resume-task
```

### Two modes: `launch` and `attach`

- **`launch`** (default) is the universal baseline: Antakarsa starts the agent,
  supervises the process, owns the commit and is the only mode that can be
  sandboxed.
- **`attach`** starts nothing. It records a task while the host session works
  in the worktree itself: status `attached`, no process, PID or timeout, and
  removal always needs `--force` because it may be a live session's directory.
  Antakarsa cannot confine a host it did not start, so `attach` is **never**
  sandboxed.

`attach` is **unverified for every host** today: a host write guard has to stop
subagents and the shell tool, and no observed guard does both. Skills use
`launch` until a binding is proven. See [docs/host-matrix.md](docs/host-matrix.md).

## Features today

### Workspace lifecycle

- One worktree and branch per task: `.ak/worktree-{name}`, `ak/{name}`, recorded
  in SQLite, the source of truth for mode, PID, session ID and status. A name
  collision gets a numeric suffix by default; `create-task --on-collision fail`
  (MCP `on_collision: "fail"`) refuses with a conflict error naming the taken
  path/branch instead.
- Names are slugged and validated (no separators, `..` or leading dashes), and
  every path is resolved with symlinks evaluated and checked inside its root
  before any create, delete or merge.
- `.ak/` is appended to the project's `.gitignore` on first use as an
  uncommitted main-tree edit; `create-task` reports a `gitignore_warning` when
  that could not be done.
- `--repo` selects the repository (default `.`), and `ANTAKARSA_WORKTREE_ROOT`
  moves the worktree root when a caller wants it elsewhere.
- `resume-task` continues a recorded agent session in the same worktree and
  branch, with a new or reused timeout.

### Supervision and observability

- Detached supervisor, per-task timeout, global concurrency cap (default 2,
  `ANTAKARSA_MAX_CONCURRENT`) and a per-session task limit. `session-status`
  (and the MCP `session_status` tool) reports the active tasks and live
  reservations holding that session's slots in this repository's store, the
  configured limit and the remaining slots; a refused create or resume names
  every occupant in the structured error details.
- Recursion guard: a launched child gets `ANTAKARSA_DEPTH=1` and cannot create
  nested tasks.
- `agent_plugins` is `inherit` by default (the child loads your normal plugins)
  or `none` where the adapter supports it.
- `get-status` separates clean exit, non-zero exit, crash, timeout and kill, and
  reports exit code, reason, and tokens/cost when the adapter reports usage.
- Task logs from the CLI and as MCP resources; `events` streams lifecycle
  records as NDJSON, so a host waits on an event instead of polling
  ([Task events](#task-events)).

### Merge gate and safety

- Every commit on a task branch is treated as untrusted. Antakarsa commits
  from outside after a clean exit; launched agents do not commit by default.
- **The merge gate:** `merge-task` requires `--confirm`, a clean conflict
  check and a non-empty diff, and refuses a running task.
- Default merge moves only the base ref. `--refresh-base` fast-forwards a
  checked-out base only when safe and warns otherwise; without it, the
  checkout may stay stale.
- `kill-task` requires `--confirm` and refuses a dirty, unmerged or attached
  worktree without `--force`; the refusal is reported with the task's
  `worktree_removed: false`, `branch_deleted: false`, `removed: false` and
  `reason` in the error details.
- `antakarsa prune --json` writes the error envelope (with `details.problems`
  and the partial `details.result`) whenever an apply run finishes with refused
  or failed items and exits non-zero.
- No shell strings: children spawn through `os/exec` with an argv slice.
- Exit codes: `0` success, `1` error, `2` invalid input, `3` conflict (merge
  conflict or create-task collision), `4` failed merge checks. With `--json`, a
  failure also writes a structured error envelope (`ok`, `error`, `code`,
  `details`) to stdout while the human-readable error stays on stderr; the
  stable codes are listed in [docs/mcp-tools.md](docs/mcp-tools.md).

### Agent-agnostic by design

- Built-in adapters: `claude` (Claude Code), `gemini` (Gemini CLI) and
  `opencode` (**OpenCode v2 only**), plus the scripted `fake` agent.
- Generic adapter: drop a JSON definition into the user agents directory
  (`ANTAKARSA_AGENTS_DIR`, default `<UserConfigDir>/antakarsa/agents`) and run
  any headless CLI agent without a Go change. The repo's own `agents/` is only
  read with `ANTAKARSA_ALLOW_REPO_AGENTS=1`, because a cloned repo must not get
  to name a program to run.
- Selection: per-task `agent` > server `--agent` > `ANTAKARSA_AGENT` > `fake`.
  An unknown name fails before a worktree exists.
- `ANTAKARSA_AGENT_BIN_<NAME>` points a built-in adapter at a specific
  executable (for example `ANTAKARSA_AGENT_BIN_OPENCODE`) when `PATH` holds a
  shim or a second install.
- The core has no agent-specific logic: adapters build the command, parse
  output into Antakarsa's own event type, and report detection.

### Host integration

- `antakarsa mcp`: stdio MCP server with all ten tools (including
  `session_status`) and task-log resources.
  It answers `initialize` before the database or git (72.5, 39.8 and 45.0 ms
  measured on Windows; see [docs/host-matrix.md](docs/host-matrix.md)), so a
  headless host does not drop it.
- The OpenCode v2 plugin
  ([packages/opencode-v2-plugin](packages/opencode-v2-plugin)) registers the MCP
  server and renders task toasts and a sidebar summary from the event stream,
  observed in a real TUI.
- The Pi plugin ([packages/pi-plugin](packages/pi-plugin)) exports event-stream
  pieces (`startEventStream`, `parseEventLine`, `indicatorFor`) to render.
- Host skills: [skills/antakarsa/SKILL.md](skills/antakarsa/SKILL.md) and
  [skills/opencode/SKILL.md](skills/opencode/SKILL.md); the Claude Code plugin
  carries a copy of the canonical skill.

## Use cases

- **Race agents on one task.** Separate worktrees, compare diffs, merge the best.
- **Let an orchestrator run inside the child.** Any orchestrator keyword reaches the launched agent
  untouched, so its own skills and subagents work in the worktree.
- **Sandbox risky or untrusted work.** The agent is confined to the worktree
  while your host tree and git directory stay read-only.
- **Run long tasks in the background.** Check in through `events` or task logs.
- **Rehearse for free.** The `fake` agent runs the whole workflow, no tokens, no
  network.

## Quickstart

Prerequisites: Go, `git`, and a git repository with at least one commit.

```bash
go build -o antakarsa ./cmd/antakarsa
```

Every command supports `--json` and writes exactly one JSON document to stdout;
logs go to stderr. Then, in a scratch repo:

```bash
# Create three tasks. The default concurrency cap is 2; raise it for the demo.
ANTAKARSA_MAX_CONCURRENT=3 ./antakarsa create-task --name fix-a --prompt "do work" --json
ANTAKARSA_MAX_CONCURRENT=3 ./antakarsa create-task --name fix-b --prompt "do work" --json
ANTAKARSA_MAX_CONCURRENT=3 ./antakarsa create-task --name fix-c --prompt "do work" --json

# Wait for the launched agents, inspect their changes and merge two.
./antakarsa wait --task-ids <id1>,<id2>,<id3> --timeout 60 --json
./antakarsa list-tasks --json
./antakarsa get-diff --task-id <id1> --stat --json
./antakarsa check-conflicts --task-id <id1> --json
./antakarsa merge-task --task-id <id1> --confirm --json
./antakarsa merge-task --task-id <id2> --confirm --json

# A task that conflicts needs force before its worktree is removed.
./antakarsa check-conflicts --task-id <id3> --json
./antakarsa kill-task --task-id <id3> --confirm --force --json
```

The fake agent writes `result.txt` in its worktree; everything else is the real
CLI, worktrees, SQLite state and merge gate. The scenario is pinned by
`TestThreeTasksTwoMergesAndAConflict` and narrated in
[docs/demo.md](docs/demo.md).

Check what your machine has:

```bash
./antakarsa doctor --json
```

`doctor` reports the chosen binary and why, binary and contract versions, git
version, every detected adapter with its version and supported modes, and the
`agentbox` sandbox binary with its pinned flag check. It also reports read-only
task and worktree health for the repository under `task_health`:
`stale_attached_tasks` (attached tasks that still hold a session slot but whose
worktree is missing, whose branch is missing, or whose branch is already
merged, with task id, name, age and branch state), `orphan_worktrees` (worktree
directories under the default, configured or recorded roots that no task row
references) and `stale_registrations` (git worktree registrations whose
directory is missing; doctor reports them and never prunes them). A repository
with no task database reports no task findings and doctor never creates `.ak/`
or the database.

`prune` reclaims those findings safely. The default is a read-only dry-run
(`dry_run: true` in `--json`) that reports each candidate and whether it would
be removed, refused or skipped, changing no files, git registrations or task
rows and never creating `.ak/` or the database. `--confirm` (alias `--apply`)
performs the pruning: clean orphan worktrees are removed, unreferenced stale
registrations are pruned (a stale registration any task row references is
reported as skipped and left untouched), and stale attached tasks whose worktree
directory is already gone are moved to `killed` with a lifecycle event so their
session slots return. Dirty or unmerged orphan worktrees are refused unless
`--force` is given, and an attached task whose worktree still exists is never
touched. `--older-than <duration>` (alias `--max-age`) restricts attached-task
reclamation to tasks at least that old; the default is no age limit. Apply exits
non-zero when any item is refused or fails: with `--json` stdout is the
structured error envelope carrying `details.problems` and the partial
`details.result`; without `--json` stdout keeps the truthful per-item text
result. Both print the summary to stderr.

### Choosing a real agent

```bash
./antakarsa create-task --name add-auth --agent opencode --prompt "use antakarsa, add auth" --json
ANTAKARSA_AGENT=claude ./antakarsa create-task --name fix-bug --prompt "fix the failing test" --json
```

A per-task `--agent` wins over `ANTAKARSA_AGENT`. Built-in names are `claude`,
`gemini` and `opencode`; a data-file agent uses its JSON name. Real agents cost
real tokens. When `PATH` resolves the wrong executable, set
`ANTAKARSA_AGENT_BIN_<NAME>` to the one to run. Adapter flags and completion
rules: [docs/agents/adapters.md](docs/agents/adapters.md).

## Sandboxed run on Linux or WSL2

`--sandbox` per task, or `ANTAKARSA_SANDBOX=1` / `--sandbox` on the MCP server,
runs the agent through the `Agentbox` runner. The `Direct` runner is the
default and **is not a sandbox**: a missing, too-old or profile-less agentbox
refuses the launch rather than silently downgrading to an unsandboxed run
([docs/security.md](docs/security.md)).

`agentbox` is **not bundled**: install `agentbox` ≥ 0.5.0 separately (from the
[agentbox releases](https://github.com/hamzahraihan/agentbox/releases)) and put
it on `PATH` or point `ANTAKARSA_AGENTBOX_BIN` at it. Antakarsa drives it through
a frozen interface contract (currently v8,
[docs/agentbox-contract.md](docs/agentbox-contract.md)).

```bash
export ANTAKARSA_AGENTBOX_BIN=/path/to/agentbox        # or put agentbox >= 0.5.0 on PATH
export ANTAKARSA_SANDBOX_MEMORY_MB=1048576             # opencode/Bun needs a large RLIMIT_AS in demos
./antakarsa doctor --json   # expect agentbox.found=true, flags_ok=true, contract_version=8

./antakarsa create-task --name add-auth --agent opencode --sandbox --timeout 1200 \
  --prompt "add auth: ..." --json
./antakarsa wait --task-ids <id> --timeout 1200 --json
./antakarsa get-status --task-id <id> --json   # outcome should be clean_exit; blocked actions land in violations[]
./antakarsa get-diff --task-id <id> --json
./antakarsa check-conflicts --task-id <id> --json
./antakarsa merge-task --task-id <id> --confirm --refresh-base --json
```

Inside the sandbox:

- The **worktree is writable**; the host root, main tree and your home are
  read-only, and the common git directory is readable but not writable.
  `git status`/`diff`/`log` work; `git add`, commits, branch changes and hook or
  config edits are blocked. **Antakarsa commits from outside.**
- Each agent keeps a persistent sandbox `HOME` at
  `<worktree-root>/sandbox-home/<agent>` across runs. Extra profile writable
  directories are bound at their real paths (`--writable-path`), and read-only
  credentials are staged one file at a time, never as your whole home.
- Network egress is an allowlist taken from the agent's profile. Widen it for a
  custom provider with `ANTAKARSA_AGENTBOX_EXTRA_HOSTS=host1,host2`.
- In WSL, a worktree, repo or home under `/mnt` needs
  `ANTAKARSA_AGENTBOX_ALLOW_MNT=1`; agentbox otherwise hides `/mnt`, and the
  opt-in exposes it read-only.
- `ANTAKARSA_SANDBOX_CPUS` and `ANTAKARSA_SANDBOX_MEMORY_MB` set resource
  limits (zero lets the sandbox choose).

Violation reporting is partial: a headless `agentbox run` does not emit
`denied` events, so an empty `violations[]` does **not** mean nothing was
blocked. Treat it as evidence, not a ledger. Full boundary:
[docs/security.md](docs/security.md).

## From a host agent

Register the MCP server with the host using command `antakarsa` and argument
`mcp` (the OpenCode v2 plugin does this for you), then ask naturally:

```text
use antakarsa, add auth
```

The host model follows [skills/antakarsa/SKILL.md](skills/antakarsa/SKILL.md)
and drives the ten tools. Antakarsa itself parses no keywords, and the prompt
reaches the child verbatim.

- **Sandboxing is a server-level switch,** not a per-prompt one: the OpenCode
  v2 plugin registers a plain `antakarsa mcp`, so set `ANTAKARSA_SANDBOX=1` in
  its environment ([Sandboxed run](#sandboxed-run-on-linux-or-wsl2)).
- **Agent choice inside a host:** `create_task`'s `agent` argument wins over the
  server's `--agent`.
- **Cost note:** a launched child loads your normal plugins (`agent_plugins:
  inherit`), so an orchestrator works in the worktree; its own subagents
  multiply token cost and are not counted against the concurrency cap.
- Without MCP, any agent with shell access can run the CLI directly.

## Commands

| Command | Purpose |
|---|---|
| `create-task` | Create a worktree, branch and task record; launch or attach, choosing an adapter with `--agent`. `--on-collision suffix` (default) adds a numeric suffix; `fail` refuses with a conflict error naming the taken path/branch. |
| `list-tasks` | List tasks, optionally filtered with `--status`; `--limit`/`--cursor` page the newest-first listing (`next_cursor` in the output resumes it). |
| `session-status` | Report active tasks and live reservations, their count, the configured session limit and remaining slots for this repository's session bucket (`--session`, default `(default)`); same rows the session limit counts. |
| `get-status` | Show the state and outcome of one task. |
| `wait` | Block until any listed task finishes or a timeout expires. |
| `get-diff` | Show the reviewable diff of a task branch. |
| `check-conflicts` | Check a merge with `git merge-tree` without touching a worktree. |
| `merge-task` | Merge a reviewed task into its base branch through the gate ([Merge gate and safety](#merge-gate-and-safety)); `--refresh-base` refreshes a checked-out base when safe. |
| `kill-task` | Stop a task and remove its worktree and branch; `--force` for dirty, unmerged or attached work; reports `worktree_removed` and `branch_deleted` separately, always includes `reason`, and returns the refusal result fields plus `reasons` in error details. |
| `resume-task` | Continue a finished launch task's session in its worktree; `--prompt` overwrites the stored prompt, `--timeout 0` reuses the stored timeout. |
| `events` | Stream task events as NDJSON; flags and record kinds are in [Task events](#task-events). |
| `doctor`, `--version` | Report binary and contract versions, git version, chosen binary, the `agentbox` sandbox binary and its pinned flag set, every registered adapter with its version and supported modes, and read-only task/worktree health (stale attached tasks, orphan worktrees, stale git worktree registrations). |
| `prune` | Reclaim what doctor reports: orphan worktrees, unreferenced stale git worktree registrations (referenced ones are skipped) and stale attached tasks whose worktree is gone. Dry-run by default; `--confirm`/`--apply` to prune, `--force` for dirty/unmerged orphans, `--older-than`/`--max-age` to bound attached-task age. |
| `mcp` | Serve MCP over stdio with all ten tools and task-log resources. |

All commands accept `--repo` (default `.`).

## Task events

`antakarsa events --json` prints one object per line, in ascending `id`:

```json
{"id":7,"task_id":"t_abc","seq":3,"at":"2026-12-05T10:00:00.123456789Z","kind":"lifecycle","message":"finished status=completed outcome=clean_exit"}
```

It reads the same `.ak/` database as every other command, so no server is
involved. `--task-id` narrows the stream, `--since <id>` resumes after the last
record a reader saw, `--from-end` starts after the newest record so a live
reader does not replay history, `--follow` keeps streaming until interrupted,
and `--session` limits the stream to one host session; a repo with no database
yet prints nothing. `lifecycle` records
cover creation, agent start, merge, kill and the terminal `finished
status=… outcome=…`, so a host can wait on that event instead of polling
`get_status`.

## Status: what works today, what is not proven yet

This README claims only what the docs and recorded runs show (roadmap status
2026-12-11).

**Works today**

- Core lifecycle, MCP server and host skills, contract 1.22.0; the fake-agent
  demo is pinned by an e2e test.
- OpenCode v2 `launch` end to end against a real host, through `Direct` and
  under `--sandbox` with the shipped profile; the data-file `opencode-data` twin
  completed the full loop through the generic adapter.
- Merge gate, conflict check, guarded removal and resume, all covered by tests.
- OpenCode v2 plugin registering MCP and rendering task toasts and a sidebar
  entry in a real TUI.
- Sandbox contract v8 mechanics: env staging, directory seeding, persistent
  home and writable paths, each demonstrated against a real agentbox. The v8
  `/mnt` opt-in is implemented and unit-tested, with no recorded real-agentbox
  run yet.
- Platforms: Linux, macOS, or everything inside WSL2 with the binary, plugin,
  repo and agent in the same environment. Cross-boundary setups (Windows Node
  with a WSL repo) are detected and refused. The sandbox is Linux/WSL2 only:
  agentbox has no native Windows backend, so a sandboxed task on Windows is
  refused, not run unconfined.

**Not proven yet**

- `attach` for **every** host: no write guard that covers subagents *and* the
  shell tool has been demonstrated. It is also never sandboxed.
- Real end-to-end runs for the `claude` and `gemini` adapters: they exist and
  are tested, but a real Claude/Gemini child has not run (no paid account on the
  demo host). The `claude` sandbox profile is accepted through env staging, not
  proven by a paid run. No Copilot CLI adapter is written.
- Complete violation reporting: empty `violations[]` does not mean nothing was
  blocked.
- A bundled sandbox: `agentbox` must be installed separately.
- A published GitHub release: v0.2.0 (pre-release) is published with the
  release script, checksum manifest and verified installer; the agentbox
  binary is not bundled and must be installed separately.

## Docs map

- [docs/mcp-tools.md](docs/mcp-tools.md) and
  [docs/json-schema.md](docs/json-schema.md): the ten MCP tools and every
  `--json` output shape; `schemas/` is the source of truth.
- [docs/security.md](docs/security.md): exactly what is and is not confined.
- [docs/host-matrix.md](docs/host-matrix.md): what each host has actually been observed doing.
- [docs/demo.md](docs/demo.md): a recorded run of the whole workflow.
- [docs/install.md](docs/install.md): release layout, verification and installation.
- [docs/configuration.md](docs/configuration.md): the optional user config file, its keys and precedence.
- [docs/agents/adapters.md](docs/agents/adapters.md): adapter flags, completion rules, data-file agents.
- [docs/agentbox-contract.md](docs/agentbox-contract.md): the frozen Antakarsa ↔ agentbox interface.
- [ROADMAP.md](ROADMAP.md): the phase plan and its current status.

## Checks

```bash
go build ./...
go vet ./...
staticcheck ./...
test -z "$(gofmt -l .)"
go test ./...
go test -race ./...
```
