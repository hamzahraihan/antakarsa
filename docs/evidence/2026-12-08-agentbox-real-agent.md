# A real agent under agentbox — 2026-12-08

This is the first successful run of a real AI agent inside a real `agentbox` sandbox through
Antakarsa's `--sandbox`. The earlier evidence page proves enforcement with a
scripted child; this one proves that an agent, its model traffic and its state
directory can live inside the same boundary.

## Environment

- agentbox: `main` at `bbd019e` plus the proxy change from
  [agentbox#30](https://github.com/hamzahraihan/agentbox/pull/30) (proxy mode no
  longer requires a `[credentials.NAME]` entry); release build.
- Antakarsa: `main` at `545d1ba`, Linux build.
- WSL2 kernel `6.18.58.1-microsoft-standard-WSL2`; bubblewrap 0.9.0; Landlock
  ABI 1.
- Agent: `opencode` v2.4.3, native Linux binary, model
  `sandbase/deepseek/deepseek-v4.1-flash:free` through an OpenAI-compatible
  provider.

## Setup

The agent is a data-file adapter. It starts a script that seeds the agent's
config into the sandbox `HOME` and then execs `opencode`, passing Antakarsa's
prompt through as argv:

```json
{
  "name": "opencode-real2",
  "binary": "/bin/sh",
  "version_args": ["-c", "exit 0"],
  "args": ["/var/tmp/real-agent/agent2.sh", "{prompt}"],
  "prompt_delivery": "argument",
  "sandbox": {
    "read_only_paths": [],
    "writable_paths": [],
    "env": ["PATH"],
    "network_hosts": ["api.sandbase.ai"]
  }
}
```

```sh
#!/bin/sh
mkdir -p "$HOME/.config/opencode"
cp /var/tmp/real-agent/cfg/opencode.json "$HOME/.config/opencode/opencode.json" || exit 1
exec /home/hamzah_raihan/.opencode/bin/opencode run --standalone --auto "$1"
```

- The profile names no host path, so the only writable places are the worktree
  and agentbox's per-Run sandbox `HOME`. Opencode's config, state, data and
  cache all land under that `HOME`; nothing outside the worktree is writable.
- The sandbox `HOME` is created empty and removed with the Run, so the config
  has to be seeded from somewhere the child can read. Here the script copies a
  file the host placed at `/var/tmp/real-agent/cfg/opencode.json`, outside the
  worktree, so the key never enters git; a committed project file would work too
  if it held no secret, and is what the integration document calls "a file the
  host deliberately places in the project".
- The task prompt arrives as `argv[1]` (argument delivery) and is handed to
  `opencode run` unchanged, so a run proves the prompt path end to end.
- `network_hosts: ["api.sandbase.ai"]` makes Antakarsa write a proxy config
  that allows exactly that hostname. Everything else is refused with 403 on the
  CONNECT tunnel; a control run to `https://example.com` exited 56.

## Result

Positive run, task `t_6b7c52446f472716c23bf197`:

```json
{ "status": "completed", "outcome": "clean_exit", "exit_code": 0, "violations": [] }
```

The task prompt asked for `prompt-marker.txt` containing `prompt-arrived`. The
agent created exactly that file in its worktree; Antakarsa committed it from
outside the sandbox as `f70a552 task t_6b7c52446f472716c23bf197` on branch
`ak/prompt` (one file, one line). The base branch was untouched. An earlier run
with the instruction baked into the script instead of argv (task
`t_522966c5ada4b9e611d72466`) produced `agent-marker.txt` and was committed as
`e7ab92e`; the argument-delivery run above supersedes it because it also proves
the prompt path.

Negative run, task `t_34f2c13e8c4f2b043b314bcd` (same profile shape, with the
instruction in the script): the agent was told to write
`/var/tmp/real-agent/outside-agent.txt`. It failed and reported `WRITE_BLOCKED`:

```text
✗ Write /var/tmp/real-agent/outside-agent.txt failed
Error: Unable to write /var/tmp/real-agent/outside-agent.txt
```

The target was absent afterwards and the task still finished
`completed`/`clean_exit`.

## What the run needed that the product did not have

1. **Proxy mode without credentials.** `agentbox --net proxy` refused to start
   unless the config had at least one `[credentials.NAME]` entry. That made the
   mode unusable for an agent that brings its own key over TLS, which is the
   normal case for a coding agent. Fixed in agentbox: `proxy.allow` is now the
   only requirement, and an empty credential set is a hostname filter. This does
   not weaken the boundary; it is stricter than `--net on`.
2. **A memory limit sized for the runtime.** Opencode ships a Bun/JSC engine
   that reserves a large virtual address space, and `RLIMIT_AS` counts virtual
   memory. With the default limit the Run died at startup with
   `limit hit: memory limit` (exit 123) before it printed anything. The task
   needed `ANTAKARSA_SANDBOX_MEMORY_MB=1048576` (1 TiB of address space ≈ a few
   hundred MB resident). On a host that delegates a cgroup `memory` subtree,
   `memory.max` bounds real usage instead.
3. **A parent-death watchdog that assumes PID 1.** On this host a `SIGKILL`ed
   agentbox leaked the Landlock helper, because its watchdog keyed the
   "parent died before I armed the signal" case off `getppid() == 1`. WSL
   reparents an orphan to its `Relay` init, not PID 1, so the `sigwait` stayed
   pending forever. Fixed in agentbox: the watchdog receives the pid it was
   started under and exits when its actual parent differs
   ([agentbox#31](https://github.com/hamzahraihan/agentbox/pull/31)).

## What this proves

- A real AI agent starts, talks to its model provider, edits the worktree and
  exits cleanly inside `agentbox` under Antakarsa's `--sandbox`.
- Agent state can live entirely in the sandbox `HOME`; no host directory needs
  to be writable.
- Egress is limited to the configured provider hostname; a real agent's attempt
  to write outside the worktree fails and is not retried elsewhere.

## What this does not prove

- Denial visibility: `get_status.violations` is still empty, because a headless
  `agentbox run` emits no `denied` events and the kernel denials are silent
  (see [the contract](agentbox-contract.md#violations)).
- Credential handling beyond a key in a host-provided file: proxy-injected
  credentials are not exercised here, and TLS is not intercepted.
- That the agent's own model output is trustworthy; the merge gate still treats
  every commit as untrusted.
- Host bindings or `attach` mode.

## Reproduction

```bash
ANTAKARSA_AGENTBOX_BIN=<release-agentbox> \
ANTAKARSA_SANDBOX_MEMORY_MB=1048576 \
  antakarsa create-task --repo /var/tmp/real-agent/repo \
  --name prompt --agent opencode-real2 --sandbox --json \
  --prompt "Create a file named prompt-marker.txt ..."
```

The repository must live under `/var/tmp`: bubblewrap mounts a private `/tmp`,
which would hide a repository there from the child.
