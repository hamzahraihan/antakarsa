# Evidence: extra writable paths bind at their real paths (contract v7)

Date: 2026-12-10. Companion agentbox change: `--writable-path`
(hamzahraihan/agentbox#45, branch-built binary from commit `5411dbf` at demo
time; merge to agentbox `main` pending review).

## Environment

- WSL2 Ubuntu-24.04, agentbox release binary built from the
  `feat/writable-paths` branch (`5411dbf`, version string still `0.4.0` —
  `--writable-path` present in `agentbox run --help`).
- Antakarsa built from the working tree (`CGO_ENABLED=0`, contract 1.11.0)
  with `ANTAKARSA_AGENTBOX_BIN` pointing at that binary:
  `doctor` reported agentbox `contract_version: 7`, `flags_ok: true`.
- `ANTAKARSA_SANDBOX_MEMORY_MB=1048576` (Bun/agent memory quirk from earlier
  evidence), `ANTAKARSA_MAX_CONCURRENT=3`.
- Scratch repo `~/ak-demo14` (initial commit `0946e19`), never under `/tmp`.

## Mechanism

Agentbox gained a repeatable, CLI-only `--writable-path <DIR>` flag:

- Each named directory is bind-mounted writable at its real absolute path
  inside the sandbox (bubblewrap bind and Landlock `--rw` alike), in every
  backend, **before** the protected read-only binds and hidden credential
  subtrees are applied — so protected mounts still win over an extra bind.
- Directories are caller-owned: created if missing, never deleted by
  agentbox. Passing the filesystem root `/` is refused at setup.
- Omitting the flag keeps the previous behaviour: anything outside the
  worktree, sandbox `HOME` and these binds sits on the read-only host-root
  mount.

Antakarsa (contract v7) passes a profile's writable path via the flag only
when it lies outside both the worktree and the host home (home-relative
paths keep sandbox-`HOME` semantics; in-worktree paths are already the
working tree). Antakarsa creates missing directories host-side (mode 0700,
never removed by task cleanup) and refuses, before launch: the filesystem
root, the host home itself, paths inside the main working tree or the
common git directory, and paths inside hidden credential subtrees of the
host home (`.ssh`, `.aws`, `.gnupg`, `.config/gh` — mirroring agentbox).

Read-only profile paths outside the home need no new flag: the host root is
already mounted read-only at its real paths, hidden credential subtrees
aside.

## Setup

A generic data-file agent `stateprobe` whose sandbox profile names one
writable path outside the worktree, the host home and the main tree:
`/var/tmp/ak-state14/outside-state`. Its script (binary in the scratch
repo) appends a line to `<state-dir>/log.txt` and writes `lines=<count>` to
`result.txt` in its working directory. Two sequential sandboxed tasks
(`state-first`, `state-second`) ran against the same state directory.

## Result

- Task 1 `t_c92448efa0c2446e303ec6e7`: `completed/clean_exit`, exit 0.
  `/var/tmp/ak-state14/outside-state` was created (mode 0700) with one
  `run` line; diff was only `result.txt` = `lines=1`; conflicts clean;
  Antakarsa completion commit `09fe578`, merge `be1fb75`.
- Task 2 `t_77958783ebb83a837635962b`: `completed/clean_exit`, exit 0.
  Diff `result.txt`: `lines=1` → `lines=2`; conflicts clean; completion
  commit `c9cc0d2`, merge `b41e8be`. Host-side `/var/tmp/ak-state14/outside-state/log.txt`
  still holds both lines after both merges.

## What this proves / does not prove

Proves: a profile writable path outside the worktree and the home is bound
writable at its real path, persists across sequential sandboxed tasks,
Antakarsa creates it 0700 and never removes it, and the refusals above fire
before launch (unit tests). Does not prove: a real agent using such a path
(claude remains paid-blocked on this host); read-only extra paths beyond
the existing RO root mount; behaviour when two profiles name the same
directory concurrently (they would share it, as with a persistent home);
the agentbox half is merge-pending at demo time (PR #45), so `doctor`
`flags_ok` under contract v7 requires that branch's binary until merge and
release.

## Reproduction

Build agentbox from `feat/writable-paths` (or newer), build Antakarsa from
this tree, then run two sequential
`create-task --sandbox --agent stateprobe` tasks whose profile binds the
same outside-home directory and assert the second observes the first's
writes. Demo scripts: `ak4b\phaseW7{A,B,C,D}.sh` (kept outside the repo).
