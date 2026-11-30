# MCP tools

Phase 2 will add `antakarsa mcp`, a stdio server exposing the eight task tools
below. Phase 1 ships the same operations through the CLI (`cmd/antakarsa`). The
schemas in `schemas/` are the source of truth for argument and result shapes.

All tools take structured arguments. Prompts are passed through verbatim:
orchestrator keywords such as `ulw` are never parsed or rewritten.

| Tool | Arguments | Result | Behaviour |
|---|---|---|---|
| `create_task` | `name`, `prompt`, `mode`, optional `worktree_root`, `host_root`, `timeout` | `task_id`, `worktree_path`, `branch`, `repo_root`, `mode`, `status`, `pid`, `timeout`, `gitignore_warning` | Creates a worktree and branch, records the task and returns immediately. `launch` starts the agent; `attach` only records the task. |
| `list_tasks` | none | `tasks[]` | Returns tasks newest first. |
| `get_status` | `task_id` | task fields including `status` and `outcome` | Reports the persisted state; `outcome` distinguishes clean exit, crash, timeout and kill. |
| `wait` | `task_ids[]`, `timeout` | `outcome`, `finished[]`, `pending[]`, `tasks[]` | Returns when any listed task finishes or the timeout expires. |
| `get_diff` | `task_id`, optional `stat` | `diff`, `stat` | Returns the reviewable diff of the task branch against its base. |
| `check_conflicts` | `task_id` | `conflicted`, `conflicts[]` | Runs `git merge-tree --write-tree` without touching any working tree. |
| `merge_task` | `task_id`, `confirm` | `merged`, `commit`, `status` | Merges only after confirmation, a clean conflict check and a non-empty diff. Never changes a working tree. |
| `kill_task` | `task_id`, `confirm`, optional `force` | `removed`, `status` | Stops a running agent and removes a worktree. Refuses a dirty or unmerged worktree without `force`. |

Statuses: `attached`, `running`, `completed`, `failed`, `timed_out`, `killed`,
`conflicted`, `merged`. Outcomes: `unknown`, `clean_exit`, `nonzero_exit`,
`crashed`, `timed_out`, `killed`.

Task logs are MCP resources. In `launch` mode Antakarsa controls the process and
sandbox; in `attach` mode it does not, and a host may commit or change git
config on its own. Only `launch` can be sandboxed.
