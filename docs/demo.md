# Recorded demo: three tasks, two merges, one conflict

This is a transcript of the Phase 1 exit scenario, run end to end against the
scripted `fake` agent. It costs no tokens, needs no network and no real agent,
so you can replay it yourself before installing anything. The `fake` agent
writes `result.txt` in its worktree and exits cleanly; everything else here is
the real CLI, the real worktrees, the real SQLite state and the real merge gate.

Output is abridged to the fields that matter. Paths come from a Windows run;
on Linux and macOS they look the same with `/` separators.

## Set up a scratch repository

```console
$ git init demo && cd demo
$ git config user.email demo@example.com
$ git config user.name Demo
$ echo base > a.txt && git add . && git commit -m base
$ export ANTAKARSA_MAX_CONCURRENT=3
```

The default concurrency cap is 2; the demo raises it so all three tasks run at
once.

## Start three tasks

```console
$ antakarsa create-task --name alpha --prompt "change alpha" --json
{
  "task_id": "t_7be27d1688d8f3892cdddff2",
  "worktree_path": "G:\\Temp\\tmp\\ak-demo\\repo\\.ak\\worktree-alpha",
  "branch": "ak/alpha",
  "repo_root": "G:\\Temp\\tmp\\ak-demo\\repo",
  "mode": "launch",
  "status": "running",
  "pid": null,
  "timeout": 1800,
  "gitignore_warning": null
}
```

`create-task` returns immediately; the agent runs in the background. Do the same
for `beta` and `gamma`. `.ak/` was appended to `.gitignore` on the first call.

## Wait for all three

```console
$ antakarsa wait --task-ids t_7be27d...,t_8074c8...,t_40b66c... --timeout 60 --json
{
  "outcome": "finished",
  "finished": [
    "t_7be27d1688d8f3892cdddff2",
    "t_8074c88cef5fd5dc2a9d4f75",
    "t_40b66c713de5db3296b10c46"
  ],
  "pending": [],
  "tasks": [
    { "task_id": "t_7be27d1688d8f3892cdddff2", "status": "completed", "outcome": "clean_exit" },
    { "task_id": "t_8074c88cef5fd5dc2a9d4f75", "status": "completed", "outcome": "clean_exit" },
    { "task_id": "t_40b66c713de5db3296b10c46", "status": "completed", "outcome": "clean_exit" }
  ]
}
```

`wait` returns as soon as any listed task finishes, or at the timeout. It is the
only call that blocks on agent work.

## Inspect one task

```console
$ antakarsa get-diff --task-id t_7be27d1688d8f3892cdddff2 --stat --json
{
  "task_id": "t_7be27d1688d8f3892cdddff2",
  "branch": "ak/alpha",
  "base_branch": "main",
  "diff": "diff --git a/result.txt b/result.txt\nnew file mode 100644\nindex 0000000..19f86f4\n--- /dev/null\n+++ b/result.txt\n@@ -0,0 +1 @@\n+done\n",
  "stat": " result.txt | 1 +\n 1 file changed, 1 insertion(+)\n"
}
```

The diff is against the base branch, so it shows only what the task changed.
`check-conflicts` answers whether it would merge cleanly:

```console
$ antakarsa check-conflicts --task-id t_7be27d1688d8f3892cdddff2 --json
{
  "task_id": "t_7be27d1688d8f3892cdddff2",
  "branch": "ak/alpha",
  "base_branch": "main",
  "conflicted": false,
  "conflicts": []
}
```

## Merge two of them

```console
$ antakarsa merge-task --task-id t_7be27d1688d8f3892cdddff2 --confirm --json
{
  "task_id": "t_7be27d1688d8f3892cdddff2",
  "branch": "ak/alpha",
  "base_branch": "main",
  "status": "merged",
  "merged": true,
  "commit": "2ce02b4f8c3a0cdae30e1e9b4b4d6088fb40fa6c",
  "reason": null
}
```

Then the same for `beta`, which merges cleanly because both tasks add the same
file with the same content:

```console
$ antakarsa merge-task --task-id t_8074c88cef5fd5dc2a9d4f75 --confirm --json
{
  "task_id": "t_8074c88cef5fd5dc2a9d4f75",
  "branch": "ak/beta",
  "base_branch": "main",
  "status": "merged",
  "merged": true,
  "commit": "e2719c0438a5b30eaf05b0bcc86847a3a3b6a91d",
  "reason": null
}
```

Merging without `--refresh-base` leaves the checked-out working tree alone. Only
`--refresh-base` may fast-forward a clean base branch, and it warns instead of
forcing when local changes would be overwritten.

## The third task conflicts

Change the same file on `gamma`'s branch, so it can no longer merge:

```console
$ echo conflict > .ak/worktree-gamma/result.txt
$ git -C .ak/worktree-gamma commit -am "conflicting change"
$ antakarsa check-conflicts --task-id t_40b66c713de5db3296b10c46 --json
{
  "task_id": "t_40b66c713de5db3296b10c46",
  "branch": "ak/gamma",
  "base_branch": "main",
  "conflicted": true,
  "conflicts": [
    "result.txt"
  ]
}
```

The merge gate refuses it:

```console
$ antakarsa merge-task --task-id t_40b66c713de5db3296b10c46 --confirm --json
error: task t_40b66c713de5db3296b10c46 conflicts with main: merge conflicts: result.txt: merge conflict
$ echo $?
3
```

The task is recorded as conflicted, and its work stays in the worktree:

```console
$ antakarsa get-status --task-id t_40b66c713de5db3296b10c46 --json
  "status": "conflicted",
  "outcome": "clean_exit",
```

## Removing a conflicted worktree needs force

```console
$ antakarsa kill-task --task-id t_40b66c713de5db3296b10c46 --confirm --json
{
  "ok": false,
  "error": "task t_40b66c713de5db3296b10c46 not removed: 2 unmerged commit(s); pass force=true to remove anyway: worktree has uncommitted changes or unmerged commits",
  "code": "dirty_worktree",
  "details": {
    "branch": "ak/gamma",
    "branch_deleted": false,
    "reason": "2 unmerged commit(s); pass force=true to remove anyway",
    "reasons": [
      "2 unmerged commit(s)"
    ],
    "removed": false,
    "status": "killed",
    "task_id": "t_40b66c713de5db3296b10c46",
    "worktree_path": "G:\\Temp\\tmp\\ak-demo\\repo\\.ak\\worktree-gamma",
    "worktree_removed": false
  }
}
error: task t_40b66c713de5db3296b10c46 not removed: 2 unmerged commit(s); pass force=true to remove anyway: worktree has uncommitted changes or unmerged commits
$ echo $?
1

$ antakarsa kill-task --task-id t_40b66c713de5db3296b10c46 --confirm --force --json
{
  "task_id": "t_40b66c713de5db3296b10c46",
  "status": "killed",
  "worktree_path": "G:\\Temp\\tmp\\ak-demo\\repo\\.ak\\worktree-gamma",
  "branch": "ak/gamma",
  "removed": true,
  "worktree_removed": true,
  "branch_deleted": true,
  "reason": null
}
```

Nothing is deleted without the explicit `--force`, because the worktree may hold
work that was never merged.

## Replay it yourself

The same scenario is pinned as a test, so it cannot rot silently:

```bash
go test -race -run TestThreeTasksTwoMergesAndAConflict -v ./test/e2e
```

That test drives the compiled CLI through the same commands and asserts the same
outcomes. This page is the readable version; the test is the guarantee.

## What this does not show

The demo uses the scripted `fake` agent, so it proves the workflow and the merge
gate, not any particular real agent. A real agent costs tokens and runs through
the `Direct` runner by default; pass `--sandbox` on `create-task` to confine it
with agentbox instead, as described in [security.md](security.md) and the
README quickstart. Host support is only partly observed: OpenCode v2 `launch`
has been run end to end against a real host, while `attach` remains unverified
for every host; see [host-matrix.md](host-matrix.md).

## Recording

A real terminal capture of this scenario is checked in beside this page. It was
made with the scripted `fake` agent, so it costs no tokens and needs no network:

- [media/demo.cast](media/demo.cast): an asciinema v2 recording. Play it with
  `asciinema play docs/media/demo.cast` on a machine that has asciinema.
- [media/demo.typescript](media/demo.typescript) and
  [media/demo.timing](media/demo.timing): the raw `script(1)` capture. Replay it
  with `scriptreplay -T docs/media/demo.timing -O docs/media/demo.typescript`.

The capture was made in WSL (Ubuntu 24.04) with `script(1)`, because asciinema,
vhs and ffmpeg are not installed on the recording machine, and then converted to
the asciinema v2 format by `scripts/demo-record-cast.py`. The terminal size
(100x30) is metadata, and `demo.cast` caps idle time at two seconds per event so
the Go build does not become a long silent pause; the `.timing` file keeps the
exact timing. Paths and task IDs in the recording differ from the transcript
above, which came from a Windows run.

To reproduce it, from the repository root (needs bash, git, go and python3):

```bash
# Watch the demo directly:
bash scripts/demo-record.sh

# Capture it and convert the capture to a cast:
script -q -e -c "stty cols 100 rows 30; bash scripts/demo-record.sh" \
  docs/media/demo.typescript -T docs/media/demo.timing
python3 scripts/demo-record-cast.py \
  --typescript docs/media/demo.typescript --timing docs/media/demo.timing \
  --out docs/media/demo.cast --width 100 --height 30 --maxdelay 2 \
  --timestamp "$(date +%s)"

# Or, on a machine that has asciinema (--command on asciinema 3 and later):
asciinema rec -c "bash scripts/demo-record.sh" docs/media/demo.cast
```

The recording shows `(exit N)` where the transcript above shows `$ echo $?`:
the script prints the exit code of a failing command instead of asking the
shell for it.
