import assert from "node:assert/strict";
import { test } from "node:test";
import type { TaskEvent } from "../src/events.ts";
import { createTuiPlugin, toastFor, type ToastOptions, type TuiContext } from "../src/tui.ts";

function lifecycle(taskId: string, message: string): TaskEvent {
  return { id: 1, task_id: taskId, seq: 1, at: "2026-12-07T00:00:00Z", kind: "lifecycle", message };
}

/** A TUI context that records toasts and the options the plugin was given. */
function toastContext(
  version: string,
  options: Readonly<Record<string, unknown>>,
  toasts: ToastOptions[],
): TuiContext {
  return {
    app: { version },
    location: { directory: "/repo" },
    options,
    ui: { toast: { show: (toast) => toasts.push(toast) } },
  };
}

test("a finished task becomes a toast with its status", () => {
  const toasts: ToastOptions[] = [];
  let emit: ((event: TaskEvent) => void) | undefined;
  const plugin = createTuiPlugin({
    probeContractVersion: () => "1.10.0",
    startStream({ onEvent }) {
      emit = onEvent;
      return { stop() {}, done: Promise.resolve() };
    },
  });
  plugin.setup(toastContext("2.4.3", { binary: "/opt/antakarsa" }, toasts));

  emit?.(lifecycle("t_1234567890", "finished status=completed outcome=clean_exit"));
  assert.deepEqual(toasts, [
    { title: "Antakarsa", message: "t_123456 completed (clean_exit)", variant: "info" },
  ]);

  emit?.(lifecycle("t_1234567890", "finished status=failed outcome=crashed"));
  assert.deepEqual(toasts[1], {
    title: "Antakarsa",
    message: "t_123456 failed (crashed)",
    variant: "warning",
  });
});

test("task output is not a status change", () => {
  const toasts: ToastOptions[] = [];
  let emit: ((event: TaskEvent) => void) | undefined;
  const plugin = createTuiPlugin({
    probeContractVersion: () => "1.10.0",
    startStream({ onEvent }) {
      emit = onEvent;
      return { stop() {}, done: Promise.resolve() };
    },
  });
  plugin.setup(toastContext("2.4.3", { binary: "/opt/antakarsa" }, toasts));

  emit?.({ id: 1, task_id: "t_1", seq: 1, at: "now", kind: "stdout", message: "hello" });
  assert.deepEqual(toasts, []);
});

test("cleanup stops the stream it started", () => {
  let stops = 0;
  const plugin = createTuiPlugin({
    probeContractVersion: () => "1.10.0",
    startStream() {
      return { stop: () => (stops += 1), done: Promise.resolve() };
    },
  });
  const cleanup = plugin.setup(toastContext("2.4.3", { binary: "/opt/antakarsa" }, []));
  assert.equal(typeof cleanup, "function");
  (cleanup as () => void)();
  assert.equal(stops, 1);
});

test("a v1 host is refused before a stream starts", () => {
  let starts = 0;
  const plugin = createTuiPlugin({
    probeContractVersion: () => "1.10.0",
    startStream() {
      starts += 1;
      return { stop() {}, done: Promise.resolve() };
    },
  });
  assert.throws(
    () => plugin.setup(toastContext("1.4.0", { binary: "/opt/antakarsa" }, [])),
    /v2 is required/,
  );
  assert.equal(starts, 0);
});

test("a contract mismatch is refused before a stream starts", () => {
  let starts = 0;
  const plugin = createTuiPlugin({
    probeContractVersion: () => "1.9.0",
    startStream() {
      starts += 1;
      return { stop() {}, done: Promise.resolve() };
    },
  });
  assert.throws(
    () => plugin.setup(toastContext("2.4.3", { binary: "/opt/antakarsa" }, [])),
    /contract mismatch/,
  );
  assert.equal(starts, 0);
});

test("followEvents false starts no stream, and an unknown option is refused", () => {
  let starts = 0;
  const plugin = createTuiPlugin({
    probeContractVersion: () => "1.10.0",
    startStream() {
      starts += 1;
      return { stop() {}, done: Promise.resolve() };
    },
  });
  plugin.setup(toastContext("2.4.3", { binary: "/opt/antakarsa", followEvents: false }, []));
  assert.equal(starts, 0);

  assert.throws(
    () => plugin.setup(toastContext("2.4.3", { sandbox: true }, [])),
    /unknown antakarsa plugin option sandbox/,
  );
});

test("toastFor maps the indicator level onto a toast variant", () => {
  assert.equal(toastFor({ taskId: "t_1", level: "info", text: "done" }).variant, "info");
  assert.equal(toastFor({ taskId: "t_1", level: "warn", text: "failed" }).variant, "warning");
});
