import { realpathSync } from "node:fs";
import { basename, dirname, isAbsolute, join, relative, resolve, sep } from "node:path";

export interface BindingResult {
  readonly path: string;
}

/**
 * The real path of `path`, resolving symlinks in the nearest existing
 * ancestor and rejoining the remainder for a path that does not exist
 * yet. Throws only when no ancestor can be resolved at all.
 */
function realpathNearest(path: string): string {
  let current = resolve(path);
  const remainder: string[] = [];
  for (;;) {
    try {
      const real = realpathSync(current);
      return remainder.length === 0 ? real : join(real, ...remainder);
    } catch {
      const parent = dirname(current);
      if (parent === current) {
        throw new Error(`cannot realpath "${path}"`);
      }
      remainder.unshift(basename(current));
      current = parent;
    }
  }
}

function mapLexical(repoRoot: string, worktreePath: string, inputPath: string): string {
  const root = resolve(repoRoot);
  const worktree = resolve(worktreePath);
  const input = resolve(inputPath);
  const prefix = root.endsWith(sep) ? root : root + sep;

  if (input === root) {
    return worktree;
  }
  if (!input.startsWith(prefix)) {
    throw new Error(`Path "${inputPath}" escapes repo root "${repoRoot}"`);
  }
  return join(worktree, input.slice(prefix.length));
}

export function mapWorktreePath(
  repoRoot: string,
  worktreePath: string,
  inputPath: string,
): string {
  let root: string;
  let worktree: string;
  let input: string;
  try {
    root = realpathNearest(repoRoot);
    worktree = realpathNearest(worktreePath);
    input = realpathNearest(inputPath);
  } catch {
    // Realpath unavailable for these paths; keep the lexical behaviour.
    return mapLexical(repoRoot, worktreePath, inputPath);
  }

  const rel = relative(root, input);
  if (rel === "") {
    return worktree;
  }
  if (rel === ".." || rel.startsWith(`..${sep}`) || isAbsolute(rel)) {
    throw new Error(`Path "${inputPath}" escapes repo root "${repoRoot}"`);
  }
  return join(worktree, rel);
}
