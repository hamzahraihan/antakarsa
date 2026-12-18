import { spawn } from "node:child_process";

// Task rows are display data only: they come from `antakarsa list-tasks
// --json` (the binary-reported list, fields pinned in schemas/list_tasks.json)
// and this module only formats them. It never decides anything about the
// tasks, and merged/killed rows are hidden here as a presentation choice —
// the core list itself stays unfiltered.

/** One task as `antakarsa list-tasks --json` reports it. */
export interface TaskRow {
  readonly taskId: string;
  readonly name: string;
  readonly mode: string;
  readonly status: string;
  readonly branch: string;
  readonly worktreePath: string;
  readonly baseBranch: string;
  readonly createdAt: string;
}

/** One option for `ui.dialog.select`: title, description, value = task id. */
export interface TaskDialogOption {
  readonly title: string;
  readonly description: string;
  readonly value: string;
}

const TERMINAL_HIDDEN = new Set(["merged", "killed"]);

/** Rows worth showing: merged/killed stay in the core list but out of the UI. */
export function displayTasks(tasks: readonly TaskRow[]): TaskRow[] {
  return tasks.filter((task) => !TERMINAL_HIDDEN.has(task.status));
}

/**
 * The one-line sidebar summary, or "" when there is nothing to show (the slot
 * renders null then, preserving the empty behavior). `running` and `attached`
 * are the live states; the total counts the displayable rows.
 */
export function summaryFor(tasks: readonly TaskRow[]): string {
  const visible = displayTasks(tasks);
  if (visible.length === 0) {
    return "";
  }
  const active = visible.filter((task) => task.status === "running" || task.status === "attached").length;
  const counts =
    active > 0 ? `${active} active · ${visible.length} tasks` : `${visible.length} tasks`;
  return `Antakarsa: ${counts} — /antakarsa-tasks`;
}

/** Maps displayable rows onto dialog options, newest first as reported. */
export function dialogOptionsFor(tasks: readonly TaskRow[]): TaskDialogOption[] {
  return displayTasks(tasks).map((task) => ({
    title: task.name,
    description: `${task.status} · ${task.mode} · ${task.branch}`,
    value: task.taskId,
  }));
}

/** The copy-ready detail line a selection shows: name, state, branch, path. */
export function detailFor(task: TaskRow): string {
  return `${task.name} — ${task.status} · ${task.mode} · ${task.branch} · ${task.worktreePath}`;
}

function parseRow(value: unknown): TaskRow | undefined {
  if (typeof value !== "object" || value === null) {
    return undefined;
  }
  const record = value as Record<string, unknown>;
  const {
    task_id: taskId,
    name,
    mode,
    status,
    branch,
    worktree_path: worktreePath,
    base_branch: baseBranch,
    created_at: createdAt,
  } = record;
  if (
    typeof taskId !== "string" ||
    typeof name !== "string" ||
    typeof mode !== "string" ||
    typeof status !== "string" ||
    typeof branch !== "string" ||
    typeof worktreePath !== "string" ||
    typeof baseBranch !== "string" ||
    typeof createdAt !== "string"
  ) {
    return undefined;
  }
  return {
    taskId,
    name,
    mode,
    status,
    branch,
    worktreePath,
    baseBranch,
    createdAt,
  };
}

/** Parses `list-tasks --json` output ({tasks: [...]}); undefined if not that shape. */
export function parseTaskList(stdout: string): TaskRow[] | undefined {
  let value: unknown;
  try {
    value = JSON.parse(stdout);
  } catch {
    return undefined;
  }
  if (typeof value !== "object" || value === null) {
    return undefined;
  }
  const { tasks } = value as Record<string, unknown>;
  if (!Array.isArray(tasks)) {
    return undefined;
  }
  const rows: TaskRow[] = [];
  for (const item of tasks) {
    const row = parseRow(item);
    if (row !== undefined) {
      rows.push(row);
    }
  }
  return rows;
}

/**
 * Reads the task list by spawning the binary asynchronously (never
 * spawnSync: setup must not block, and the dialog opens from a keypress).
 * Rejects on spawn failure, non-zero exit, timeout, or malformed output;
 * callers decide how to degrade.
 */
export function spawnTaskList(options: {
  readonly binary: string;
  readonly repoRoot: string;
  readonly timeoutMs?: number;
  readonly env?: Readonly<Record<string, string>>;
}): Promise<TaskRow[]> {
  return new Promise<TaskRow[]>((resolve, reject) => {
    const child = spawn(options.binary, ["list-tasks", "--repo", options.repoRoot, "--json"], {
      stdio: ["ignore", "pipe", "pipe"],
      windowsHide: true,
      env: options.env === undefined ? process.env : { ...process.env, ...options.env },
    });
    // stderr is drained, not read: an unread pipe fills up and blocks the child.
    child.stderr.on("data", () => {});
    const chunks: string[] = [];
    const timer = setTimeout(() => {
      child.kill();
      reject(new Error(`list-tasks timed out after ${options.timeoutMs ?? 5000}ms`));
    }, options.timeoutMs ?? 5000);
    timer.unref?.();
    child.stdout.setEncoding("utf8");
    child.stdout.on("data", (chunk: string) => chunks.push(chunk));
    child.once("error", (err) => {
      clearTimeout(timer);
      reject(err);
    });
    child.once("close", (code) => {
      clearTimeout(timer);
      if (code !== 0) {
        reject(new Error(`list-tasks exited with code ${code}`));
        return;
      }
      const rows = parseTaskList(chunks.join(""));
      if (rows === undefined) {
        reject(new Error("list-tasks output was not a task list"));
        return;
      }
      resolve(rows);
    });
  });
}
