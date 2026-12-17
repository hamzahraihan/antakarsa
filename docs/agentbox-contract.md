# Antakarsa ↔ agentbox interface contract

**Contract version: 8.** Frozen on the Antakarsa side. Antakarsa implements its
half in `internal/runner/agentbox.go` and `internal/runner/agentbox_binary.go`
and tests it against a stand-in. An opt-in e2e test runs the same half against a
real `agentbox` binary when `ANTAKARSA_AGENTBOX_BIN` is set. Everything a
conforming `agentbox` must do is below.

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

**Version 2 replaces a contract that never ran.** Version 1 described
`agentbox run --profile <json> --violations-json`, an interface `agentbox` does
not publish; no Antakarsa release ships an `agentbox` binary, and version 1
has not been exercised against a real one. Version 2 describes the interface
`agentbox` actually documents: `run --project ... --json ...`.

**Version 3 maps home-relative profile paths onto the sandbox `HOME`.**
agentbox publishes no flag for extra writable or read-only paths and no
environment passthrough, so Antakarsa translates instead of asking: a
writable path under the host home is accepted because the sandbox `HOME` is
writable at the same home-relative location (ephemerally — writes there are
discarded when the run ends), and a read-only *file* under the host home is
staged host-side and copied into the sandbox `HOME` by a bootstrap wrapper
before the agent starts. The argv layout, event stream and violation shape
are unchanged from version 2; only the profile-mapping rules narrow.

**Version 4 lets a read-only home path name a directory.** Version 3 could
seed only a single regular file under the home, which left downloaded
plugin caches behind: an agent that resolves its plugins from a cache
directory under the home found an empty sandbox cache and had to reach
the network — or quietly run without its plugins. A directory tree under
the home is now walked host-side and its regular files staged under the
same caps-by-kind as files: at most 64 MiB per file inside a tree and
512 MiB staged in total for one launch. Symlinks inside a tree are not
followed or reproduced (following one could import files from outside the
tree the profile named), and empty directories are not recreated. The
bootstrap therefore copies more files through the same per-file script;
the argv layout, event stream and violation shape are unchanged. Staging
a cache now costs a host-side copy of the tree on every sandboxed launch,
which profiles should weigh before naming large directories.

**Version 5 honours profile env names by staging their values.** Versions 1–4
refused any profile env name outside agentbox's fixed child allowlist, which
left env-keyed agents (Claude Code's `ANTHROPIC_API_KEY`) refused outright:
the key could not ride the credential proxy, which rewrites only plain-HTTP
requests. The values now travel the same bootstrap path as seeded files: for
each profile env name that is set in the host environment, Antakarsa writes an
`export NAME='value'` line (single-quoted, so quotes and newlines survive) to a
0600 `.antakarsa-env.sh` in the staging directory, and the wrapper sources it
after the file copies and before `exec`. A name that is unset on the host is
skipped rather than failing the launch; a name that is not a valid variable
name is refused. The child argv, event stream and violation shape are
unchanged, and agentbox itself still sees only its fixed environment — the
export happens inside the sandbox, by the wrapper, into the agent's own
process.

**Version 6 gives agentbox a home it may keep: `--home-dir <dir>`.** Until now
the sandbox `HOME` was created per run and deleted afterwards, so every
home-relative write a profile permits (version 3) expired with the run. When
Antakarsa sets `SandboxSpec.PersistentHome`, it passes `--home-dir <dir>`:
agentbox uses that caller-owned directory as the sandbox `HOME`, creating it
if missing and never deleting it, so agent state under the home survives
across runs. Antakarsa derives the directory per agent beside the worktree —
`<worktree-root>/sandbox-home/<agent>` — under the same ignore-checked root
as the worktree, refuses a persistent home inside the worktree or equal to
the host home, and creates it mode 0700 when missing. The child argv, event
stream and violation shape are unchanged.

**Version 7 binds extra writable directories at their real paths:
`--writable-path <dir>` (repeatable).** Until now a writable profile path
outside the worktree and the host home was refused, because agentbox granted
writes nowhere else — an agent whose state must live at a fixed absolute path
(an application server's data directory, a shared tool cache) could not be
sandboxed without widening the profile's intent. Each `--writable-path` names
a caller-owned directory agentbox binds writable at the same absolute path
inside the sandbox, creating it if missing and never deleting it, like
`--home-dir`. Agentbox refuses the filesystem root itself, and its protected
mounts (read-only binds and hidden credential subtrees) are applied after the
extra binds, so they still win over a wider writable path. Antakarsa passes
only writable profile paths that are outside both the worktree and the host
home — resolved absolute, created mode 0700 when missing — and refuses a
writable path that is the filesystem root or the host home, lies inside the
main working tree or the common git directory, or sits inside a hidden
credential subtree of the host home. Read-only paths need no equivalent flag:
the host root is already mounted read-only at its real paths, hidden
credential subtrees aside. The child argv (one repeated flag per extra path),
event stream and violation shape are otherwise unchanged.

**Version 8 forwards agentbox's WSL mount switch: `--allow-mnt`.** On WSL,
agentbox mounts a tmpfs over `/mnt` (its view of every Windows drive) before it
changes into the project directory, unless this flag is passed, so a worktree,
repository or home under `/mnt` would be unreachable. Antakarsa refuses a spec
whose worktree, persistent home, common git directory, main tree or extra
writable path is under `/mnt` unless `ANTAKARSA_AGENTBOX_ALLOW_MNT` is set;
then it passes `--allow-mnt` once. The flag exposes `/mnt` read-only while the
`--project`, `--home-dir` and `--writable-path` binds under it stay writable.
The event stream and violation shape are unchanged.

## Process surface

Antakarsa starts exactly this argv, never through a shell:

```
agentbox run --project <worktree> --json --net <off|proxy> [--config <toml>] \
  [--cpu-limit <seconds>] [--memory-limit <bytes>] [--timeout <seconds>] \
  [--home-dir <dir>] [--writable-path <dir>]... [--allow-mnt] -- <agent-path> <agent-args...>
```

- **`run`** is the only subcommand Antakarsa uses.
- **`--project <worktree>`** makes the task worktree the one durable writable
  directory. agentbox canonicalizes it and refuses `/`, a home directory, or an
  ancestor of one. On WSL, agentbox additionally mounts a tmpfs over `/mnt`
  (its view of every Windows drive) before it changes into the project
  directory, so a worktree, repository or home under `/mnt` is unreachable.
  Antakarsa therefore refuses a spec whose worktree, persistent home, common
  git directory, main tree or extra writable path is under `/mnt` unless
  `ANTAKARSA_AGENTBOX_ALLOW_MNT` is set; then it passes `--allow-mnt` once,
  exposing `/mnt` read-only while the `--project`, `--home-dir` and
  `--writable-path` binds under it stay writable.
- **`--json`** selects the versioned event stream below. Antakarsa never parses
  the human-readable output.
- **`--net`** is always explicit, `off` included, so the recorded mode is the
  mode that ran even if agentbox's default changes. With hosts it is `proxy`
  plus a `--config` file holding the exact allowlist. That file has a `[proxy]`
  table and no `[credentials.*]` entries: an agent that holds its own key (over
  TLS) runs under the allowlist as a pure hostname filter, and everything else
  is refused at the tunnel. Before the allowlist is generated, Antakarsa may
  widen the profile's hosts with `ANTAKARSA_AGENTBOX_EXTRA_HOSTS` (plain
  hostnames, comma-separated; an invalid value refuses the launch), for
  destinations a shipped profile cannot know such as a user's custom provider
  endpoints. Agentbox sees only the resulting allowlist.
- **limits** map one to one: `limits.cpu_seconds` → `--cpu-limit`,
  `limits.memory_bytes` → `--memory-limit`, `limits.wall_clock_seconds` →
  `--timeout`. A zero limit is not passed and keeps agentbox's default.
- **`--home-dir <dir>`** (version 6) names the caller-owned sandbox `HOME`:
  agentbox creates it if missing and never deletes it, so home-relative
  writes persist across runs. Omitted means the ephemeral per-run home.
- **`--writable-path <dir>`** (version 7, repeatable) binds one caller-owned
  directory writable at its real absolute path. Agentbox creates it if
  missing and never deletes it. Omitted, a directory outside the worktree,
  the sandbox `HOME` and the extra binds stays on the read-only root mount.
- **`--`** ends agentbox's flags. Every argument after it is the child argv,
  passed verbatim — with one version 3 exception: when the profile has
  read-only files under the host home to seed, or host-set env values to
  stage (version 5), the child argv is
  `/bin/sh -c <seed-script> sh <staging-dir> <agent-path> <agent-args...>`.
  The script copies each staged file into the sandbox `HOME` at its
  home-relative path, sources the staged env file if there is one, then
  `exec`s the agent, so the prompt, streams and exit code are the agent's
  own. The staging directory is host-side (mode 0700, files 0600, under
  `/var/tmp` on Unix so the child's private `/tmp` cannot hide it) and
  removed when the run ends.
- **Working directory, stdin, stdout, stderr and exit status belong to the
  child.** agentbox must not inject framing, prefixes, timing lines or progress
  chatter into the child's streams. agentbox's own messages go to its stderr.
- **`agentbox run --help`** must advertise every flag in `requiredFlags`.
  `antakarsa doctor` reads the help text and treats a missing flag as a
  configuration error visible before any task runs.
- **`agentbox --version`** prints one line; `doctor` reports it verbatim. The
  binary exposes no contract version of its own, so `doctor` also reports
  Antakarsa's expected contract version (`agentbox.contract_version`, always
  present); `flags_ok` — not a version comparison — is the compatibility
  evidence.

### Environment

agentbox starts the child with an empty environment plus a fixed allowlist:
`PATH`, `HOME` (a sandbox-local directory, not the host home), `LANG` and
`TERM`. Antakarsa therefore cannot ask agentbox for any other variable. Since
version 5 it does not need to: a profile env name outside that set whose value
is set in the host environment is staged host-side and exported by the
bootstrap wrapper inside the sandbox (see Version 5 above), while a name
that is unset on the host is skipped. A profile env entry that is not a valid
variable name is refused before launch. Credentials enter through that staged
env file, through agentbox's credential proxy, or through a config file the
host provides for the agent to read — committed in the worktree, at a host
path the child can read, or seeded into the sandbox `HOME` from a read-only
profile file under the host home (see Paths). They never arrive through the
child's inherited environment: agentbox fixes that environment, and any
export happens inside the sandbox, by the wrapper, into the agent's own
process.

## Paths

The worktree is the primary durable writable directory; agentbox also gives
the child a writable sandbox `HOME` and a private `/tmp`, both discarded when
the Run ends, except a `--home-dir` home, which its owner keeps, and any
`--writable-path` directories (version 7), which are caller-owned and kept.

| Path | Antakarsa's intent | Under agentbox |
|---|---|---|
| `worktree` | the primary writable directory | `--project` |
| `common_git_dir` | readable, never writable | the host root is mounted read-only, so no flag is needed |
| `main_tree` | never writable | read-only by the same mount |
| `home` | never writable; credentials mounted read-only, one file at a time | read-only by the same mount; the child's `HOME` is agentbox's sandbox directory, and agentbox hides host credential directories |
| `read_only_paths` | readable, never writable | outside the home: read-only by the same mount; under the home: a regular file (≤ 16 MiB) or a directory tree (regular files ≤ 64 MiB each, ≤ 512 MiB staged in total, symlinks not reproduced) staged host-side and copied into the sandbox `HOME` at the same home-relative path before the agent starts |
| `writable_paths` | extra writable directories | accepted inside the worktree; under the host home at the same home-relative location in the writable sandbox `HOME` (ephemeral unless `--home-dir` persists the sandbox `HOME`); anywhere else bound writable at its real absolute path via `--writable-path` (version 7) |

Because those paths are read-only only while they stay outside the worktree,
Antakarsa refuses `common_git_dir`, `main_tree`, `home` or a read-only path that
resolves inside the worktree: inside it, they would be writable. A writable path
outside both the worktree and the home is bound writable at its real path
(version 7), except the filesystem root, the host home itself, a path inside
the main working tree or the common git directory, and a path inside a hidden
credential subtree of the host home, which Antakarsa refuses. A read-only
path under the home that is missing, not a
regular file or directory, over its staging cap (16 MiB for a named file,
64 MiB per file and 512 MiB in total for a directory tree), quote-unsafe,
or the home directory itself is refused before launch rather than silently
skipped: seeding is how the path reaches the sandbox, so a path that
cannot be seeded is a profile agentbox cannot honour. The one stated
exception is inside a directory tree: symlinks are skipped rather than
followed, and empty directories are not recreated.

## The JSON event stream

One object per line on stdout, each with a `version` field. Version 1 is
additive only: a consumer must reject or ignore an unknown version, never
guess.

```json
{"version":1,"type":"started","command":["true"]}
{"version":1,"type":"stdout","text":"line\n"}
{"version":1,"type":"stderr","text":"warning\n"}
{"version":1,"type":"denied","path":"/home/me/.claude/settings.json","kind":"write","policy_change":"allow_write"}
{"version":1,"type":"limit_hit","kind":"CPU limit"}
{"version":1,"type":"exited","code":0,"timed_out":false}
```

| `type` | Fields | Antakarsa's handling |
|---|---|---|
| `started` | `command` | dropped |
| `stdout` | `text` | forwarded to the child's stdout |
| `stderr` | `text` | forwarded to the child's stderr |
| `denied` | `path`, `kind`, `policy_change` | becomes a violation (below) |
| `limit_hit` | `kind` | forwarded as `agentbox: limit hit: <kind>` on stderr |
| `exited` | `code`, `timed_out` | dropped; the process exit code is authoritative |

A line that is not a version 1 envelope is forwarded unchanged: agentbox's own
stderr and any future event type must not be swallowed.

## Violations

One JSON object per line, in the shape Antakarsa's `ParseViolation` accepts:

```json
{"op":"denied","path":"/home/me/.claude/settings.json","reason":"write allow_write"}
```

- `op` and `path` are non-empty; a line missing either is not a violation and is
  treated as agent output.
- `reason` is free text for a human and carries no machine meaning.
- A violation changes neither the child's exit code nor the task status. It is
  evidence, not a verdict: the merge gate and the checks decide what happens to
  the work.

Only `denied` events can be reported live. A headless `agentbox run` does not
enable the filtered view that emits them, so an ordinary sandboxed Run reports
no violations at all: a write outside the worktree fails inside the child with
`EACCES` or `EROFS` and is never turned into an event. An empty
`get_status.violations` therefore does not mean nothing was blocked; it means
the sandbox reported nothing.

`agentbox log --violations` is not a fallback. It reads
`$HOME/.config/agentbox/violations.jsonl`, an append-only record of observable
limit hits with `ts`, `project` and `kind`; it stores no paths and no blocked
writes. Bubblewrap and Landlock denials are silent by design
([ADR 0009](https://github.com/hamzahraihan/agentbox/blob/main/docs/adr/0009-violation-log-scope.md)).
Violations are best-effort evidence, never a complete ledger of what the
sandbox stopped. A host must rely on the sandbox for enforcement and on the
task's exit status and worktree diff for the outcome.

## Exit codes

| Code | Meaning |
|---|---|
| the child's own | passed through unchanged |
| `123` | a resource limit or budget was hit |
| `124` | the wall-clock timeout |
| `125` | sandbox setup or policy error |

Antakarsa records the code as the task's exit and reads the event stream for
the reason; a non-zero code alone is not a diagnosis.

## Fail-closed rules

Antakarsa refuses to start the task, with an error and no child process, when:

- there is no sandbox,
- the worktree is empty,
- the command's directory resolves outside the worktree,
- the profile names an env entry that is not a valid variable name,
- a writable path is the filesystem root or the host home, lies inside the
  main working tree or the common git directory, or sits inside a hidden
  credential subtree of the host home,
- a read-only path under the host home cannot be staged (missing, not a
  regular file or directory, over its cap — 16 MiB for a named file, 64 MiB
  per file and 512 MiB in total for a tree — the home itself, or a name
  that cannot be quoted safely),
- a read-only path (including `common_git_dir`, `main_tree` or `home`) lies
  inside the worktree,
- a persistent home lies inside the worktree or is the host home.

agentbox must likewise exit non-zero and start no child when it cannot enforce
a requested limit or layer. Falling back to an unconfined launch is a contract
violation.

## How the contract is checked today

`internal/runner/agentbox_binary_test.go` pins the argv, the proxy config, the
event translation and the refusals; `internal/runner/agentbox_test.go` pins
profile delivery and process-group teardown; `internal/runner/contract_doc_test.go`
keeps this document in sync with the code; `test/agentboxstandin` is a
cross-platform double of the CLI; `test/e2e` drives the whole seam.

None of that is enforcement. The stand-in confines nothing. The five
conformance scenarios that need a real binary are:

1. a write outside the worktree and a write to `main_tree` are both blocked and
   recorded;
2. `common_git_dir` is readable but a commit fails;
3. egress is limited to the listed hosts under `--net proxy`;
4. an unsupported env name or profile field is refused with no child;
5. `doctor` reports the binary, its version, Antakarsa's expected contract
   version and `flags_ok`.

## Change control

`AgentboxContractVersion` and the number at the top of this document move
together. Renaming a flag or field, changing the violation shape or changing a
field's meaning is a contract change across both repositories. Adding an
optional event type is minor and must be ignored safely by older consumers.

Windows is not covered yet: agentbox has no native Windows backend, so on
Windows Antakarsa reports the sandbox as unavailable and refuses a sandboxed
task instead of running it unconfined.

Open questions: none outstanding on extra paths. (Resolved: extra writable
paths outside the home bind at their real paths via `--writable-path`
(version 7); extra read-only paths outside the home need no flag because the
host root is already mounted read-only at its real paths, hidden credential
subtrees aside. Resolved agentbox-side: `--home-dir` (version 6)
lets a caller-owned directory serve as the sandbox `HOME` and survive runs;
Antakarsa wires it per agent. Resolved:
`doctor` reports Antakarsa's expected contract version; the binary exposes
none of its own, so `flags_ok` remains the compatibility signal — see the
`--version` bullet. Resolved Antakarsa-side: profile env names are honoured
by staging their values into the bootstrap seed (version 5), so env-keyed
credentials such as Claude Code's `ANTHROPIC_API_KEY` no longer refuse; an
agentbox-side allowlist or TLS-aware credential-proxy generation remains a
possible future simplification, not a prerequisite.)
