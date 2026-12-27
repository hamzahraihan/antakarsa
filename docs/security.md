# Security boundary

This page states what Antakarsa confines today and what it does not. It is
deliberately narrow: do not read more into the current boundary than this page
claims.

## Today: Direct by default, agentbox when asked

Every launched agent runs through the `Direct` runner unless the task asks for
`--sandbox` (or the server sets `ANTAKARSA_SANDBOX=1`). Direct runs in the task's
worktree with the user's normal environment. Nothing confines the process: it
can read and write anything the user can, reach the network and read
credentials.

With `--sandbox`, the `Agentbox` runner shells out to an `agentbox` binary named
by `ANTAKARSA_AGENTBOX_BIN` or found on `PATH`. Antakarsa does not ship that
binary, so a default install still has only Direct. When a real `agentbox` is
supplied, it confines the child with bubblewrap and Landlock. A recorded run on
WSL2 on 2026-12-08 blocked a write outside the worktree, a write to the main
tree and a write to `.git/hooks`, while the worktree change was committed and
the task finished cleanly
([evidence](evidence/2026-12-08-agentbox-real-sandbox.md)). A built-in
`opencode` task has since run end to end under `--sandbox` with its shipped
profile ([evidence](evidence/2026-12-09-agentbox-builtin-opencode.md)), and
scripted-agent demos proved profile env injection (contract v5), per-agent
sandbox `HOME` persistence (v6) and writable binds outside the worktree and
home (v7) — see [agentbox-contract.md](agentbox-contract.md).

The merge gate remains the safety boundary for Direct runs and for any commit a
sandboxed child makes:

- `merge_task` requires explicit confirmation, a clean conflict check and a
  non-empty diff against the base branch;
- every commit on a task branch is treated as untrusted;
- a merge never runs a working tree command as a side effect, and only
  `refresh_base: true` may fast-forward a clean, checked-out base branch.

`attach` mode never confines anything either. It records a task while the host
session works in the worktree, and there is no process for Antakarsa to
supervise. Never present `attach` as sandboxed; when a user asks for a sandbox, use
`launch` with `--sandbox` and an installed `agentbox` binary.

## What is enforced now

- **Paths.** Worktree paths are built with `path/filepath`, resolved with
  symlinks evaluated and checked to be inside the chosen root before any
  create, delete or merge. Names are slugged; separators, `..` and leading
  dashes are rejected rather than passed into a path.
- **No shell strings.** Child processes start with `os/exec` and an argv slice;
  input is never interpolated into a shell command.
- **Legacy artifact cleanup.** `merge_task`, `kill_task` and worktree removal
  are destructive and gate on an explicit confirmation; a dirty, unmerged or
  attached worktree needs `--force`. `kill_task` prunes stale worktree
  registrations before deleting the branch and reports `worktree_removed` and
  `branch_deleted` independently in its result.
- **Recursion and cost.** `ANTAKARSA_DEPTH` stops a launched agent from creating
  further tasks, and the core enforces a global concurrency cap and a
  per-session task limit.
- **Agent selection.** A per-task `agent` is resolved against the registry
  before any worktree exists; an unknown name fails and leaves nothing behind.
- **Releases.** Published artifacts carry SHA-256 checksums and the installer
  verifies them before writing anything; see [install.md](install.md).
- **Sandbox runner.** The `Agentbox` runner refuses to start an agent with no
  sandbox profile, refuses fields agentbox cannot honour
  (environment entries that are not valid variable names, read-only paths
  inside the worktree, and writable paths that are the filesystem root or
  the host home, inside the main working tree or the common git directory,
  or inside a hidden credential subtree of the host home, and a worktree,
  home, git directory or writable path under `/mnt` on WSL unless
  `ANTAKARSA_AGENTBOX_ALLOW_MNT` is set), and
  confines the command directory to the task worktree. Read-only profile
  paths under the host home are staged host-side (private temp directory,
  mode 0600) and copied into the sandbox `HOME` by a bootstrap wrapper
  before the agent starts: a named file is capped at ≤ 16 MiB, a directory
  tree (such as a plugin cache) at ≤ 64 MiB per file and ≤ 512 MiB staged in
  total, with symlinks inside a tree not followed or reproduced. Writable
  home-relative paths land in that same sandbox `HOME`; by default they are
  discarded when the run ends, but Antakarsa wires a per-agent persistent
  home (contract v6, `--home-dir` under `<worktree-root>/sandbox-home/<agent>`,
  created mode 0700, caller-owned and never removed by task cleanup, so
  agent state survives across that agent's runs; concurrent tasks of the
  same agent share the one home). Writable profile paths outside both are
  bound writable at their real absolute paths through agentbox
  `--writable-path` (contract v7, repeatable): caller-owned directories
  Antakarsa creates mode 0700 if missing and never removes by task cleanup,
  so state there also persists across runs; agentbox's protected mounts
  still win over an extra bind. A home read-only path that is missing, not a regular
  file or directory, or over its cap refuses the launch rather than being
  skipped. `ANTAKARSA_AGENTBOX_EXTRA_HOSTS` (comma-separated plain
  hostnames) widens a sandboxed profile's network allowlist for
  destinations a shipped profile cannot know, such as custom provider
  endpoints in the user's own agent configuration; an invalid value
  refuses the launch. `ANTAKARSA_AGENTBOX_ALLOW_MNT` makes the runner pass
  `--allow-mnt` on WSL, exposing `/mnt` read-only instead of refusing paths
  under it. It invokes agentbox's published CLI:
  `agentbox run --project <worktree> --json --net <off|proxy>
  [--config <toml>] [--cpu-limit] [--memory-limit] [--timeout]
  [--home-dir <dir>] [--writable-path <dir>]... [--allow-mnt] -- <agent> ...`. Antakarsa's half is frozen in
  [docs/agentbox-contract.md](agentbox-contract.md); the stand-in tests prove
  that half, not the sandbox's. The real binary is not shipped, so no default
  install enforces a sandbox. One real run is recorded in the evidence page; an
  opt-in e2e test repeats it when `ANTAKARSA_AGENTBOX_BIN` points at a real
  binary. Limits map to agentbox flags: wall-clock is the task timeout, CPU and
  memory come from `ANTAKARSA_SANDBOX_CPUS` and `ANTAKARSA_SANDBOX_MEMORY_MB`
  when set, with zero meaning the sandbox chooses. `doctor` pins the flag set
  the runner passes by running `agentbox run --help` and reporting `flags_ok`
  plus any `missing_flags`, so an upstream rename is visible before a task is
  created.
- **Blocked-action visibility is partial.** `get_status.violations` contains
  only lines a sandbox reports in the documented shape. A headless
  `agentbox run` does not enable the filtered view that emits `denied` events,
  so its violations are empty even when writes were blocked. `agentbox log
  --violations` records observable limit hits only, not paths
  ([contract](agentbox-contract.md#violations)). Empty violations are not proof
  that nothing was blocked.

## Not enforced now

- **Direct runs.** Without `--sandbox`, a launched agent inherits the user's
  access. It can write the repository's git directory, commit, change branches
  or edit hooks, and it can reach the network. Antakarsa commits after the run,
  but it cannot stop a Direct child from committing too.
- **What a sandboxed run still lacks.** Writable paths outside the worktree
  and host home are supported since contract v7 as `--writable-path` binds
  at their real paths (with the refusals in the sandbox bullet); read-only
  paths outside the home ride the host root's read-only mount, hidden
  credential subtrees aside. Env-passed credentials
  are supported since contract v5: a profile env value set on the host is
  staged into a 0600 seed file (removed when the run ends) and exported by
  the bootstrap wrapper inside the sandbox, and a name unset on the host is
  skipped; sandbox `HOME` state persists per agent since contract v6 when
  the runner wires `--home-dir` (see the sandbox runner bullet); credentials can still also come from agentbox's credential proxy,
  files in the worktree, or a seeded home config file. Denials are not a
  complete ledger: headless agentbox reports no `denied` events, and its
  violation log stores limit hits only. Hard cgroup caps depend on a delegated
  subtree; where the host does not provide one, agentbox says on stderr that it
  observes processes and memory instead of enforcing a hard cap. The real run
  above used bubblewrap and Landlock and saw those notices on WSL2.
- **Real agents.** A real AI agent has run inside the sandbox: `opencode`
  v2.4.3 with a hosted model, its state in the sandbox `HOME`, egress limited to
  the provider hostname, editing its worktree and correctly refused when it
  tried to write outside. It needed two things the product did not have: proxy
  mode without credentials (agentbox
  [#30](https://github.com/hamzahraihan/agentbox/pull/30) makes `proxy.allow`
  alone sufficient) and a
  `--memory-limit` large enough for a Bun/JSC runtime, whose virtual reservation
  `RLIMIT_AS` counts
  ([run](evidence/2026-12-08-agentbox-real-agent.md)). As of the follow-up in
  [the built-in evidence page](evidence/2026-12-09-agentbox-builtin-opencode.md),
  contract v3 maps the built-in profiles' home-relative paths onto the sandbox
  `HOME` (writable state) and seeds their read-only config files, so the
  built-in `opencode` profile is no longer refused before launch
  ([earlier attempt](evidence/2026-12-08-agentbox-real-agent-refused.md));
  contract v4 additionally seeds a read-only directory tree where a profile
  names one — the shipped `opencode` profile seeds its npm plugin cache
  when one exists on the host — and `ANTAKARSA_AGENTBOX_EXTRA_HOSTS` can
  widen the egress allowlist for a custom provider's hostname without a
  data-file agent.
  Contract v5 additionally stages profile env values — for example `claude`'s
  `ANTHROPIC_API_KEY` when it is set on the host — through the bootstrap seed
  file, so the `claude` profile is no longer refused before launch for its env
  keys (agentbox's credential proxy alone could not do this: it rewrites only
  plain-HTTP requests, not the TLS traffic Claude Code makes). A real
  `claude` run under the sandbox was not done — the demo host has no paid key —
  so that leg is proven by the staged-env mechanism and unit tests, not by a
  completed Claude task. See
  [the contract v4 evidence](evidence/2026-12-10-agentbox-dir-seeding-extra-hosts.md)
  for the directory-seeding and extra-hosts run and its stated limits, and
  [the contract v5 evidence](evidence/2026-12-10-agentbox-env-injection.md)
  for the env-injection run.
- **Hosts.** No host binding is verified, so a host session is not moved into
  the worktree and no host write guard is installed. See
  [host-matrix.md](host-matrix.md); until a binding is proven, use `launch`.

The Phase 4 runner seam is merged; the gaps above are why this page still calls
the boundary narrow rather than complete.
