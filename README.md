# Antakarsa

Antakarsa gives every AI coding task its own git worktree and branch, and brings
the result back safely. It does not care which agent or orchestrator does the
work. The core is Go; host bindings are TypeScript shims under `packages/` and
`claude-plugin/`.

The core, the stdio MCP server, the host skills and the real-agent adapters are
implemented and tested. Every launched agent runs through the `Direct` runner
by default; opting in with `--sandbox` (per task on the CLI, or `ANTAKARSA_SANDBOX=1`
/ `--sandbox` on the MCP server) runs it through the `Agentbox` runner instead.
The `claude`, `gemini` and `opencode` adapters are built in, and any
other headless agent is added with a data file in `agents/`. The agentbox binary
is **not** bundled with an Antakarsa release: install `agentbox` ≥ 0.5.0 separately
(from the [agentbox releases](https://github.com/hamzahraihan/agentbox/releases))
and `antakarsa doctor` verifies it against the frozen contract (v7) before the
first sandboxed launch. The built-in `opencode` adapter has run end to end under
`--sandbox` with its shipped profile
([evidence](docs/evidence/2026-12-09-agentbox-builtin-opencode.md)); the `claude`
profile is sandbox-accepted (its env keys are staged into the sandbox, contract
v5) but a real paid Claude run has not been demonstrated yet. Without agentbox,
the merge gate is the safety boundary. The OpenCode v2 host plugin lives in
`packages/opencode-v2-plugin` and turns `antakarsa events` into toasts and a
sidebar entry; `attach` is not enabled for any host. See
[docs/agents/adapters.md](docs/agents/adapters.md) and
[docs/security.md](docs/security.md).

## Build

```bash
go build -o antakarsa ./cmd/antakarsa
```

Every command supports `--json` and writes exactly one JSON document to stdout;
logs go to stderr.

## Install

A release is a directory with static binaries for linux, macOS and windows on
amd64 and arm64, their archives, the two plugin packages and a `SHA256SUMS`
manifest covering every artifact:

```bash
node scripts/release.mjs --version 1.14.0
node scripts/release.mjs --version 1.14.0 --verify dist/1.14.0
node scripts/install.mjs --from dist/1.14.0 --to ~/.local/antakarsa
```

The installer verifies checksums before writing, refuses a mismatch without
leaving a partial package, and places a launcher next to the bundled platform
binary. The binary is chosen from `ANTAKARSA_BIN`, then the bundled platform
package, then `PATH`; `antakarsa doctor` reports which path won and why, whether
an `agentbox` sandbox binary is available, which frozen agentbox contract
version Antakarsa will drive it with, and whether its `run --help` still
advertises the flags Antakarsa passes. See
[docs/install.md](docs/install.md) for the layout and the version rules, and
[docs/security.md](docs/security.md) for what the current runner does and does
not confine.

## Demo

[docs/demo.md](docs/demo.md) is a recorded run of the whole workflow against the
scripted `fake` agent: three tasks in parallel, two merges, one detected
conflict, and the guarded removal of the conflicted worktree. No tokens, no
network.

## Quickstart

Run these in a git repository with at least one commit:

```bash
# Create three tasks. The default concurrency cap is 2; raise it for the demo.
ANTAKARSA_MAX_CONCURRENT=3 ./antakarsa create-task --name fix-a --prompt "ulw do work" --json
ANTAKARSA_MAX_CONCURRENT=3 ./antakarsa create-task --name fix-b --prompt "ulw do work" --json
ANTAKARSA_MAX_CONCURRENT=3 ./antakarsa create-task --name fix-c --prompt "ulw do work" --json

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

## Sandboxed run with a real agent (Linux / WSL2)

`--sandbox` needs an `agentbox` ≥ 0.5.0 (see above); `doctor` fails the flag
check loudly if the binary on `PATH` is too old, so check that first:

```bash
export ANTAKARSA_AGENTBOX_BIN=/path/to/agentbox        # or put agentbox >= 0.5.0 on PATH
export ANTAKARSA_SANDBOX_MEMORY_MB=1048576             # opencode/Bun needs a large RLIMIT_AS in demos
./antakarsa doctor --json   # expect agentbox.found=true, flags_ok=true, contract_version=8

./antakarsa create-task --name add-auth --agent opencode --sandbox --timeout 1200 \
  --prompt "ulw add auth: ..." --json
./antakarsa wait --task-ids <id> --timeout 1200 --json
./antakarsa get-status --task-id <id> --json   # outcome should be clean_exit; blocked actions land in violations[]
./antakarsa get-diff --task-id <id> --json
./antakarsa check-conflicts --task-id <id> --json
./antakarsa merge-task --task-id <id> --confirm --refresh-base --json
```

Inside the sandbox the agent can write its worktree (and its profile's paths),
read the host read-only, and cannot commit — Antakarsa commits from outside
after a clean exit. A missing agentbox or an unusable profile refuses the
launch; it never silently falls back to an unsandboxed run. Custom provider
hostnames go in a data-file profile's `network_hosts`, or widen every profile
at launch with `ANTAKARSA_AGENTBOX_EXTRA_HOSTS=host1,host2`. In WSL, a
sandboxed launch with the worktree, repo or home under `/mnt` (a Windows
drive) needs `ANTAKARSA_AGENTBOX_ALLOW_MNT=1`: agentbox hides `/mnt` unless
told otherwise, and the opt-in exposes it read-only.

## From a host agent

Register the MCP server with your host — command `antakarsa`, argument `mcp`
(the OpenCode v2 plugin in `packages/opencode-v2-plugin` does this for you) —
then prompt the host naturally, e.g. "use antakarsa, sandbox: add auth". The
host model follows `skills/antakarsa/SKILL.md` and drives the nine MCP tools;
Antakarsa itself parses no keywords, and the prompt reaches the child verbatim.
Sandboxing is a **server-level** switch, not a per-prompt one: start the server
with `--sandbox` or set `ANTAKARSA_SANDBOX=1` in its environment (the plugin
registers a plain `antakarsa mcp`, so the env var is the switch there). Without
MCP, any agent with shell access can run the CLI commands above directly.

`create-task` also accepts `--mode attach`, which records the task without
starting a process. An attached worktree may be a live session, so removing it
always needs `--force`. Only `launch` mode can be sandboxed.

The launched agent is chosen per task with `create_task`'s `agent` argument, or
for every task with `--agent <name>` or `ANTAKARSA_AGENT`; without any of them,
the scripted `fake` agent runs. Built-in adapters are `claude`, `gemini` and
`opencode`; any other headless agent is added by dropping a JSON definition into `agents/`
(or `ANTAKARSA_AGENTS_DIR`) and selecting it by name; `doctor` lists every
adapter it finds with its version and whether it accepts `agent_plugins=none`.
A name that does not exist fails before a worktree is created, and the
per-task `agent` wins over the server default. When `PATH` holds the wrong file
for a built-in adapter — an npm shim on Windows, a second install — set
`ANTAKARSA_AGENT_BIN_<NAME>` (for example `ANTAKARSA_AGENT_BIN_OPENCODE`) to the
executable to run; see [docs/agents/adapters.md](docs/agents/adapters.md).

Launching a real agent costs real tokens. A launched child also loads the user's
normal plugins, so an orchestrator works inside the worktree; its
own subagents multiply cost and are not counted against the concurrency cap.

To drive Antakarsa from an MCP host, register the server with command
`antakarsa` and argument `mcp`, then follow `skills/antakarsa/SKILL.md`. The
host-facing skills are `skills/antakarsa/SKILL.md` and
`skills/opencode/SKILL.md`; the Claude Code plugin carries a copy of the
canonical skill (`claude-plugin/skills/antakarsa/SKILL.md`, tool table
abbreviated). Task logs are MCP resources at
`antakarsa://task/<task_id>/log`.

The fake agent writes a file named `result.txt` in its worktree. Antakarsa
commits that change on the task branch after the agent exits successfully; the
merge gate then checks for conflicts and a non-empty diff before advancing the
base branch. By default only the base ref moves and no working tree is touched.
With `refresh_base: true`, a checked-out base branch is fast-forwarded so its
files match; if local changes block the fast-forward, the ref still advances and
the result carries a warning naming the stale checkout.

## Commands

| Command | Purpose |
|---|---|
| `create-task` | Create a worktree, branch and task record; launch or attach, choosing an adapter with `--agent`. |
| `list-tasks` | List tasks, optionally filtered with `--status`. |
| `get-status` | Show the state and outcome of one task. |
| `wait` | Block until any listed task finishes or a timeout expires. |
| `get-diff` | Show the reviewable diff of a task branch. |
| `check-conflicts` | Check a merge with `git merge-tree` without touching a worktree. |
| `merge-task` | Merge a reviewed task into its base branch with `--confirm`, refreshing a checked-out base when safe. |
| `kill-task` | Stop a task and remove its worktree; `--force` for dirty or unmerged work. |
| `resume-task` | Resume a finished launch task in its worktree by continuing its agent session; `--prompt` overwrites the stored prompt, `--timeout` 0 reuses the stored timeout. |
| `events` | Stream task events as NDJSON with `--json`, resuming from `--since`; `--follow` keeps streaming; `--session` limits the stream to one host session. |
| `doctor`, `--version` | Report binary and contract versions, git version, chosen binary, the `agentbox` sandbox binary and its pinned flag set, and every registered adapter with its version and supported modes. |
| `mcp` | Serve MCP over stdio with all nine tools and task-log resources. |

All commands accept `--repo` (default `.`). Exit codes: 0 success, 1 error, 2
invalid input, 3 merge conflict, 4 failed merge checks.

## Task events

`antakarsa events --json` prints one object per line, in ascending `id`:

```json
{"id":7,"task_id":"t_abc","seq":3,"at":"2026-12-05T10:00:00.123456789Z","kind":"lifecycle","message":"finished status=completed outcome=clean_exit"}
```

It reads the same `.ak/` database as the other commands, so no server is
involved. `--task-id` narrows the stream, `--since <id>` resumes after the last
record a reader saw, `--from-end` starts after the newest record so a live
reader does not replay history, and `--follow` keeps streaming until
interrupted. A repo
with no database yet prints nothing. The `lifecycle` kind marks creation, agent
start, merge, kill and the terminal `finished status=… outcome=…`, so a host can
wait on that event instead of polling `get_status`.

## Checks

```bash
go build ./...
go vet ./...
staticcheck ./...
test -z "$(gofmt -l .)"
go test ./...
go test -race ./...
```

The contract is documented in `docs/mcp-tools.md` and `docs/json-schema.md`;
`schemas/` is the source of truth for tool arguments and results. See
[docs/install.md](docs/install.md) for release artifacts and installation,
[docs/security.md](docs/security.md) for what is and is not confined,
[docs/demo.md](docs/demo.md) for a recorded run of the workflow, and
`ROADMAP.md` for the phase plan. Host support is in
[docs/host-matrix.md](docs/host-matrix.md); it records only what has been
observed, and `attach` is unverified everywhere so far.
