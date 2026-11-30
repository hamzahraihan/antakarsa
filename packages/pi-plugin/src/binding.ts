import { join, resolve, sep } from "node:path";

export interface BindingResult {
  readonly path: string;
}

export function mapWorktreePath(
  repoRoot: string,
  worktreePath: string,
  inputPath: string,
): string {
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
