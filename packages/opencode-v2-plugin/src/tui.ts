// The OpenCode v2 TUI part of the Antakarsa plugin.
//
// It renders task status the same way the server part reports it: it follows
// `antakarsa events --json --follow`, turns each lifecycle record into a
// toast, and keeps the latest one in a sidebar entry. It decides nothing about
// the tasks themselves and renders no JSX, so the package keeps no runtime
// dependency and needs no OpenTUI peers: a slot render may return a string,
// and the host's own storage store makes that string reactive.
//
// The TUI is a separate process from the server, so this part spawns its own
// stream instead of borrowing the server part's.

import { indicatorFor, startEventStream, type EventStream, type Indicator } from "./events.ts";
import {
  locateBinary,
  probeContractVersion,
  readOptions,
  type AntakarsaOptions,
} from "./index.ts";
import { checkContractVersion, checkHostVersion } from "./version.ts";

/** The subset of the TUI toast API this part uses. */
export interface ToastOptions {
  readonly title?: string;
  readonly message: string;
  readonly variant?: "info" | "success" | "warning" | "error";
  readonly duration?: number;
}

/** The subset of the v2 slot API this part uses. */
export interface SlotClaim {
  readonly append: "sidebar.content";
  readonly render: (input: { readonly sessionID: string }) => string | null;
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

/** The subset of the v2 TUI-plugin context this part uses. */
export interface TuiContext {
  readonly app: { readonly version: string };
  readonly location?: { readonly directory: string };
  readonly options: Readonly<Record<string, unknown>>;
  readonly storage: TuiStorage;
  readonly ui: {
    readonly toast: { show(options: ToastOptions): void };
    readonly slot: (claim: SlotClaim) => () => void;
  };
}

/** What the sidebar entry shows: the latest task indicator, if any. */
export interface IndicatorState {
  text: string;
}

const STATE_KEY = "antakarsa";

export interface TuiPlugin {
  readonly id: string;
  readonly setup: (context: TuiContext) => Promise<(() => void) | void> | (() => void) | void;
}

/** What the TUI part needs from outside; tests replace it. */
export interface TuiDependencies {
  /** Reads the binary's reported contract version. */
  probeContractVersion(binary: string): string;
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
    setup(context) {
      const options: AntakarsaOptions = readOptions(context.options);
      checkHostVersion(context.app.version);

      const binary = options.binary ?? locateBinary();
      checkContractVersion(deps.probeContractVersion(binary));

      const [state, setState] = context.storage.memory<IndicatorState>(STATE_KEY, {
        initial: { text: "" },
      });
      const release = context.ui.slot({
        append: "sidebar.content",
        render: () => (state.text === "" ? null : `Antakarsa: ${state.text}`),
      });

      let stream: EventStream | undefined;
      const repoRoot = options.repoRoot ?? context.location?.directory;
      if (options.followEvents !== false && repoRoot !== undefined) {
        stream = deps.startStream({
          binary,
          repoRoot,
          fromEnd: true,
          onEvent: (event) => {
            const indicator = indicatorFor(event);
            if (indicator !== undefined) {
              setState((draft) => {
                draft.text = indicator.text;
              });
              context.ui.toast.show(toastFor(indicator));
            }
          },
        });
      }

      return () => {
        release();
        stream?.stop();
      };
    },
  };
}

export default createTuiPlugin({ probeContractVersion, startStream: startEventStream });
