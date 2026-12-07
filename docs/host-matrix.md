# Host matrix

No host binding is verified yet. Phase 2 adds the MCP server and host-facing
skills, but the host-specific checks in `ROADMAP.md` Phase 0 are still
outstanding. All cells below are unverified. A demo on a real host shows that a
workflow can run; it does not promote a host or orchestrator claim to verified.

Phase 3 adds launch adapters for `claude` and native `omo`, plus data-file agents
through the generic adapter. Those adapters are still driven by the Direct
runner, which is not a sandbox and does not move a host session into the
worktree, so they change no cell in this table: `launch` works through the CLI
and MCP surfaces, and `attach` stays unverified everywhere. Adapter details,
including completion rules and how to add an agent with a data file, are in
[docs/agents/adapters.md](agents/adapters.md).

| Host | `attach` | `launch` | Notes |
|---|---|---|---|
| Claude Code | unverified | unverified | Native `EnterWorktree` candidate; needs Phase 0 check. |
| OpenCode v2 | unverified | `launch` | Only v2 is in scope; the v1 plugin and adapter were removed. A built-in `launch` task ran against real `opencode v2.4.3` end to end, and the v2 server plugin loaded in a headless `opencode run --standalone`, registered `antakarsa` with all 8 MCP tools. The toast-only TUI part loads in a real TUI, follows the event stream and rendered a task toast in a captured frame. `attach` remains untested. |
| Codex | unverified | unverified | Interactive `/cd` cannot be invoked by the agent; default to `launch`. |
| native omo | unverified | unverified | Worked example in the roadmap; needs Phase 0 check. |
| oh-my-pi / Pi | unverified | unverified | `launch` only until a binding is proven. |
| Gemini CLI | unverified | unverified | Adapter still to be written. |
| Copilot CLI | unverified | unverified | Adapter still to be written. |
| Others | unsupported | generic adapter | Add through a data file, no Go change. |

Until a row is proven, skills must use `launch`. `attach` is never sandboxed:
Antakarsa starts no process and cannot confine the host session. If a user asks
for a sandbox, use `launch`.

## Indicators from the event stream

`packages/opencode-v2-plugin` and `packages/pi-plugin` each export
`startEventStream`, `parseEventLine` and `indicatorFor` from their own
`src/events.ts`. They follow `antakarsa events --json
--follow` and turn lifecycle records into host-neutral `Indicator` values: a
finished task, a merge, a kill. A binding decides how to render one; the shim
picks no toast, status line or sidebar entry.

The OpenCode v2 package now ships a TUI part that renders toasts: it calls
`startEventStream` from `setup`, shows each `Indicator` with `ui.toast.show`,
and stops the stream from the cleanup function it returns. A real TUI has
loaded it, started the stream and rendered a task toast (see
`docs/agents/adapters.md`), so OpenCode v2 is the first host observed rendering
an indicator. The part also claims a `sidebar.content` entry with a plain
string render over the host's reactive storage store (no JSX or peer
dependencies), but no rendered sidebar has been observed yet, so only toasts
count as evidence. A binding still owns when the stream starts and stops; the
shim deliberately does not start a child without a cleanup path, and the
stream remains a library for any host without a part of its own.
