# Development reference

Disclosed reference moved out of `AGENTS.md`: the exact check commands and the
Go, testing and TypeScript rules consulted on demand. `AGENTS.md` keeps the
invariants and pointers here. `.github/workflows/ci.yml` is the source of truth
for what CI runs; `package.json` scripts are the source of truth for the
TypeScript commands.

## Local checks

- `npm run check` (`scripts/check.mjs`) runs the fast subset of CI locally: Go build, vet, gofmt over tracked files, staticcheck when installed, Go tests, a bundled-binary contract probe (`scripts/check-bundled.mjs`: a stale dev-tree copy under `packages/opencode-v2-plugin/bin/<os>-<arch>/` — wrong contract, missing, or older than its newest non-test Go source — fails naming its rebuild command, an absent one skips; when the console binary is present its `antakarsa-mcp` GUI sibling is probed the same way), then root and per-package typecheck/lint/test. Flags: `--skip-tests`, `--skip-go`, `--skip-ts`. Two local-only guards: concurrent runs refuse via a single-flight lock in tmpdir (a stale lock's dead pid is taken over), and when fixtures under `test/` changed (working tree or last commit) the e2e suite re-runs with `-count=1` because the go test cache cannot see the stand-in binary the e2e harness builds as a subprocess. CI remains the source of truth and additionally runs `-race` and the fuzz targets.
- A pre-commit guardrail at `.githooks/pre-commit` runs only the checks relevant to staged files (gofmt + vet for staged Go changes, the owning package's lint for staged TypeScript). Activate it once per clone: `git config core.hooksPath .githooks`.

## Commands

```bash
# Go (run from repo root)
go build ./...
go vet ./...
staticcheck ./...
test -z "$(gofmt -l .)"
go test ./...
go test -race ./...          # needs cgo; run it in CI if your machine has no C toolchain
go test -run=NONE -fuzz=FuzzValidateArgs -fuzztime=30s ./internal/contract   # example: run one fuzz target briefly

# Benchmarks: run all of them, one count, with allocations
go test -bench=. -benchmem -count=1 -run=^$ ./internal/store/ ./internal/contract/ ./internal/git/ ./internal/mcp/ ./internal/task/

# Compare two benchmark runs (install benchstat with `go install github.com/google/benchstat@latest`)
benchstat base.txt current.txt

# Root + bundled Windows binaries (the root pair is what ANTAKARSA_BIN
# hosts spawn; antakarsa-mcp is the windowsgui sibling — no console window,
# no paired conhost — and check-bundled.mjs names these exact commands):
CGO_ENABLED=0 go build -o antakarsa.exe ./cmd/antakarsa
CGO_ENABLED=0 go build -ldflags "-H=windowsgui" -o antakarsa-mcp.exe ./cmd/antakarsa-mcp
CGO_ENABLED=0 go build -o packages/opencode-v2-plugin/bin/windows-amd64/antakarsa.exe ./cmd/antakarsa
CGO_ENABLED=0 go build -ldflags "-H=windowsgui" -o packages/opencode-v2-plugin/bin/windows-amd64/antakarsa-mcp.exe ./cmd/antakarsa-mcp

# TypeScript (run inside each package)
npm run typecheck && npm run lint && npm test

# Version lockstep (contract and binary versions across schemas, docs, manifests)
npm run check:versions
```

Before reporting a task done, run every check that covers the files you changed. Go changes need build, vet, staticcheck, gofmt and the tests, with `-race` whenever you touched concurrent or process-handling code. Changes to `packages/` need typecheck, lint and tests. Release binaries are built with `CGO_ENABLED=0`. After a host restart or reload interrupts a run, treat earlier results as stale and re-run the covering checks before reporting done (see `CODING_STANDARDS.md`, "Change hygiene").

## CI benchmarks

The `bench` job in `.github/workflows/ci.yml` (ubuntu, after the `go` job) runs the Go benchmark suite listed in Commands on every push, saves the raw results to `bench-{sha}.txt`, and uploads all `bench-*.txt` files as the `bench-{full-sha}` build artifact — download it from the run to see the numbers. Where a base ref is available (the PR's base commit, otherwise the parent commit) it checks the base out into a temp worktree, reruns the same benchmarks, and writes a `benchstat` comparison to `bench-compare-{sha}.txt`. If the base is missing or the comparison fails, the step prints the raw current numbers and succeeds: benchmarks are advisory visibility, not a regression gate.

## Go rules

- Pin the Go version in `go.mod` and CI. All logic lives in `internal/`; `cmd/` only wires things together.
- Errors are returned and wrapped with `%w`. Expected failures (git failed, agent crashed, invalid input) are errors, not panics. `panic` is for programmer errors only, and nothing may panic across the CLI or MCP boundary: recover there and return an error result.
- Every operation that can block takes a `context.Context` as its first argument. Child processes start with `exec.CommandContext`, in their own process group (`SysProcAttr{Setpgid: true}`), and the whole group is killed on cancel or timeout. Always call `Wait` so no zombies are left.
- Argv slices only. Never build a command line by string concatenation.
- Paths use `path/filepath`. Never concatenate path strings or assume `/` as the separator, and always check containment after resolving symlinks.
- Every goroutine has an owner that waits for it, and none may outlive its context. Shared state is either guarded by a mutex or owned by a single goroutine and reached over channels. `go test -race ./...` must pass. Prefer keeping state in SQLite over sharing it in memory.
- Parsers of untrusted input (agent event lines, MCP arguments, name slugging, `.gitignore` handling) have fuzz tests.
- Format with `gofmt`. `go vet` and `staticcheck` must be clean. Exported identifiers carry doc comments.
- Dependencies are declared in `go.mod`. Prefer the standard library, justify each new dependency in the commit message, and do not vendor or copy third-party source into the tree. Use a pure-Go SQLite driver so release builds need no cgo.

## Testing rules

- Tests that touch git create a temporary repo (`t.TempDir()`) and never use the real repo or the user's home directory.
- Tests must not call real agents, real models or the network. Use the fake agent, which emits scripted events, and the fake host, which calls our tools and applies a binding.
- New behaviour needs a test. Bug fixes need a regression test that fails without the fix.
- Process-management code needs tests for crash, hang and non-zero exit.
- MCP tools are tested through the server's JSON-RPC interface, including invalid and hostile arguments.
- Both modes are tested end to end: `launch` runs the fake agent in the worktree, `attach` has the fake host work through its binding.
- Worktree location tests cover: the default `.ak/worktree-{name}` path inside the repo, hostile names (separators, `..`, leading dashes, very long names), name collisions, `.gitignore` created when missing, appended once and never duplicated, existing content and line endings untouched, `.ak/` already ignored by another rule, and an unwritable `.gitignore` giving a warning instead of a failure.
- A prompt containing an orchestrator keyword reaches the launched agent byte for byte. A regression test pins this.
- Binding tests cover: working directory or path mapping into the worktree, a write to the main tree being blocked where the binding supports guards, and a subagent of the fake host inheriting the binding.
- Orchestrator behaviours (a child spawning its own subagents, trying to commit or create branches, looping on continuation, trying to load our MCP server) are simulated with the fake agent. Never test them against a real orchestrator plugin.
- The fake agent also covers a blocked commit followed by a retry loop, which must end in a timeout or a clear failed status rather than a hang.
- The `Agentbox` runner refuses to start an agent that has no sandbox profile, and a test pins this.
- A test adds a new agent through a data file only, with no Go code change, and runs it through the `generic` adapter.
- CI runs the real TypeScript shims against the real compiled binary, so contract drift fails a test. The root test suite also runs `scripts/check-contract-docs.mjs`, which diffs the tool tables in `docs/mcp-tools.md`, `skills/antakarsa/SKILL.md` and `skills/opencode/SKILL.md` (tool set, argument names, result fields, contract version) against `schemas/`.

## TypeScript rules

- Strict mode on. No `any` (enforced deterministically by ESLint `@typescript-eslint/no-explicit-any` in each package's lint script; `tsc --strict` alone permits it). No runtime dependencies beyond what the host plugin API requires.
- Never interpolate input into a shell command; use `child_process` with an argv array.

## Cutting a release

Releases share one lockstep version across the binary and both npm plugin packages; `v0.1.0` and `v0.2.0` were published as GitHub pre-releases while the project is 0.x.

1. Bump every version-bearing value, then run `npm run check:versions` (`scripts/check-versions.mjs`); it fails, naming the file and value, when values that must match diverge. Two groups stay in lockstep:
   - Contract version: `schemas/contract.json` (`contract_version`), `internal/contract/contract.go` (`ContractVersion`), `claude-plugin/plugin.json` (`contract_version`), the contract-version sentences in `docs/mcp-tools.md` and `docs/json-schema.md`, and `SUPPORTED_CONTRACT_VERSIONS` in `packages/opencode-v2-plugin/src/version.ts`.
   - Binary/release version: `internal/contract/contract.go` (`BinaryVersion`), `claude-plugin/plugin.json` (`version`), the binary-version sentences in `docs/mcp-tools.md` and `docs/json-schema.md`, and any package manifest that carries a `version`.
   Update stale "no release yet" claims and version examples in `docs/install.md`.
2. Run `npm run check`. For changes to concurrent or process-handling code, also run the full CI set (`go test -race ./...` and the fuzz targets).
3. Build and verify the artifacts locally:
   `node scripts/release.mjs --version <v>`
   `node scripts/release.mjs --version <v> --verify dist/<v>`
   `node scripts/install.mjs --from dist/<v> --to <tmp>`
   Check `<tmp>/antakarsa --version --json` reports `binary_version: <v>` and `antakarsa doctor --json` reports `"binary_source": "bundled"`.
4. Commit the bump, then tag and push:
   `git tag v<v> && git push origin v<v>`
   Pushing the tag runs `.github/workflows/release.yml`, which builds every target, verifies checksums, smoke-tests the linux-amd64 package, uploads the artifact bundle, and creates the GitHub release with the tarballs, npm tarballs and `SHA256SUMS`.
5. The workflow's release notes are one fixed paragraph. Edit the release afterwards to add full notes (Highlights, Install, Support, Known gaps) and, while 0.x, mark it pre-release:
   `gh release edit v<v> --prerelease --notes-file <file>`

Never retag or rewrite a published release; cut a new patch version instead.
