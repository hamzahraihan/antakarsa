import { spawn } from "node:child_process";

// TaskEvent is one record from `antakarsa events --json`. The id is the
// stream-wide cursor; pass it back as `since` to resume without gaps.
export interface TaskEvent {
  readonly id: number;
  readonly task_id: string;
  readonly seq: number;
  readonly at: string;
  readonly kind: string;
  readonly message: string;
}

// Indicator is host-neutral display data. A binding decides how to render it;
// nothing here chooses a toast, a status line or a sidebar entry.
export interface Indicator {
  readonly taskId: string;
  readonly level: "info" | "warn";
  readonly text: string;
}

export interface StreamOptions {
  readonly binary: string;
  readonly repoRoot: string;
  readonly taskId?: string;
  readonly since?: number;
  /** Starts after the newest event, so a fresh reader does not replay history. */
  readonly fromEnd?: boolean;
  readonly onEvent: (event: TaskEvent) => void;
  readonly onMalformedLine?: (line: string) => void;
  readonly env?: Readonly<Record<string, string>>;
}

export interface EventStream {
  stop(): void;
  readonly done: Promise<void>;
}

export function parseEventLine(line: string): TaskEvent | undefined {
  const trimmed = line.trim();
  if (trimmed === "") {
    return undefined;
  }
  let value: unknown;
  try {
    value = JSON.parse(trimmed);
  } catch {
    return undefined;
  }
  if (typeof value !== "object" || value === null) {
    return undefined;
  }
  const record = value as Record<string, unknown>;
  const { id, task_id: taskId, seq, at, kind, message } = record;
  if (
    typeof id !== "number" ||
    typeof taskId !== "string" ||
    typeof seq !== "number" ||
    typeof at !== "string" ||
    typeof kind !== "string" ||
    typeof message !== "string"
  ) {
    return undefined;
  }
  return { id, task_id: taskId, seq, at, kind, message };
}

// LineBuffer turns a byte stream into complete lines and keeps the tail for
// the next chunk, so a record split across two reads is still parsed once.
export class LineBuffer {
  // Fragments of the current line, joined only when a newline arrives. A long
  // line split into many chunks used to be re-copied on every chunk
  // (`this.#rest + chunk`), which is O(n²) in the line length; appending to an
  // array is O(1) per chunk and each byte is joined at most once per line.
  #pending: string[] = [];

  push(chunk: string): string[] {
    const newline = chunk.lastIndexOf("\n");
    if (newline === -1) {
      if (chunk !== "") {
        this.#pending.push(chunk);
      }
      return [];
    }
    this.#pending.push(chunk.slice(0, newline + 1));
    const text = this.#pending.join("");
    const tail = chunk.slice(newline + 1);
    this.#pending = tail === "" ? [] : [tail];
    const lines = text.split("\n");
    lines.pop(); // text ends with "\n", so the last element is always ""
    return lines;
  }

  flush(): string[] {
    const rest = this.#pending.join("").trim();
    this.#pending = [];
    return rest === "" ? [] : [rest];
  }
}

// indicatorFor maps the lifecycle events a host cares about onto display data.
// stdout and stderr events are task output, not status, so they are skipped.
export function indicatorFor(event: TaskEvent): Indicator | undefined {
  if (event.kind !== "lifecycle") {
    return undefined;
  }
  const short = event.task_id.slice(0, 8);
  const finished = /^finished status=(\S+) outcome=(\S+)$/.exec(event.message);
  if (finished !== null) {
    const status = finished[1] ?? "";
    const outcome = finished[2] ?? "";
    return {
      taskId: event.task_id,
      level: status === "completed" ? "info" : "warn",
      text: `${short} ${status} (${outcome})`,
    };
  }
  if (event.message.startsWith("merged into ")) {
    return {
      taskId: event.task_id,
      level: "info",
      text: `${short} ${event.message}`,
    };
  }
  if (event.message === "killed") {
    return { taskId: event.task_id, level: "warn", text: `${short} killed` };
  }
  return undefined;
}

// The single active stream for this process, if any. Hosts reload plugins
// without always running the previous setup's cleanup, and every setup
// started its own `events --follow` child: the orphans accumulated (each
// with its own console window on Windows). Starting a new stream now
// stops the previous one first, so a process holds at most one events
// child however often setup re-runs.
let activeStream: EventStream | undefined;

// startEventStream follows the task event stream until stop() is called. A
// host calls it from its own lifecycle hook: the shim has no cleanup hook of
// its own, so it never starts a child without one. It is a singleton: any
// stream still active in this process is stopped before the new child is
// spawned.
export function startEventStream(options: StreamOptions): EventStream {
  activeStream?.stop();
  const args = ["events", "--repo", options.repoRoot, "--json", "--follow"];
  if (options.taskId !== undefined) {
    args.push("--task-id", options.taskId);
  }
  if (options.since !== undefined) {
    args.push("--since", String(options.since));
  }
  if (options.fromEnd === true) {
    args.push("--from-end");
  }
  const child = spawn(options.binary, args, {
    stdio: ["ignore", "pipe", "pipe"],
    windowsHide: true,
    env: options.env === undefined ? process.env : { ...process.env, ...options.env },
  });
  // stderr is drained, not read: an unread pipe fills up and blocks the child,
  // and this follower is long-lived, so that would hang it forever.
  child.stderr.on("data", () => {});
  const buffer = new LineBuffer();
  const emit = (line: string): void => {
    const event = parseEventLine(line);
    if (event === undefined) {
      options.onMalformedLine?.(line);
      return;
    }
    options.onEvent(event);
  };
  child.stdout.setEncoding("utf8");
  child.stdout.on("data", (chunk: string) => {
    for (const line of buffer.push(chunk)) {
      emit(line);
    }
  });
  let stream: EventStream;
  const done = new Promise<void>((resolve) => {
    const finish = (): void => {
      for (const line of buffer.flush()) {
        emit(line);
      }
      if (activeStream === stream) {
        activeStream = undefined;
      }
      resolve();
    };
    child.once("close", finish);
    child.once("error", finish);
  });
  stream = {
    stop() {
      child.kill();
      if (activeStream === stream) {
        activeStream = undefined;
      }
    },
    done,
  };
  activeStream = stream;
  return stream;
}
