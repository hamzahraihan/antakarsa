# Evidence: persistent sandbox HOME (`--home-dir`, contract v6) — 2026-12-10

Until contract v6 the agentbox sandbox `HOME` was created fresh per run and
deleted when the run ended, so everything a sandboxed agent wrote under its
home-relative state paths (caches it seeded itself, session state, memory)
expired with the task. This record shows a caller-owned home surviving
across runs on both sides of the boundary: agentbox gained `--home-dir`,
and Antakarsa wires it per agent.

## Environment

- WSL2 Ubuntu-24.04, kernel as reported by the v4/v5 demos.
- agentbox 0.3.0 plus the `feat/home-dir` branch build
  (`~/projects/agentbox/target/release/agentbox`, commit `71d8854`).
  That branch is PR hamzahraihan/agentbox#43, **open and not yet merged**
  at the time of this demo — the binary used here is the branch build.
  Agentbox's own coverage: `crates/agentbox-cli/tests/home_dir.rs`
  (`home_dir_persists_across_runs`, `default_home_stays_ephemeral`)
  passing on that branch.
- Antakarsa built from the working tree on `main` @ `d7ee114` with the
  v6 changes uncommitted (`CGO_ENABLED=0`, `~/bin/antakarsa`).
- `opencode` was not the demo child (see limits below); the child is a
  scripted generic agent, `homeprobe`.
- `ANTAKARSA_SANDBOX_MEMORY_MB=1048576` (Bun/agentbox memory-limit quirk
  carried over from earlier demos), `ANTAKARSA_MAX_CONCURRENT=3`.

## Mechanism

Agentbox side (`--home-dir <DIR>`, PR #43):

- `--home-dir` is CLI-only (not a config-file key). A relative path is
  resolved against the current directory before use.
- `Policy` records whether it owns the home: a caller-supplied directory
  is kept (`sandbox_home_owned = false`); the default temporary home is
  owned and removed on drop as before. The default path (no flag) is
  unchanged and still ephemeral.
- The directory is created by `activate_sandbox_home` if missing, and
  the backend already binds it as the sandbox `HOME` — no backend change
  was needed.

Antakarsa side (contract v6):

- `SandboxSpec.PersistentHome` carries the directory. The runner refuses
  a persistent home inside the worktree or equal to the host home
  (symlink-resolved comparison), creates it host-side with mode `0700`
  when missing, and appends `--home-dir <dir>` before `--`. Cleanup
  never removes it.
- Wiring is **per agent, not per task**: `agentboxRunnerFor` derives
  `<worktree-root>/sandbox-home/<agent-name>` (a sibling of the worktree
  under the same ignore-checked root), so sequential tasks of the same
  agent share one home and state carries over. An agent name that is not
  a plain path component refuses the sandboxed launch.
- `AgentboxContractVersion` is 6; `--home-dir` joined the frozen required
  flag set, and `doctor` reports `agentbox.contract_version: 6` with
  `flags_ok` now requiring the new flag. The `agentboxstandin` test
  double accepts and advertises `--home-dir`.

## Demo

Scratch repo `~/ak-demo13` (never under `/tmp`), initial commit
`e60f89e`. The generic agent `homeprobe` is a script: if
`$HOME/marker.txt` exists it writes `saw:<content>` to `result.txt` in
the worktree; otherwise it writes `first` to `$HOME/marker.txt` and
`first-run` to `result.txt`. Two sequential sandboxed tasks ran the same
agent (`doctor` first: contract 1.11.0, agentbox found with
`contract_version: 6`, `flags_ok: true`).

One setup failure first: a completely empty sandbox profile is refused
before launch (`agent refuses to start without a sandbox profile`), so
the working definition carries a dummy env entry. That is the intended
fail-closed behaviour for profile-less agents, not a persistence issue.

- **Run 1** (`home-first`, task `t_89b07b20043aa9a4140bbe8b`):
  `completed` / `clean_exit`, exit 0. The home
  `.ak/sandbox-home/homeprobe` was created mode `0700`
  (`drwx------`) and `marker.txt` containing `first` survived the run
  end. Diff was only `result.txt` (`first-run`); conflicts clean;
  Antakarsa's completion commit `4eabdcb`; merged as `ecd0c634`.
- **Run 2** (`home-second`, same agent, task
  `t_76187b6c3a58fa861163aa33`): `completed` / `clean_exit`. Diff was
  `result.txt`: `first-run` → `saw:first` — the second task read what
  the first wrote into its home. Completion commit `b56d787`; merged as
  `478333da`; `main` carries `result.txt` = `saw:first`, and the home
  marker still contains `first`.

## What this proves

- A caller-owned `--home-dir` survives agentbox runs (files written
  under the sandbox `HOME` are still there for a later run), while the
  default home stays ephemeral (agentbox's own regression test).
- Antakarsa wires one persistent home per agent beside the worktree,
  creates it `0700`, refuses unsafe placements, and never deletes it —
  two sequential sandboxed tasks of the same agent observably share
  state through it, with Antakarsa committing and merging from outside
  as usual.

## What it does not prove

- **Agentbox PR #43 is not merged.** Until it lands, released agentbox
  binaries reject `--home-dir`; contract v6 needs that release.
- **Concurrent same-agent tasks share one home.** The per-agent home is
  a shared mutable directory; two simultaneous sandboxed tasks of one
  agent can see each other's state. Sequential sharing is the proven
  case; concurrency isolation is deliberately not claimed.
- **No real agent ran.** `homeprobe` is scripted. That a real
  `opencode` run benefits (its caches/session state persisting) follows
  from the mechanism but was not re-demonstrated here; the Dec 9/10
  real-opencode sandbox runs remain the evidence for real agents under
  agentbox.
- **Real claude is still not demonstrated** (no paid key on this host,
  #8 class) — env injection (v5) plus this home does not change that.
- Extra read/write paths outside the home still have no agentbox knob,
  and the persistent home is reclaimed only by the user removing `.ak/`
  (task cleanup never deletes it, by design).
