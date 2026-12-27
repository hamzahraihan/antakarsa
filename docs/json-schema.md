# JSON schema and `--json` output

`schemas/` holds the JSON Schema definitions for tool arguments and results.
`internal/contract` mirrors those field names in Go and embeds the schema files
for validation; TypeScript types are generated from the same files with
`npm run gen-types`. Never hand-write a type that duplicates a schema. Go
validation is fail-closed: a schema keyword the validator does not implement is
an error, so adding a keyword forces the validator to be updated.

`common.json` defines the shared vocabulary: mode (`launch` or `attach`), status
(`attached`, `running`, `completed`, `failed`, `timed_out`, `killed`,
`conflicted`, `merged`), outcome (`unknown`, `clean_exit`, `nonzero_exit`,
`crashed`, `timed_out`, `killed`) and the error Envelope (`ok`, `error`, `code`,
`details`) used by failing `--json` commands and MCP tool-error
`structuredContent`.

Every CLI command supports `--json`. The flag makes the command write one JSON
document to stdout and nothing else; logs go to stderr. On success the document
is the tool's `$defs.result` object from its schema. On failure it is the error
Envelope from `schemas/common.json`: `ok` false, `error` text, a stable `code`
listed in [docs/mcp-tools.md](mcp-tools.md), and `details` (an object when the
service attached context, null otherwise), while stderr still carries the
human-readable error. For example:

```console
$ antakarsa create-task --repo . --name issue-42 --prompt "..." --json
{
  "task_id": "t_...",
  "worktree_path": ".../.ak/worktree-issue-42",
  "branch": "ak/issue-42",
  "repo_root": "...",
  "mode": "launch",
  "status": "running",
  "pid": null,
  "timeout": 1800,
  "gitignore_warning": null
}
```

`antakarsa --version --json` writes the version result. `antakarsa doctor --json`
writes its report, defined by `schemas/doctor.json` (`doctor` is not an MCP tool,
so it has no tool argument schema). Its `task_health` object carries
`stale_attached_tasks`, `orphan_worktrees` and `stale_registrations` (plus
optional `warnings`); the scan is read-only and never creates `.ak/` or the task
database. `antakarsa prune --json` writes its result, defined by
`schemas/prune.json`: `dry_run`, `applied`, `force`, `older_than_seconds`, and
per-candidate arrays `orphan_worktrees`, `stale_registrations` and
`stale_attached_tasks` with an action (would_*/removed/refused/skipped/failed/
pruned/reclaimed) and nullable reason. Dry-run is the default and changes
nothing; `--confirm`/`--apply` prunes, `--force` allows dirty or unmerged
orphans, and `--older-than`/`--max-age` filters attached tasks by age. A stale
git worktree registration referenced by a task row is reported as `skipped` and
never pruned; only unreferenced stale registrations are removed. When an apply
run exits non-zero because any item was refused or failed, `prune --json`
writes the error envelope instead, with `details.problems` and
`details.result` carrying the partial result; without `--json` it prints the
truthful text result and the stderr summary.
`antakarsa events --json` writes one
`schemas/event.json` result per line, in ascending `id`, rather than a single
document. `wait --json` writes `outcome`, `finished`, `pending` and a `tasks`
array of `task_id`, `status` and `outcome`. `session-status --json` writes the
`session_status` result: `session`, `limit`, `active_count`, `remaining` and
`active_tasks`, matching the MCP tool for the repository's store and session
bucket.

Errors are mapped to exit codes by `contract.ExitCodeFor`: 0 success, 1
general error, 2 invalid input, 3 conflict (merge conflict or `create_task`
collision), 4 failed merge checks. The codes are unchanged; the stable error
`code` in the envelope is a separate field callers can branch on without parsing
messages. MCP tool failures return the same envelope in `structuredContent`
with `isError: true` rather than a JSON-RPC protocol error. A `kill_task`
refusal carries the refusal result fields (`task_id`, `status`,
`worktree_path`, `branch`, the three removal booleans) and `reasons` in the
error `details`; every `kill_task` result includes `reason` (null only when both
removals are true).

The contract version is `1.22.0` and the binary version is `0.2.0`. Timeout arguments (`create_task`, `wait`, `resume_task`) carry a `maximum` of 9223372036 seconds alongside `exclusiveMinimum` 0, so an out-of-range value is rejected by validation instead of overflowing a duration.
`schemas/contract.json` holds the version shared with generated TypeScript
types. Shims check the contract version at startup and refuse a mismatch, naming
both the detected and supported versions. A change to any tool, argument or
result updates `schemas/`, `docs/mcp-tools.md`, the tool tables at the bottom of
each skill and the contract version in the same change.
