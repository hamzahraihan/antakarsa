// Performance benchmarks for the OpenCode v2 shim. Not a CI gate yet: the
// latency number is only logged as a diagnostic, and the assertions cover the
// coarse bounds a regression would blow through (PATH walks, list-tasks
// spawns, probe count). Run with `npm run bench`.
import assert from "node:assert/strict";
import fs, { existsSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { syncBuiltinESMExports } from "node:module";
import { tmpdir } from "node:os";
import { delimiter, dirname, join } from "node:path";
import { performance } from "node:perf_hooks";
import { test } from "node:test";
import { fileURLToPath } from "node:url";
import type { TaskEvent } from "../src/events.ts";
import {
  bundledBinaryPath,
  bundledMcpBinaryPath,
  createPlugin,
  mcpBinaryName,
  type ServerContext,
} from "../src/index.ts";
import type { TaskRow } from "../src/tasks.ts";
import {
  createTuiPlugin,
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
];

function lifecycle(taskId: string, message: string): TaskEvent {
  return { id: 1, task_id: taskId, seq: 1, at: "2026-12-07T00:00:00Z", kind: "lifecycle", message };
}

function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

function isSame(rendered: unknown, expected: { readonly content: string }): boolean {
  return (
    typeof rendered === "object" &&
    rendered !== null &&
    "content" in rendered &&
    (rendered as { content: unknown }).content === expected.content
  );
}

interface CapturedServer {
  readonly context: ServerContext;
  readonly sets: { readonly name: string; readonly config: { readonly type: string; readonly command: readonly string[] } }[];
  readonly reloads: () => number;
  readonly disposes: () => number;
}

/** A v2 server context that records MCP edits, reloads and disposals. */
function fakeContext(version: string): CapturedServer {
  const sets: { name: string; config: { type: string; command: readonly string[] } }[] = [];
  let reloads = 0;
  let disposes = 0;
  const context: ServerContext = {
    app: { version },
    options: {},
    mcp: {
      async transform(edit) {
        edit({
          set(name, config) {
            sets.push({ name, config });
          },
        });
        return {
          async dispose() {
            disposes += 1;
          },
        };
      },
      async reload() {
        reloads += 1;
      },
    },
  };
  return { context, sets, reloads: () => reloads, disposes: () => disposes };
}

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
  const context: TuiContext = {
    app: { version },
    location: { directory: "/repo" },
    options,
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

test("setup latency against the bundled binary is logged, not budgeted", async (t) => {
  const packageRoot = dirname(dirname(fileURLToPath(import.meta.url)));
  const binary = bundledBinaryPath(packageRoot, process.platform, process.arch);
  const mcpBinary = bundledMcpBinaryPath(packageRoot, process.platform, process.arch);
  if (!existsSync(binary) || !existsSync(mcpBinary)) {
    t.skip(`bundled binary not present at ${binary}`);
    return;
  }
  const previous = process.env["ANTAKARSA_BIN"];
  process.env["ANTAKARSA_BIN"] = binary;
  try {
    const { context } = fakeContext("2.4.3");
    const started = performance.now();
    const cleanup = await createPlugin().setup(context);
    const elapsed = performance.now() - started;
    await cleanup?.();
    assert.ok(Number.isFinite(elapsed) && elapsed >= 0);
    // No hard budget yet: this line is the fixture a future CI gate reads.
    t.diagnostic(`opencode setup latency: ${elapsed.toFixed(1)} ms`);
  } finally {
    if (previous === undefined) {
      delete process.env["ANTAKARSA_BIN"];
    } else {
      process.env["ANTAKARSA_BIN"] = previous;
    }
  }
});

test("a 50-dir PATH is walked once, and a repeated setup walks it zero times", async (t) => {
  const root = mkdtempSync(join(tmpdir(), "antakarsa-bench-path-"));
  const dirs = Array.from({ length: 50 }, (_, index) => join(root, `dir${index}`));
  const hitDir = dirs[dirs.length - 1] as string;
  const sibling = join(hitDir, mcpBinaryName());
  const consoleBinary = join(hitDir, process.platform === "win32" ? "antakarsa.exe" : "antakarsa");
  const previousPath = process.env["PATH"];
  const previousPathTitle = process.env["Path"];
  const previousBin = process.env["ANTAKARSA_BIN"];
  const original = fs.existsSync;
  let calls = 0;
  try {
    process.env["PATH"] = dirs.join(delimiter);
    process.env["ANTAKARSA_BIN"] = "antakarsa";
    fs.existsSync = ((candidate: string) => {
      calls += 1;
      return candidate === sibling || candidate === consoleBinary;
    }) as typeof fs.existsSync;
    syncBuiltinESMExports();

    const { context } = fakeContext("2.4.3");
    const plugin = createPlugin({ probeContractVersion: () => "1.15.0" });
    await plugin.setup(context);
    // One scan of 50 dirs is ~50 sibling checks plus the console check in the
    // hit dir; two full scans would be ~150.
    assert.ok(calls <= 150, `PATH walk must stay bounded, got ${calls} existsSync calls`);
    t.diagnostic(`PATH scan existsSync calls: ${calls} over ${dirs.length} dirs`);

    calls = 0;
    await plugin.setup(context);
    assert.equal(calls, 0, "the second setup must reuse the cached PATH walk");
  } finally {
    fs.existsSync = original;
    syncBuiltinESMExports();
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
    if (previousBin === undefined) {
      delete process.env["ANTAKARSA_BIN"];
    } else {
      process.env["ANTAKARSA_BIN"] = previousBin;
    }
    rmSync(root, { recursive: true, force: true });
  }
});

test("a burst of lifecycle events keeps one list-tasks child in flight", async (t) => {
  const dir = mkdtempSync(join(tmpdir(), "antakarsa-bench-tui-"));
  try {
    const binary = join(dir, process.platform === "win32" ? "antakarsa.exe" : "antakarsa");
    writeFileSync(binary, "console binary");
    writeFileSync(join(dir, mcpBinaryName()), "gui binary");

    let emit: ((event: TaskEvent) => void) | undefined;
    let calls = 0;
    let active = 0;
    let maxActive = 0;
    let latestRows: TaskRow[] = ROWS;
    const plugin = createTuiPlugin({
      probeContractVersion: () => "1.15.0",
      createTextElement: (content) => ({ tag: "text", content }),
      listTasks: () => {
        calls += 1;
        active += 1;
        maxActive = Math.max(maxActive, active);
        const rows = latestRows;
        return new Promise<TaskRow[]>((resolve) => {
          // Each child outlives several 200 ms debounce windows, so
          // refreshes arriving while it runs must coalesce instead of spawn.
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
    const { context, recorded } = tuiContext("2.4.3", { binary });
    await plugin.setup(context);
    assert.equal(calls, 1);

    // Ten lifecycle events, 250 ms apart: each one lands in a debounce window
    // of its own, and several of them while a list-tasks child is still running.
    for (let i = 1; i <= 10; i += 1) {
      latestRows = [
        { ...(ROWS[0] as TaskRow), taskId: `t_${i}`, status: i === 10 ? "completed" : "running" },
        ROWS[1] as TaskRow,
      ];
      emit?.(lifecycle(`t_${i}`, "task created"));
      await sleep(250);
    }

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
    t.diagnostic(`list-tasks spawns for 10 lifecycle events: ${calls} (max in flight ${maxActive})`);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("three setups in one process probe the contract version once", async () => {
  const dir = mkdtempSync(join(tmpdir(), "antakarsa-bench-probe-"));
  const previous = process.env["ANTAKARSA_BIN"];
  try {
    const binary = join(dir, process.platform === "win32" ? "antakarsa.exe" : "antakarsa");
    writeFileSync(binary, "console binary");
    writeFileSync(join(dir, mcpBinaryName()), "gui binary");
    process.env["ANTAKARSA_BIN"] = binary;

    let probes = 0;
    const plugin = createPlugin({
      probeContractVersion: () => {
        probes += 1;
        return "1.15.0";
      },
    });
    const { context } = fakeContext("2.4.3");
    for (let run = 0; run < 3; run += 1) {
      await plugin.setup(context);
    }
    assert.equal(probes, 1, "the module-level probe cache serves repeated setups");
  } finally {
    if (previous === undefined) {
      delete process.env["ANTAKARSA_BIN"];
    } else {
      process.env["ANTAKARSA_BIN"] = previous;
    }
    rmSync(dir, { recursive: true, force: true });
  }
});
