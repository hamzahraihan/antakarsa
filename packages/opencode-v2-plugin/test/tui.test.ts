import assert from "node:assert/strict";
import { test } from "node:test";
import type { StreamOptions, TaskEvent } from "../src/events.ts";
import {
  createTuiPlugin,
  toastFor,
  type SlotClaim,
  type ToastOptions,
  type TuiContext,
} from "../src/tui.ts";

function lifecycle(taskId: string, message: string): TaskEvent {
  return { id: 1, task_id: taskId, seq: 1, at: "2026-12-07T00:00:00Z", kind: "lifecycle", message };
}

/** Stands in for the <text> element the real factory builds. */
function createTextElement(content: string): unknown {
  return { tag: "text", content };
}

interface Recorded {
  readonly toasts: ToastOptions[];
  readonly claims: SlotClaim[];
  releases: number;
}

/** A TUI context that records toasts, slot claims and their releases. */
function tuiContext(
  version: string,
  options: Readonly<Record<string, unknown>>,
): { context: TuiContext; recorded: Recorded } {
  const recorded: Recorded = { toasts: [], claims: [], releases: 0 };
  const context: TuiContext = {
    app: { version },
    location: { directory: "/repo" },
    options,
    storage: {
      memory<Value extends object>(_key: string, { initial }: { readonly initial: Value }) {
        return [initial, (mutation: (draft: Value) => void) => mutation(initial)];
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
    },
  };
  return { context, recorded };
}

test("a finished task becomes a toast with its status", () => {
  let emit: ((event: TaskEvent) => void) | undefined;
  const plugin = createTuiPlugin({
    probeContractVersion: () => "1.10.0",
    createTextElement,
    startStream({ onEvent }) {
      emit = onEvent;
      return { stop() {}, done: Promise.resolve() };
    },
  });
  const { context, recorded } = tuiContext("2.4.3", { binary: "/opt/antakarsa" });
  plugin.setup(context);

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

test("the event stream starts at the end so history is not replayed", () => {
  let streamOptions: StreamOptions | undefined;
  const plugin = createTuiPlugin({
    probeContractVersion: () => "1.10.0",
    createTextElement,
    startStream(options) {
      streamOptions = options;
      return { stop() {}, done: Promise.resolve() };
    },
  });
  plugin.setup(tuiContext("2.4.3", { binary: "/opt/antakarsa" }).context);
  assert.equal(streamOptions?.fromEnd, true);
});

test("the sidebar shows the latest indicator and nothing before one", () => {
  let emit: ((event: TaskEvent) => void) | undefined;
  const plugin = createTuiPlugin({
    probeContractVersion: () => "1.10.0",
    createTextElement,
    startStream({ onEvent }) {
      emit = onEvent;
      return { stop() {}, done: Promise.resolve() };
    },
  });
  const { context, recorded } = tuiContext("2.4.3", { binary: "/opt/antakarsa" });
  plugin.setup(context);

  const claim = recorded.claims[0];
  assert.ok(claim);
  assert.equal(claim.append, "sidebar.content");
  assert.equal(claim.render({ sessionID: "ses_1" }), null);

  emit?.(lifecycle("t_1234567890", "finished status=completed outcome=clean_exit"));
  assert.deepEqual(claim.render({ sessionID: "ses_1" }), {
    tag: "text",
    content: "Antakarsa: t_123456 completed (clean_exit)",
  });

  emit?.(lifecycle("t_1234567890", "finished status=failed outcome=crashed"));
  assert.deepEqual(claim.render({ sessionID: "ses_1" }), {
    tag: "text",
    content: "Antakarsa: t_123456 failed (crashed)",
  });
});

test("task output is not a status change", () => {
  let emit: ((event: TaskEvent) => void) | undefined;
  const plugin = createTuiPlugin({
    probeContractVersion: () => "1.10.0",
    createTextElement,
    startStream({ onEvent }) {
      emit = onEvent;
      return { stop() {}, done: Promise.resolve() };
    },
  });
  const { context, recorded } = tuiContext("2.4.3", { binary: "/opt/antakarsa" });
  plugin.setup(context);

  emit?.({ id: 1, task_id: "t_1", seq: 1, at: "now", kind: "stdout", message: "hello" });
  assert.deepEqual(recorded.toasts, []);
  assert.equal(recorded.claims[0]?.render({ sessionID: "ses_1" }), null);
});

test("cleanup releases the sidebar claim and stops the stream it started", () => {
  let stops = 0;
  const plugin = createTuiPlugin({
    probeContractVersion: () => "1.10.0",
    createTextElement,
    startStream() {
      return { stop: () => (stops += 1), done: Promise.resolve() };
    },
  });
  const { context, recorded } = tuiContext("2.4.3", { binary: "/opt/antakarsa" });
  const cleanup = plugin.setup(context);
  assert.equal(typeof cleanup, "function");
  assert.equal(recorded.releases, 0);
  (cleanup as () => void)();
  assert.equal(stops, 1);
  assert.equal(recorded.releases, 1);
});

test("a v1 host is refused before a stream starts", () => {
  let starts = 0;
  const plugin = createTuiPlugin({
    probeContractVersion: () => "1.10.0",
    createTextElement,
    startStream() {
      starts += 1;
      return { stop() {}, done: Promise.resolve() };
    },
  });
  assert.throws(
    () => plugin.setup(tuiContext("1.4.0", { binary: "/opt/antakarsa" }).context),
    /v2 is required/,
  );
  assert.equal(starts, 0);
});

test("a contract mismatch is refused before a stream starts", () => {
  let starts = 0;
  const plugin = createTuiPlugin({
    probeContractVersion: () => "1.9.0",
    createTextElement,
    startStream() {
      starts += 1;
      return { stop() {}, done: Promise.resolve() };
    },
  });
  assert.throws(
    () => plugin.setup(tuiContext("2.4.3", { binary: "/opt/antakarsa" }).context),
    /contract mismatch/,
  );
  assert.equal(starts, 0);
});

test("followEvents false starts no stream, and an unknown option is refused", () => {
  let starts = 0;
  const plugin = createTuiPlugin({
    probeContractVersion: () => "1.10.0",
    createTextElement,
    startStream() {
      starts += 1;
      return { stop() {}, done: Promise.resolve() };
    },
  });
  plugin.setup(tuiContext("2.4.3", { binary: "/opt/antakarsa", followEvents: false }).context);
  assert.equal(starts, 0);

  assert.throws(
    () => plugin.setup(tuiContext("2.4.3", { sandbox: true }).context),
    /unknown antakarsa plugin option sandbox/,
  );
});

test("toastFor maps the indicator level onto a toast variant", () => {
  assert.equal(toastFor({ taskId: "t_1", level: "info", text: "done" }).variant, "info");
  assert.equal(toastFor({ taskId: "t_1", level: "warn", text: "failed" }).variant, "warning");
});
