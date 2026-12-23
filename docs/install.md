# Install and release layout

This page describes how a release is built and installed. It matches
`scripts/release.mjs` and `scripts/install.mjs`; the binary builds are static
(`CGO_ENABLED=0`) and the SQLite driver is pure Go, so an artifact has no shared
library dependency.

## What a release contains

`node scripts/release.mjs --version <version>` writes `dist/<version>/`:

```
dist/<version>/
  SHA256SUMS
  antakarsa-<version>-<goos>-<goarch>.tar.gz      one per target
  antakarsa-<goos>-<goarch>-<version>.tgz         @antakarsa/<goos>-<goarch>, one per target
  antakarsa-types-<version>.tgz                   @antakarsa/types
  antakarsa-opencode-v2-plugin-<version>.tgz      @antakarsa/opencode-v2-plugin
  antakarsa-pi-plugin-<version>.tgz               @antakarsa/pi-plugin
  bin/<goos>-<goarch>/antakarsa[.exe]             the cross-compiled binaries
  bin/<goos>-<goarch>/antakarsa-mcp[.exe]         the GUI-subsystem sibling (MCP/events/list-tasks/--version)
```

The npm tarball names drop the scope: `@antakarsa/linux-amd64` packs as
`antakarsa-linux-amd64-<version>.tgz`. Every tarball is versioned for the
release and covered by `SHA256SUMS`, so the files published to npm are the
ones verification checked.

Every target also builds `antakarsa-mcp` from `cmd/antakarsa-mcp`, beside
`antakarsa` in the tarballs above and, for the plugin packages, in the
bundled `bin/<goos>-<goarch>/` layout inside the npm packages. On Windows
it is built with `-H=windowsgui`, so hosts that spawn it without honouring
`windowsHide` still allocate no console window for it; on other platforms
it is a plain build of the same entrypoint.
On Windows the plugins require `antakarsa-mcp.exe` beside `antakarsa` (shipped by current releases) and fail with a clear error when it is missing, rather than spawning the console binary.

Targets are linux, macOS (darwin) and windows on amd64 and arm64. The
`SHA256SUMS` file covers every other file in the directory, the archives and the
shim packages included, not only the binaries.

`npm run release -- --version <version>` is equivalent to calling the script
directly. Add `--out <dir>` to write somewhere other than `dist/`.

## Verify an artifact set

```console
$ node scripts/release.mjs --version 0.2.0 --verify dist/0.2.0
checksums verified in dist/0.2.0
```

Verification re-hashes every listed file and reports:

- `missing file: <name>` for a listed file that is gone,
- `checksum mismatch: <name>` when the content changed,
- `not a file: <name>` for a non-regular entry,
- `unlisted artifact: <name>` for a stray archive the manifest does not cover,
- `artifact from another release: <name>` when an archive is named for a
  different version.

Any problem exits non-zero.

## Install

```console
$ node scripts/install.mjs --from dist/0.2.0 --to ~/.local/antakarsa
installed ~/.local/antakarsa/bin/linux-amd64/antakarsa
```

Flags: `--from` (release directory, required), `--to` (install directory,
required), `--version` (expected version), `--goos` and `--goarch` (override
host detection). The installer:

1. verifies `SHA256SUMS` before touching the target, so a mismatch or a missing
   file refuses the install and leaves the previous installation intact;
2. copies the platform binary to `<to>/bin/<goos>-<goarch>/` and a launcher copy
   to `<to>/antakarsa[.exe]`, so the bundled lookup below finds it (and the
   `antakarsa-mcp` sibling beside both, when the release ships it);
3. writes `<to>/install.json` with the version, platform and binary path;
4. stages everything beside `<to>` and renames it into place, so a failure never
   leaves a partial installation.

The installer writes only under `--to`. It never installs into a system
directory by itself.

## Install a host plugin

The OpenCode v2 and Pi plugins are npm packages. Once a release is published
to npm:

```console
$ npm install @antakarsa/opencode-v2-plugin
$ npm install @antakarsa/pi-plugin
```

Before then, or to pin one release, install the tarball attached to the
GitHub release:

```console
$ npm install ./antakarsa-opencode-v2-plugin-0.2.0.tgz
```

Each plugin declares every platform package as an optional dependency, and
npm installs only the one whose `os`/`cpu` fields match the host: for example
`@antakarsa/windows-amd64` on Windows x64, `@antakarsa/darwin-arm64` on Apple
silicon, `@antakarsa/linux-arm64` on Linux arm64. The other five are skipped,
so one plugin tarball serves every platform. Each platform package contains
only that target's `bin/<goos>-<goarch>/antakarsa[.exe]` and
`antakarsa-mcp[.exe]` - the same bundled layout a plugin package uses - plus a
`bin` entry, so it can also be installed directly:

```console
$ npm install -g @antakarsa/linux-amd64
$ antakarsa --version
```

The plugin tarball also keeps the binaries bundled in its own
`bin/<goos>-<goarch>/`, so the existing lookup next to the plugin still works
when the platform package is skipped (an offline install, or a host the
release did not stage). `ANTAKARSA_BIN` overrides both.

## The agentbox binary (optional, for `--sandbox`)

An Antakarsa release does not bundle `agentbox`. Sandboxed launches
(`create-task --sandbox`, or `ANTAKARSA_SANDBOX=1` / `--sandbox` on the MCP
server) need a separately installed `agentbox` ≥ 0.5.0 — from the
[agentbox releases](https://github.com/hamzahraihan/agentbox/releases) — on
Linux or inside WSL2 (its bubblewrap/Landlock backends). Point Antakarsa at it
with `ANTAKARSA_AGENTBOX_BIN`, or put it on `PATH`, then verify before the
first sandboxed task:

```console
$ antakarsa doctor --json
agentbox.contract_version = 8, flags_ok = true   (an older binary on PATH reports flags_ok=false with missing_flags)
```

A missing or too-old binary makes sandboxed launches refuse; Direct launches
are unaffected. The frozen argv behind that check is
[docs/agentbox-contract.md](agentbox-contract.md); the confinement boundary is
[docs/security.md](security.md).

## Which binary runs

`antakarsa` resolves its binary in this order, and never guesses silently:

1. `ANTAKARSA_BIN`, when set;
2. the bundled platform package next to the running executable,
   `bin/<goos>-<goarch>/antakarsa[.exe]`;
3. `antakarsa` on `PATH`;
4. the literal name `antakarsa` as a last resort.

`antakarsa doctor` and `antakarsa doctor --json` report the chosen path and why
as `binary` and `binary_source` (`override`, `bundled`, `path` or `fallback`),
alongside the binary and contract versions, git version, detected agents and
the `agentbox` sandbox binary (`agentbox` object: `found`, `path`, `version`,
`contract_version`, `flags_ok`, `missing_flags`, `flags_error`). The version is
whatever the binary prints for `--version`, unparsed; `contract_version` is
Antakarsa's frozen agentbox contract version it will drive the binary with (the
binary exposes none of its own, so it is reported even when no binary was
found). `flags_ok` says whether `run --help`
advertises every flag the frozen argv layout uses, so an upstream rename is
visible before a task is created; a missing binary is reported, not treated as
an error, because the sandbox is opt-in.

User settings for concurrency, worktree root, agent choice and sandbox defaults
can also live in a JSON config file; see
[configuration.md](configuration.md) for its location, keys and precedence.

## Versions

The binary, the per-platform packages, the types and the plugin packages share
one release version; `antakarsa --version --json` reports it as
`binary_version`. The tool contract has its own version,
reported as `contract_version`, because shims and hosts check it at startup and
refuse a mismatch. A release artifact set must not mix versions: verification
rejects an archive named for another release.

## Supported setups

Linux, macOS, or everything inside WSL2, with the binary, plugin, repository
and agent in the same environment. A cross-boundary setup, such as Windows Node
with a WSL repository, is detected and refused with a message instead of
running half-supported. In WSL2, a worktree, repository or home under `/mnt`
(a Windows drive) needs `ANTAKARSA_AGENTBOX_ALLOW_MNT=1` for a sandboxed
launch, or a Linux-native root: agentbox otherwise hides `/mnt` in the
sandbox.
