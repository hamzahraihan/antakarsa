# ADR 0001: Opt-in refresh of a checked-out base branch

## Status

Accepted.

## Context

`merge_task` writes a merge commit and advances the base branch. When the base
branch is checked out, moving only the ref leaves that checkout's index and
files at the previous commit. `git status` then shows staged deletions and
reverts, and the next commit made in that checkout can silently undo the merge.

The hard safety rule forbids task operations from modifying the user's main
working tree. At the same time, a stale checkout is dangerous and easy to miss.

## Decision

Merge refreshes the checked-out base branch only when the caller explicitly
passes `refresh_base: true`.

With the option off, merging is unchanged: the base ref advances with a
compare-and-swap and no working tree is touched.

With the option on, Antakarsa fast-forwards the worktree that has the base
branch checked out, so the ref, index and files move together. It never forces
the fast-forward. When git refuses because local changes would be overwritten,
the base ref still advances, the local changes are preserved, and the result
contains a `warning` identifying the stale checkout. The warning does not
contain a shell command; the host or user decides how to reconcile the
checkout.

The fast-forward runs only after the merge gate has produced a clean merge
commit, only in the worktree that git reports as having the base branch checked
out, and only after resolving that path with symlinks evaluated.

## Consequences

- The default merge path still satisfies the Phase 2 demo requirement that the
  main working tree is untouched.
- A caller that wants a consistent checkout opts in and gets a warning when
  local changes make that impossible.
- The public contract gains the optional `refresh_base` argument and the merge
  result gains an optional `warning`. The contract version moves to 1.3.0.
- A successful refresh can modify tracked files in the user's main working
  tree. This is the single documented exception to the no-write rule, and it
  exists only behind the option.

## Alternatives considered

- **Always refresh.** Default behaviour would break the untouched-main-tree
  guarantee and story 52.
- **Never refresh.** The checkout stays stale after every merge, which can
  revert the merge on the next commit.
- **Silently run `reset --hard`.** This would discard local changes. Refused.
- **Refuse to merge into a checked-out branch.** Safe, but makes the normal
  repository layout unusable.
