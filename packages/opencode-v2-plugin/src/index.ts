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

import { execFile, spawnSync } from "node:child_process";
import { existsSync } from "node:fs";
import { delimiter, dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import {
  indicatorFor,
  startEventStream,
  type EventStream,
  type Indicator,
  type StreamOptions,
} from "./events.ts";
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
  probeContractVersion(binary: string): string | Promise<string>;
  /** Receives every rendered indicator, when the host asked for them. */
  onIndicator?: (indicator: Indicator) => void;
  /** Starts the task event stream; defaults to the real follower. */
  startStream?: (options: StreamOptions) => EventStream;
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

/**
 * The GUI-subsystem sibling's file name for a platform. On Windows the
 * release builds antakarsa-mcp.exe with -H=windowsgui, so a host that
 * spawns it (ignoring windowsHide, as Bun hosts have been observed to)
 * allocates no console window and no paired conhost for it.
 */
export function mcpBinaryName(platform: string = process.platform): string {
  return platform === "win32" ? "antakarsa-mcp.exe" : "antakarsa-mcp";
}

/** Where a release drops the bundled GUI-subsystem binary in the plugin package. */
export function bundledMcpBinaryPath(packageRoot: string, platform: string, arch: string): string {
  const target = goPlatform(platform, arch);
  return join(packageRoot, "bin", `${target.os}-${target.arch}`, mcpBinaryName(platform));
}

/**
 * Finds the antakarsa-mcp sibling next to a resolved antakarsa binary
 * when one exists: beside a path binary (ANTAKARSA_BIN or bundled), or in
 * the PATH directory that holds a bare-name binary. For a bare name a
 * PATH directory only counts when it holds antakarsa[.exe] as well as
 * the sibling — the same directory the console binary would resolve
 * from — so an antakarsa-mcp dropped in an unrelated PATH dir next to
 * an unrelated (or no) antakarsa is never picked. Returns undefined
 * when there is no sibling, so resolveMcpBinary can fall back to the
 * console binary off Windows or fail closed on Windows.
 */
export function siblingMcpBinary(
  binary: string,
  env: NodeJS.ProcessEnv = process.env,
  platform: string = process.platform,
): string | undefined {
  const name = mcpBinaryName(platform);
  if (binary.includes("/") || binary.includes("\\")) {
    const sibling = join(dirname(binary), name);
    return existsSync(sibling) ? sibling : undefined;
  }
  const pathValue = env.PATH ?? env.Path ?? "";
  for (const dir of pathValue.split(delimiter)) {
    if (dir === "") {
      continue;
    }
    const sibling = join(dir, name);
    if (!existsSync(sibling)) {
      continue;
    }
    const hasConsoleBinary =
      existsSync(join(dir, "antakarsa.exe")) || existsSync(join(dir, "antakarsa"));
    if (hasConsoleBinary) {
      return sibling;
    }
  }
  return undefined;
}

// The PATH-dir sibling search above walks every PATH directory with
// existsSync, and one setup asks for it twice (locateBinary's PATH probe,
// then resolveMcpBinary). Cache the result per platform/PATH for the process
// lifetime so a repeated setup walks PATH at most once. A directory that
// changes while the process runs is not seen again, the same trade-off the
// probe cache below makes.
const siblingResults = new Map<string, string | undefined>();

function cachedSiblingMcpBinary(
  binary: string,
  env: NodeJS.ProcessEnv,
  platform: string,
): string | undefined {
  if (binary.includes("/") || binary.includes("\\")) {
    return siblingMcpBinary(binary, env, platform);
  }
  const cacheKey = `${platform}|${env.PATH ?? env.Path ?? ""}`;
  if (siblingResults.has(cacheKey)) {
    return siblingResults.get(cacheKey);
  }
  const sibling = siblingMcpBinary(binary, env, platform);
  siblingResults.set(cacheKey, sibling);
  return sibling;
}

/** The clear error a sibling-missing Windows install gets instead of a console spawn. */
function missingMcpSiblingError(binary: string): Error {
  return new Error(
    `antakarsa-mcp.exe sibling not found for ${binary}: on Windows the plugins require antakarsa-mcp.exe beside antakarsa (shipped by current releases) and never spawn the console binary. ` +
      "Reinstall/update Antakarsa, or point ANTAKARSA_BIN at an install containing the sibling.",
  );
}

/**
 * The binary to spawn for MCP, events, list-tasks and --version: the GUI
 * sibling when present. On Windows there is no fallback to the console
 * binary — a missing sibling throws, because spawning the console binary
 * flashes a window on hosts that ignore windowsHide. Off Windows the
 * console binary itself is spawned, as before.
 */
export function resolveMcpBinary(
  binary: string,
  env: NodeJS.ProcessEnv = process.env,
  platform: string = process.platform,
): string {
  const sibling = cachedSiblingMcpBinary(binary, env, platform);
  if (sibling !== undefined) {
    return sibling;
  }
  if (platform === "win32") {
    throw missingMcpSiblingError(binary);
  }
  return binary;
}

function packageRoot(): string {
  return dirname(dirname(fileURLToPath(import.meta.url)));
}

// PATH probe results, cached for the process lifetime per platform/PATH:
// setup re-runs must not re-spawn `--version` just to rediscover a binary
// that was already on PATH (or already not). ANTAKARSA_BIN and the bundled
// path are rechecked on every call and never reach this cache. On Windows
// the probe never spawns the bare console `antakarsa`: it probes the GUI
// sibling found by a PATH-dir existsSync search, and when only the console
// exe is on PATH it reports presence by existsSync alone, so locateBinary
// still returns the bare name and resolveMcpBinary then throws the
// sibling-missing error.
const pathProbeResults = new Map<string, boolean>();

function consoleBinaryOnPath(env: NodeJS.ProcessEnv): boolean {
  const pathValue = env.PATH ?? env.Path ?? "";
  return pathValue
    .split(delimiter)
    .some(
      (dir) =>
        dir !== "" &&
        (existsSync(join(dir, "antakarsa.exe")) || existsSync(join(dir, "antakarsa"))),
    );
}

function pathProbeCached(env: NodeJS.ProcessEnv, platform: string): boolean {
  const cacheKey = `${platform}|${env.PATH ?? env.Path ?? ""}`;
  const cached = pathProbeResults.get(cacheKey);
  if (cached !== undefined) {
    return cached;
  }
  let result: boolean;
  if (platform === "win32") {
    const sibling = cachedSiblingMcpBinary("antakarsa", env, platform);
    result =
      sibling !== undefined
        ? spawnSync(sibling, ["--version", "--json"], { encoding: "utf8", windowsHide: true }).status === 0
        : consoleBinaryOnPath(env);
  } else {
    const probe = spawnSync("antakarsa", ["--version", "--json"], { encoding: "utf8", windowsHide: true });
    result = probe.status === 0;
  }
  pathProbeResults.set(cacheKey, result);
  return result;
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
  if (pathProbeCached(env, platform) === true) {
    return "antakarsa";
  }
  throw new Error(
    "antakarsa binary not found: set ANTAKARSA_BIN, install the bundled package, or put antakarsa on PATH.",
  );
}

/**
 * Probes the binary for its contract version without blocking the host's
 * event loop: the host may run this on its startup path.
 */
export function probeContractVersion(binary: string): Promise<string> {
  return new Promise((resolve, reject) => {
    execFile(
      binary,
      ["--version", "--json"],
      { encoding: "utf8", windowsHide: true },
      (error, stdout, stderr) => {
        if (error !== null) {
          reject(new Error(`antakarsa --version failed for ${binary}: ${stderr || error}`));
          return;
        }
        let parsed: unknown;
        try {
          parsed = JSON.parse(stdout);
        } catch {
          reject(new Error(`antakarsa --version did not print JSON: ${stdout}`));
          return;
        }
        const version = (parsed as { contract_version?: unknown }).contract_version;
        if (typeof version !== "string" || version === "") {
          reject(new Error("antakarsa --version did not report a contract_version"));
          return;
        }
        resolve(version);
      },
    );
  });
}

// Successful probe results, module-level and keyed by the probe function
// itself: the default probe is one stable function, so repeated setup()
// calls in this process reuse its result instead of re-spawning
// `--version` every time. Tests inject a fresh probe function per plugin,
// so their expectations are never served a stale entry from another test.
// A probe that throws or rejects is not cached: a later setup may retry it.
const probeResults = new WeakMap<
  (binary: string) => string | Promise<string>,
  Map<string, string>
>();

/** Runs a contract probe, serving repeated probes of one binary from the module cache. */
export async function cachedProbeContractVersion(
  probe: (binary: string) => string | Promise<string>,
  binary: string,
): Promise<string> {
  let byBinary = probeResults.get(probe);
  if (byBinary === undefined) {
    byBinary = new Map<string, string>();
    probeResults.set(probe, byBinary);
  }
  const cached = byBinary.get(binary);
  if (cached !== undefined) {
    return cached;
  }
  const version = await probe(binary);
  byBinary.set(binary, version);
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
// Registrations already made in this process, keyed by the host's mcp
// object: setup() re-runs (host reloads) must not re-register and reload
// the same server again — observed live, five identical `mcp` children in
// 26s from one host. The entry records which binary was registered so a
// setup pointing at a different binary still re-registers.
const sharedRegistrations = new WeakMap<object, { readonly binary: string; readonly registration: Registration }>();

export function createPlugin(deps: Dependencies = { probeContractVersion }): Plugin {
  return {
    id: PLUGIN_ID,
    async setup(context) {
      const options = readOptions(context.options);
      checkHostVersion(context.app.version);

      const binary = options.binary ?? locateBinary();
      // Spawn the GUI-subsystem sibling for MCP, events, list-tasks and
      // the version probe. On Windows resolveMcpBinary throws instead of
      // falling back when no sibling can be resolved.
      const mcpBinary = resolveMcpBinary(binary);
      checkContractVersion(await cachedProbeContractVersion(deps.probeContractVersion, mcpBinary));

      const existing = sharedRegistrations.get(context.mcp);
      let registration: Registration;
      let ownsRegistration = false;
      if (existing !== undefined && existing.binary === mcpBinary) {
        registration = existing.registration;
      } else {
        registration = await context.mcp.transform((editor) => {
          editor.set(MCP_SERVER_NAME, { type: "local", command: [mcpBinary, "mcp"] });
        });
        await context.mcp.reload();
        sharedRegistrations.set(context.mcp, { binary: mcpBinary, registration });
        ownsRegistration = true;
      }

      let stream: EventStream | undefined;
      const repoRoot = options.repoRoot ?? context.location?.directory;
      const onIndicator = deps.onIndicator;
      // Without an indicator sink every event would be discarded, so the
      // follower child is only started when the host actually consumes one.
      // (The TUI runs its own follower in its own process.)
      if (options.followEvents !== false && repoRoot !== undefined && onIndicator !== undefined) {
        stream = (deps.startStream ?? startEventStream)({
          binary: mcpBinary,
          repoRoot,
          fromEnd: true,
          onEvent: (event) => {
            const indicator = indicatorFor(event);
            if (indicator !== undefined) {
              onIndicator(indicator);
            }
          },
        });
      }

      return async () => {
        stream?.stop();
        if (!ownsRegistration) {
          // A repeated setup shares the first setup's registration; its
          // cleanup must not dispose the registration the other setups
          // still rely on. The owning setup disposes it (below).
          return;
        }
        if (sharedRegistrations.get(context.mcp)?.registration === registration) {
          sharedRegistrations.delete(context.mcp);
        }
        await registration.dispose();
        await context.mcp.reload();
      };
    },
  };
}

export default createPlugin();
export * from "./events.ts";
