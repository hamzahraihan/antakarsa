# Directory seeding and extra network hosts under agentbox — 2026-12-10

The [2026-12-09 evidence](2026-12-09-agentbox-builtin-opencode.md) proved a
built-in `opencode` task could run under `--sandbox` with its shipped profile,
but contract v3 could seed only single config files into the sandbox `HOME`.
A real agent also resolves its plugins from a cache directory under the home
(`~/.cache/opencode/npm` here — 349 MiB in 15,815 files on this host), and a
user-configured custom provider's hostname is in no shipped profile's network
allowlist. This page records contract v4 (directory seeding) and the
`ANTAKARSA_AGENTBOX_EXTRA_HOSTS` widening, exercised by a built-in `opencode`
task run under `--sandbox` with both enabled.

## Environment

- Antakarsa: `main` at `19f6736` plus the uncommitted contract-v4 change this
  page accompanies, built `CGO_ENABLED=0` to `~/bin/antakarsa`.
- agentbox: `0.3.0`, release binary at
  `~/projects/agentbox/target/release/agentbox` (`ANTAKARSA_AGENTBOX_BIN`);
  `agentbox --version` printed `agentbox 0.3.0`.
- WSL2 Ubuntu-24.04; scratch repository under the home directory, not `/tmp`
  (bubblewrap gives the child a private `/tmp`).
- Agent: `opencode` v2.4.3, native Linux binary, built-in adapter.
- `ANTAKARSA_SANDBOX_MEMORY_MB=1048576`, `ANTAKARSA_MAX_CONCURRENT=3`,
  `ANTAKARSA_AGENTBOX_EXTRA_HOSTS=api.sandbase.ai,100milionseek.top` (the
  custom provider hostnames from this host's own opencode configuration;
  names only, no credentials involved in the widening itself).

## Setup

The shipped `opencode` profile gained the npm plugin cache as a read-only
directory (included only where the directory exists on the host, so a fresh
install with no cache is not refused):

- read-only: `~/.config/opencode/opencode.json`, `~/.cache/opencode/npm`;
- writable: `~/.config/opencode`, `~/.local/share/opencode`,
  `~/.local/state/opencode`, `~/.cache/opencode`;
- network hosts: `opencode.ai`, widened at launch by
  `ANTAKARSA_AGENTBOX_EXTRA_HOSTS` to also allow the two provider hosts above.

Contract v4 staging: a named file is capped at 16 MiB; a directory tree is
walked host-side with regular files capped at 64 MiB each and 512 MiB staged
in total (this host's cache: largest file 52 MiB, 349 MiB total — inside both
caps). Symlinks inside a tree are not followed or reproduced (31 exist in
this cache, mostly `node_modules/.bin` links). The bootstrap copies each tree
with one `cp -R` rather than a line per file: a per-file script for 15,815
files would exceed the OS single-argument limit. An invalid
`ANTAKARSA_AGENTBOX_EXTRA_HOSTS` value (empty entry, scheme, port, path)
refuses the launch instead of silently narrowing the allowlist.

Fresh scratch repository `~/ak-demo11` (initial commit `e7c625e`), then:

```bash
antakarsa create-task --name sandbox-dir-seed --agent opencode --sandbox \
  --timeout 900 --json \
  --prompt "Create a file named prompt-marker.txt containing exactly one line: dir-seeded-arrived. Do not create any other files. Do not commit."
```

## Result

Task `t_2a802498d2b8a45df7a99c41` (worktree
`~/ak-demo11/.ak/worktree-sandbox-dir-seed`, branch `ak/sandbox-dir-seed`)
settled `completed` / `clean_exit`, exit 0, created
`2026-12-10T03:41:26Z`, updated `03:42:49Z` (~83 s, including staging and
copying the 349 MiB cache tree twice — host-side staging, then `cp -R` into
the sandbox `HOME`; the 2026-12-09 run without directory seeding took ~40 s).
Session `ses_da1f4d0fcffeBPbl5RogOHuk6c`, violations `[]`.

- `get-diff` showed only the new `prompt-marker.txt`
  (`dir-seeded-arrived`); `check-conflicts` reported `conflicted: false`.
- Antakarsa made the completion commit from outside the sandbox
  (`08b2b85` `task t_2a802498d2b8a45df7a99c41` on the task branch); the child
  log ends with its own summary that nothing was committed, and its final
  `git status` showed only `?? prompt-marker.txt` — the seeded cache landed
  in the sandbox `HOME`, not the worktree.
- `merge-task --confirm` merged it (`5a6c4f3`); the checked-out main tree was
  not refreshed (merge without `refresh_base` advances the ref only, so the
  main checkout still lacks `prompt-marker.txt` while `main` contains it).

## What this proves and does not prove

Proves: the shipped profile with a directory seed is honoured by a real
agentbox launch (staging walked a 349 MiB / 15,815-file tree within the caps
and the `cp -R` bootstrap delivered it into the sandbox `HOME`); the
extra-hosts value was accepted at launch and folded into the generated proxy
allowlist; Antakarsa still commits and merges from outside; env-keyed
credentials remain refused (`claude` unchanged).

Does not prove: that any specific provider hostname actually served the model
(the child log records tokens but cost 0, and names no provider — egress to
the two extra hosts was allowed by the proxy configuration, not isolated as
the path the model traffic took); that plugins loaded from the seeded cache
(the headless log carries no plugin-load lines either way — the same marker
task completed in the 2026-12-09 run with an unseeded cache, so plugin
presence is not isolated by this run); anything about claude or gemini
sandboxed runs, HOME persistence across runs (still ephemeral), or symlink
reproduction inside seeded trees (skipped by design).
