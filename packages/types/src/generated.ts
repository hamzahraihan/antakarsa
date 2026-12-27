// Generated from schemas/ by npm run gen-types — do not edit by hand.

export const CONTRACT_VERSION = "1.21.0" as const;

export const TOOL_NAMES = [
  "check_conflicts",
  "create_task",
  "get_diff",
  "get_status",
  "kill_task",
  "list_tasks",
  "merge_task",
  "resume_task",
  "session_status",
  "wait",
] as const;
export type ToolName = typeof TOOL_NAMES[number];

export interface CheckConflictsArgs {
  task_id: string;
}

export interface CheckConflictsResult {
  base_branch: string;
  branch: string;
  conflicted: boolean;
  conflicts: string[];
  task_id: string;
}

export interface CreateTaskArgs {
  agent?: string;
  agent_plugins?: "inherit" | "none";
  host_root?: string;
  mode: "launch" | "attach";
  name: string;
  on_collision?: "suffix" | "fail";
  prompt: string;
  timeout?: number;
  worktree_root?: string;
}

export interface CreateTaskResult {
  branch: string;
  gitignore_warning?: string | null;
  mode: "launch" | "attach";
  pid?: number | null;
  repo_root: string;
  status: "attached" | "running";
  task_id: string;
  timeout?: number | null;
  worktree_path: string;
}

export interface GetDiffArgs {
  stat?: boolean;
  task_id: string;
}

export interface GetDiffResult {
  base_branch: string;
  branch: string;
  diff: string;
  stat: string;
  task_id: string;
}

export interface GetStatusArgs {
  task_id: string;
}

export interface GetStatusResult {
  base_branch: string;
  branch: string;
  cost_usd?: number | null;
  created_at: string;
  exit_code?: number | null;
  mode: "launch" | "attach";
  name: string;
  outcome: "unknown" | "clean_exit" | "nonzero_exit" | "crashed" | "timed_out" | "killed";
  pid?: number | null;
  reason: string | null;
  repo_root: string;
  session_id: string;
  status: "attached" | "running" | "completed" | "failed" | "timed_out" | "killed" | "conflicted" | "merged";
  task_id: string;
  tokens_in?: number | null;
  tokens_out?: number | null;
  updated_at: string;
  violations: ({ op: string; path: string; reason?: string })[];
  worktree_path: string;
}

export interface KillTaskArgs {
  confirm: true;
  force?: boolean;
  task_id: string;
}

export interface KillTaskResult {
  branch: string;
  branch_deleted: boolean;
  reason?: string | null;
  removed: boolean;
  status: "killed" | "failed";
  task_id: string;
  worktree_path: string;
  worktree_removed: boolean;
}

export interface ListTasksArgs {
  cursor?: string;
  limit?: number;
  status?: "attached" | "running" | "completed" | "failed" | "timed_out" | "killed" | "conflicted" | "merged";
}

export interface ListTasksResult {
  next_cursor?: string;
  tasks: ({ base_branch: string; branch: string; created_at: string; mode: "launch" | "attach"; name: string; status: "attached" | "running" | "completed" | "failed" | "timed_out" | "killed" | "conflicted" | "merged"; task_id: string; worktree_path: string })[];
}

export interface MergeTaskArgs {
  confirm: true;
  refresh_base?: boolean;
  task_id: string;
}

export interface MergeTaskResult {
  base_branch: string;
  branch: string;
  commit: string;
  merged: boolean;
  reason?: string | null;
  status: "merged" | "failed";
  task_id: string;
  warning?: string | null;
}

export interface ResumeTaskArgs {
  prompt: string;
  task_id: string;
  timeout?: number;
}

export interface ResumeTaskResult {
  branch: string;
  gitignore_warning?: string | null;
  mode: "launch" | "attach";
  pid?: number | null;
  repo_root: string;
  status: "running";
  task_id: string;
  timeout?: number | null;
  worktree_path: string;
}

export interface SessionStatusArgs {
}

export interface SessionStatusResult {
  active_count: number;
  active_tasks: ({ created_at: string; kind: "task" | "reservation"; mode: "launch" | "attach"; name: string | null; repo_root: string; status: "attached" | "running" | "conflicted" | "reserved"; task_id: string })[];
  limit: number;
  remaining: number;
  session: string;
}

export interface WaitArgs {
  task_ids: string[];
  timeout: number;
}

export interface WaitResult {
  finished: string[];
  outcome: "finished" | "timeout";
  pending: string[];
  tasks: ({ outcome: "unknown" | "clean_exit" | "nonzero_exit" | "crashed" | "timed_out" | "killed"; status: "attached" | "running" | "completed" | "failed" | "timed_out" | "killed" | "conflicted" | "merged"; task_id: string })[];
}
