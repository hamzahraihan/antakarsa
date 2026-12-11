# Antakarsa: refined plan and roadmap

## Verdict: orchestrators + Antakarsa + agentbox (opencode is the worked example)

**It can work, but not with the brief as written.** The design supports it in one combination only:

| Combination | Works? |
|---|---|
| Any agent or orchestrator as the child (opencode is the worked example), `launch` mode, Agentbox runner | Yes, once the gaps below are closed. This is the target. |
| Any MCP-capable agent or orchestrator as the host (opencode, Claude Code, others) | Probably. Needs a Phase 0 check per host (see below). |
| `attach` mode + agentbox | No, by design. Agentbox confines a process Antakarsa starts. `attach` starts nothing, so it is never sandboxed. Docs and skills must say so. |
| OpenCode v2 + agentbox | The current focus (see decision D1). |

## Scope

Antakarsa is general. It is the workspace layer for any agent or orchestrator: it creates, guards and merges worktrees, and does not care what does the work inside them. opencode appears in this document only as the worked example: it is the host agent used day to day, and it exercises the hard case (a host that spawns its own subagents, with its own plugins and MCP servers). Nothing in the core may be written for opencode. Planning and decomposing work stays with the host agent or orchestrator.

## Status (2026-12-11)

The plan below is the original; this section records where it actually landed.

- **Phases 1–2: done.** Core vertical slice with the fake agent, MCP server and
  host skills, contract version 1.11.0 (`docs/mcp-tools.md`).
- **Phase 3: adapters built, exit demo partially proven.** Built-in `opencode`,
  `claude`, `gemini` and native `omo` adapters plus the generic data-file adapter
  exist. The built-in `opencode` launch leg is proven end to end (2026-12-09,
  `docs/host-matrix.md`), including under `--sandbox`. The three-child exit
  criterion is **unmet**: real `claude`/`omo`/`gemini` children have not run (no
  paid account on the demo host; issue #8).
- **Phase 4: done in substance.** Agentbox contract v7 with the runner
  implemented: home file/tree seeding (v3–v4), profile env injection (v5),
  per-agent persistent sandbox `HOME` via `--home-dir` (v6) and writable binds
  outside the home via `--writable-path` (v7), all demoed against real agentbox
  (escape writes blocked 2026-12-08; built-in `opencode` sandboxed 2026-12-09).
  `agentbox` 0.5.0 is released separately and `doctor` verifies it
  (`flags_ok`, `contract_version`). Only a real sandboxed `claude` run is
  outstanding (issue #4).
- **Phase 5: mostly done; `attach` still unverified.** `antakarsa events`
  streams lifecycle records; the OpenCode v2 plugin renders toasts and a sidebar
  entry, both observed in a real TUI (the sidebar's bare-string render crashed
  the host and was fixed 2026-12-10). Round-3 attach probes found a
  `tool.transform` guard covering structured file tools including subagents,
  but the shell tool defeats it, so no host may claim `attach` yet — `launch`
  remains the default (issue #5).
- **Phase 6: partial.** Release script, verified installer and checksum
  manifest are implemented and tested (`docs/install.md`), but no Antakarsa
  GitHub release has been published yet, and the agentbox binary is not bundled.

## What changed in the landscape

The brief describes oh-my-openagent as an OpenCode v1 plugin. That is out of date. According to the project's current README, OmO 5.0 is a native `omo` command built on "senpi", a fork of Pi, with the OpenCode plugin kept as a second edition. Both editions read one config at `~/.omo/omo.jsonc` plus project-level `.omo/` files. Third-party tooling describes a headless mode, `omo -p --mode json` with the prompt on stdin. The OpenCode edition has its own non-interactive runner (`oh-my-openagent run`), documented to wait until todos clear and background tasks go idle. A plain `opencode run` would not do that.

Treat all of this as claims to verify in Phase 0, not as facts.

## Gaps in the current brief

1. **Adapter coverage is narrow and closed.** The agent list names Claude Code, Codex, OpenCode v2, oh-my-pi/Pi, Gemini CLI and Copilot CLI. Native omo is missing, and any other agent would need new code. A general tool needs a configurable generic adapter (decision D8) as well as the built-in ones.
2. **The launch-plus-orchestrator claim is unverified.** The brief states that `ulw` in a launched prompt starts OmO inside the worktree. That is plausible but untested. Only `attach` is marked unverified.
3. **Completion is undefined for orchestrators.** A child may exit before its background agents finish, or never exit while a continuation loop runs. The adapter needs a verified completion rule per agent, plus the timeout you already have.
4. **No sandbox profile.** Agentbox confines writes to a folder, but a real agent needs more than the worktree: its own state and cache directories, its memory or session store, its auth file, and network access to its model providers. opencode, for example, keeps its provider config under `~/.config/opencode` and its state in a data directory outside the worktree. Without a per-agent profile, the sandboxed agent fails on startup, or the sandbox gets opened so wide it stops meaning anything.
5. **Git inside the sandbox is undecided.** A linked worktree's git data lives in the main repo's `.git`, outside the worktree. If it is unreadable, `git status` and `git diff` fail. If it is writable, the agent can edit hooks and config, which the brief forbids. The brief also says orchestrator skills may try to commit, with no rule for what happens when that fails inside the sandbox.
6. **Credentials and network are unaddressed.** Giving a sandboxed agent read access to its auth file is necessary, and it is also a risk unless egress is restricted to the model providers.
7. **Possible double orchestration.** "use antakarsa, ulw add auth" typed into an OmO host session may trigger ultrawork in the host as well as in the child, which doubles cost and can make the host loop while it waits. This only applies while OmO is a candidate host; opencode has no equivalent keyword behaviour observed.
8. **Agentbox has no written interface.** Antakarsa depends on features agentbox may not have yet (extra read-only and writable paths, env and network allow-lists, limits, machine-readable output).
9. **MCP startup budget.** An oh-my-pi issue reports that in headless print mode the MCP tool list is snapshotted after about 250 ms, and slower servers are silently dropped. A headless opencode run did not drop a server that took 12 s to start (see `docs/host-matrix.md`), and our `initialize` round trip is about 40 ms, but the budget still argues for keeping startup fast for other hosts.

## Decisions

- **D1. Reference agents, not a favourite.** opencode is the worked example and the first target, because it is the host used day to day. Prove generality with at least three different agents: OpenCode v2, Claude Code, and native omo (an orchestrator that spawns its own subagents). OpenCode v2 is in scope now; v1 is out of scope.
- **D2. Per-agent sandbox profiles.** Each adapter declares a `SandboxProfile`: read-only paths, writable paths, env variables to pass, network hosts, and notes. The Agentbox runner enforces it. The Direct runner ignores it. All agent-specific knowledge stays in the adapter, consistent with the existing rule.
- **D3. Git policy for sandboxed launch.** Worktree writable. The repo's common git directory readable but not writable, so status, diff and log work. Commits, branch changes and hook or config edits are blocked, and Antakarsa commits from outside. The adapter must make sure a blocked commit does not trap the agent in a retry loop. How to tell the child it cannot commit without altering the verbatim prompt is an open question for Phase 0 (candidates: an environment variable, or a note file excluded through the worktree's `info/exclude`).
- **D3b. Credentials.** Mount only the agent's auth file read-only, and restrict network egress to the providers it needs. Never mount the home directory.
- **D4. Modes versus sandboxing is explicit.** Only `launch` can be sandboxed. If the user asks for a sandbox, skills must use `launch`.
- **D5. Mark unverified claims.** Until Phase 0 passes, docs say "unverified" next to launch-with-orchestrator, host-calls-MCP and every host-matrix cell.
- **D6. Fast MCP startup.** Lazy-initialise everything; the server answers the handshake first.
- **D7. Conservative concurrency default.** Antakarsa counts one agent process as one task, but a host such as opencode or omo runs its own subagents. Default the Antakarsa cap low (for example 2) and document that a task's internal parallelism is not counted.
- **D8. Generic adapter and profiles as data.** Besides the built-in adapters, add a `generic` adapter configured by a file: the argv template, how the prompt is delivered (argument or stdin), how completion is decided (process exit by default), and an optional mapping from JSON lines to `AgentEvent`. Sandbox profiles are data files in the same format, so a user can add any headless CLI agent or orchestrator without touching Go code. Built-in adapters remain code only where an agent's event format needs it.
- **D9. Language: Go for the core, TypeScript for the shims.** Chosen for light builds on a limited machine, static single-binary releases that cross-compile easily, and built-in concurrency for supervising many child processes. The trade-off accepted is less low-level depth than C++ or Rust, so process-group handling, symlink-safe path containment and untrusted-input parsing get explicit rules and fuzz tests. The MCP server is a subcommand of the one binary (`antakarsa mcp`).

## What Antakarsa needs from agentbox

Frozen as the versioned [agentbox interface contract](docs/agentbox-contract.md)
before Phase 4, with the needed behaviours listed in the table below.

| Need | Why |
|---|---|
| Run a command with a working directory and argv array | Launching the agent |
| Extra writable paths (list) | Agent state, caches, memory store |
| Extra read-only paths (list) | Auth file, the repo's common git directory, config |
| Environment allow-list | Pass only what the profile names |
| Network allow-list by host | Model providers only |
| CPU, memory and wall-clock limits | Per-task resource control |
| Pass-through stdout/stderr and the real exit code | Adapter parses events and decides completion |
| Machine-readable violation events (JSON) | Surface blocked writes in task status |
| `--version` and a stable flag set | Version checks in `antakarsa doctor` |

## Roadmap

Sizes are relative (S, M, L), not dates. Each phase ends with something you can demo or test.

### Phase 0: Verify before building (S)

Manual spikes, no Antakarsa code. Record the results in `docs/host-matrix.md`.

| # | Check |
|---|---|
| 1 | `opencode run --format json` run inside a linked worktree: is the working directory respected, what do the events and exit codes look like, does it try to commit? **Observed: works** (see `docs/host-matrix.md`). |
| 2 | opencode as a host: does its main agent see an MCP server registered in `.opencode/opencode.json`? Can its subagents call it? **Observed: the main agent can; subagents inherit the working directory but not the MCP tools.** |
| 3 | Sandbox probe: run opencode under a manual sandbox (bubblewrap, Landlock or an early agentbox) with only the worktree writable. Record every denied path and every network host it needs. This becomes the draft `SandboxProfile`. **Observed: `opencode.ai` was the only network host a run needed, and a full run needed a 32 GiB memory limit.** |
| 4 | Git in a linked worktree whose common git directory is read-only: which commands work, which fail, and whether the agent loops on failure. **Observed: status, diff and log work; add, commit, config and hook writes fail; opencode reported the exact error and stopped.** |
| 5 | Repeat checks 1, 3 and 4 with `claude -p` and `codex exec`, so the design does not fit opencode only. |
| 6 | Headless MCP discovery: does the host drop slow MCP servers? Measure Antakarsa's startup against it later. **Observed for opencode: no, a server that took 12 s to start was still connected and called.** |
| 7 | Concurrency: run three instances of the same agent at once in three worktrees. Do they fight over shared state in the home directory (session databases, lock files, memory stores)? **Observed: three parallel headless opencode runs in three separate linked worktrees all exited 0 and each wrote only its own file (2026-12-08; see `docs/host-matrix.md`).** |
| 8 | Worktree tolerance: do the agent and its tools cope with `.git` being a file that points elsewhere, rather than a directory? **Observed for opencode: yes.** |

**Exit:** the host matrix has observed results, and there is a draft sandbox profile for opencode and for Claude Code. Fix the brief wherever a check disproves it.

### Phase 1: Core vertical slice with a fake agent (M)

- `git` module: worktree add, list and remove; status; `merge-tree`.
- Worktree location, slugging and the `.gitignore` rules from the brief.
- SQLite state and the task lifecycle; process manager with spawn, kill and timeout.
- Fake agent with scripted events; `antakarsa` CLI with `--json`.
- CI with build, vet, staticcheck, race-detector tests and short fuzz runs, on Linux and macOS.

**Exit:** create three tasks with the fake agent in parallel from the CLI, merge two, detect a conflict on the third, all under the race detector.

### Phase 2: MCP server and skills (M)

- Write `schemas/` first, then the eight tools, `wait`, and fast startup.
- Fake host for contract tests, including hostile arguments. `antakarsa doctor` and version checks.
- Update the two skills for modes, sandbox requests and the unverified-host rule.

**Exit:** one real MCP host (start with Claude Code) drives the fake agent end to end using the skills.

### Phase 3: Real agents, Direct runner (M to L) (the MVP)

- Adapters for `opencode` (the worked example), `claude` and native `omo`, each with its verified completion rule and timeout, plus the configurable `generic` adapter (D8), proven by adding a third agent (for example `codex exec`) through config only.
- Antakarsa commits from outside; merge gate with `get_diff`, `check_conflicts` and `merge_task`.
- One real parallel run on a sample repo.

**Exit demo:** "use antakarsa to add auth" from the host leads to a worktree, a child agent working in it, a review, and a confirmed merge. Run it with three different children (opencode, Claude Code, and a generic-adapter agent) to show nothing in the core is tied to one of them.

### Phase 4: Agentbox runner (L, depends on agentbox)

- Freeze the agentbox interface contract (table above) and implement what is missing on that side.
- Implement the `Agentbox` runner and `SandboxProfile` for opencode and Claude Code. Apply the git, credential and network policy.
- Surface violations in `get_status`.

**Exit:** the Phase 3 demo again, sandboxed, plus a recorded test showing a write outside the worktree and a write to the main tree both being blocked. Docs state exactly what is and is not confined.

### Phase 5: Host bindings and indicators (M, optional)

- `antakarsa events --json` event stream. TypeScript shims that turn it into host indicators (OpenCode toasts and sidebar, Pi-style status lines).
- OpenCode v2 adapter and plugin. `attach` for hosts proven in Phase 0 only, documented as unsandboxed.

### Phase 6: Distribution and polish (M)

- Platform packages built from cross-compiled static binaries (`GOOS`/`GOARCH`, `CGO_ENABLED=0`), checksums, lockstep versions.
- README, demo recording, host matrix and security notes as public docs.

### If time runs short

Ship Phases 0 to 3 plus a minimal Phase 4. Drop `attach` and indicators first, then hosts other than opencode. Phase 4 is the part that makes the project different from the other worktree managers, so cut breadth before cutting it.

### Later, not committed

Task dependencies (`depends_on`, for example run B after A merges) would be the first step towards orchestration inside Antakarsa. Decide this only after the MVP, because it moves planning from the host into the core.

## Changes applied to AGENTS.md

All eight changes below are now in AGENTS.md. Items 1 and 2 stay marked as unverified there until Phase 0 passes; revise them then. The `agents/` directory for generic agent definitions and sandbox profiles (D8) was added to the layout as part of this. The list records the original edit; the later plan change removed OpenCode v1 entirely, so AGENTS.md and `docs/host-matrix.md` now describe v2 only. A further plan change made OpenCode v2 the worked example (D1), so the omo items below are kept as history.

1. **Now.** In "Orchestrator plugins", replace "oh-my-openagent (OmO, an OpenCode v1 plugin)" with: "oh-my-openagent (OmO), which ships as a native `omo` agent and as an OpenCode plugin". Add `omo` to the adapter list and to the host table, both marked unverified.
2. **Now.** Mark "`ulw` in the prompt starts oh-my-openagent inside the worktree" as unverified until Phase 0 check 1 passes.
3. **Agent interface.** Add `sandbox_profile()` to the `Agent` interface (read-only paths, writable paths, env passthrough, network hosts). The `Runner` rule says only the Agentbox runner enforces it.
4. **Safety rules.** Add the git policy (D3), the credentials rule (D3b) and the sentence "`attach` is never sandboxed; if the user asks for a sandbox, use `launch`".
5. **Adapters.** Add: "Each adapter documents how completion is decided and how a blocked commit is handled so the child does not loop."
6. **MCP server.** Add: "The server answers the MCP handshake before any other initialisation, and its startup is measured in tests."
7. **Testing.** Add a fake-agent scenario for a blocked commit and a retry loop, and a test that the Agentbox runner refuses to start without a profile.
8. **Generality.** Orchestrator and agent names appear only in adapters, shipped profiles, docs and tests, never in core logic. Add the `generic` adapter (D8) and a test that adds an agent through config only.
