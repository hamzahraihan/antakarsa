# Profile env injection under agentbox — 2026-12-10

Through contract v4, a sandboxed launch was refused before starting whenever
an agent's sandbox profile named an environment variable outside the four
agentbox always passes (`PATH`, `HOME`, `LANG`, `TERM`). That refused the
shipped `claude` profile outright: it names `ANTHROPIC_API_KEY`,
`ANTHROPIC_BASE_URL` and `ANTHROPIC_MODEL`. This page records contract v5,
which honours profile env names Antakarsa-side — values are staged host-side
and sourced by the bootstrap wrapper inside the sandbox — exercised by a
sandboxed data-file agent whose only credential channel is a profile env var.
No real `claude` run was done: this host has no Anthropic key and no paid
account (`ANTHROPIC_API_KEY` presence was checked without printing it:
absent).

## Environment

- Antakarsa: `main` at `4fb42c9` plus the uncommitted contract-v5 change this
  page accompanies, built `CGO_ENABLED=0` to `~/bin/antakarsa`.
- agentbox: `0.3.0`, release binary at
  `~/projects/agentbox/target/release/agentbox` (`ANTAKARSA_AGENTBOX_BIN`);
  `agentbox --version` printed `agentbox 0.3.0`.
- WSL2 Ubuntu-24.04; scratch repository under the home directory, not `/tmp`
  (bubblewrap gives the child a private `/tmp`).

## Mechanism

Agentbox still starts the child with only its fixed environment. For each
name in the profile's `env` list that is set in the child command's
environment (first occurrence wins; a nil command env means the host
process's own), Antakarsa writes one `export NAME='value'` line — single-quote
escaped, so quotes and newlines in a value survive — into
`.antakarsa-env.sh` in the existing seed directory (0600 file, 0700 directory,
under `/var/tmp` on Unix, removed by the run's cleanup). The bootstrap copies
any seeded home files first, then sources that file, then `exec`s the agent
unchanged. Names already in agentbox's fixed set are never injected. A name
set on the host is the only thing injected: an unset profile name (normally
`ANTHROPIC_BASE_URL` and `ANTHROPIC_MODEL`) is skipped, not exported empty. A
profile entry that is not a valid variable name (`1TOKEN`, `MY-TOKEN`, a name
containing `=`) refuses the launch, as does a staged read-only path that would
collide with the env file's name inside the seed directory.

Two profile changes ride along: `claude`'s read-only `~/.claude.json` is now
included only where it exists as a regular file (mirroring the opencode npm
cache rule), so a host with no claude config is not refused for a missing
file; and the boundary test's claude case becomes acceptance — a fabricated
home plus a dummy `ANTHROPIC_API_KEY` in the command env builds successfully
with the wrapper staged.

## Setup and result

A generic data-file agent, `envprobe` (definition in
`~/ak-demo12-agents/` via `ANTAKARSA_AGENTS_DIR`), ran a committed shell
script as its binary: prompt on stdin, completion on process exit, sandbox
profile with no paths or network hosts and `env: ["DEMO_TOKEN"]`. The script
ignores its input and writes `env-presence.txt` in its working directory
recording only whether `DEMO_TOKEN` is set and its length — never the value.

```bash
DEMO_TOKEN='…' antakarsa create-task --name sandbox-env-inject \
  --agent envprobe --sandbox --timeout 600 --json \
  --prompt 'write the env-presence marker'
```

Fresh scratch repository `~/ak-demo12` (initial commit `2856b0e`). `doctor`
for the setup reported contract `1.11.0`, agentbox `found: true`,
`contract_version: 5`, `flags_ok: true`, with `envprobe` among the agents.

Task `t_ecea76f8cb9bedb88e625aa6` (worktree
`~/ak-demo12/.ak/worktree-sandbox-env-inject`, branch
`ak/sandbox-env-inject`) settled `completed` / `clean_exit`, exit 0, created
`2026-12-10T06:39:51Z`, updated `06:39:52Z` (sub-second; scripted agent),
violations `[]`, no session id (the generic exit-completion agent reports
none).

- The marker contained exactly `present len=23`, matching the dummy token set
  in the create-task environment (23 characters). Agentbox's fixed
  environment cannot supply `DEMO_TOKEN`, and the value existed only in the
  host-side create environment, so its presence in the sandboxed child is
  proof the staged env file was sourced before `exec`.
- `get-diff` showed only the new `env-presence.txt`; `check-conflicts`
  reported `conflicted: false`. Antakarsa made the completion commit from
  outside the sandbox (`b97799a` `task t_ecea76f8cb9bedb88e625aa6`); the
  child log shows only its own `fake agent done` line (plus agentbox's usual
  cgroup-limit not-enforced notices on stderr).
- `merge-task --confirm` merged it (`d03b778`); as before, the checked-out
  main tree was not refreshed (merge without `refresh_base` advances the ref
  only, so the checkout shows `D env-presence.txt` while `main` contains it).

## What this proves and does not prove

Proves: a profile-named env value reaches the sandboxed child's environment
through the bootstrap wrapper (real agentbox launch, marker length matching
the host-side value); the unit tests pin the staged file's escaping of
quotes and newlines, its 0600 mode, cleanup removal, the no-wrapper case
when nothing is set, refusal of invalid variable names, and real `/bin/sh`
execution of the seed script including env sourcing; the shipped `claude`
profile shape is now accepted by `Build` (fabricated-home boundary test)
instead of refused before launch.

Does not prove: a real sandboxed `claude` run (no key and no paid account on
this host — the acceptance above is a build-level boundary test with a dummy
value, and the demo agent is a script, not claude); that skipping unset
profile names is sufficient for every env-keyed agent (agents that require a
base-URL or model override to be *present* would still need them set
host-side); provider-host reachability for claude (`api.anthropic.com` is in
its shipped profile but was not contacted); anything about sandbox `HOME`
persistence (still ephemeral), extra paths outside the worktree and home
(still no agentbox knob), or agentbox-side credential-proxy generation over
TLS (unneeded for env-keyed agents now, still absent for agents that insist
on their own credential files outside the seeded paths).
