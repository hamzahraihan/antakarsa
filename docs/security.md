# Security boundary

This page states what Antakarsa confines today and what it does not. It is
deliberately narrow: do not read more into the current boundary than this page
claims.

## Today: the Direct runner is not a sandbox

Every launched agent currently runs through the `Direct` runner, in the task's
worktree, with the user's normal environment. Nothing confines the process:
it can read and write anything the user can, reach the network and read
credentials. The core ships an `Agentbox` runner seam (per-agent sandbox
profiles, blocked-action events in `get_status.violations`), but the agentbox
binary itself is not shipped, so no release enables a real sandbox yet; all
tests run against a stand-in sandbox.

Because of that, the **merge gate is the safety boundary**:

- `merge_task` requires explicit confirmation, a clean conflict check and a
  non-empty diff against the base branch;
- every commit on a task branch is treated as untrusted;
- a merge never runs a working tree command as a side effect, and only
  `refresh_base: true` may fast-forward a clean, checked-out base branch.

`attach` mode never confines anything either. It records a task while the host
session works in the worktree, and there is no process for Antakarsa to
supervise. Never present `attach` as sandboxed; when a user asks for a sandbox,
use `launch`, and say that Phase 4 is not available yet.

## What is enforced now

- **Paths.** Worktree paths are built with `path/filepath`, resolved with
  symlinks evaluated and checked to be inside the chosen root before any
  create, delete or merge. Names are slugged; separators, `..` and leading
  dashes are rejected rather than passed into a path.
- **No shell strings.** Child processes start with `os/exec` and an argv slice;
  input is never interpolated into a shell command.
- **Legacy artifact cleanup.** `merge_task`, `kill_task` and worktree removal
  are destructive and gate on an explicit confirmation; a dirty or unmerged
  worktree needs `--force`.
- **Recursion and cost.** `ANTAKARSA_DEPTH` stops a launched agent from creating
  further tasks, and the core enforces a global concurrency cap and a
  per-session task limit.
- **Agent selection.** A per-task `agent` is resolved against the registry
  before any worktree exists; an unknown name fails and leaves nothing behind.
- **Releases.** Published artifacts carry SHA-256 checksums and the installer
  verifies them before writing anything; see [install.md](install.md).
- **Sandbox seams.** The `Agentbox` runner refuses to start an agent with no
  sandbox profile, confines the command directory to the task worktree, and
  surfaces machine-readable blocked actions in `get_status.violations` when a
  sandbox reports them. The runner is wired into `cmd/antakarsa` behind
  `--sandbox` or `ANTAKARSA_SANDBOX=1`; it shells out to the `agentbox`
  binary found on `ANTAKARSA_AGENTBOX_BIN` or `PATH`. The interface it uses —
  argv layout, profile document and violation stream — is frozen in
  [docs/agentbox-contract.md](agentbox-contract.md); the stand-in tests prove
  Antakarsa's half of that contract, not the sandbox's. The `agentbox` binary
  is not shipped, so no release enforces a real sandbox today; all tests
  run against a stand-in sandbox. An e2e test drives `--sandbox` through a
  compiled stand-in: it proves the missing-binary refusal, and that a
  stand-in's blocked write reaches `get_status.violations` while the agent's
  own change still lands. That is wiring evidence, not enforcement. Each task's
  limits are rendered into the profile document too: wall-clock is the task
  timeout, and CPU and memory come from `ANTAKARSA_SANDBOX_CPUS` and
  `ANTAKARSA_SANDBOX_MEMORY_MB` when set, with zero meaning the sandbox
  chooses. Rendering them is not applying them; only a real sandbox enforces
  the ceilings. `doctor` also pins the flag set the runner passes: it runs
  `agentbox run --help` and reports `flags_ok` plus any `missing_flags`, so an
  upstream rename is visible before a task is created.

## Not enforced now

- **Filesystem, credentials and network.** A launched agent inherits the user's
  access. There is no profile that limits writable paths, mounts credentials
  read-only, or restricts network hosts.
- **Git metadata.** A launched agent can write the repository's git directory,
  so it can commit, change branches or edit hooks. Antakarsa commits after the
  run, but it cannot stop the child from committing too.
- **Hosts.** No host binding is verified, so a host session is not moved into
  the worktree and no host write guard is installed. See
  [host-matrix.md](host-matrix.md); until a binding is proven, use `launch`.

When Phase 4 lands, this page will state exactly which paths, credentials and
hosts the Agentbox runner confines, and the claims above will be revised rather
than extended by assumption.
