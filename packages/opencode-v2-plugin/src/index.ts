// The OpenCode v2 server plugin for Antakarsa.
//
// It does three things, and decides nothing: it refuses to run on a host that
// is not v2 or against a binary whose contract version does not match, it
// registers the `antakarsa` MCP server in memory, and (when a repo directory is
// known) it follows the task event stream and hands each lifecycle record to a
// callback. The host renders whatever it likes from those records.
//
// v2 exposes `Plugin.define` as a type helper; a plugin is a plain object with
// `id` and `setup`. The structural types below are the subset of the documented
// context this shim uses, so the package needs no runtime dependency.

import { spawnSync } from "node:child_process";
import { existsSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { indicatorFor, startEventStream, type EventStream, type Indicator } from "./events.ts";
import { checkContractVersion, checkHostVersion } from "./version.ts";

/** Options a host may set in its plugin entry. Unknown values are refused. */
export interface AntakarsaOptions {
  readonly binary?: string;
  readonly repoRoot?: string;
  readonly followEvents?: boolean;
}

/** The editor v2 hands a plugin inside `mcp.transform`. */
export interface McpEditor {
  set(name: string, config: { readonly type: "local"; readonly command: readonly string[] }): void;
}

export interface Registration {
  dispose(): Promise<void>;
}

/** The subset of the v2 server-plugin context this shim uses. */
export interface ServerContext {
  readonly app: { readonly version: string };
  readonly location?: { readonly directory: string };
  readonly options: Readonly<Record<string, unknown>>;
  readonly mcp: {
    transform(edit: (editor: McpEditor) => void): Promise<Registration>;
    reload(): Promise<void>;
  };
}

export interface Plugin {
  readonly id: string;
  readonly setup: (context: ServerContext) => Promise<(() => Promise<void>) | void>;
}

/** What the shim needs from outside; tests replace it. */
export interface Dependencies {
  /** Reads the binary's reported contract version. */
  probeContractVersion(binary: string): string;
  /** Receives every rendered indicator, when the host asked for them. */
  onIndicator?: (indicator: Indicator) => void;
}

export const PLUGIN_ID = "antakarsa";
export const MCP_SERVER_NAME = "antakarsa";

/** Maps Node's platform names onto the Go ones used by the bundled layout. */
export function goPlatform(platform: string, arch: string): { os: string; arch: string } {
  const os = platform === "win32" ? "windows" : platform;
  const cpu = arch === "x64" ? "amd64" : arch;
  return { os, arch: cpu };
}

/** Where a release drops the bundled binary inside the plugin package. */
export function bundledBinaryPath(packageRoot: string, platform: string, arch: string): string {
  const target = goPlatform(platform, arch);
  const name = target.os === "windows" ? "antakarsa.exe" : "antakarsa";
  return join(packageRoot, "bin", `${target.os}-${target.arch}`, name);
}

function packageRoot(): string {
  return dirname(dirname(fileURLToPath(import.meta.url)));
}

/**
 * Finds the binary: ANTAKARSA_BIN, then the bundled copy for this platform,
 * then PATH. A missing binary throws rather than registering a broken server.
 */
export function locateBinary(
  env: NodeJS.ProcessEnv = process.env,
  platform: string = process.platform,
  arch: string = process.arch,
): string {
  const override = env.ANTAKARSA_BIN?.trim();
  if (override) {
    return override;
  }
  const bundled = bundledBinaryPath(packageRoot(), platform, arch);
  if (existsSync(bundled)) {
    return bundled;
  }
  const probe = spawnSync("antakarsa", ["--version", "--json"], { encoding: "utf8" });
  if (probe.status === 0) {
    return "antakarsa";
  }
  throw new Error(
    "antakarsa binary not found: set ANTAKARSA_BIN, install the bundled package, or put antakarsa on PATH.",
  );
}

/** Probes the binary for its contract version. */
export function probeContractVersion(binary: string): string {
  const result = spawnSync(binary, ["--version", "--json"], { encoding: "utf8", windowsHide: true });
  if (result.status !== 0) {
    throw new Error(`antakarsa --version failed for ${binary}: ${result.stderr || result.error}`);
  }
  let parsed: unknown;
  try {
    parsed = JSON.parse(result.stdout);
  } catch {
    throw new Error(`antakarsa --version did not print JSON: ${result.stdout}`);
  }
  const version = (parsed as { contract_version?: unknown }).contract_version;
  if (typeof version !== "string" || version === "") {
    throw new Error("antakarsa --version did not report a contract_version");
  }
  return version;
}

/** Reads the plugin options the host wrote, refusing anything malformed. */
export function readOptions(raw: Readonly<Record<string, unknown>>): AntakarsaOptions {
  const options: { binary?: string; repoRoot?: string; followEvents?: boolean } = {};
  for (const [key, value] of Object.entries(raw)) {
    switch (key) {
      case "binary":
      case "repoRoot":
        if (typeof value !== "string" || value.trim() === "") {
          throw new Error(`antakarsa plugin option ${key} must be a non-empty string`);
        }
        options[key] = value;
        break;
      case "followEvents":
        if (typeof value !== "boolean") {
          throw new Error("antakarsa plugin option followEvents must be a boolean");
        }
        options.followEvents = value;
        break;
      default:
        throw new Error(`unknown antakarsa plugin option ${key}`);
    }
  }
  return options;
}

/**
 * Builds the plugin. `createPlugin` exists so a test can replace the version
 * probe and the indicator sink; the default export is the real plugin.
 */
export function createPlugin(deps: Dependencies = { probeContractVersion }): Plugin {
  return {
    id: PLUGIN_ID,
    async setup(context) {
      const options = readOptions(context.options);
      checkHostVersion(context.app.version);

      const binary = options.binary ?? locateBinary();
      checkContractVersion(deps.probeContractVersion(binary));

      const registration = await context.mcp.transform((editor) => {
        editor.set(MCP_SERVER_NAME, { type: "local", command: [binary, "mcp"] });
      });
      await context.mcp.reload();

      let stream: EventStream | undefined;
      const repoRoot = options.repoRoot ?? context.location?.directory;
      if (options.followEvents !== false && repoRoot !== undefined) {
        stream = startEventStream({
          binary,
          repoRoot,
          fromEnd: true,
          onEvent: (event) => {
            const indicator = indicatorFor(event);
            if (indicator !== undefined) {
              deps.onIndicator?.(indicator);
            }
          },
        });
      }

      return async () => {
        stream?.stop();
        await registration.dispose();
        await context.mcp.reload();
      };
    },
  };
}

export default createPlugin();
export * from "./events.ts";
