---
name: antakarsa
description: Use when a task needs an isolated git worktree, parallel implementation work, review and merge. Call the Antakarsa MCP tools instead of creating branches or worktrees by hand.
---

# Antakarsa

Antakarsa owns the workspace, not the work. It creates one git worktree and branch
per task, supervises the agent working there, and merges the result back with
checks. Host agents use its MCP tools; they do not create worktrees or branches
themselves.

## Setup

Register the server in the host with command `antakarsa` and argument `mcp`.
`agent_plugins` defaults to `inherit`, which loads the launched agent's normal
host plugins. Use `none` only for cost-sensitive or untrusted work; an adapter
that cannot disable plugins must reject `none` with a clear unsupported error.

Sandboxing is a server-level switch, not a per-task argument: start the server
with `--sandbox` or set `ANTAKARSA_SANDBOX=1` in its environment and every
launched task runs under agentbox (binary from `ANTAKARSA_AGENTBOX_BIN` or
`PATH`; a missing or too-old binary refuses the launch, never downgrades to
unsandboxed). If the user asks for a sandbox but launches are not sandboxed,
say so — never describe Direct work or `attach` as sandboxed.

A launch uses the scripted `fake` agent unless `create_task` names an `agent`,
the server is started with `--agent <name>`, or `ANTAKARSA_AGENT` is set. A
per-task `agent` wins over the server default and is validated against the
registry before a worktree exists. Built-in adapters are `claude`, `gemini` and
`opencode`; a JSON definition in `agents/` adds any other headless agent without a Go change.
See `docs/agents/adapters.md` for flags, completion rules and plugin support.

`antakarsa doctor` also reports read-only task and worktree health for the
repository: stale attached tasks (missing worktree or branch, already-merged
branch, age), orphan worktree directories under known roots, and stale git
worktree registrations. It never creates `.ak/` or the task database and never
prunes registrations. `antakarsa prune` reclaims those findings: dry-run by
default, `--confirm`/`--apply` to remove clean orphan worktrees, prune stale
registrations no task row references (referenced ones are reported skipped) and
kill missing-worktree attached tasks (returning their session
slots), `--force` for dirty or unmerged orphans, and `--older-than`/`--max-age`
to limit attached-task reclamation by age. `--json` reports each candidate's
action and reason.

## Workflow

1. `create_task` with a name, the user's prompt verbatim, and a mode. Do not parse
   or strip orchestrator keywords; prompts pass through byte for
   byte. The call returns immediately with a task ID and worktree path.
2. `wait` on the task IDs with a bounded timeout. Never poll in a loop: continuation
   mechanisms in the host can spin while the task runs. Call `wait` again only
   when the first call times out and the work is still relevant.
3. Use `list_tasks` or `get_status` to inspect state. `outcome` distinguishes a
   clean exit from a crash, timeout, kill and non-zero exit.
4. Read `get_diff` and `check_conflicts` before merging. Every commit on a task
   branch is untrusted.
5. `merge_task` with `confirm: true` to advance the base branch, or `kill_task`
   with `confirm: true` and `force: true` when the worktree is dirty or has
   unmerged commits. Add `refresh_base: true` only when the checked-out base
   worktree should be fast-forwarded too. If the result has a `warning`, relay
   it: the checkout may still show the old commit or need verification.

Task logs are MCP resources at `antakarsa://task/<task_id>/log`. Read them from
the resource instead of asking for shell access.

Errors come back as tool results with `isError: true`, an actionable message,
and `structuredContent` carrying the error envelope (`ok: false`, `error`, a
stable `code`, and `details` where available), not as protocol errors. Branch
on `code` instead of matching message text. Pass `confirm: true` for destructive
calls and `force: true` only after reviewing what would be discarded.

## Workspace modes

- `launch` is the default and the universal baseline. Antakarsa starts the agent
  headless with its working directory in the worktree, passes the prompt verbatim,
  supervises the process and owns the commit.
- `attach` starts nothing. The host session moves into the worktree itself. The
  task is recorded with status `attached`, has no PID and no timeout, and stays
  listed until merged or killed. Antakarsa cannot confine a host it did not start.
- Only `launch` can be sandboxed. If the user asks for a sandbox, use `launch`.
  Never describe `attach` as sandboxed.
- Removing an `attach` worktree always needs `force`, because it may be a live
  session's working directory.

## Verification status

`docs/host-matrix.md` is the record; claim only what it shows. Observed so far:
OpenCode v2 `launch` through MCP works for the main agent, and subagents inherit
the working directory but did not inherit our MCP tools in the Phase 0 checks.
Still **unverified**: `attach` for every host, and `launch` from Claude Code or
Pi hosts. Do not extend a demo into a support claim beyond what was observed.

Which subagents in your host can reach MCP tools varies by host and is
unverified. Do not assume every subagent can call them.

Host-side subagents are for research inside the session. Antakarsa tasks are for
isolated implementation work in worktrees. Use the right layer for each; a
task's own internal parallelism does not count against Antakarsa's concurrency
cap.

## Tool reference

| Tool | Arguments | Result | Notes |
|---|---|---|---|
| `create_task` | `name`, `prompt`, `mode`, optional `worktree_root`, `host_root`, `timeout`, `agent_plugins`, `agent`, `on_collision` | `task_id`, `worktree_path`, `branch`, `repo_root`, `mode`, `status`, `pid`, `timeout`, `gitignore_warning` | Returns immediately; `launch` starts an agent, `attach` records only. `on_collision` is `suffix` (default) or `fail` (conflict error naming the taken path/branch). |
| `list_tasks` | optional `status`, `limit`, `cursor` | `tasks[]`, optional `next_cursor` | Tasks newest first; filter by any status. No `limit`/`cursor` returns every row; loop on `next_cursor` for pages. |
| `session_status` | none | `session`, `limit`, `active_count`, `remaining`, `active_tasks[]` | Active tasks and live reservations in this repository's store for the current session bucket (the same rows the session limit counts), the limit and remaining slots. |
| `get_status` | `task_id` | `task_id`, `name`, `mode`, `status`, `outcome`, `pid`, `session_id`, `branch`, `base_branch`, `worktree_path`, `repo_root`, `exit_code`, `tokens_in`, `tokens_out`, `cost_usd`, `reason`, `violations`, `created_at`, `updated_at` | `outcome` separates clean exit, crash, timeout and kill. `reason` explains a refused launch or adapter failure, and is null after a clean exit. A sandboxed launch reports blocked actions in `violations`. `tokens_in`, `tokens_out` and `cost_usd` are lifetime reported usage totals across all runs; null means the adapter never reported usage. |
| `wait` | `task_ids[]`, `timeout` | `outcome`, `finished[]`, `pending[]`, `tasks[]` | Returns when any task finishes or the timeout expires; never poll. |
| `get_diff` | `task_id`, optional `stat` | `task_id`, `branch`, `base_branch`, `diff`, `stat` | Reviewable unified diff; does not touch a worktree. |
| `check_conflicts` | `task_id` | `task_id`, `branch`, `base_branch`, `conflicted`, `conflicts[]` | Uses `git merge-tree` without changing any working tree. |
| `merge_task` | `task_id`, `confirm`, optional `refresh_base` | `task_id`, `branch`, `base_branch`, `status`, `merged`, `commit`, `reason`, optional `warning` | Requires `confirm: true` and a clean gate; `refresh_base: true` refreshes a checked-out base when safe and warns when it cannot. |
| `kill_task` | `task_id`, `confirm`, optional `force` | `task_id`, `status`, `worktree_path`, `branch`, `removed`, `worktree_removed`, `branch_deleted`, `reason` | Requires `confirm: true`; `force: true` for dirty, unmerged or attached worktrees. Prunes stale worktree registrations before deleting the branch; reports worktree and branch removal separately. |
| `resume_task` | `task_id`, `prompt`, optional `timeout` | `task_id`, `worktree_path`, `branch`, `repo_root`, `mode`, `status`, `pid`, `timeout`, `gitignore_warning` | Resumes a failed, timed_out, completed or conflicted launch task by continuing its recorded agent session; the prompt overwrites the stored prompt, and an omitted or zero timeout reuses the stored timeout. |
