# Agent adapters

Antakarsa drives agents through the `Agent` interface in `internal/agent`. An
adapter only builds the command, parses output into our `Event` type and reports
detection; it makes no decisions about worktrees, merges or limits. Every launched task
runs through the `Direct` runner unless the task asks for `--sandbox`. Direct is
not a sandbox. With `--sandbox` and a real `agentbox` binary, the `Agentbox`
runner confines the child to the worktree; the merge gate still treats every
branch commit as untrusted.

## Choosing an agent

The agent is chosen per task and carried to the spawned `__supervise` process,
so a task always finishes with the adapter that started it. Both `create-task`
and the MCP `create_task` tool take the name; `create_task`'s `agent` wins over
the server default.

```bash
antakarsa create-task --name fix-auth --prompt "use antakarsa, ulw add auth" --agent claude
ANTAKARSA_AGENT=omo antakarsa create-task ...
```

- `create_task`'s `agent` argument names a per-task adapter and wins over both
  the server default and `--agent`. Without any of them, the adapter the server
  or command started with is used.
- An unknown name fails before a worktree is created, and lists the available
  adapters.
- A host selects a default adapter with the `--agent` flag on the `mcp`
  subcommand, and overrides it per task with `create_task`'s `agent`.
- `doctor` lists every registered adapter with its version, whether `launch` and
  `attach` are supported, and whether `agent_plugins=none` is accepted.

## Adapters

### `claude` (Claude Code)

Flags are pinned by tests:

```
claude -p <prompt> --output-format stream-json --verbose
```

`--model` and `--permission-mode` are added only when the task sets them.
Antakarsa never passes a permission-bypass flag by default. The prompt is one
argv element, byte for byte, so `ulw` reaches the child untouched.

- **Completion rule:** process exit, settling early on a `result`
  event with `subtype` `success` (process-exit fallback otherwise).
  `claude -p` exits after the final `result` event; exit 0 is success
  and any other exit is a failure.
- **Events:** `stream-json` lines (`system`, `assistant`, `result`) map to our
  types; `session_id` is stored, assistant text is joined, and unknown lines are
  kept as `raw` events.
- **Resume:** `--resume <session_id>`.
- **`agent_plugins=none`:** rejected. Claude Code needs its normal config and
  plugins to start.
- **Sandbox profile:** a draft (`~/.claude.json` read-only, `~/.claude` and
  `~/.cache/claude` writable, `ANTHROPIC_*` env, `api.anthropic.com`). The Direct
  runner ignores it.

### `gemini` (Gemini CLI)

```
gemini --prompt=<prompt> --output-format stream-json --skip-trust
```

`--model` and `--approval-mode` are added only when the task sets them. The
prompt is one argv element, so it arrives byte for byte and a prompt beginning
with `-` is never read as a flag. `--skip-trust` is always passed: the working
directory is a worktree Antakarsa just created, and an untrusted folder
silently downgrades every approval mode to `default`, which a headless run
cannot answer. Trust is scoped to the session and approves no action by itself.

- **Completion rule:** process exit. The documented exit codes are 0 success,
  1 general error, 42 input error and 53 turn limit exceeded, so any non-zero
  exit is a failure.
- **Events:** `stream-json` lines (`init`, `message`, `tool_use`, `tool_result`,
  `error`, `result`); the record fields are only partly documented, so the
  parser reads `type`, `subtype`, `session_id` and
  `content`/`message`/`output`/`text`, and keeps everything else as `raw`.
- **Resume:** unsupported. The CLI resumes by `latest` or a session index, not
  by session id.
- **`agent_plugins=none`:** rejected. Gemini CLI loads its extensions and
  settings from `~/.gemini`.
- **Sandbox profile:** a draft (`~/.gemini` writable). The Direct runner
  ignores it.

### `omo` (native omo)

```
omo -p --mode json        # prompt on stdin, unchanged
```

- **Completion rule:** process exit. The headless CLI is reported to finish only
  after its background agents and todos are done. That report is unverified, so
  the adapter trusts the exit code alone and the task timeout covers a child
  that never exits.
- **Events:** tolerant JSON parsing (`type`, `subtype`, `session_id`/`sessionId`,
  `message`/`text`/`content`); anything else becomes `raw`.
- **Resume:** unsupported.
- **`agent_plugins=none`:** supported by passing `--no-extensions` ("Disable
  extension discovery and built-in extensions (explicit -e paths still work)",
  observed in omo 5.1.66 `--help`), inserted after the base `-p --mode json`
  options and before any extra args. Implementation is present, but runtime
  session confirmation is pending: no headless omo session has been run with
  the flag yet, so the claim rests on help-text evidence only.
- **Sandbox profile:** draft (`~/.omo`, `~/.cache/omo`).

### `opencode` (OpenCode v2)

```
opencode run --format json -- <prompt>
```

- **Completion rule:** process exit. `opencode run` executes the prompt against a
  session and exits when the run is over; exit 0 is success and any other exit is
  a failure. Completion never depends on parsing output.
- **Events:** tolerant JSON parsing. v2 documents no record shape for
  `--format json`, so the adapter reads the session id from `sessionID` or
  `session_id`, the text from `part.text`, `text` or `message`, and keeps every
  other line as `raw`. A format change therefore degrades the output, not the
  task.
- **Resume:** `--session <id>`.
- **`agent_plugins=none`:** rejected; there is no verified way to start v2 without
  its plugins.
- **Sandbox profile:** draft (`~/.config/opencode/opencode.json` read-only;
  `~/.config/opencode`, `~/.local/share/opencode`, `~/.local/state/opencode` and
  `~/.cache/opencode` writable).
- Only v2 is supported. The adapter's `detect` reports whatever version is
  installed; the host plugin refuses any major other than 2.

## Batch shims on native Windows

An npm global install puts a `.cmd` shim on `PATH` and no native executable, so
`exec.LookPath` finds `C:\Users\<name>\AppData\Roaming\npm\<agent>.cmd`. Windows
starts that shim through `cmd.exe`, which re-parses the command line: when the
path needs quoting and the command carries more than one argument, cmd splits the
path at the first space and the agent never starts. A single argument such as
`--version` survives, which is how the trap stayed hidden: the probe passed while
every real task failed with exit 1.

Antakarsa refuses such a path when it resolves it, before a worktree is created.
The error reaches the task as its `reason` with `outcome=crashed`, naming the
variable that points the adapter at the native executable (below), an install
path without spaces, and WSL2. It never builds a shell command line to work
around the shim, because that would put the prompt through a shell. `doctor`
resolves each agent the same way a task does, so a refused shim is reported as
not found instead of as an agent that would fail every task.

### Pointing an adapter at a specific binary

A binary on `PATH` is not always the one to run — most often on Windows, where an
npm install puts a shim there and the executable lives deeper in the tree. Set
`ANTAKARSA_AGENT_BIN_<NAME>` to choose the path for a built-in adapter, with the
adapter name uppercased and every character other than `A-Z`, `0-9` replaced by
`_`:

```bash
ANTAKARSA_AGENT_BIN_OPENCODE='C:\Users\me\AppData\Roaming\npm\node_modules\@opencode\cli\bin\opencode.exe'
ANTAKARSA_AGENT_BIN_OH_MY_PI=/opt/oh-my-pi/bin/omp
```

The override wins over `PATH` and is not limited to Windows; use it for a second
install, a wrapper build or a store path. The chosen path is still checked for
being launchable with arguments, so an override that points at an unrunnable
shim is refused with the same message, naming the override as the source.

## The generic adapter (no Go change)

A third agent is added by dropping a JSON file into the user-scoped agents
directory: `ANTAKARSA_AGENTS_DIR` when that variable is set, otherwise
`<UserConfigDir>/antakarsa/agents` (for example `~/.config/antakarsa/agents`
on Linux, `~/.config/antakarsa/agents` on macOS, and
`%AppData%\antakarsa\agents` on Windows). The repository's own `agents/`
directory is **not** loaded by default: a definition names a program to run,
so a file planted in a cloned repo must never be executed just because the
repo is opened. Set `ANTAKARSA_ALLOW_REPO_AGENTS=1` (exactly `1`) to opt in to
loading `<repoRoot>/agents` as well; user-directory definitions then shadow
repo definitions of the same name. Two definitions ship with the repository:
`agents/claude-data.json` and `agents/omo-data.json`. They are data-file
equivalents of the built-in `claude` and `omo` adapters, with the `-data`
suffix so they do not shadow the built-ins (a data file that uses a built-in
name fails at load time with "registered twice"). Copy them into the user
directory to use them, or opt in to the repo directory as above. Their
`sandbox` fields carry the same profiles the built-in adapters report; the
Direct runner ignores them, and the Agentbox runner enforces them when a real
`agentbox` binary is configured. The example below is a Codex-shaped
definition to copy for a new agent; Codex is not verified (see
`docs/host-matrix.md`).

```json
{
  "name": "codex",
  "binary": "codex",
  "version_args": ["--version"],
  "args": ["exec", "--cd", "{workdir}", "{prompt}"],
  "prompt_delivery": "argument",
  "plugins_none_args": [],
  "completion": { "mode": "exit" },
  "events": {
    "type_field": "type",
    "message_field": "message",
    "session_id_field": "session_id",
    "types": { "finished": "done" }
  },
  "sandbox": {
    "read_only_paths": [],
    "writable_paths": [],
    "env": [],
    "network_hosts": []
  }
}
```

| Field | Meaning |
|---|---|
| `name` | Adapter name; letters, digits, `.`, `_`, `-`. Must be unique. Asking for it with `--agent` is the only selection step. |
| `binary` | Plain program name only, looked up in `PATH`. Absolute or relative paths, path separators, a leading dash, whitespace and shell metacharacters are rejected at load time. To run a program by full path, set `ANTAKARSA_AGENT_BIN_<NAME>` (the user-controlled override above) instead of naming a path here. |
| `version_args` | Printed for `doctor`; default `["--version"]`. |
| `args` | `argv[1:]`. Only `{workdir}` and `{prompt}` placeholders exist; unknown ones are an error. |
| `prompt_delivery` | `argument` (default) or `stdin`. Argument mode needs at least one `{prompt}`; stdin mode forbids it and writes the prompt unchanged. |
| `plugins_none_args` | Appended when the task asks for `agent_plugins=none`. Empty means `none` is rejected. |
| `completion` | `exit` (default) or `events`. `events` needs `success` and/or `failure` event types; a terminal event stops the process. |
| `events` | Optional mapping from the agent's JSON lines to our events. Non-JSON lines become `raw`. |
| `sandbox` | A profile the Agentbox runner enforces; the Direct runner ignores it. |

The definition is argv data only. It cannot add shell strings, retries or
special cases. A missing user agents directory is not an error (only the
built-in adapters are registered); a malformed definition file in a loaded
directory fails the load with the file named.

### Running an agent under the sandbox

Built-in profiles are designed to run under `--sandbox`: the built-in `opencode`
adapter ran end to end under its shipped profile on 2026-12-09
([evidence](../evidence/2026-12-09-agentbox-builtin-opencode.md)), including a
data-file variant (2026-12-08), and the sandbox refuses — before launch, never
silently unsandboxed — profiles it cannot honour (no profile at all, an
unstageable home file, an invalid env name, a writable path that is the
filesystem root, the host home, inside the main tree or common git directory,
or inside a hidden credential subtree). Contract v3–v7 mechanics:

- `env` names variables whose host values are staged into the sandbox through a
  `0600` seed file the bootstrap sources before `exec` (v5) — e.g. `claude`'s
  `ANTHROPIC_API_KEY`. Unset variables are skipped; `PATH`, `HOME`, `LANG` and
  `TERM` are provided by agentbox itself and never staged.
- `read_only_paths` under the host home (a file ≤ 16 MiB, or a directory tree
  within caps) is staged host-side and copied into the sandbox `HOME` before
  the agent starts (v3 files, v4 trees incl. `opencode`'s npm cache when one
  exists). Paths outside the home ride agentbox's read-only host mount; hidden
  credential subtrees (`.ssh`, `.aws`, `.gnupg`, `.config/gh`) are excluded.
- `writable_paths` inside the worktree are part of the worktree itself; paths
  under the host home land in the sandbox `HOME`, which persists per agent
  across runs (v6, `--home-dir` at `<worktree-root>/sandbox-home/<agent>`);
  anywhere else is bound writable at its real absolute path via repeated
  `--writable-path` (v7), caller-owned and never removed by task cleanup.
- `network_hosts` becomes the proxy allowlist. Everything else is refused, and
  an agent that brings its own key over TLS works without any
  `[credentials.NAME]` entry. The shipped `opencode` profile allows only
  `opencode.ai`; custom provider hostnames belong in a data-file profile or in
  `ANTAKARSA_AGENTBOX_EXTRA_HOSTS` (widens every profile, hostnames only).
- Runtimes that reserve a large virtual address space (Bun/JSC, the JVM) need
  `ANTAKARSA_SANDBOX_MEMORY_MB` raised, because agentbox caps virtual memory with
  `RLIMIT_AS`. `opencode` needs about a terabyte of address space (a few hundred
  MB resident).

Recorded runs: [2026-12-08 data-file agent](../evidence/2026-12-08-agentbox-real-agent.md),
[2026-12-09 built-in opencode](../evidence/2026-12-09-agentbox-builtin-opencode.md),
[2026-12-10 directory seeding + extra hosts](../evidence/2026-12-10-agentbox-dir-seeding-extra-hosts.md),
[2026-12-10 env injection](../evidence/2026-12-10-agentbox-env-injection.md),
[2026-12-10 home persistence](../evidence/2026-12-10-agentbox-home-persistence.md) and
[2026-12-10 writable paths](../evidence/2026-12-10-agentbox-writable-paths.md).
A real `claude` run under the sandbox has not been demonstrated yet (no paid key
on the demo host); its profile is accepted at build time and env injection is
proven with a scripted agent.

## Completion, timeouts and blocked actions

- Every task has a timeout. A child that never exits is killed with its whole
  process group and recorded `timed_out`.
- A crash, a non-zero exit and a cancel are recorded as `failed`/`crashed`,
  `failed`/`nonzero_exit` and `killed`/`killed`.
- With the Direct runner a child **can** commit, change git config or write
  outside the worktree; Antakarsa cannot prevent it in Phase 3. Those commits are
  untrusted: the merge gate reviews the diff, checks conflicts and requires
  confirmation. Antakarsa still stages and commits the agent's changes from
  outside after a successful exit, and never makes `.git` hooks or config
  writable.
- A retrying child cannot trap the supervisor: the timeout ends it and the task
  fails clearly instead of hanging.

## Host plugins and subagents

- `agent_plugins` defaults to `inherit`, so a launched child loads the user's
  normal configuration and plugins; an orchestrator works inside the worktree.
- `none` runs the child without host plugins, but only when the adapter knows
  the flag. `doctor` reports this, and an unsupported request is rejected with a
  clear message before a worktree exists.
- A launched child cannot create a nested task: `ANTAKARSA_DEPTH=1` is set in
  its environment, and the core refuses to create tasks above zero. That guard
  does not stop the child from loading its own MCP configuration, so never add
  Antakarsa's server to a child's agent config; `doctor` and the plugins only
  register it for the host session.
- A child's own subagents and background agents are inside that one process
  group but outside Antakarsa's view. They multiply cost, and none of them is
  counted against the concurrency cap; the core counts one task as one agent
  process.

## Orchestrators calling Antakarsa as host

Host agents may bring their own orchestration: oh-my-openagent (OmO, which
ships as a native `omo` agent and as an OpenCode plugin), oh-my-pi's `task`
subagents, Claude Code subagents, or other plugins. Antakarsa touches them in
two ways only: as a **host** (it calls our MCP tools) and as a **child** (we
launch it headless; see "Completion, timeouts and blocked actions" and "Host
plugins and subagents" above). Any tool that can call MCP tools can be a host,
and any tool with a headless mode can be a child. Do not add special cases for
a specific orchestrator in the core.

- Orchestrators may restrict which of their agents can call MCP tools or
  delegate. Do not assume every agent in the host can reach our tools. Skills
  say which calls to make and keep `wait` on sensible timeouts instead of
  polling, because "keep going" or continuation mechanisms in the host can
  otherwise loop while tasks run.
- Host-side parallelism and Antakarsa tasks are different layers. Ours isolate
  work in a worktree and merge with checks. Skills steer hosts to use
  Antakarsa for parallel implementation work and their own subagents for
  in-session research.
- Do not claim support for a host that has not been tested (see
  `docs/host-matrix.md`).
- As a child, an orchestrator's skills may try to create branches, worktrees
  or commits. Antakarsa owns the worktree and, in `launch` mode, the commit.
  Never make `.git` metadata writable to make a plugin work.

## Real-agent evidence

Automated tests never call a real agent. The adapter flags, output parsers,
generic definitions and the supervision path are covered by tests using the
fake agent, whose scripted events are fed through each adapter's parser and
through a definition that completes on an event.

One run against a real agent has been recorded: `opencode v2.4.3` on native
Windows, launched through the built-in adapter with
`ANTAKARSA_AGENT_BIN_OPENCODE` naming the native executable. It created a file
inside the worktree with a `write` tool call, exited 0, was committed from
outside, and merged after a clean conflict check. The `--format json` record
shape the adapter parses (`type`, `sessionID`, `part.text`, `part.tool`,
`part.state`) was confirmed against that run. See the issue #5 comment for the
transcript.

A second real-agent run was made inside the sandbox rather than through the
built-in adapter: `opencode v2.4.3` as a data-file agent under `--sandbox` with
a real `agentbox` binary, its state in the sandbox `HOME`, egress limited to the
model provider, creating a file in the worktree and being refused when it tried
to write outside it
([evidence](../evidence/2026-12-08-agentbox-real-agent.md)).

The `gemini` adapter was checked against the installed Gemini CLI (`v0.51.0`):
`--version` works, our exact argv is accepted (only an authentication error
follows), and an unknown flag is rejected, which pins the flag names. No
headless run was possible: this machine's Gemini account is disabled, so no
model was called and no stream-json record was captured. The parser stays
defensive for that reason.

What that run does not cover: no sandbox or write confinement (the Direct
runner only), no `attach`, and no rendering of indicators by a host binding —
so the `attach` cell in `docs/host-matrix.md` stays unverified. The three-child
demo in `ROADMAP.md` (Claude Code, native omo with `ulw`, and a data-file agent)
is the phase exit step and has not been recorded.

A second real-host check covered the plugin side: with a throwaway repo holding
`.opencode/plugins/antakarsa/` (the package source plus an `exports` field), a
headless `opencode run --standalone` loaded the v2 server plugin, ran its setup,
passed the host-major and contract-version checks, and reported
`mcp connected server=antakarsa tools=8`. A marker-writing probe plugin also
loaded in the same mode, so plugin discovery itself is proven. That verifies
the server part only.

The package also ships a TUI part (`src/tui.ts`, the `./tui` export). It
follows the same task event stream, shows a task's terminal state as an
OpenCode toast (`info` for a clean finish, `warning` for anything else), and
keeps a one-line task summary in a `sidebar.content` entry. The summary
(active/total counts, merged/killed hidden) is fed by `antakarsa list-tasks
--json` — on load and debounced after lifecycle events — and a
`/antakarsa-tasks` command (palette + slash, alias `/ak-tasks`, no keybind)
opens the full list in a read-only `dialog.select` picker; selecting a row
only toasts its name, status, mode, branch and worktree path (no navigation,
merge or kill from the TUI). The sidebar render
reads the host's own reactive `storage.memory` store and returns a `<text>`
element built with `@opentui/solid` (`createElement` + `insert`) — the
package's only runtime dependency. A plain-string render was tried first and a
real TUI rejected it (`crashed in slot sidebar.content: rendered bare text;
wrap it in <text>`, 2026-12-10); probes against the real host confirmed only a
real element renders, whether created directly or through the `@opentui/solid`
JSX runtime.

That part has been loaded by a real TUI, and a toast has been rendered. A
hidden `opencode --standalone --print-logs --log-level debug` in a throwaway
repo logged `stage=setup plugin=antakarsa role=cli` with no error, with
`antakarsa events --repo <dir> --json --follow` as a live child, so the host
and contract checks passed, the binary was found and the stream started. A task
created while that TUI ran produced a captured screen frame containing the
`Antakarsa` toast with `t_cff9fc completed (clean_exit)`, so the whole chain
event → `indicatorFor` → `ui.toast.show` → rendered toast is observed, not just
unit-tested. The sidebar entry has since been observed rendering in a session
view of a real TUI: after the bare-string crash above was fixed, a fake-agent
task (`t_bc27058296836685a935ee42`) completed and the sidebar showed
`Antakarsa: t_bc2705 completed (clean_exit)` (wrapped across two rows, no
`crashed in slot` text), having been empty before the event — so the claim is
reactive as well as rendered. That observation predates the summary/picker
above: as of 2026-12-11 they are implemented and covered by fake-host unit
tests, and the plugin loads `active` (server+tui) after a location reload,
but no real-TUI frame of the summary line or the picker has been captured
yet — that manual check is still pending, so treat the picker as unverified
on a real host. Both earlier surfaces are observed; whether a toast
or a sidebar entry is the right surface is still undecided, and `attach`
remains unverified (round 3 in `docs/host-matrix.md`: a `tool.transform`
guard does intercept subagent file-tool calls, but the shell tool defeats
it).
