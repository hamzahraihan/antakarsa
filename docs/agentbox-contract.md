# Antakarsa ↔ agentbox interface contract

**Contract version: 1.** Frozen on the Antakarsa side. It has never been
exercised against a real `agentbox` binary: Antakarsa implements its half in
`internal/runner/agentbox.go` and `internal/runner/agentbox_binary.go` and tests
it against a stand-in. Everything a conforming `agentbox` must do is below.

This document is the source of truth for the interface. The same facts exist as
code, and `internal/runner/contract_doc_test.go` fails when the two drift, so a
flag or field rename cannot land in one place only.

## Why there is a contract

Antakarsa owns the worktree, the task lifecycle and the merge gate. It does not
confine the agent. Confinement lives in a separate binary so that neither
project has to trust the other's scheduler, and so a host can bring its own
sandbox without touching the core. Antakarsa hands over a description of the
boundary; `agentbox` enforces it.

The failure mode to design against is the quiet one: an agent that is only
*usually* confined, or a task that runs unconfined because a flag was renamed or
a profile field was ignored. Every rule below is therefore fail-closed, and a
conforming binary must refuse work it cannot honour rather than approximate it.

## What Antakarsa needs

| Antakarsa needs | `agentbox` provides | Antakarsa side |
|---|---|---|
| Start a command at a working directory with an argv array | `agentbox run … -- <path> <args…>` | `agentboxCLI.Build` appends `cmd.Args` unchanged |
| Extra writable paths | `writable_paths` | `agent.Profile.WritablePaths` |
| Extra read-only paths | `read_only_paths` | `agent.Profile.ReadOnlyPaths` |
| Environment allow-list | `env` names | `agent.Profile.Env` |
| Network allow-list by host | `network_hosts` | `agent.Profile.NetworkHosts` |
| CPU, memory and wall-clock ceilings | `limits` | `runner.Limits` |
| Pass-through stdio and the real exit code | must not buffer, prefix or re-code | `Direct` runs the wrapped command |
| Machine-readable violations | one JSON object per line | `runner.ParseViolation` |
| `--version` and a stable flag set | both | `antakarsa doctor` probes them |

Nothing else is required: no daemon, no socket, no database, no MCP, no opinion
about git or the merge gate.

## Process surface

Antakarsa starts exactly this argv, never through a shell:

```
agentbox run --profile <path> --violations-json -- <agent-path> <agent-args…>
```

- **`run`** — the only subcommand Antakarsa uses.
- **`--profile <path>`** — the profile document below. Antakarsa writes it to
  `.antakarsa-agentbox.json` in the command's working directory with mode `0600`,
  before the sandbox starts, and deletes it when the child has been reaped. It
  holds paths and variable *names*, never a secret. If Antakarsa itself is killed
  before it reaps the child, the file can be left behind as an untracked file in
  the worktree.
- **`--violations-json`** — enables the violation stream below. Antakarsa always
  passes it; a binary that ignores it loses only its own diagnostics.
- **`--`** — every argument after it is the child argv. Antakarsa never quotes,
  joins, reorders or rewrites it, and it includes the prompt verbatim. The child
  is started with that argv and nothing added.
- **Working directory, stdin, stdout, stderr and exit status belong to the
  child.** Antakarsa records output as it arrives and treats both streams as the
  agent's own, so `agentbox` must not inject framing, prefixes, timing lines or
  progress chatter into them. A line that is not a violation is the agent's.
- **`agentbox run --help`** must advertise `--profile` and `--violations-json`.
  `antakarsa doctor` reads the help text and treats a missing flag as a
  configuration error that is visible before any task runs.
- **`agentbox --version`** prints one line; `doctor` reports it verbatim.

### Environment

Antakarsa starts the sandbox with its own full environment, including the API
keys the agent needs, plus `ANTAKARSA_DEPTH=1`. Filtering it is `agentbox`'s job:
the child must start with only the variables named in the profile's `env` array,
so that a credential the profile does not name cannot reach the child by
accident. This is why `env` holds names and never `NAME=value` — the value is
already in the sandbox's own environment, and copying it into the profile
document would put it in a file inside the agent's writable worktree.

## The profile document

One JSON object, written by Antakarsa, read once by `agentbox`.

| Field | Type | Meaning |
|---|---|---|
| `worktree` | string | The task worktree: the only directory writable by default. |
| `common_git_dir` | string | The repository's git directory: readable, never writable, so `status`, `diff` and `log` work and commits do not. |
| `main_tree` | string | The user's working tree: never writable, not even when it is the parent of `worktree`. |
| `home` | string | The user's home directory: never writable. Credentials are mounted read-only, one file at a time. |
| `read_only_paths` | []string, optional | Extra paths the child may read but not write: auth files, config, caches. |
| `writable_paths` | []string, optional | Extra paths the child may write: agent state, caches, memory stores. |
| `env` | []string, optional | Variable names the child keeps. An entry containing `=` is invalid. |
| `network_hosts` | []string, optional | Hosts the child may reach. An absent or empty list means no network. |
| `limits` | object, optional | Omitted entirely when no ceiling is set. |
| `limits.cpu_seconds` | int | Total CPU seconds for the child and its process group. |
| `limits.memory_bytes` | int | Peak bytes for the child and its process group. |
| `limits.wall_clock_seconds` | int | Wall-clock ceiling, taken from the task timeout, so a runaway child cannot outlive its task. |

Paths are passed as Antakarsa resolved them, but that is not a reason to trust
them: `agentbox` must resolve symlinks and re-check containment itself, because
a path that was inside the worktree at launch time can be replaced afterwards.

## Violations

One JSON object per line, on stdout:

```json
{"op":"write","path":"/home/me/.claude/settings.json","reason":"outside the worktree"}
```

- `op` and `path` must be non-empty; a line missing either is not a violation and
  is treated as agent output.
- `reason` is free text for a human and carries no machine meaning.
- Antakarsa collects every violation into `get_status.violations` and still
  passes the line to the task log unchanged, so a host sees the blocked action
  without losing the agent's own output.
- A violation changes neither the child's exit code nor the task status. It is
  evidence, not a verdict: the merge gate and the checks decide what happens to
  the work.

## Fail-closed rules

`agentbox` must exit non-zero, with a message on stderr, and start no child when:

- `--profile` is missing, unreadable, not a JSON object, or names a path it
  cannot honour;
- an `env` entry is an assignment (`NAME=value`) or is empty;
- it cannot restrict network egress to the listed hosts, or cannot enforce a
  limit that was requested;
- any required capability is unavailable on the platform.

Falling back to an unconfined launch is a contract violation. A task must fail
and say why, not succeed quietly.

Antakarsa refuses before `agentbox` is ever started when: the runner has no
sandbox, the agent has no profile (all four arrays empty), no worktree is given,
the command's working directory resolves outside the worktree, or the sandbox
cannot build its command. Those checks are Antakarsa's and do not need
duplicating.

## How the contract is checked today

Antakarsa's half is pinned by tests against a stand-in binary:

- `internal/runner/agentbox_binary_test.go` — the exact argv prefix, the profile
  document's fields and omitted limits, env handling, violation collection, exit
  code preservation, and the required-flag probe.
- `internal/runner/agentbox_test.go` — refusals (no sandbox, no profile, no
  worktree, escape from the worktree), pass-through, cancellation and process
  group kill.
- `internal/runner/contract_doc_test.go` — this document still matches the code.

None of that is enforcement. Real conformance is still unmet, and until it is
recorded `docs/security.md` must not claim a sandbox exists:

1. A task with `--sandbox` where the child writes outside the worktree and to
   `main_tree`: both blocked, both in `get_status.violations`, task not clean.
2. Reading `common_git_dir` succeeds; a commit from inside the child fails
   without trapping it in a retry loop.
3. Egress to a host absent from `network_hosts` is refused, and the provider
   host present in the list works.
4. `--profile` omitted, and a profile with an `env` assignment: both refused,
   no child started.
5. `doctor` reports the binary, its version and `flags_ok`.

## Change control

`AgentboxContractVersion` in `internal/runner/agentbox_binary.go` and the number
at the top of this file move together. Renaming a flag or a field, changing the
violation shape, or changing what a field means is a contract change: bump it
here, in the constant, and in `agentbox` in the same release. Adding an optional
field is a minor change and must be ignored safely by an older binary.

## Open questions

- Whether `agentbox` should receive only the allow-listed variables instead of
  the whole environment with a filter. The filter is the current rule because it
  needs no secret to cross the process boundary twice.
- How limits are enforced on Windows, where the process-group and CPU-accounting
  primitives differ from POSIX.
- Whether `doctor` should also report the contract version the binary claims.
  It cannot today, because no binary advertises one.
