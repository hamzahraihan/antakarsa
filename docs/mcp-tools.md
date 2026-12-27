# MCP tools

`antakarsa mcp` is a stdio JSON-RPC 2.0 server exposing the ten task tools
below. The same operations are available through the CLI (`cmd/antakarsa`). The
schemas in `schemas/` are the source of truth for argument and result shapes.
The contract version is `1.22.0`; the binary version is `0.2.0`.

The server writes protocol messages only to stdout and logs only to stderr. It
answers `initialize` before opening a database or running git, so a headless
host does not drop it before the first turn. Messages are compact JSON objects
separated by newlines. `ping` is answered; `notifications/initialized` and
`notifications/cancelled` produce no response. `resources/list` and
`resources/read` expose task logs.

All tools take structured arguments. Prompts are passed through verbatim:
orchestrator keywords are never parsed or rewritten.

`create_task`'s `agent` names a per-task adapter and wins over the adapter the
server started with. It is resolved against the registry before a worktree
exists, so an unknown name returns a tool error and leaves nothing behind.
Without it, the server's `--agent` value, `ANTAKARSA_AGENT`, then the scripted
`fake` agent apply, in that order.

`ANTAKARSA_WORKTREE_ROOT` sets the default worktree root for new tasks when a
`create_task` call passes neither `worktree_root` nor `host_root`. Precedence:
`worktree_root` > `host_root` > `ANTAKARSA_WORKTREE_ROOT` > `<repo>/.ak`.
Relative values resolve against the repository root; a root outside the
repository is a caller choice and is never added to `.gitignore`.

`on_collision` selects what happens when the requested slug's worktree path
`<root>/worktree-<slug>` or branch `ak/<slug>` already exists. `suffix` is the
default and keeps the historical behavior of picking the first free `slug-2`,
`slug-3`, ... name. `fail` refuses before reserving a slot or creating
anything, returning a structured `conflict` error whose message and `details`
name the requested name/slug and which of the requested `worktree_path` and
`branch` are taken (`path_exists`, `branch_exists`, `collision` =
`path`, `branch` or `path_and_branch`). The CLI flag is `--on-collision`.

`session_status` and the per-session limit use one store rule and one session
bucket. The store scope is the repository the command or server is wired to
(`<repo>/.ak/antakarsa.db`): entries in another repository's store are never
counted, even when they carry the same host session id. Within that store the
bucket is the session id stamped on tasks at create (`--session` on the CLI or
the MCP server; empty means the default session, reported as `(default)` and
also covering legacy tasks whose `session_id` is NULL). "Active" means every
non-terminal task (`attached`, `running`, `conflicted`) plus live reservations
for the bucket; `completed`, `failed`, `timed_out`, `killed` and `merged` rows
are not counted. `limit` is the configured per-session cap (default 8) and
`remaining` is `limit - active_count`, floored at 0. `active_tasks` lists the
same rows the cap counts, newest first; an entry carries `task_id`, `kind`
(`task` or `reservation`), `name` (null for a live reservation), `repo_root`
(the service repository for a reservation), `mode`, `status` (the task status
or `reserved`) and `created_at`.

| Tool | Arguments | Result | Behaviour |
|---|---|---|---|
| `create_task` | `name`, `prompt`, `mode`, optional `worktree_root`, `host_root`, `timeout`, `agent_plugins`, `agent`, `on_collision` | `task_id`, `worktree_path`, `branch`, `repo_root`, `mode`, `status`, `pid`, `timeout`, `gitignore_warning` | Creates a worktree and branch, records the task and returns immediately. `launch` starts the agent; `attach` only records the task. `on_collision` is `suffix` (default, numeric suffix) or `fail` (refuse with a conflict error naming the colliding path/branch). |
| `list_tasks` | optional `status`, `limit`, `cursor` | `tasks[]`, optional `next_cursor` | Returns tasks newest first; filter by any status. Without `limit` and `cursor` it returns every row, as before. `limit` (must be > 0) bounds the page; pass a page's `next_cursor` back as `cursor` and loop until `next_cursor` is absent. `cursor` alone pages with a default limit of 50. An undecodable cursor is invalid input. |
| `session_status` | none | `session`, `limit`, `active_count`, `remaining`, `active_tasks[]` | Reports the configured session bucket's non-terminal tasks and live reservations (the same rows the per-session limit counts), the configured limit and the remaining slots. Matches the CLI `session-status`. |
| `get_status` | `task_id` | `task_id`, `name`, `mode`, `status`, `outcome`, `pid`, `session_id`, `branch`, `base_branch`, `worktree_path`, `repo_root`, `exit_code`, `tokens_in`, `tokens_out`, `cost_usd`, `reason`, `violations`, `created_at`, `updated_at` | Reports the persisted state; `outcome` distinguishes clean exit, crash, timeout and kill. `reason` carries Antakarsa's own explanation of a refused launch or adapter failure, and is null after a clean exit. A sandboxed launch reports the blocked actions it hit in `violations`. `tokens_in`, `tokens_out` and `cost_usd` are the lifetime usage totals the agent adapter reported for the task, across all runs including resumed ones, where each run's usage is aggregated from its events (summed per-step, latest for cumulative) and added to the totals; each is null when the adapter never reported usage, and zero when it reported zero. |
| `wait` | `task_ids[]`, `timeout` | `outcome`, `finished[]`, `pending[]`, `tasks[]` | Returns when any listed task finishes or the timeout expires. |
| `get_diff` | `task_id`, optional `stat` | `task_id`, `branch`, `base_branch`, `diff`, `stat` | Returns the reviewable diff of the task branch against its base. |
| `check_conflicts` | `task_id` | `task_id`, `branch`, `base_branch`, `conflicted`, `conflicts[]` | Runs `git merge-tree --write-tree` without touching any working tree. |
| `merge_task` | `task_id`, `confirm`, optional `refresh_base` | `task_id`, `branch`, `base_branch`, `status`, `merged`, `commit`, `reason`, optional `warning` | Merges only after confirmation, a clean conflict check and a non-empty diff; a still-running task is refused. By default only the base ref advances and no working tree is touched. With `refresh_base: true`, fast-forwards a checked-out base branch when git can do so safely; otherwise it advances the ref and returns a `warning` describing the refresh problem. |
| `kill_task` | `task_id`, `confirm`, optional `force` | `task_id`, `status`, `worktree_path`, `branch`, `removed`, `worktree_removed`, `branch_deleted`, `reason` | Stops a running agent and removes its worktree and branch. Refuses a dirty or unmerged worktree without `force`, and an attached worktree always needs `force`. |
| `resume_task` | `task_id`, `prompt`, optional `timeout` | `task_id`, `worktree_path`, `branch`, `repo_root`, `mode`, `status`, `pid`, `timeout`, `gitignore_warning` | Resumes a launch task in failed, timed_out, completed or conflicted status by continuing its recorded agent session in the same worktree and branch. The prompt overwrites the stored prompt verbatim; an omitted or zero timeout reuses the stored timeout. Returns immediately with the task running. |

`kill_task` stops a running agent and then cleans up. Before deleting the
branch it prunes stale git worktree registrations, so a branch whose worktree
directory was removed outside git can still be deleted. `worktree_removed` and
`branch_deleted` report each removal independently: true when the worktree
directory or branch is absent after the kill (removed now or already absent,
including a branch that was already deleted before a non-force kill). `removed`
is true only when both are true, and `reason` is always present in the result:
it is null only when both are removed and names what was left behind whenever
any removal flag is false. Refusals before removal (missing confirmation, stale
PID, or a dirty, unmerged or attached worktree without `force`) return an error
whose `details` carry the same refusal result (`task_id`, `status`,
`worktree_path`, `branch`, `removed`, `worktree_removed`, `branch_deleted`, and
`reason`, with all three removal flags false) plus `reasons`, while the message
explains the refusal. Once removal is allowed, a failed worktree removal or branch
deletion is reported in those fields (`removed: false`, the affected flag false,
and `reason` naming the failure) with `status: killed`, not as an error, because
the agent is already stopped and the result is the caller's record of what
remains on disk. `force` removes the worktree with `git worktree remove --force`
and deletes the branch with `git branch -D`; without it a dirty worktree or
unmerged branch is refused, and an attached worktree is always refused. A branch
that is gone after the kill counts as deleted.

Statuses: `attached`, `running`, `completed`, `failed`, `timed_out`, `killed`,
`conflicted`, `merged`. Outcomes: `unknown`, `clean_exit`, `nonzero_exit`,
`crashed`, `timed_out`, `killed`.

Task logs are MCP resources at `antakarsa://task/<task_id>/log`, with
`text/plain` contents built from persisted task events. The task ID must match
`^[A-Za-z0-9_-]{1,128}$`; path traversal is refused.

A tool-level failure is returned as a result with `isError: true`, so a bad
call cannot tear down the protocol stream. `content` carries one readable text
block (the error message plus an actionable hint where one applies) and
`structuredContent` carries the error envelope: `ok` false, `error` (the raw
message), `code` (a stable machine-readable code) and `details` (a structured
object when the service attached context, otherwise null). Protocol failures
(parse error, invalid request, unknown method, invalid params, internal error)
use JSON-RPC error codes -32700, -32600, -32601, -32602 and -32603. A panic is
recovered at the request boundary and returned as -32603; the next request
still succeeds. Destructive tools keep the same `confirm` and `force` arguments
over MCP as over the CLI.

The envelope is defined by `$defs.Envelope` in `schemas/common.json`. Every
CLI command run with `--json` writes the same envelope to stdout when it fails
and still writes the human-readable error to stderr, with exit codes unchanged:

- `invalid_input` (`ErrInvalidInput`, exit 2): an argument or flag failed validation.
- `not_found` (`ErrNotFound`, exit 1): no task matches the identifier.
- `conflict` (`ErrConflict`, exit 3): the merge conflicts with the base branch (`details`: `task_id`, `branch`, `base_branch`, `conflicts`), or `create_task` with `on_collision: "fail"` found the requested worktree path or branch already taken (`details`: `name`, `slug`, `worktree_path`, `branch`, `path_exists`, `branch_exists`, `collision` = `path`, `branch` or `path_and_branch`, `policy`).
- `checks_failed` (`ErrChecksFailed`, exit 4): the merge gate checks did not pass.
- `needs_confirmation` (`ErrNeedsConfirmation`, exit 1): a destructive call lacked `confirm: true`.
- `has_changes` (`ErrHasChanges`, exit 1) and `dirty_worktree` (`ErrDirtyWorktree`, exit 1): the worktree has uncommitted changes or unmerged commits; both codes are kept for compatibility and map to the same force hint. A `kill_task` refusal carries the refusal result fields plus `reasons` in `details`.
- `session_task_limit` (`ErrMaxTasks`, exit 1): the per-session limit or the global concurrency cap was reached. A per-session refusal carries `details.limit_kind` `"session"` with `session`, `limit`, `active_count`, `remaining` and `active_tasks` (the same entries as `session_status`, one per counted slot); a concurrency refusal carries `limit_kind` `"concurrency"` and `max_concurrent`.
- `agent_failure` (`ErrAgentFailed`, exit 1): the agent process exited unsuccessfully.
- `timeout` (`ErrTimeout`, exit 1): the operation exceeded its deadline.
- `unsupported` (`ErrUnsupported`, exit 1): the mode, host, agent or operation is not supported.
- `recursion` (`ErrRecursion`, exit 1): a launched agent tried to create a nested task.
- `cross_boundary` (`ErrCrossBoundary`, exit 1): host and repository live in different environments (for example a Windows host with a WSL repository).
- `internal` (no sentinel, exit 1): any failure matching no sentinel above, including a `prune --json` run that finished with per-item refusals or failures; that envelope's `details` carry `problems` (the human summary lines) and `result` (the partial `PruneResult`).

`details` is an object when the service knows structured context (for example
`task_id` on a not-found error, the conflicting paths or colliding branch on a
conflict, the refusal result fields and `reasons` list on a dirty-worktree
refusal, or `problems` and `result` on a failing `prune --json`) and null
otherwise. Exit code 0 is success; the mapping in `contract.ExitCodeFor` is
unchanged.

In `launch` mode Antakarsa controls the process and sandbox; in `attach` mode it
does not, and a host may commit or change git config on its own. Only `launch`
can be sandboxed.
