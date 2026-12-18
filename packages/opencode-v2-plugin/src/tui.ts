// The OpenCode v2 TUI part of the Antakarsa plugin.
//
// It renders task status the same way the server part reports it: it follows
// `antakarsa events --json --follow`, turns each lifecycle record into a
// toast, and keeps a one-line task summary in a sidebar entry. The
// `/antakarsa-tasks` command opens the full list (from `antakarsa list-tasks
// --json`) in a read-only picker. It decides nothing about the tasks
// themselves. The sidebar entry is a <text> element built with
// `@opentui/solid` — the one runtime dependency the host plugin API requires,
// because the host rejects a slot render that returns bare text (observed in
// a real TUI on 2026-12-10: "crashed in slot sidebar.content: rendered bare
// text; wrap it in <text>"). That package is imported lazily, only when the
// TUI starts and no element factory was injected: its dependency tree
// (Babel, solid-js, @opentui/core and its native FFI packages) is far too
// large to load on every import of this module. The host's own storage store
// makes the entry reactive.
//
// The TUI is a separate process from the server, so this part spawns its own
// stream instead of borrowing the server part's.
import { indicatorFor, startEventStream, type EventStream, type Indicator } from "./events.ts";
import {
  cachedProbeContractVersion,
  locateBinary,
  probeContractVersion,
  readOptions,
  resolveMcpBinary,
  type AntakarsaOptions,
} from "./index.ts";
import {
  detailFor,
  dialogOptionsFor,
  displayTasks,
  spawnTaskList,
  summaryFor,
  type TaskRow,
} from "./tasks.ts";
import { checkContractVersion, checkHostVersion } from "./version.ts";

/** The subset of the TUI toast API this part uses. */
export interface ToastOptions {
  readonly title?: string;
  readonly message: string;
  readonly variant?: "info" | "success" | "warning" | "error";
  readonly duration?: number;
}

/**
 * The subset of the v2 slot API this part uses. The render must return null
 * or a host element (see `createTextElement`): a bare string crashes the
 * slot in the real host.
 */
export interface SlotClaim {
  readonly append: "sidebar.content";
  readonly render: (input: { readonly sessionID: string }) => unknown;
}

/**
 * The subset of the v2 storage API this part uses. `memory` returns a reactive
 * store, so a slot render that reads it updates when the plugin writes to it.
 */
export interface TuiStorage {
  memory<Value extends object>(
    key: string,
    options: { readonly initial: Value },
  ): readonly [Value, (mutation: (draft: Value) => void) => void];
}

/** The subset of the v2 select-dialog API this part uses. */
export interface DialogApi {
  select(options: {
    readonly title: string;
    readonly options: readonly { title: string; description?: string; value: string }[];
  }): Promise<string | undefined>;
}

/** One command a keymap layer registers (palette and/or slash, no keybind). */
export interface KeymapCommand {
  readonly id: string;
  readonly title: string;
  readonly group?: string;
  readonly palette?: boolean;
  readonly slash?: { readonly name: string; readonly aliases?: readonly string[] };
  readonly run: (input?: string) => unknown;
}

/** The subset of the v2 keymap API this part uses. */
export interface KeymapApi {
  layer(factory: () => {
    readonly mode?: string;
    readonly commands: readonly KeymapCommand[];
  }): (() => void) | void;
}

/** The subset of the v2 TUI-plugin context this part uses. */
export interface TuiContext {
  readonly app: { readonly version: string };
  readonly location?: { readonly directory: string };
  readonly options: Readonly<Record<string, unknown>>;
  readonly storage: TuiStorage;
  readonly keymap?: KeymapApi;
  readonly ui: {
    readonly toast: { show(options: ToastOptions): void };
    readonly slot: (claim: SlotClaim) => () => void;
    readonly dialog?: DialogApi;
  };
}

/**
 * What the sidebar entry shows: the one-line task summary ("" hides it).
 * The shape replaced a latest-indicator text; memory storage is discarded
 * when the TUI exits, and a stale shape reads as "" via the `?? ""` guard.
 */
export interface SidebarState {
  summary: string;
}

const STATE_KEY = "antakarsa";

export interface TuiPlugin {
  readonly id: string;
  readonly setup: (context: TuiContext) => Promise<(() => void) | void> | (() => void) | void;
}

/** What the TUI part needs from outside; tests replace it. */
export interface TuiDependencies {
  /** Reads the binary's reported contract version. */
  probeContractVersion(binary: string): string | Promise<string>;
  /**
   * Builds the <text> element the sidebar slot render returns. When omitted,
   * `loadTextElement` provides it.
   */
  createTextElement?(content: string): unknown;
  /**
   * Loads the default text-element factory, called once during setup only
   * when `createTextElement` is omitted. Defaults to importing
   * `@opentui/solid` on demand.
   */
  loadTextElement?(): Promise<(content: string) => unknown>;
  /** Lists the repo's tasks by running the binary; rejects on failure. */
  listTasks(binary: string, repoRoot: string): Promise<TaskRow[]>;
  /** Starts the task event stream. */
  startStream(options: {
    readonly binary: string;
    readonly repoRoot: string;
    readonly fromEnd?: boolean;
    readonly onEvent: (event: Parameters<typeof indicatorFor>[0]) => void;
  }): EventStream;
}

export const TUI_ID = "antakarsa";

/** Maps a host-neutral indicator onto the toast variant the TUI shows. */
export function toastFor(indicator: Indicator): ToastOptions {
  return {
    title: "Antakarsa",
    message: indicator.text,
    variant: indicator.level === "info" ? "info" : "warning",
  };
}

/**
 * Builds the TUI part. `createTuiPlugin` exists so a test can replace the
 * version probe and the event stream; the default export is the real plugin.
 */
export function createTuiPlugin(deps: TuiDependencies): TuiPlugin {
  return {
    id: TUI_ID,
    async setup(context) {
      const options: AntakarsaOptions = readOptions(context.options);
      checkHostVersion(context.app.version);

      const binary = options.binary ?? locateBinary();
      // The GUI-subsystem sibling serves the probe, the event stream and
      // every list-tasks refresh below: spawning the console binary per
      // refresh flashes a window on hosts that ignore windowsHide.
      const mcpBinary = resolveMcpBinary(binary);
      checkContractVersion(await cachedProbeContractVersion(deps.probeContractVersion, mcpBinary));

      const [state, setState] = context.storage.memory<SidebarState>(STATE_KEY, {
        initial: { summary: "" },
      });
      // Resolved once, before the slot is claimed, so the render stays
      // synchronous. The default factory imports @opentui/solid here (TUI
      // start), never at module load; an injected factory skips the import.
      const createTextElement =
        deps.createTextElement ?? (await (deps.loadTextElement ?? loadOpentuiTextElement)());
      const release = context.ui.slot({
        append: "sidebar.content",
        render: () => {
          const summary = state.summary ?? "";
          return summary === "" ? null : createTextElement(summary);
        },
      });

      const repoRoot = options.repoRoot ?? context.location?.directory;

      // The sidebar summary is fed only by the binary's list, refreshed on
      // load, on open of the picker, and (debounced) on lifecycle events.
      // Events are too thin to build rows from, and they start at the end,
      // so a fresh TUI has no history to reconstruct from. No polling.
      let disposed = false;
      let generation = 0;
      let refreshTimer: ReturnType<typeof setTimeout> | undefined;
      // At most one list-tasks child runs at a time. A refresh requested
      // while one is running is coalesced into a single trailing refresh, so
      // a burst of lifecycle events cannot pile up uncancelled processes;
      // the last event's state is what the trailing refresh reads.
      let refreshRunning = false;
      let refreshPending = false;
      const refreshSummary = (): void => {
        if (repoRoot === undefined || disposed) {
          return;
        }
        if (refreshRunning) {
          refreshPending = true;
          return;
        }
        refreshRunning = true;
        const gen = ++generation;
        let pending: Promise<TaskRow[]>;
        try {
          pending = deps.listTasks(mcpBinary, repoRoot);
        } catch {
          refreshRunning = false;
          return;
        }
        const settle = (): void => {
          refreshRunning = false;
          if (refreshPending && !disposed) {
            refreshPending = false;
            refreshSummary();
          }
        };
        pending.then(
          (tasks) => {
            if (!disposed && gen === generation) {
              setState((draft) => {
                draft.summary = summaryFor(tasks);
              });
            }
            settle();
          },
          () => {
            // Degrade silently: the sidebar keeps its last summary.
            settle();
          },
        );
      };
      const scheduleRefresh = (): void => {
        if (refreshTimer !== undefined) {
          clearTimeout(refreshTimer);
        }
        refreshTimer = setTimeout(refreshSummary, 200);
        refreshTimer.unref?.();
      };
      refreshSummary();

      // The picker: fresh list on open, read-only. Selecting a row only
      // toasts its detail — no navigation, merge or kill from the TUI;
      // workspace modes are the core's decision, not the shim's.
      const dialog = context.ui.dialog;
      const openTasks = async (): Promise<void> => {
        if (dialog === undefined) {
          return;
        }
        if (repoRoot === undefined) {
          context.ui.toast.show({
            title: "Antakarsa",
            message: "No repository location for this session.",
            variant: "info",
          });
          return;
        }
        let tasks: TaskRow[];
        try {
          tasks = await deps.listTasks(mcpBinary, repoRoot);
        } catch {
          context.ui.toast.show({
            title: "Antakarsa",
            message: "Could not list tasks.",
            variant: "warning",
          });
          return;
        }
        setState((draft) => {
          draft.summary = summaryFor(tasks);
        });
        if (displayTasks(tasks).length === 0) {
          context.ui.toast.show({
            title: "Antakarsa",
            message: "No tasks yet.",
            variant: "info",
          });
          return;
        }
        const selected = await dialog.select({
          title: "Antakarsa tasks",
          options: dialogOptionsFor(tasks),
        });
        if (selected === undefined) {
          return;
        }
        const task = tasks.find((row) => row.taskId === selected);
        if (task !== undefined) {
          context.ui.toast.show({
            title: "Antakarsa",
            message: detailFor(task),
            variant: "info",
          });
        }
      };

      let releaseLayer: (() => void) | undefined;
      if (context.keymap !== undefined && dialog !== undefined) {
        const layer = context.keymap.layer(() => ({
          mode: "global",
          commands: [
            {
              id: "antakarsa.tasks",
              title: "Antakarsa: Tasks",
              group: "Antakarsa",
              palette: true,
              slash: { name: "antakarsa-tasks", aliases: ["ak-tasks"] },
              run: () => openTasks(),
            },
          ],
        }));
        releaseLayer = typeof layer === "function" ? layer : undefined;
      }

      let stream: EventStream | undefined;
      if (options.followEvents !== false && repoRoot !== undefined) {
        stream = deps.startStream({
          binary: mcpBinary,
          repoRoot,
          fromEnd: true,
          onEvent: (event) => {
            if (event.kind === "lifecycle") {
              scheduleRefresh();
            }
            const indicator = indicatorFor(event);
            if (indicator !== undefined) {
              context.ui.toast.show(toastFor(indicator));
            }
          },
        });
      }

      return () => {
        disposed = true;
        if (refreshTimer !== undefined) {
          clearTimeout(refreshTimer);
        }
        releaseLayer?.();
        release();
        stream?.stop();
      };
    },
  };
}

/**
 * Loads @opentui/solid and returns a factory for the <text> element the host
 * slot expects. The import is dynamic so merely importing this module (the
 * plugin loader, the tests, the server path) never loads the package's large
 * dependency tree; only a TUI that starts without an injected factory does.
 */
async function loadOpentuiTextElement(): Promise<(content: string) => unknown> {
  const { createElement, insert } = await import("@opentui/solid");
  return (content: string): unknown => {
    const element: unknown = createElement("text");
    insert(element, content);
    return element;
  };
}

export default createTuiPlugin({
  probeContractVersion,
  listTasks: (binary, repoRoot) => spawnTaskList({ binary, repoRoot }),
  startStream: startEventStream,
});
