# Real agent under the sandbox — 2026-12-08

The scripted-child run in
[2026-12-08-agentbox-real-sandbox.md](2026-12-08-agentbox-real-sandbox.md)
proved the boundary. This page records the follow-up attempt to put a real AI
agent behind it. The attempt was refused before any agent started, and the
refusal is the correct behaviour, not a bug in the run.

## Environment

- agentbox: `main` at `3b86570`, release build.
- Antakarsa: `main` at `d77df62`, Linux build.
- WSL2 kernel `6.18.58.1-microsoft-standard-WSL2`; bubblewrap 0.9.0; Landlock
  ABI 1.
- Agent: `opencode` v2.4.3 (native Linux binary at `~/.opencode/bin/opencode`).
  `gemini` and `claude` on this host are Windows npm shims, so opencode was the
  only usable candidate; the user has no Claude subscription and no longer runs
  omo.

## What happened

```bash
ANTAKARSA_AGENTBOX_BIN=.../agentbox \
  antakarsa create-task --repo /var/tmp/antakarsa-real-agent/repo \
  --name real-opencode --prompt "reply with the single word hi" \
  --agent opencode --sandbox --json
```

The task was created and then failed immediately, with no process launched:

| agent | `outcome` | `reason` |
| --- | --- | --- |
| opencode | `crashed` | `cannot make "/home/<user>/.config/opencode" writable; agentbox writes only inside the worktree` |
| gemini | `crashed` | `cannot make "/home/<user>/.gemini" writable; agentbox writes only inside the worktree` |
| claude | `crashed` | `cannot keep environment variable "ANTHROPIC_API_KEY"; agentbox starts the child with only PATH, HOME, LANG and TERM` |

Each failure comes from `checkAgentboxProfile` before `agentbox run` is
executed, so nothing was started and no sandbox was weakened.

## Why the refusal is correct

The built-in profiles in `internal/agent/*.go` were written for the Direct
runner, where they described the host directories an agent expects to use. Under
contract v2 those fields mean something stricter:

- a writable path outside the task worktree cannot be granted, because agentbox
  makes everything outside the project read-only;
- an environment variable other than `PATH`, `HOME`, `LANG` or `TERM` cannot be
  kept, because the child starts with a fixed allowlist and credentials must
  come from agentbox's credential proxy or files.

Silently dropping `~/.config/opencode` or `ANTHROPIC_API_KEY` would leave the
caller believing the agent had what it asked for. Refusing and naming the field
is what the contract requires, and `TestAgentboxRefusesBuiltInAgentProfiles`
pins it.

## What would make a real agent work

Both need a decision, not a patch:

1. **Credential/state injection.** A sandboxed agent needs somewhere to write
   its session database and a way to authenticate without an inherited
   environment variable. Options: a per-task writable state directory inside the
   sandbox HOME that agentbox owns, or credentials injected by the credential
   proxy so the child only ever sees a placeholder plus a base URL.
2. **A profile per sandbox mode.** The Direct profile and the sandbox profile
   are not the same thing. The adapter interface currently returns one profile,
   so it cannot describe "writable on the host, not in the sandbox" without
   lying to one of them.

Until then, `--sandbox` is usable with a data-file agent whose profile fits the
contract, as the scripted-child evidence shows, and unavailable for the built-in
adapters. That limitation is stated on the security page.

## What this proves

- The fail-closed profile check runs before launch and reports which field
  cannot be honoured.
- No agent is started, and no partial sandbox is applied, when the profile is
  not conforming.

## What this does not prove

- That a real AI agent can run under the sandbox. It cannot, today.
- Anything about network policy, credential injection or host bindings.
