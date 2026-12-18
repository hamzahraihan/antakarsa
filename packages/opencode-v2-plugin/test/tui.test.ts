import assert from "node:assert/strict";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { delimiter, join } from "node:path";
import { test } from "node:test";
import { mcpBinaryName } from "../src/index.ts";
import type { StreamOptions, TaskEvent } from "../src/events.ts";
import type { TaskRow } from "../src/tasks.ts";
import {
  createTuiPlugin,
  toastFor,
  type DialogApi,
  type KeymapCommand,
  type SlotClaim,
  type ToastOptions,
  type TuiContext,
} from "../src/tui.ts";

const ROWS: TaskRow[] = [
  {
    taskId: "t_1",
    name: "auth-fix",
    mode: "attach",
    status: "running",
    branch: "ak/auth-fix",
    worktreePath: "/repo/.ak/worktree-auth-fix",
    baseBranch: "main",
    createdAt: "2026-12-11T00:00:00Z",
  },
  {
    taskId: "t_2",
    name: "billing",
    mode: "launch",
    status: "completed",
    branch: "ak/billing",
    worktreePath: "/repo/.ak/worktree-billing",
    baseBranch: "main",
    createdAt: "2026-12-10T00:00:00Z",
  },
  {
    taskId: "t_3",
    name: "old",
    mode: "launch",
    status: "merged",
    branch: "ak/old",
    worktreePath: "/repo/.ak/worktree-old",
    baseBranch: "main",
    createdAt: "2026-12-09T00:00:00Z",
  },
];

function lifecycle(taskId: string, message: string): TaskEvent {
  return { id: 1, task_id: taskId, seq: 1, at: "2026-12-07T00:00:00Z", kind: "lifecycle", message };
}

/** Stands in for the <text> element the real factory builds. */
function createTextElement(content: string): unknown {
  return { tag: "text", content };
}

function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

// A fake install holding both the console binary and its GUI sibling, as a
// real install does. Tests that pass "/opt/antakarsa" are pointed at this
// pair so their expectations hold on every host — including Windows, where
// a sibling-missing binary now refuses to spawn instead of falling back.
const fakeInstallDir = mkdtempSync(join(tmpdir(), "antakarsa-tui-fake-install-"));
const fakeBinary = join(fakeInstallDir, process.platform === "win32" ? "antakarsa.exe" : "antakarsa");
writeFileSync(fakeBinary, "console binary");
writeFileSync(join(fakeInstallDir, mcpBinaryName()), "gui binary");

interface Recorded {
  readonly toasts: ToastOptions[];
  readonly claims: SlotClaim[];
  releases: number;
  layerReleases: number;
  readonly layers: { readonly commands: readonly KeymapCommand[] }[];
  readonly dialogs: Parameters<DialogApi["select"]>[0][];
  selectResult: string | undefined;
}

/** A TUI context that records toasts, slot claims and their releases. */
function tuiContext(
  version: string,
  options: Readonly<Record<string, unknown>>,
): { context: TuiContext; recorded: Recorded } {
  const recorded: Recorded = {
    toasts: [],
    claims: [],
    releases: 0,
    layerReleases: 0,
    layers: [],
    dialogs: [],
    selectResult: undefined,
  };
  const resolvedOptions =
    options.binary === "/opt/antakarsa" ? { ...options, binary: fakeBinary } : options;
  const context: TuiContext = {
    app: { version },
    location: { directory: "/repo" },
    options: resolvedOptions,
    storage: {
      memory<Value extends object>(_key: string, { initial }: { readonly initial: Value }) {
        return [initial, (mutation: (draft: Value) => void) => mutation(initial)];
      },
    },
    keymap: {
      layer: (factory) => {
        recorded.layers.push(factory());
        return () => {
          recorded.layerReleases += 1;
        };
      },
    },
    ui: {
      toast: { show: (toast) => recorded.toasts.push(toast) },
      slot: (claim) => {
        recorded.claims.push(claim);
        return () => {
          recorded.releases += 1;
        };
      },
      dialog: {
        select: async (options) => {
          recorded.dialogs.push(options);
          return recorded.selectResult;
        },
      },
    },
  };
  return { context, recorded };
}

test("a finished task becomes a toast with its status", async () => {
  let emit: ((event: TaskEvent) => void) | undefined;
  const plugin = createTuiPlugin({
    probeContractVersion: () => "1.15.0",
    createTextElement,
    listTasks: async () => [],
    startStream({ onEvent }) {
      emit = onEvent;
      return { stop() {}, done: Promise.resolve() };
    },
  });
  const { context, recorded } = tuiContext("2.4.3", { binary: "/opt/antakarsa" });
  await plugin.setup(context);

  emit?.(lifecycle("t_1234567890", "finished status=completed outcome=clean_exit"));
  assert.deepEqual(recorded.toasts, [
    { title: "Antakarsa", message: "t_123456 completed (clean_exit)", variant: "info" },
  ]);

  emit?.(lifecycle("t_1234567890", "finished status=failed outcome=crashed"));
  assert.deepEqual(recorded.toasts[1], {
    title: "Antakarsa",
    message: "t_123456 failed (crashed)",
    variant: "warning",
  });
});

test("the event stream starts at the end so history is not replayed", async () => {
  let streamOptions: StreamOptions | undefined;
  const plugin = createTuiPlugin({
    probeContractVersion: () => "1.15.0",
    createTextElement,
    listTasks: async () => [],
    startStream(options) {
      streamOptions = options;
      return { stop() {}, done: Promise.resolve() };
    },
  });
  await plugin.setup(tuiContext("2.4.3", { binary: "/opt/antakarsa" }).context);
  assert.equal(streamOptions?.fromEnd, true);
});

test("the sidebar shows the task summary from the list, and nothing before it loads", async () => {
  let resolveTasks: ((rows: TaskRow[]) => void) | undefined;
  const plugin = createTuiPlugin({
    probeContractVersion: () => "1.15.0",
    createTextElement,
    listTasks: () =>
      new Promise<TaskRow[]>((resolve) => {
        resolveTasks = resolve;
      }),
    startStream() {
      return { stop() {}, done: Promise.resolve() };
    },
  });
  const { context, recorded } = tuiContext("2.4.3", { binary: "/opt/antakarsa" });
  await plugin.setup(context);

  const claim = recorded.claims[0];
  assert.ok(claim);
  assert.equal(claim.append, "sidebar.content");
  assert.equal(claim.render({ sessionID: "ses_1" }), null);

  resolveTasks?.(ROWS);
  await new Promise((resolve) => setImmediate(resolve));
  // The merged row is hidden: 1 active (running) of 2 displayable tasks.
  assert.deepEqual(claim.render({ sessionID: "ses_1" }), {
    tag: "text",
    content: "Antakarsa: 1 active · 2 tasks — /antakarsa-tasks",
  });
});

test("the @opentui/solid element factory loads lazily, only when none is injected", async () => {
  let loads = 0;
  const loadTextElement = async (): Promise<((content: string) => unknown)> => {
    loads += 1;
    return createTextElement;
  };

  const injected = createTuiPlugin({
    probeContractVersion: () => "1.15.0",
    createTextElement,
    loadTextElement,
    listTasks: async () => [],
    startStream() {
      return { stop() {}, done: Promise.resolve() };
    },
  });
  await injected.setup(tuiContext("2.4.3", { binary: "/opt/antakarsa" }).context);
  assert.equal(loads, 0, "an injected factory must not trigger the import");

  const lazy = createTuiPlugin({
    probeContractVersion: () => "1.15.0",
    loadTextElement,
    listTasks: async () => ROWS,
    startStream() {
      return { stop() {}, done: Promise.resolve() };
    },
  });
  const { context, recorded } = tuiContext("2.4.3", { binary: "/opt/antakarsa" });
  await lazy.setup(context);
  assert.equal(loads, 1);
  await new Promise((resolve) => setImmediate(resolve));
  assert.deepEqual(recorded.claims[0]?.render({ sessionID: "ses_1" }), {
    tag: "text",
    content: "Antakarsa: 1 active · 2 tasks — /antakarsa-tasks",
  });
});

test("the /antakarsa-tasks command registers for palette and slash, without a keybind", async () => {
  const plugin = createTuiPlugin({
    probeContractVersion: () => "1.15.0",
    createTextElement,
    listTasks: async () => [],
    startStream() {
      return { stop() {}, done: Promise.resolve() };
    },
  });
  const { context, recorded } = tuiContext("2.4.3", { binary: "/opt/antakarsa" });
  await plugin.setup(context);

  const command = recorded.layers[0]?.commands[0];
  assert.ok(command);
  assert.equal(command.id, "antakarsa.tasks");
  assert.equal(command.title, "Antakarsa: Tasks");
  assert.equal(command.palette, true);
  assert.deepEqual(command.slash, { name: "antakarsa-tasks", aliases: ["ak-tasks"] });
  assert.equal("bind" in command, false);
});

test("the command opens a read-only picker and toasts the selected task's detail", async () => {
  const plugin = createTuiPlugin({
    probeContractVersion: () => "1.15.0",
    createTextElement,
    listTasks: async () => ROWS,
    startStream() {
      return { stop() {}, done: Promise.resolve() };
    },
  });
  const { context, recorded } = tuiContext("2.4.3", { binary: "/opt/antakarsa" });
  await plugin.setup(context);
  recorded.selectResult = "t_1";

  const command = recorded.layers[0]?.commands[0];
  assert.ok(command);
  await command.run();

  assert.deepEqual(recorded.dialogs, [
    {
      title: "Antakarsa tasks",
      options: [
        { title: "auth-fix", description: "running · attach · ak/auth-fix", value: "t_1" },
        { title: "billing", description: "completed · launch · ak/billing", value: "t_2" },
      ],
    },
  ]);
  assert.deepEqual(recorded.toasts, [
    {
      title: "Antakarsa",
      message: "auth-fix — running · attach · ak/auth-fix · /repo/.ak/worktree-auth-fix",
      variant: "info",
    },
  ]);
});

test("the command toasts instead of opening an empty picker, and a cancel toasts nothing", async () => {
  const plugin = createTuiPlugin({
    probeContractVersion: () => "1.15.0",
    createTextElement,
    listTasks: async () => [],
    startStream() {
      return { stop() {}, done: Promise.resolve() };
    },
  });
  const { context, recorded } = tuiContext("2.4.3", { binary: "/opt/antakarsa" });
  await plugin.setup(context);

  const command = recorded.layers[0]?.commands[0];
  assert.ok(command);
  await command.run();
  assert.deepEqual(recorded.dialogs, []);
  assert.deepEqual(recorded.toasts, [
    { title: "Antakarsa", message: "No tasks yet.", variant: "info" },
  ]);
});

test("a lifecycle event refreshes the summary even when it has no toast indicator", async () => {
  let emit: ((event: TaskEvent) => void) | undefined;
  let listCalls = 0;
  const plugin = createTuiPlugin({
    probeContractVersion: () => "1.15.0",
    createTextElement,
    listTasks: async () => {
      listCalls += 1;
      return [];
    },
    startStream({ onEvent }) {
      emit = onEvent;
      return { stop() {}, done: Promise.resolve() };
    },
  });
  const { context, recorded } = tuiContext("2.4.3", { binary: "/opt/antakarsa" });
  await plugin.setup(context);
  assert.equal(listCalls, 1);

  // "task created" has no indicator/toast, but the sidebar must still refresh.
  emit?.(lifecycle("t_new", "task created"));
  await new Promise((resolve) => setTimeout(resolve, 300));
  assert.equal(listCalls, 2);
  assert.deepEqual(recorded.toasts, []);
});

test("a burst of lifecycle events keeps one list-tasks child in flight and converges on the latest summary", async () => {
  let emit: ((event: TaskEvent) => void) | undefined;
  let calls = 0;
  let active = 0;
  let maxActive = 0;
  let latestRows: TaskRow[] = [];
  const plugin = createTuiPlugin({
    probeContractVersion: () => "1.15.0",
    createTextElement,
    listTasks: () => {
      calls += 1;
      active += 1;
      maxActive = Math.max(maxActive, active);
      const rows = latestRows;
      return new Promise<TaskRow[]>((resolve) => {
        // Each child outlives several 200 ms debounce windows, so refreshes
        // arriving while it runs must coalesce instead of spawning.
        setTimeout(() => {
          active -= 1;
          resolve(rows);
        }, 1000);
      });
    },
    startStream({ onEvent }) {
      emit = onEvent;
      return { stop() {}, done: Promise.resolve() };
    },
  });
  const { context, recorded } = tuiContext("2.4.3", { binary: "/opt/antakarsa" });
  await plugin.setup(context);
  assert.equal(calls, 1);

  // Ten lifecycle events, 250 ms apart: each one lands in a debounce window
  // of its own, and several of them while a list-tasks child is still running.
  for (let i = 1; i <= 10; i += 1) {
    latestRows = [
      { ...ROWS[0], taskId: `t_${i}`, status: i === 10 ? "completed" : "running" },
      ROWS[1],
    ];
    emit?.(lifecycle(`t_${i}`, "task created"));
    await sleep(250);
  }

  // The last state is what the trailing refresh must end up rendering: poll
  // until it does (a running child plus one trailing child at most), so the
  // assertion does not depend on exact timer scheduling.
  const claim = recorded.claims[0];
  assert.ok(claim);
  const expected = { tag: "text", content: "Antakarsa: 2 tasks — /antakarsa-tasks" };
  const deadline = Date.now() + 5000;
  while (Date.now() < deadline && !isSame(claim.render({ sessionID: "ses_1" }), expected)) {
    await sleep(25);
  }

  assert.equal(maxActive, 1, "never more than one list-tasks child in flight");
  assert.ok(calls <= 6, `refreshes coalesce instead of one per debounce window, got ${calls}`);
  assert.deepEqual(claim.render({ sessionID: "ses_1" }), expected);
});

function isSame(rendered: unknown, expected: { readonly content: string }): boolean {
  return (
    typeof rendered === "object" &&
    rendered !== null &&
    "content" in rendered &&
    (rendered as { content: unknown }).content === expected.content
  );
}

test("task output is not a status change", async () => {
  let emit: ((event: TaskEvent) => void) | undefined;
  const plugin = createTuiPlugin({
    probeContractVersion: () => "1.15.0",
    createTextElement,
    listTasks: async () => [],
    startStream({ onEvent }) {
      emit = onEvent;
      return { stop() {}, done: Promise.resolve() };
    },
  });
  const { context, recorded } = tuiContext("2.4.3", { binary: "/opt/antakarsa" });
  await plugin.setup(context);

  emit?.({ id: 1, task_id: "t_1", seq: 1, at: "now", kind: "stdout", message: "hello" });
  assert.deepEqual(recorded.toasts, []);
  assert.equal(recorded.claims[0]?.render({ sessionID: "ses_1" }), null);
});

test("cleanup releases the sidebar claim and keymap layer and stops the stream it started", async () => {
  let stops = 0;
  const plugin = createTuiPlugin({
    probeContractVersion: () => "1.15.0",
    createTextElement,
    listTasks: async () => [],
    startStream() {
      return { stop: () => (stops += 1), done: Promise.resolve() };
    },
  });
  const { context, recorded } = tuiContext("2.4.3", { binary: "/opt/antakarsa" });
  const cleanup = await plugin.setup(context);
  assert.equal(typeof cleanup, "function");
  assert.equal(recorded.releases, 0);
  assert.equal(recorded.layerReleases, 0);
  (cleanup as () => void)();
  assert.equal(stops, 1);
  assert.equal(recorded.releases, 1);
  assert.equal(recorded.layerReleases, 1);
});

test("a v1 host is refused before a stream starts", async () => {
  let starts = 0;
  const plugin = createTuiPlugin({
    probeContractVersion: () => "1.15.0",
    createTextElement,
    listTasks: async () => [],
    startStream() {
      starts += 1;
      return { stop() {}, done: Promise.resolve() };
    },
  });
  await assert.rejects(
    async () => plugin.setup(tuiContext("1.4.0", { binary: "/opt/antakarsa" }).context),
    /v2 is required/,
  );
  assert.equal(starts, 0);
});

test("a contract mismatch is refused before a stream starts", async () => {
  let starts = 0;
  const plugin = createTuiPlugin({
    probeContractVersion: () => "1.9.0",
    createTextElement,
    listTasks: async () => [],
    startStream() {
      starts += 1;
      return { stop() {}, done: Promise.resolve() };
    },
  });
  await assert.rejects(
    async () => plugin.setup(tuiContext("2.4.3", { binary: "/opt/antakarsa" }).context),
    /contract mismatch/,
  );
  assert.equal(starts, 0);
});

test("followEvents false starts no stream, and an unknown option is refused", async () => {
  let starts = 0;
  const plugin = createTuiPlugin({
    probeContractVersion: () => "1.15.0",
    createTextElement,
    listTasks: async () => [],
    startStream() {
      starts += 1;
      return { stop() {}, done: Promise.resolve() };
    },
  });
  await plugin.setup(tuiContext("2.4.3", { binary: "/opt/antakarsa", followEvents: false }).context);
  assert.equal(starts, 0);

  await assert.rejects(
    async () => plugin.setup(tuiContext("2.4.3", { sandbox: true }).context),
    /unknown antakarsa plugin option sandbox/,
  );
});

test("the task list is read from the GUI sibling beside the binary, not the console binary", async () => {
  const dir = mkdtempSync(join(tmpdir(), "antakarsa-tui-"));
  try {
    const binary = join(dir, process.platform === "win32" ? "antakarsa.exe" : "antakarsa");
    const sibling = join(dir, mcpBinaryName());
    writeFileSync(sibling, "");
    let listedWith: string | undefined;
    const plugin = createTuiPlugin({
      probeContractVersion: () => "1.15.0",
      createTextElement,
      listTasks: async (listedBinary) => {
        listedWith = listedBinary;
        return [];
      },
      startStream() {
        return { stop() {}, done: Promise.resolve() };
      },
    });
    await plugin.setup(tuiContext("2.4.3", { binary }).context);
    assert.equal(listedWith, sibling);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("a PATH-only binary resolves to the sibling on PATH for list-tasks and events", async () => {
  const dir = mkdtempSync(join(tmpdir(), "antakarsa-tui-path-only-"));
  const previousPath = process.env["PATH"];
  const previousPathTitle = process.env["Path"];
  try {
    writeFileSync(join(dir, "antakarsa"), "console binary");
    const sibling = join(dir, mcpBinaryName());
    writeFileSync(sibling, "gui binary");
    const existing = previousPath ?? previousPathTitle ?? "";
    process.env["PATH"] = existing === "" ? dir : `${dir}${delimiter}${existing}`;
    let listedWith: string | undefined;
    let streamedWith: string | undefined;
    const plugin = createTuiPlugin({
      probeContractVersion: () => "1.15.0",
      createTextElement,
      listTasks: async (listedBinary) => {
        listedWith = listedBinary;
        return [];
      },
      startStream(options) {
        streamedWith = options.binary;
        return { stop() {}, done: Promise.resolve() };
      },
    });
    await plugin.setup(tuiContext("2.4.3", { binary: "antakarsa" }).context);
    assert.equal(listedWith, sibling, "list-tasks must use the PATH sibling");
    assert.equal(streamedWith, sibling, "the event stream must use the PATH sibling");
  } finally {
    if (previousPath === undefined) {
      delete process.env["PATH"];
    } else {
      process.env["PATH"] = previousPath;
    }
    if (previousPathTitle === undefined) {
      delete process.env["Path"];
    } else {
      process.env["Path"] = previousPathTitle;
    }
    rmSync(dir, { recursive: true, force: true });
  }
});

test("toastFor maps the indicator level onto a toast variant", () => {
  assert.equal(toastFor({ taskId: "t_1", level: "info", text: "done" }).variant, "info");
  assert.equal(toastFor({ taskId: "t_1", level: "warn", text: "failed" }).variant, "warning");
});
