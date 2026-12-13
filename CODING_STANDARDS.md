# Coding standards — review-time judgement

Read this file at **review**, not during implementation. It holds only the
rules no tool can decide: cross-file consistency, matching the surrounding
style, and whether a change belongs where it landed. Mechanical rules
(formatting, vet, lint, `any`, the test suite) are enforced by CI, the
pre-commit hook and `npm run check` — see `docs/development.md`. Invariants
and hard safety rules live in `AGENTS.md`; this file does not restate them,
it turns them into a reviewer's checklist.

## Consistency across layers

- One concept, one name, everywhere: Go identifiers, MCP tool arguments,
  schema properties, generated TypeScript types, docs and skill tables use
  the same words (`task_id`, `worktree_path`, `launch`/`attach`, runner,
  adapter). A rename that lands in one layer but not the others is a review
  block even when every check is green.
- Reuse the repo's vocabulary; do not coin synonyms for existing terms (see
  `writing-for-agents` on leading words). New terms earn a definition in the
  doc that introduces them.
- When a contract change lands, the reviewer greps for the old name across
  `schemas/`, `docs/mcp-tools.md` and `skills/` before approving. The drift
  check (`scripts/check-contract-docs.mjs`, part of the root tests) covers
  the tables; prose mentions are the reviewer's job.

## Place and shape

- Logic goes in `internal/`; `cmd/` wires things together; shims and skills
  stay passive (see "Host bindings" and "The contract" in `AGENTS.md`). A
  decision appearing in a TypeScript shim or a skill is a block: move it to
  the core.
- Before approving a new file, ask whether the change belongs beside its
  nearest neighbour instead. New files earn their place by hiding a branch
  or a sequence, not by restating a sibling.
- Match the surrounding code's shape: error wrapping, doc-comment voice,
  table layout, test structure. Novel idioms in an otherwise uniform package
  need a reason stated in the commit message.
- Comments explain *why* and name the gotcha; they do not narrate the code.
  A comment that restates the next line is noise — flag it.

## Tests (judgement half)

The enforceable half (fake agent/host, `t.TempDir()`, no network) is in
`docs/development.md`, "Testing rules". At review, check what no linter
sees:

- The test asserts behaviour, not implementation: renaming an internal
  helper should not break it.
- A bug-fix test would fail without the fix — if you cannot see why, ask
  for the failing run.
- Hostile inputs are covered where the surface is hostile (MCP arguments,
  names, event lines), not only the happy path.
- Peer cases (many inputs, one assertion shape) belong in one test with
  named subtests, not copy-pasted test functions.

## Change hygiene

- One concern per change. Unrelated refactors, renames or clean-ups riding
  along are flagged, however small.
- An edit counts as landed only when the new text is re-read or grepped in
  the same turn that made it. Summaries are claims, not evidence: a change
  the reviewer cannot find on disk blocks approval however green the checks
  are (twice this session a summarized edit was absent from the file, and
  each absence invalidated a full-suite result that had to be re-run).
- Verification evidence expires at an interruption. A host restart, reload or
  session break invalidates earlier full-suite results: they predate any
  edits after it, and a cached `ok` can mask a changed package. Re-run the
  checks covering the changed files before claiming done; a PASS recorded
  before the interruption is not evidence for the tree as it stands.
- A new dependency is justified in the commit message (per `AGENTS.md`);
  "the standard library could not do this" is the bar.
- Docs that describe behaviour change in the same change as the behaviour.
  A pointer that names a file which does not exist is a defect, not a nit.

## Safety lens (review checklist)

These are invariants from `AGENTS.md`; the reviewer verifies them because
no check can:

- No git invocation outside the `git` module; no shell strings anywhere.
- No write outside the task's worktree except the documented `.gitignore`
  append and the opt-in `refresh_base` fast-forward.
- Nothing makes `.git` metadata writable to a launched agent, and `attach`
  is never described as sandboxed.
- Destructive operations (`merge_task`, `kill_task`, worktree removal)
  still require explicit confirmation and refuse on failed checks.
