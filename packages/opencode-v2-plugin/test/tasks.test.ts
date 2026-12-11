import assert from "node:assert/strict";
import { test } from "node:test";
import {
  detailFor,
  dialogOptionsFor,
  displayTasks,
  parseTaskList,
  summaryFor,
  type TaskRow,
} from "../src/tasks.ts";

function row(overrides: Partial<TaskRow>): TaskRow {
  return {
    taskId: "t_1",
    name: "auth-fix",
    mode: "attach",
    status: "running",
    branch: "ak/auth-fix",
    worktreePath: "/repo/.ak/worktree-auth-fix",
    baseBranch: "main",
    createdAt: "2026-12-11T00:00:00Z",
    ...overrides,
  };
}

test("parseTaskList maps the binary's JSON shape and drops malformed rows", () => {
  const stdout = JSON.stringify({
    tasks: [
      {
        task_id: "t_1",
        name: "auth-fix",
        mode: "attach",
        status: "running",
        branch: "ak/auth-fix",
        worktree_path: "/repo/.ak/worktree-auth-fix",
        base_branch: "main",
        created_at: "2026-12-11T00:00:00Z",
      },
      { task_id: "t_bad", name: 42 },
    ],
  });
  assert.deepEqual(parseTaskList(stdout), [row({})]);
  assert.equal(parseTaskList("not json"), undefined);
  assert.equal(parseTaskList(JSON.stringify({ nope: [] })), undefined);
  assert.deepEqual(parseTaskList(JSON.stringify({ tasks: [] })), []);
});

test("displayTasks hides merged and killed rows only", () => {
  const rows = [
    row({ status: "running" }),
    row({ taskId: "t_2", status: "attached" }),
    row({ taskId: "t_3", status: "completed" }),
    row({ taskId: "t_4", status: "failed" }),
    row({ taskId: "t_5", status: "timed_out" }),
    row({ taskId: "t_6", status: "conflicted" }),
    row({ taskId: "t_7", status: "merged" }),
    row({ taskId: "t_8", status: "killed" }),
  ];
  assert.deepEqual(
    displayTasks(rows).map((task) => task.taskId),
    ["t_1", "t_2", "t_3", "t_4", "t_5", "t_6"],
  );
});

test("summaryFor is empty with nothing displayable, else counts active and total", () => {
  assert.equal(summaryFor([]), "");
  assert.equal(summaryFor([row({ status: "merged" })]), "");
  assert.equal(summaryFor([row({ status: "completed" })]), "Antakarsa: 1 tasks — /antakarsa-tasks");
  assert.equal(
    summaryFor([row({}), row({ taskId: "t_2", status: "attached" }), row({ taskId: "t_3", status: "completed" })]),
    "Antakarsa: 2 active · 3 tasks — /antakarsa-tasks",
  );
});

test("dialogOptionsFor and detailFor format name, status, mode, branch and path", () => {
  const task = row({});
  assert.deepEqual(dialogOptionsFor([task, row({ taskId: "t_9", status: "killed" })]), [
    { title: "auth-fix", description: "running · attach · ak/auth-fix", value: "t_1" },
  ]);
  assert.equal(detailFor(task), "auth-fix — running · attach · ak/auth-fix · /repo/.ak/worktree-auth-fix");
});
