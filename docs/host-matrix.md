# Host matrix

No host binding is verified yet. Only Phase 1 core is implemented; the host
specific checks in `ROADMAP.md` Phase 0 are still outstanding. All cells below
are unverified.

| Host | `attach` | `launch` | Notes |
|---|---|---|---|
| Claude Code | unverified | unverified | Native `EnterWorktree` candidate; needs Phase 0 check. |
| OpenCode v1 | unverified | unverified | Only v1 is in scope; v2 is not supported. |
| Codex | unverified | unverified | Interactive `/cd` cannot be invoked by the agent; default to `launch`. |
| native omo | unverified | unverified | Worked example in the roadmap; needs Phase 0 check. |
| oh-my-pi / Pi | unverified | unverified | `launch` only until a binding is proven. |
| Gemini CLI | unverified | unverified | Adapter still to be written. |
| Copilot CLI | unverified | unverified | Adapter still to be written. |
| Others | unsupported | generic adapter | Add through a data file, no Go change. |

Until a row is proven, skills must use `launch`. `attach` is never sandboxed:
Antakarsa starts no process and cannot confine the host session. If a user asks
for a sandbox, use `launch`.
