# Configuration

Most of Antakarsa's knobs are environment variables. The ones that describe how
this machine is set up can also live in one JSON file, so they need not be
exported in every shell.

## Where the file lives

`<UserConfigDir>/antakarsa/config.json`:

- Windows: `%AppData%\antakarsa\config.json`
- Linux and other Unix: `$XDG_CONFIG_HOME/antakarsa/config.json`, or
  `~/.config/antakarsa/config.json`
- macOS: `~/Library/Application Support/antakarsa/config.json`

`ANTAKARSA_CONFIG` overrides the location:

```bash
ANTAKARSA_CONFIG=/etc/antakarsa/config.json ./antakarsa doctor
```

A missing file is fine: every key keeps its default. The file must be a JSON
object, and every key is optional. An unknown key, a value of the wrong type or
malformed JSON is an error that names the file and the key - nothing is
silently ignored. An empty file is malformed JSON, not an empty config.

## Precedence

Per key, the first layer that sets it wins:

1. a CLI flag (`--agent`, `--sandbox`, `create-task --worktree-root`)
2. the environment variable
3. the config file
4. the built-in default

A per-task value still wins over the server default: `create_task`'s `agent`
argument beats the server `--agent`, and `worktree_root` beats the configured
default. Set vs unset is preserved, so an explicit `false` or `0` in the file is
a value, not an absence.

## Keys

| Key | Type | Default | Environment variable |
|---|---|---|---|
| `max_concurrent` | integer ≥ 1 | `2` | `ANTAKARSA_MAX_CONCURRENT` |
| `worktree_root` | string | in-repo `.ak` | `ANTAKARSA_WORKTREE_ROOT` |
| `agent` | string | `fake` | `ANTAKARSA_AGENT` |
| `sandbox` | boolean | `false` | `ANTAKARSA_SANDBOX` |
| `agentbox_bin` | string | PATH lookup | `ANTAKARSA_AGENTBOX_BIN` |
| `agentbox_allow_mnt` | boolean | `false` | `ANTAKARSA_AGENTBOX_ALLOW_MNT` |
| `agentbox_extra_hosts` | array of hostnames | `[]` | `ANTAKARSA_AGENTBOX_EXTRA_HOSTS` |
| `sandbox_cpus` | integer ≥ 0 | `0` (sandbox chooses) | `ANTAKARSA_SANDBOX_CPUS` |
| `sandbox_memory_mb` | integer ≥ 0 | `0` (sandbox chooses) | `ANTAKARSA_SANDBOX_MEMORY_MB` |
| `agents_dir` | string | `<UserConfigDir>/antakarsa/agents` | `ANTAKARSA_AGENTS_DIR` |

- `max_concurrent` caps running agent tasks; `create_task` also has a
  per-session limit, and `session-status` reports the active tasks and live
  reservations holding that session's slots, the limit and remaining slots.
- `worktree_root` is the fallback when a create call passes neither
  `worktree_root` nor `host_root`; a relative path resolves against the
  repository root, and an outside root is never added to `.gitignore`.
  `antakarsa doctor` scans the default `.ak` root, this configured root and
  the parent directories of recorded task worktrees for orphan worktrees.
- `agent` names an adapter (`claude`, `gemini`, `opencode`, a data-file name) or
  the scripted `fake` agent. An unknown name fails before a worktree exists.
- `sandbox`, `agentbox_bin`, `agentbox_allow_mnt`, `agentbox_extra_hosts`,
  `sandbox_cpus` and `sandbox_memory_mb` configure the opt-in
  [Agentbox sandbox](security.md). Extra hosts are plain DNS names, no scheme,
  port or path.
- `agents_dir` is where generic adapter definitions are read from. The
  repository's own `agents/` directory is still only read with
  `ANTAKARSA_ALLOW_REPO_AGENTS=1`.

`ANTAKARSA_BIN` (which binary to run) and `ANTAKARSA_DEPTH` (the recursion
guard) are environment-only; they are not configurable from this file.

## Example

```json
{
  "max_concurrent": 3,
  "worktree_root": "/home/me/worktrees",
  "agent": "opencode",
  "sandbox": true,
  "agentbox_bin": "/usr/local/bin/agentbox",
  "agentbox_extra_hosts": ["api.example.com", "cdn.example.com"],
  "sandbox_memory_mb": 4096,
  "agents_dir": "/home/me/.config/antakarsa/agents"
}
```

`antakarsa doctor` reports the resolved path and whether the file loaded, and
`antakarsa doctor --json` includes it as a `config` object (`path`, `loaded`,
and `error` when it could not be read).
