# Antakarsa

Antakarsa gives every AI coding task its own git worktree and branch, and brings the result back safely through a reviewed, confirmed merge. It has no UI and no planning of its own; the host agent interprets the request and calls Antakarsa's tools.

## Language

**Release version**:
The single version shared by the `antakarsa` binary and every plugin package in one release (e.g. `0.1.0`), carried by the `v<version>` tag and injected into the binary at build time. The binary and the packages never release independently of each other, so this one version names the whole set.
_Avoid_: App version, binary version on its own

**Tool contract version**:
The version of the contract between Antakarsa and its callers: the MCP tool arguments and the `--json` output schemas in `schemas/`, which shims pin exactly and check at startup (currently `1.11.0`).
_Avoid_: API version, schema version

**Agentbox contract version**:
The version of the interface between Antakarsa's runner and the `agentbox` sandbox binary that confines a launched agent (currently 7). Antakarsa records the version it expects; the binary itself exposes none, so its flag set is the compatibility evidence.
_Avoid_: Sandbox version, runner version
