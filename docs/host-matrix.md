# Host matrix

No `attach` binding is verified for any host. Cells below record only what was
actually observed — `unverified` means no real-host check has proved that cell
yet, and a demo on a real host does not promote a claim beyond what it showed.
(OpenCode v2 `launch` is the one observed cell; see its row.)

Phase 3 adds launch adapters for `opencode`, `claude` and native `omo`, plus data-file agents
through the generic adapter. Those adapters run through the Direct
runner unless a task asks for `--sandbox`; Direct is not a sandbox. With a real
`agentbox` binary, the optional `Agentbox` runner confines the child to the
worktree (plus the profile's paths under the sandbox `HOME`); on 2026-12-09 a
built-in `opencode` task ran end to end under `--sandbox` with its shipped
profile — see
[evidence/2026-12-09-agentbox-builtin-opencode.md](evidence/2026-12-09-agentbox-builtin-opencode.md)
for what that does and does not prove (at that date `claude` remained refused
on its environment keys). Contract v4 (2026-12-10) additionally seeds read-only
directory trees into the sandbox `HOME` — the shipped `opencode` profile now
seeds its npm plugin cache when one exists — and
`ANTAKARSA_AGENTBOX_EXTRA_HOSTS` can widen a profile's egress allowlist at
launch; see
[evidence/2026-12-10-agentbox-dir-seeding-extra-hosts.md](evidence/2026-12-10-agentbox-dir-seeding-extra-hosts.md).
Contract v5 (2026-12-10) stages profile env values set on the host (for
example `claude`'s `ANTHROPIC_API_KEY`) into the sandbox through the bootstrap
seed file, so that profile is no longer refused before launch; a real
`claude` run under the sandbox still has not been done (no paid key on the
demo host). See
[evidence/2026-12-10-agentbox-env-injection.md](evidence/2026-12-10-agentbox-env-injection.md).
Contract v6 (2026-12-10) persists the sandbox `HOME` per agent through
agentbox `--home-dir`: Antakarsa wires `<worktree-root>/sandbox-home/<agent>`,
created mode 0700 and never removed by task cleanup, so agent state
survives across that agent's sandboxed runs. See
[evidence/2026-12-10-agentbox-home-persistence.md](evidence/2026-12-10-agentbox-home-persistence.md).
Contract v7 (2026-12-10) binds writable profile paths outside the
worktree and home at their real absolute paths through repeated agentbox
`--writable-path` flags: caller-owned directories Antakarsa creates mode
0700 and never removes, with the filesystem root, host home, main
working tree, common git directory and hidden credential subtrees
refused. See
[evidence/2026-12-10-agentbox-writable-paths.md](evidence/2026-12-10-agentbox-writable-paths.md).
Neither mode moves a host session into the worktree, so they change
no cell in this table: `launch` works through the CLI and MCP surfaces, and
`attach` stays unverified everywhere. Adapter details,
including completion rules and how to add an agent with a data file, are in
[docs/agents/adapters.md](agents/adapters.md).

| Host | `attach` | `launch` | Notes |
|---|---|---|---|
| Claude Code | unverified | unverified | Native `EnterWorktree` candidate; needs Phase 0 check. |
| OpenCode v2 | unverified | `launch` | Only v2 is in scope; the v1 plugin and adapter were removed. A built-in `launch` task ran against real `opencode v2.4.3` end to end, and the v2 server plugin loaded in a headless `opencode run --standalone`, registered `antakarsa` with all 8 MCP tools. The toast-only TUI part loads in a real TUI, follows the event stream and rendered a task toast in a captured frame. `attach` remains unverified: the v2 plugin API does expose `session.move` and a live session was moved into a directory by a plugin (2026-12-08). Round 3 (2026-12-10) found a guard shape that does cover subagents for structured file tools — wrapping native tool `execute` through `ctx.tool.transform` — but the shell tool defeats it (see round 3 below), so no complete write guard has been demonstrated. |
| Codex | unverified | unverified | Interactive `/cd` cannot be invoked by the agent; default to `launch`. |
| native omo | unverified | unverified | Needs a Phase 0 check. |
| oh-my-pi / Pi | unverified | unverified | `launch` only until a binding is proven. |
| Gemini CLI | unverified | unverified | Built-in adapter exists (`docs/agents/adapters.md`); not yet run end to end. |
| Copilot CLI | unverified | unverified | Adapter still to be written. |
| Others | unsupported | generic adapter | Add through a data file, no Go change. |

Until a row is proven, skills must use `launch`. `attach` is never sandboxed:
Antakarsa starts no process and cannot confine the host session. If a user asks
for a sandbox, use `launch`.

## Candidate attach mechanisms

**Everything below is unverified until a test or a documented manual check proves it.**
Record results here and do not claim support before then. (Moved from AGENTS.md,
which keeps only the host-binding principles.)

| Host | `attach` candidate | `launch` | Open questions |
|---|---|---|---|
| Claude Code | Native `EnterWorktree` tool moves cwd, write access and project config; possibly limited to worktrees under `.claude/worktrees/`. Worktree-creation hooks may let Antakarsa create the tree. | `claude -p` (headless) | Can it enter a worktree Antakarsa created? Do subagents inherit it? |
| OpenCode v2 | `ctx.session.move` moves a live session into a worktree (verified from a plugin tool). Write guards from config `permissions`, `session.update` rules and agent transforms confine the main session but not subagents; a round-3 `ctx.tool.transform` guard that wraps tool `execute` does intercept subagent file-tool calls, but not the shell tool, so `attach` stays unverified. A TUI plugin can render indicators through `ui.toast.show` and `ui.slot`. | `opencode run` | Can any in-process guard also cover the shell tool? Does the TUI plugin load under headless `run`? Phase 0 observed: `launch` works in a linked worktree, a slow MCP server is not dropped, subagents inherit the working directory but not our MCP tools; attach probes are recorded below. |
| Codex | Interactive `/cd` exists as a user command in recent versions, so the agent cannot call it. Default to `launch`. | `codex exec` with `--cd` | Does workspace-write keep `.git` read-only inside a linked worktree, and what does that do to Antakarsa's own commit step? |
| omo (native) | None known. Default to `launch`. | `omo -p --mode json`, prompt on stdin (reported by third-party tooling, unverified) | Does it wait for its background agents and todos before exiting? Does it load our MCP server from `.omo/mcp.json` or `~/.omo/agent/mcp.json`, and can its subagents call it? Does `ulw` in the user's message to a host session also trigger ultrawork in the host? |
| oh-my-pi (omp) | `/move` and `/wt` slash commands exist; unknown whether the agent can invoke them. Default to `launch`. | `omp -p` | Does omp load our MCP server natively, or only through `pi-plugin`? |
| Pi | None known. | headless mode | |
| Others | None. | their headless mode, if any, or the `generic` adapter | |

## Phase 0 check results

Observed on 2026-12-07 on native Windows 11 with WSL2 Ubuntu 24.04. These are
partial results: the opencode checks are done, while the checks that need
`claude`, `codex`, network probing or concurrency runs are still blocked (see
the end of this section).

| Tool | Windows | WSL2 |
|---|---|---|
| `claude` | installed (npm shim) | installed (npm shim via `/mnt/c`) |
| `opencode` | v2.4.3 | installed (`~/.cargo/bin`) |
| `gemini` | installed (npm shim) | installed (npm shim via `/mnt/c`) |
| `agentbox` | not installed | installed (`~/.cargo/bin`) |
| `bwrap` | n/a | installed |
| `omo`, `codex`, `omp`/`pi` | not installed | not installed |

**Check 4 (git in a linked worktree whose common git dir is read-only).**
WSL2, git 2.43.0. From the worktree, `git status`, `git diff` and `git log`
work. `git add` and `git commit` both fail with
`Unable to create '.../.git/worktrees/wt/index.lock': Permission denied`, so a
sandboxed child cannot even stage. `git config core.foo bar` fails with
`could not lock config file .../.git/config`, and writing a hook under the
common `.git/hooks` is denied. This matches the policy: Antakarsa stages and
commits from outside. The blocked `git add`, not only the blocked commit, must
be documented for the child. Whether a real agent loops on these failures has
not been observed yet.

**Check 6 (MCP startup, Antakarsa half).** The `initialize` round trip of
`antakarsa mcp`, measured from process start on Windows: 72.5, 39.8 and 45.0 ms,
fastest 39.8 ms. Well under the roughly 250 ms headless-discovery budget. The
omo half (whether omo drops slow MCP servers) is not tested.

**Still blocked:** check 5 needs `claude` and `codex`, and the paid-model
question keeps it from running for now.

### opencode as the worked example

`omo` is not available on this machine, so the checks are re-pointed at
`opencode v2.4.3` in WSL2, which is the host agent used here.

- **Checks 1 and 8 (headless run in a linked worktree).** Observed. A headless
  `opencode run --standalone --auto --format json` in a linked worktree (`.git`
  is a file) created its file inside the worktree, left the main tree clean,
  made no commit, and exited 0. The event types seen were `step_start`, `text`,
  `tool_use`, `tool`, `step_finish` and `retry`, with `sessionID` and
  `part.text`/`part.type`, matching what the adapter parses. Provider errors
  appear as `retry` events (`provider.quota`, `provider.free-limit`, ...) and a
  later successful attempt still exits 0.
- **Check 4, agent half (blocked commit).** Observed. With the common
  git dir read-only, opencode created the file, `git add`/`git commit` failed
  with `Unable to create .../index.lock: Permission denied` (exit 128), and it
  reported the exact error and stopped instead of looping. An earlier run also
  hit provider quota fallback and ended with a `provider.no-route` error, so its
  non-zero exit was not attributable to the git failure alone. A clean retest on
  a free model exited 0 with exactly one `git add` attempt, no commit attempt
  and no retry: it said `git add hello.txt` failed and, per instruction, it would
  not run the commit. Note that opencode records git snapshots internally
  (events carry `snapshot` hashes), which a read-only common git dir may affect.
- **Check 6, host half.** Observed. `opencode mcp list` reports configured MCP
  servers and their status without a model call, but that status is racy (an
  0 s server came back `pending` once and `connected` twice), so it proves
  nothing on its own. The real test: a headless `opencode run` with only one
  MCP server configured whose startup takes 12 s (`sleep 12` before
  `exec antakarsa mcp`). opencode still connected to it and the model called
  `slowant.list_tasks`, so opencode does not drop a slow MCP server in headless
  mode. Separately, a headless run with the normal `antak` MCP server called
  `tools.antak.list_tasks({})` and got `{"tasks":[]}` back, on a free model
  (`opencode/deepseek-v4.1-flash-free`, reported cost 0).
- **Check 2, subagent part.** Observed in a linked worktree. An `explorer`
  subagent launched by the parent inherited the working directory (it reported
  `CWD: /tmp/ak-p0sub/wt`, the worktree) and its writes landed there. It did
  **not** inherit the parent's MCP tools: it reported `MCP list_tasks
  available: no`, with two `search` calls returning no antakarsa server or
  `list_tasks` tool. So subagents share the worktree, but Antakarsa's MCP
  tools are not automatically reachable from them.
- **Checks 3 and 7 (sandbox probe, concurrency).** Static half of check 3
  observed. `agentbox 0.1.0` in WSL2 reports bubblewrap 0.9.0 and Landlock
  ABI 1 enforced. With `--net off` and only the project directory writable:
  `opencode --version` exits 0, but anything that loads the provider/model
  list (`opencode models`, `opencode debug agents`) hits the memory limit at
  4 and 8 GiB and only succeeds at 16 GiB. opencode (bun) reserves far more
  address space than it uses, so a sandbox profile must allow at least 16 GiB
  or leave the limit unset. The hard process limit is not enforced without a
  delegated cgroup v2 subtree (agentbox says so on stderr and observes the
  count instead). agentbox emits JSON lines: `started`, `stdout`, `limit_hit`,
  `exited`. Under `--net proxy` (the credential proxy) a sandboxed run with
  only `opencode.ai` allowed completed and wrote its file (exit 0); with only
  `models.dev` or only `models.opencode.ai` allowed, the proxy refused the
  tunnel (403). So a model run needs `opencode.ai`; `models.opencode.ai` is
  fetched for the model catalog but is not required when `-m` names the model.
  A full run with tools hit the memory limit at 16 GiB and succeeded at 32 GiB
  (host RAM is about 8 GB; this is reserved address space, not usage).
- **Check 7 (concurrency).** Observed. Three headless opencode runs in three
  separate linked worktrees at the same time all exited 0 and each wrote only
  its own file; nothing crossed between the worktrees.

### opencode attach mechanism (2026-12-08)

The OpenCode v2 server plugin API is richer than the earlier candidate table
assumed. From <https://opencode.ai/docs/build/plugins/server> and the installed
`@opencode/plugin` types, a plugin can call
`ctx.session.move({ sessionID, directory, delivery? })`,
`ctx.session.update({ sessionID, permissions })` (a `PermissionRuleset` is an
ordered array of `{ action, resource, effect }`), edit every agent's
`permissions` through `ctx.agent.transform`, and register a worktree strategy
through `ctx.worktree.transform`. So a plugin *can* move a live session; the
open question is confinement.

Observed with free models in WSL2, each in a throwaway git repo under `/tmp`:

- **Move works.** A local plugin's prompt hook called `session.move` to
  `/tmp/ak-move/wt`. The bash tool then reported `pwd` as `/tmp/ak-move/wt` and
  its file was created there, not in the original directory. A subagent later
  inherited that moved working directory too (its relative write landed in the
  worktree).
- **Session-scoped deny covers the main session only.** With
  `permissions: [{ action: "edit", resource: "<repo>/**", effect: "deny" }]`
  set through `session.update`, the main session's write to the repo was
  rejected (`permission.rejected`) while a write in the worktree succeeded.
  An `explorer` subagent started afterwards still wrote into the repo, so the
  rule was not inherited by that child, although the docs say child sessions
  inherit the rules in effect when they are created.
- **Agent-level deny had no observed effect.** Appending the same rule to every
  agent through `agent.transform` did not block either the main session or the
  subagent.
- **Config-level deny is scoped by location.** With the rule in
  `.opencode/opencode.json`, the moved main session was *not* blocked, while a
  subagent session created in the repo *was*. Likely the rules load per
  location and the moved session sits in the worktree, which has no config;
  not yet proven.
- **Move from a tool works.** A plugin tool registered through
  `ctx.tool.transform` called `session.move` with `context.sessionID`. The next
  shell call ran with `workdir` set to the worktree, and the file it wrote
  landed there, not in the repo. This is the shape a host binding would use.
- **No guard covered a subagent even combined.** With a config deny, a
  prompt-hook `session.update` deny and an `agent.transform` deny active at the
  same time, the main session's write to the repo was blocked and a worktree
  write was allowed, but a `fixer` subagent still wrote into the repo.
  `opencode debug agents` shows the deny rules do reach the build agent's
  permission list, so transforms apply; they just do not confine child
  sessions. An `explorer` child refused to write because that agent is
  read-only, which proves nothing.

Consequence: `attach` is technically reachable for OpenCode v2 through
`session.move` (from a hook or a tool), but no write guard that also covers
subagents has been demonstrated, so `attach` stays unverified and `launch`
stays the default.

### opencode attach probe round 3: tool-transform guard (2026-12-10)

Rounds 1–2 only tried permission rulesets, which never reached subagent
sessions. Round 3 tried a different mechanism: a v2 server plugin
(`{ id, setup }` — the host loader rejects the legacy function export) that
uses `ctx.tool.transform`'s draft `update` to wrap the native tools'
`execute` functions (`write`, `edit`, `patch`, `shell`) and block calls whose
resolved target path falls outside an allowed worktree directory inside the
scratch repo. Runs were headless `opencode run --standalone` in a throwaway
repo (`~/ak-attach3`), so each run got a fresh plugin setup. (An allowed
directory *outside* the project was auto-rejected by the host's
`external_directory` permission before the guard was even consulted, which
is why the worktree sat inside the repo for these probes.)

- **Main session confined for file tools.** A write inside the worktree
  succeeded; a write to the repo root was blocked
  (`guardprobe: blocked write outside allowed dir`), and the file was
  absent. An `edit` to the repo `README.md` was likewise blocked, leaving
  the file unchanged.
- **Subagent confined for file tools — new.** The main agent delegated to a
  `fixer` subagent (session `ses_da1b51192ffe9iTFcRlWmuqZp4`): its write
  inside the worktree succeeded and its write to the repo root was blocked
  with no file created. This is the first guard shape observed intercepting
  a subagent's tool calls, because the wrap is on the tool implementation
  itself rather than on a per-session ruleset.
- **`patch` wrapped but never invoked — unproven.** `patch` was wrapped at
  registration, but the agent's tool-catalog search returned no patch tool,
  so it never called one; no patch call was blocked or allowed. Patch
  coverage is therefore not evidence either way.
- **Shell defeats the guard.** With the shell tool only logged, a shell
  redirect created a file in the repo root. With string matching enabled,
  an absolute-path redirect was blocked once — and the agent immediately
  retried with a relative path and an explicit `workdir`, which succeeded.
  Command-string inspection is not confinement: relative paths, `cd`,
  variables and interpreters all bypass it, and the agent adapts.

Consequence: a `tool.transform` execute-wrap can confine the structured file
tools (`write`, `edit` proven; `patch` untested) for the main session *and*
its subagents — strictly stronger than the permission shapes of rounds 1–2.
But `attach` also requires that subagents cannot write to the main tree by
any means, and the shell tool is such a means. So `attach` remains
**unverified** and `launch` remains the default for OpenCode v2. Untried
surfaces (`ctx.tool.hook`, `ctx.session.hook`, `ctx.permission.hook`,
`ctx.shell.hook`) are still in-process inspection, not OS-level confinement;
none would change the shell verdict.

### Issue #8 demo, opencode-only (2026-12-09)

WSL2 Ubuntu-24.04, `antakarsa` @7c7eb54 built with `CGO_ENABLED=0`,
`opencode v2.4.3`, scratch repo `~/ak-demo`. The planned claude/omo/gemini
children did not run: there is no paid account for claude or omo here
(Gemini's free AI Studio key path exists but was not used). Both tasks got
the prompt `use antakarsa, ulw add auth` verbatim — `ulw` loaded the
ultrawork skill in both child logs, so the prompt was not stripped.

- **Generic adapter (data-file `opencode-data` twin): full loop observed.**
  The child completed `clean_exit` (exit 0), Antakarsa committed its
  worktree, `check-conflicts` was clean and `merge-task` merged it
  (merge commit `32b35da` in the scratch repo). The child read "add auth"
  as narrowing `opencode-data.json`'s sandbox profile to a credential
  boundary and documented it in `agents/opencode-data.auth.md`.
- **Wart (fixed):** the child's `.ak/antakarsa.db` (created inside its
  worktree when the child ran the antakarsa CLI there) was swept into
  Antakarsa's completion commit. Root cause: the base branch's
  `.gitignore` has no `.ak/` rule — the first-create append is an
  uncommitted edit in the main worktree by design — so `.ak/` inside a
  child worktree is not ignored. Staging (`git.AddAll`) now excludes
  `.ak/` explicitly (`:(exclude).ak`), pinned by a regression test.
- **Built-in `opencode` adapter: started, then stalled — supervisor,
  not child, was the failure.** The child worked in its worktree
  (loaded ultrawork, inspected the sibling task through the CLI), then
  its headless shell commands were backgrounded by opencode and never
  reported back; its last log step was 05:10:41Z. The child process
  exited a few minutes later, but the task stayed `running` past its
  1800 s timeout and `kill-task` failed with "no such process".
  Nothing was written or merged. Post-hoc diagnosis (same day): the
  supervisor process was gone with the launching WSL session —
  `spawnSupervisor` started it with no `SysProcAttr`, so it inherited
  the session and was torn down when the demo script's session ended,
  leaving the child orphaned and the row frozen at its last update
  (05:10:41Z). An early theory — a backgrounded grandchild holding the
  child's stdout pipe forever — was tested and refuted (`exec.Cmd.Wait`
  closes the pipes; the regression test passes with and without the
  drain bound). Fixes: the supervisor now detaches (`Setsid` on unix,
  `DETACHED_PROCESS` on Windows) and was verified to survive a WSL
  session exit and settle its task `completed/clean_exit`; the
  runner's post-`Wait` pipe drain is bounded as defence in depth; and
  `kill-task` tolerates an already-dead child (ESRCH) instead of
  bailing before marking the task. Built-in-adapter completion through
  a full real run is not proven by this run (the generic adapter's loop
  above, and earlier runs noted in the table, are); the follow-up re-run
  below proves it.
- **Detection:** `doctor` in the demo repo detects claude 2.1.337, omo
  5.1.101, opencode v2.4.3 and agentbox 0.1.0 (installed for the originally
  planned demo; omo was then skipped).

### Issue #8 follow-up: built-in opencode re-run (2026-12-09)

WSL2 Ubuntu-24.04, `antakarsa` built from `c27426e` with `CGO_ENABLED=0`
(`~/go-sdk/bin/go`), `opencode v2.4.3` (`opencode --version` on this
host), fresh scratch repo `~/ak-demo8`. Prompt, verbatim: `ulw add auth:
create a minimal placeholder auth module in the worktree — auth.py with
in-memory register/login functions and AUTH.md documenting it as a
placeholder only (no real credentials, no network calls).`

- **Full loop observed.** Task `t_1499b464decb0f1a316c1570` settled
  `completed`/`clean_exit`, exit 0 (created 08:23:39Z, last update
  08:25:43Z) — across separate WSL client sessions: `create-task`
  returned in one session, status polling happened in later ones, and
  the detached supervisor (pid 958) kept updating the row. The
  session-death stall above did not recur.
- **Child worked in the worktree only.** Its first shell call ran `pwd`
  in `.ak/worktree-auth-opencode`; it created only `auth.py` and
  `AUTH.md`, smoke-tested them, and ended with "No commit was made."
- **Antakarsa committed from outside** (`eaffd86`, "task <id>", 2 files,
  51 insertions). `get-diff` showed only those files;
  `check-conflicts` was clean; `merge-task --confirm` merged
  (`7eb97ed` on scratch `main`; `ls-tree main` shows both files).
- **Detection:** `doctor` reported opencode `found`, `launch: true`,
  `plugins_none: false` (no version field reported for opencode).

Caveats, honestly:

- The ultrawork skill load observed in the generic-adapter run above
  was **not** observed here (`ultrawork` appears nowhere in the child
  log; the child executed the task directly). Prompt passage remains
  verbatim by construction; this run proves the built-in adapter, not
  orchestrator-in-child behaviour.
- Merge without `refresh_base` advanced scratch `main` without
  refreshing the checked-out tree (`git status` shows the merged files
  as deleted in the checkout). The worktree and branch remain after
  merge until removed.
- The claude, omo and gemini children still have not run (no paid
  account on this host), so the three-child Phase 3 exit criterion in
  #8 remains unmet; this closes only the built-in-opencode leg.

## Indicators from the event stream

`packages/opencode-v2-plugin` and `packages/pi-plugin` each export
`startEventStream`, `parseEventLine` and `indicatorFor` from their own
`src/events.ts`. They follow `antakarsa events --json
--follow` and turn lifecycle records into host-neutral `Indicator` values: a
finished task, a merge, a kill. A binding decides how to render one; the shim
picks no toast, status line or sidebar entry.

The OpenCode v2 package now ships a TUI part that renders toasts: it calls
`startEventStream` from `setup`, shows each `Indicator` with `ui.toast.show`,
and stops the stream from the cleanup function it returns. A real TUI has
loaded it, started the stream and rendered a task toast (see
`docs/agents/adapters.md`), so OpenCode v2 is the first host observed rendering
an indicator. The part also claims a `sidebar.content` entry over the host's
reactive storage store. The first version rendered a plain string, and a real
TUI (2026-12-10) rejected it: `antakarsa crashed in slot sidebar.content:
rendered bare text; wrap it in <text>`. The render now returns a `<text>`
element built with `@opentui/solid` (`createElement` + `insert`), the package's
only runtime dependency. A follow-up real-TUI run in a session view then
observed the entry rendering reactively — empty before the event, the latest
indicator after it — with no crash text, so both toasts and the sidebar count
as evidence. The entry has since changed from latest-indicator text to a
one-line summary fed by `antakarsa list-tasks --json` (a stat-first,
non-creating read: with no database yet it returns an empty list and creates
no `.ak/`), and the part registers `/antakarsa-tasks` via `keymap.layer`
opening a read-only `dialog.select`. Those use documented v2 shapes and are
fake-host tested; the summary/picker have no captured real-TUI frame yet.
A binding still owns when the stream starts and stops; the
shim deliberately does not start a child without a cleanup path, and the
stream remains a library for any host without a part of its own.
