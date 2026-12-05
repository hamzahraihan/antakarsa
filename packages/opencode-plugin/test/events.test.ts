import assert from "node:assert/strict";
import { writeFileSync } from "node:fs";
import { mkdtempSync, rmSync } from "node:fs";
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
import type { TaskEvent } from "../src/events.ts";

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
    const records = [
      JSON.stringify(event({ id: 1, seq: 1, message: "task created" })),
      "a line the shim did not write",
      JSON.stringify(event({ id: 2, seq: 2, message: "finished status=completed outcome=clean_exit" })),
    ];
    writeFileSync(
      script,
      `import { writeSync } from "node:fs";\n` +
        `writeSync(1, ${JSON.stringify(records.join("\n") + "\n")});\n` +
        `process.exit(0);\n`,
    );

    const events: TaskEvent[] = [];
    const malformed: string[] = [];
    const stream = startEventStream({
      binary: process.execPath,
      repoRoot: dir,
      onEvent: (record) => events.push(record),
      onMalformedLine: (line) => malformed.push(line),
      env: { NODE_OPTIONS: `--import ${pathToFileURL(script).href}` },
    });
    await stream.done;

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
