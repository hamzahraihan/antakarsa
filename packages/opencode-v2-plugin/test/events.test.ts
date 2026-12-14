import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { pathToFileURL } from "node:url";
import { test } from "node:test";
import {
  LineBuffer,
  indicatorFor,
  parseEventLine,
  startEventStream,
} from "../src/events.ts";
import type { EventStream, TaskEvent } from "../src/events.ts";

function event(overrides: Partial<TaskEvent> = {}): TaskEvent {
  return {
    id: 1,
    task_id: "t_abcdef123",
    seq: 1,
    at: "2026-12-05T10:00:00.000000000Z",
    kind: "lifecycle",
    message: "task created",
    ...overrides,
  };
}

test("parseEventLine accepts a complete record", () => {
  const parsed = parseEventLine(JSON.stringify(event()));
  assert.deepEqual(parsed, event());
});

test("parseEventLine rejects blank, malformed and incomplete lines", () => {
  assert.equal(parseEventLine("  "), undefined);
  assert.equal(parseEventLine("not json"), undefined);
  assert.equal(parseEventLine("[]"), undefined);
  assert.equal(parseEventLine(JSON.stringify({ id: 1 })), undefined);
  assert.equal(parseEventLine(JSON.stringify(event({ id: "1" as unknown as number }))), undefined);
});

test("LineBuffer reassembles a record split across chunks", () => {
  const buffer = new LineBuffer();
  assert.deepEqual(buffer.push('{"id":1,'), []);
  assert.deepEqual(buffer.push('"kind":"lifecycle"}\n'), ['{"id":1,"kind":"lifecycle"}']);
  assert.deepEqual(buffer.flush(), []);
});

test("LineBuffer flushes a trailing line without a newline", () => {
  const buffer = new LineBuffer();
  assert.deepEqual(buffer.push("tail"), []);
  assert.deepEqual(buffer.flush(), ["tail"]);
  assert.deepEqual(buffer.flush(), []);
});

test("indicatorFor reports a clean finish as info", () => {
  const indicator = indicatorFor(event({ message: "finished status=completed outcome=clean_exit" }));
  assert.deepEqual(indicator, {
    taskId: "t_abcdef123",
    level: "info",
    text: "t_abcdef completed (clean_exit)",
  });
});

test("indicatorFor reports a failed finish as a warning", () => {
  const indicator = indicatorFor(event({ message: "finished status=failed outcome=nonzero_exit" }));
  assert.equal(indicator?.level, "warn");
});

test("indicatorFor reports merges and kills", () => {
  assert.deepEqual(indicatorFor(event({ message: "merged into main" })), {
    taskId: "t_abcdef123",
    level: "info",
    text: "t_abcdef merged into main",
  });
  assert.deepEqual(indicatorFor(event({ message: "killed" })), {
    taskId: "t_abcdef123",
    level: "warn",
    text: "t_abcdef killed",
  });
});

test("indicatorFor ignores creation and task output", () => {
  assert.equal(indicatorFor(event({ message: "task created" })), undefined);
  assert.equal(indicatorFor(event({ kind: "stdout", message: "building" })), undefined);
});

test("startEventStream reads records from the child and resolves done", async () => {
  const dir = mkdtempSync(join(tmpdir(), "antakarsa-events-"));
  try {
    // The child is node itself: --import runs this module before node tries to
    // treat the events argument as a script, so the fake never needs the real
    // antakarsa binary. writeSync keeps the records from being truncated by
    // the immediate exit.
    const script = join(dir, "fake-stream.mjs");
    const argvFile = join(dir, "argv.json");
    const records = [
      JSON.stringify(event({ id: 1, seq: 1, message: "task created" })),
      "a line the shim did not write",
      JSON.stringify(event({ id: 2, seq: 2, message: "finished status=completed outcome=clean_exit" })),
    ];
    writeFileSync(
      script,
      `import { writeFileSync, writeSync } from "node:fs";\n` +
        `writeFileSync(${JSON.stringify(argvFile)}, JSON.stringify(process.argv));\n` +
        `writeSync(1, ${JSON.stringify(records.join("\n") + "\n")});\n` +
        `process.exit(0);\n`,
    );

    const events: TaskEvent[] = [];
    const malformed: string[] = [];
    const stream = startEventStream({
      binary: process.execPath,
      repoRoot: dir,
      fromEnd: true,
      onEvent: (record) => events.push(record),
      onMalformedLine: (line) => malformed.push(line),
      env: { NODE_OPTIONS: `--import ${pathToFileURL(script).href}` },
    });
    await stream.done;

    const argv: string[] = JSON.parse(readFileSync(argvFile, "utf8"));
    assert.ok(argv.includes("--from-end"), `argv lacks --from-end: ${argv.join(" ")}`);

    assert.deepEqual(
      events.map((record) => record.id),
      [1, 2],
    );
    assert.equal(malformed.length, 1);
    assert.match(malformed[0] ?? "", /did not write/);
    assert.equal(indicatorFor(events[1] as TaskEvent)?.level, "info");
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("starting a new stream stops the previous one (one events child per process)", async () => {
  const dir = mkdtempSync(join(tmpdir(), "antakarsa-events-singleton-"));
  try {
    // A stream that never ends on its own: only stop() (or the next
    // startEventStream, which stops it) can resolve its done promise.
    const script = join(dir, "fake-stream-forever.mjs");
    writeFileSync(
      script,
      `import { writeSync } from "node:fs";\n` +
        `writeSync(1, ${JSON.stringify(JSON.stringify(event({ id: 1 })) + "\n")});\n` +
        `setInterval(() => {}, 1000);\n`,
    );
    const env = { NODE_OPTIONS: `--import ${pathToFileURL(script).href}` };
    const first = startEventStream({ binary: process.execPath, repoRoot: dir, onEvent: () => {}, env });
    const second = startEventStream({ binary: process.execPath, repoRoot: dir, onEvent: () => {}, env });
    try {
      const firstDone = await Promise.race([
        first.done.then(() => "stopped" as const),
        new Promise<"timeout">((resolve) => setTimeout(() => resolve("timeout"), 5000)),
      ]);
      assert.equal(firstDone, "stopped", "starting the second stream must stop the first");
    } finally {
      second.stop();
      await second.done;
    }
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// runBinary runs a command and fails the test with its output on a non-zero
// exit. It is used for git and for the real antakarsa binary in CI.
function runBinary(command: string, args: string[], cwd: string): string {
  const result = spawnSync(command, args, {
    cwd,
    encoding: "utf8",
    env: { ...process.env, ANTAKARSA_MAX_CONCURRENT: "2", GIT_CONFIG_NOSYSTEM: "1" },
  });
  assert.equal(result.status, 0, `${command} ${args.join(" ")}: ${result.stderr}`);
  return result.stdout;
}

// startEventStream must parse what the Go command actually prints, not only
// the fake emitter above. This runs against the real binary when ANTAKARSA_BIN
// points at one, which CI does; otherwise it skips.
test("startEventStream parses records from the real binary", async (t) => {
  const binary = process.env["ANTAKARSA_BIN"];
  if (binary === undefined || binary === "") {
    t.skip("ANTAKARSA_BIN is not set");
    return;
  }
  if (spawnSync("git", ["--version"]).status !== 0) {
    t.skip("git is not available");
    return;
  }

  const dir = mkdtempSync(join(tmpdir(), "antakarsa-events-real-"));
  // A private worktree root per test process: the inherited
  // ANTAKARSA_WORKTREE_ROOT is shared with concurrently running copies of this
  // test (the pi-plugin twin), and the allocate-then-add sequence is not atomic
  // across processes, so two copies can pick the same suffix and one fails with
  // "already exists".
  const worktreeRoot = mkdtempSync(join(tmpdir(), "antakarsa-events-real-worktrees-"));
  try {
    writeFileSync(join(dir, "README.md"), "# repo\n");
    runBinary("git", ["init", "-q", "-b", "main"], dir);
    // The task commits its own work after the agent exits. CI has no global
    // git identity, so the repository must carry one or the commit fails and
    // the task is recorded as crashed. Keep the test independent of the host.
    runBinary("git", ["config", "user.name", "test"], dir);
    runBinary("git", ["config", "user.email", "test@example.com"], dir);
    runBinary("git", ["add", "README.md"], dir);
    runBinary("git", ["commit", "-q", "-m", "init"], dir);

    const created = JSON.parse(
      runBinary(
        binary,
        [
          "create-task",
          "--repo",
          dir,
          "--name",
          "streamed",
          "--worktree-root",
          worktreeRoot,
          "--prompt",
          "work",
          "--json",
        ],
        dir,
      ),
    ) as { task_id?: string };
    const taskId = created.task_id;
    assert.ok(taskId !== undefined && taskId !== "", "create-task returned no task_id");
    runBinary(binary, ["wait", "--repo", dir, "--task-ids", taskId, "--timeout", "60", "--json"], dir);

    const seen: TaskEvent[] = [];
    let stream: EventStream | undefined;
    await new Promise<void>((resolve, reject) => {
      const timer = setTimeout(() => {
        stream?.stop();
        reject(new Error("no terminal event within 30s"));
      }, 30_000);
      stream = startEventStream({
        binary,
        repoRoot: dir,
        onEvent: (record) => {
          seen.push(record);
          if (record.message.startsWith("finished status=")) {
            clearTimeout(timer);
            stream?.stop();
            resolve();
          }
        },
      });
    });
    await stream?.done;

    assert.ok(seen.length >= 2, `only ${seen.length} events`);
    const ids = seen.map((record) => record.id);
    assert.deepEqual(ids, [...ids].sort((a, b) => a - b));
    for (const record of seen) {
      assert.equal(record.task_id, taskId);
    }
    const last = seen[seen.length - 1] as TaskEvent;
    assert.equal(last.kind, "lifecycle");
    assert.equal(last.message, "finished status=completed outcome=clean_exit");
    assert.equal(indicatorFor(last)?.level, "info");
  } finally {
    rmSync(worktreeRoot, { recursive: true, force: true });
    rmSync(dir, { recursive: true, force: true });
  }
});
