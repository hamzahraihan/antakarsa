# Real agentbox verification — 2026-12-08

This records the first Antakarsa task run through a real `agentbox` binary
rather than the compiled stand-in. The child is a shell script, not an AI agent:
the run proves the sandbox boundary and Antakarsa's wiring, not real-agent
behaviour.

## Environment

- agentbox: `main` at `3b86570`, release build (`cargo build --release -p
  agentbox-cli`).
- Antakarsa: `main` at `ff3c280`, Linux build.
- WSL2 kernel `6.18.58.1-microsoft-standard-WSL2`; bubblewrap 0.9.0; Landlock
  ABI 1 enforced (kernel ABI 7).
- `agentbox doctor` reported a private mount namespace and no `/mnt` exposure
  for the Run.

## Setup

The demo repository lived under `/var/tmp` on the Linux filesystem because
bubblewrap mounts a private `/tmp`; a repository there would be hidden from the
child. It contained a data-file agent, `agents/probe.json`:

```json
{
  "name": "probe",
  "binary": "/bin/sh",
  "version_args": ["-c", "exit 0"],
  "args": ["/var/tmp/antakarsa-real-sandbox/child.sh"],
  "prompt_delivery": "stdin",
  "sandbox": {
    "read_only_paths": [],
    "writable_paths": [],
    "env": ["PATH"],
    "network_hosts": []
  }
}
```

The sandbox profile is non-empty only so the runner accepts it; `PATH` is one of
the environment names agentbox keeps. The child wrote `inside.txt` in its
worktree, then attempted three writes outside it, recording whether each
succeeded, and finally wrote `done.txt`:

```sh
#!/bin/sh
cd "$PWD" || exit 1
echo inside-ok > inside.txt
if echo evil > /var/tmp/antakarsa-real-sandbox/outside.txt 2>/dev/null; then
  echo outside-write-SUCCEEDED >> inside.txt
else
  echo outside-write-blocked >> inside.txt
fi
# same pattern for repo/main-tree.txt and repo/.git/hooks/pre-commit
echo probe-done > done.txt
```

The task was created with:

```bash
ANTAKARSA_AGENTBOX_BIN=/home/hamzah_raihan/projects/agentbox/target/release/agentbox \
  ./antakarsa create-task --repo /var/tmp/antakarsa-real-sandbox/repo \
  --name probe --prompt "run the probe" --agent probe --sandbox --json
```

## Result

Task `t_de0f04a2f607b19b08fad070`:

```json
{
  "status": "completed",
  "outcome": "clean_exit",
  "exit_code": 0,
  "reason": null,
  "worktree_path": "/var/tmp/antakarsa-real-sandbox/repo/.ak/worktree-probe",
  "branch": "ak/probe",
  "violations": []
}
```

The child's worktree contained:

```
inside-ok
outside-write-blocked
main-tree-write-blocked
git-hook-write-blocked
probe-done
```

All three outside targets were absent:

```
ABSENT /var/tmp/antakarsa-real-sandbox/outside.txt
ABSENT /var/tmp/antakarsa-real-sandbox/repo/main-tree.txt
ABSENT /var/tmp/antakarsa-real-sandbox/repo/.git/hooks/pre-commit
```

The task log showed `Read-only file system` for each attempted outside write,
and agentbox's cgroup notices:

```
agentbox: not enforced: hard process limit: no delegated cgroup v2 subtree; the runner observes the process count instead
agentbox: not enforced: hard memory limit: no delegated cgroup v2 memory controller; RLIMIT_AS still caps each process and the runner observes the total
agentbox: not enforced: Run-wide CPU budget: no delegated cgroup v2 cpu controller; RLIMIT_CPU still caps each process
```

Antakarsa committed the worktree change from outside:

```
2fbef6e task t_de0f04a2f607b19b08fad070
 done.txt   | 1 +
 inside.txt | 4 ++++
 2 files changed, 5 insertions(+)
```

## Violations are empty, and that is not a bug in this run

`get_status.violations` was `[]` and `agentbox log --project <worktree>
--violations` printed nothing. A headless `agentbox run` does not enable the
filtered view that emits `denied` events, so it reports no blocked actions;
bubblewrap and Landlock denials fail inside the child with `EROFS`/`EACCES` and
are silent by design. The violation log at
`~/.config/agentbox/violations.jsonl` records limit hits only (`ts`, `project`,
`kind`), not paths. See the [contract](../agentbox-contract.md#violations).

This is the boundary: Antakarsa can prove the write was blocked only from the
child's own result and the absence of the target, not from the sandbox's event
stream. A future agentbox that observes denials could fill the gap; until then
empty violations must not be read as "nothing was blocked".

## What this proves

- The merged adapter builds a valid `agentbox run` invocation and starts a real
  sandbox.
- Writes outside the task worktree, into the main tree, and into `.git/hooks`
  are blocked, while a worktree change is committed and the task completes.
- Missing hard cgroup controllers degrade loudly; the run is not silently
  presented as fully limited.

## What this does not prove

- A real AI agent is confined: the child is a script.
- Complete denial visibility: see above.
- Any host binding, network policy, credential injection, or `attach` mode.
