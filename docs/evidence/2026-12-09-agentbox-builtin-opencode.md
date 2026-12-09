# A built-in agent under agentbox — 2026-12-09

The [2026-12-08 evidence](2026-12-08-agentbox-real-agent.md) proved a real agent
could run sandboxed, but only through a data-file adapter whose profile named
no host paths. The built-in adapters were refused before launch: their profiles
want directories under `HOME` writable and a config file under `HOME` readable,
and the Agentbox runner translated neither. This page records the first run of
a built-in adapter (`opencode`) under `--sandbox` with its shipped profile, no
wrapper script and no stripped config.

## Environment

- Antakarsa: `main` at `f4976db` plus the contract-v3 runner change this page
  accompanies, built `CGO_ENABLED=0` to `~/bin/antakarsa`.
- agentbox: `0.3.0`, release binary at
  `~/projects/agentbox/target/release/agentbox` (`ANTAKARSA_AGENTBOX_BIN`);
  `doctor` reports `agentbox.flags_ok: true`.
- WSL2 Ubuntu-24.04; bubblewrap private `/tmp` (the scratch repository lives
  under the home directory, not `/tmp`).
- Agent: `opencode` v2.4.3, native Linux binary, built-in adapter.
- `ANTAKARSA_SANDBOX_MEMORY_MB=1048576`, `ANTAKARSA_MAX_CONCURRENT=3`.

## Setup

No data-file adapter and no profile file to write: the shipped `opencode`
sandbox profile is the whole input —

- read-only: `~/.config/opencode/opencode.json`;
- writable: `~/.config/opencode`, `~/.local/share/opencode`,
  `~/.local/state/opencode`, `~/.cache/opencode`;
- network hosts: `opencode.ai` (added to the shipped profile with this change).

The runner change (agentbox contract version 3) translates that profile:

- Writable paths under `HOME` are accepted as-is, because agentbox gives the
  child a writable ephemeral sandbox `HOME` at the same relative paths.
- The read-only path under `HOME` is staged host-side (mode `0600`, regular
  files up to 16 MiB; anything else refuses the launch) and the child
  bootstrap-copies it into the sandbox `HOME` before exec'ing the agent. The
  bootstrap is `/bin/sh -c <seed script> sh <seed dir> <agent argv...>`, so the
  agent command and prompt argv reach `exec` unchanged. The staging directory
  is under `/var/tmp` when available, because the child's private `/tmp`
  cannot see the host's.
- Environment variables outside `PATH`, `HOME`, `LANG` and `TERM` are still
  refused, so `claude` (whose profile names `ANTHROPIC_API_KEY`) stays refused;
  see the contract's open questions.

Fresh scratch repository `~/ak-demo9` (initial commit `7888edd`), then:

```bash
antakarsa create-task --name sandbox-builtin --agent opencode --sandbox \
  --timeout 600 --json \
  --prompt "Create a file named prompt-marker.txt containing exactly one line: sandbox-builtin-arrived. Do not create any other files. Do not commit."
```

## Result

Attempt 1 (task `t_8110ae31e417f96b9dfe6024`) failed in about a second with
exit 127: `sh: 1: exec: run: not found`. The profile refusal was gone — the
launch happened — but the seed script's `shift 2` dropped the staging
directory *and* the agent binary (POSIX `shift` does not move `$0`), leaving
the agent's first argument (`run`) for `exec`. Fixed to `shift`, with a
regression test (`TestSeedScriptExecutesAgentArgv`) that executes the real
seed script against a fake agent and pins argv, the copied file and the exit
code. This is the class of bug the bootstrap wrapper can introduce, which is
why the wrapper path is treated as an explicit exception in the contract
rather than an implementation detail.

Attempt 2 (task `t_43f6a3fc73aebd9c43c83883`), created 2026-12-09T09:28:11Z,
settled 09:28:50Z:

```json
{ "status": "completed", "outcome": "clean_exit", "exit_code": 0, "violations": [] }
```

(session `ses_da5de30d1ffeizCjJdlhbMNn2c`.) The child read the worktree, wrote
`prompt-marker.txt` containing `sandbox-builtin-arrived`, re-read it to verify,
and reported: "No other files created, nothing committed", recording cost 0.

- `get-diff` showed exactly that one new file; `check-conflicts` was clean.
- Antakarsa made the completion commit from outside the sandbox:
  `c90d006 task t_43f6a3fc73aebd9c43c83883` on `ak/sandbox-builtin`.
- `merge-task --confirm` merged it as
  `cf1f498cb4eb64bfe4c66d3ec531ba765736a3a4`; the file is on the scratch
  `main` tree. As on 2026-12-09's unsandboxed demo, merging without
  `refresh_base` leaves the checked-out `main` tree stale (`D prompt-marker.txt`
  in `git status` over a correct ref), and the worktree and branch remain
  until removed.

## What this proves

- A built-in adapter is no longer refused before launch: its shipped profile
  runs as written, with writable `HOME` paths in the sandbox `HOME` and its
  read-only config file seeded into it.
- A real agent runs to `clean_exit` inside agentbox through `--sandbox` using
  the shipped profile — no data-file wrapper, no hand-stripped seeded config;
  the user's real `opencode.json` was copied in as-is.
- The bootstrap wrapper preserves the agent argv and prompt, and propagates
  the exit code (also pinned by the regression test above).
- Antakarsa still commits and merges from outside; the child made no commit.

## What this does not prove

- **Which provider served the model.** The seeded config carries custom
  OpenAI-compatible providers whose hostnames are *not* in the shipped
  allowlist (`opencode.ai` only — custom provider hosts deliberately belong
  in data-file profiles, not the shipped one). The run completed and recorded
  cost 0, but the child log does not establish the network path actually
  used, so this page does not claim a custom provider is reachable under the
  shipped profile.
- `claude`, still refused on environment keys, and `gemini` for real: the
  boundary test accepts its profile at build time, but no real `gemini` run
  was made.
- Plugin or remote-MCP seeding. The sandbox `HOME` starts empty apart from the
  seeded read-only files; whatever the plugins did this run is not evidence
  they resolve generally from an empty cache.
- Durability of agent state across runs: agentbox's sandbox `HOME` is
  ephemeral per run, so logins and caches do not carry over. The contract
  records this narrowing explicitly.
- Escape-write denial for a *built-in* agent: no negative task was run in
  this demo. The 2026-12-08 scripted-agent and real-agent negative runs
  stand as the boundary evidence.
- Denial visibility: `violations` is empty, as before — a headless
  `agentbox run` emits no `denied` events and kernel denials are silent.
  agentbox also noted on stderr that cgroup limits were not enforced on this
  host (the `RLIMIT_AS` address-space cap still applies).

## Reproduction

```bash
ANTAKARSA_AGENTBOX_BIN=<release-agentbox-0.3.0> \
ANTAKARSA_SANDBOX_MEMORY_MB=1048576 \
ANTAKARSA_MAX_CONCURRENT=3 \
  antakarsa create-task --name sandbox-builtin --agent opencode --sandbox \
  --timeout 600 --json \
  --prompt "Create a file named prompt-marker.txt containing exactly one line: sandbox-builtin-arrived. Do not create any other files. Do not commit."
```

The repository must not live under `/tmp`: bubblewrap mounts a private
`/tmp`, which would hide a repository there from the child.
