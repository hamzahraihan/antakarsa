import { spawnSync } from "node:child_process";
import { existsSync } from "node:fs";
import { delimiter, dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { mapWorktreePath } from "./binding.ts";
import { checkContractVersion } from "./version.ts";

export * from "./events.ts";

export interface McpServerConfig {
  readonly command: string;
  readonly args: readonly string[];
}

export interface HostApi {
  readonly mcp: {
    register(name: string, config: McpServerConfig): void;
  };
  readonly hooks: {
    mapPath(mapper: (inputPath: string) => string): void;
  };
}

export interface PluginOptions {
  readonly repoRoot: string;
  readonly worktreePath: string;
  readonly contractVersion: string;
}

export type Plugin = (host: HostApi) => void;

/** What the shim needs from outside; tests replace it. */
export interface Dependencies {
  /** Reads the binary's reported contract version. */
  probeContractVersion(binary: string): string;
}

// bundledBinaryPath maps a Node platform/arch pair onto the Go layout that
// release.mjs writes and doctor.locateBinary reads: bin/<goos>-<goarch>/.
// process.platform says win32 where Go says windows, and x64 where it says
// amd64, so the names are translated rather than passed through.
export function bundledBinaryPath(packageRoot: string, platform: string, arch: string): string {
  const goos = platform === "win32" ? "windows" : platform;
  const goarch = arch === "x64" ? "amd64" : arch;
  const executable = goos === "windows" ? "antakarsa.exe" : "antakarsa";
  return join(packageRoot, "bin", `${goos}-${goarch}`, executable);
}

/**
 * The GUI-subsystem sibling's file name for a platform. On Windows the
 * release builds antakarsa-mcp.exe with -H=windowsgui, so a host that
 * spawns it (ignoring windowsHide) allocates no console window for it.
 */
export function mcpBinaryName(platform: string = process.platform): string {
  return platform === "win32" ? "antakarsa-mcp.exe" : "antakarsa-mcp";
}

/** Where a release drops the bundled GUI-subsystem binary in the plugin package. */
export function bundledMcpBinaryPath(packageRoot: string, platform: string, arch: string): string {
  const goos = platform === "win32" ? "windows" : platform;
  const goarch = arch === "x64" ? "amd64" : arch;
  return join(packageRoot, "bin", `${goos}-${goarch}`, mcpBinaryName(platform));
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
// existsSync, and one plugin invocation asks for it twice (locateBinary's
// PATH probe, then resolveMcpBinary). Cache the result per platform/PATH for
// the process lifetime so a repeated invocation walks PATH at most once. A
// directory that changes while the process runs is not seen again, the same
// trade-off the probe caches below make.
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
 * The binary to spawn for MCP: the GUI sibling when present. On Windows
 * there is no fallback to the console binary — a missing sibling throws,
 * because spawning the console binary flashes a window on hosts that
 * ignore windowsHide. Off Windows the console binary itself is used, as
 * before.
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

function bundledBinary(platform: string = process.platform, arch: string = process.arch): string {
  const packageRoot = dirname(dirname(fileURLToPath(import.meta.url)));
  return bundledBinaryPath(packageRoot, platform, arch);
}

// PATH probe results, cached for the process lifetime per platform/PATH so
// repeated plugin invocations do not re-spawn `--version` to rediscover it.
// On Windows the probe never spawns the bare console `antakarsa`: it probes
// the GUI sibling found by a PATH-dir existsSync search, and when only the
// console exe is on PATH it reports presence by existsSync alone, so
// locateBinary still returns the bare name and resolveMcpBinary then throws
// the sibling-missing error.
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

function isOnPath(env: NodeJS.ProcessEnv = process.env, platform: string = process.platform): boolean {
  const cacheKey = `${platform}|${env.PATH ?? env.Path ?? ""}`;
  const cached = pathProbeResults.get(cacheKey);
  if (cached !== undefined) {
    return cached;
  }
  let result: boolean;
  if (platform === "win32") {
    const sibling = cachedSiblingMcpBinary("antakarsa", env, platform);
    if (sibling !== undefined) {
      const probe = spawnSync(sibling, ["--version", "--json"], { encoding: "utf8", windowsHide: true });
      result = probe.error === undefined && probe.status === 0;
    } else {
      result = consoleBinaryOnPath(env);
    }
  } else {
    const probe = spawnSync("antakarsa", ["--version", "--json"], { encoding: "utf8", windowsHide: true });
    result = probe.error === undefined && probe.status === 0;
  }
  pathProbeResults.set(cacheKey, result);
  return result;
}

export function locateBinary(
  env: NodeJS.ProcessEnv = process.env,
  platform: string = process.platform,
  arch: string = process.arch,
): string {
  const fromEnv = env["ANTAKARSA_BIN"];
  if (fromEnv !== undefined && fromEnv !== "") {
    return fromEnv;
  }
  const bundled = bundledBinary(platform, arch);
  if (existsSync(bundled)) {
    return bundled;
  }
  if (isOnPath(env, platform)) {
    return "antakarsa";
  }
  throw new Error("antakarsa binary not found: set ANTAKARSA_BIN or install the bundled package");
}

/** Probes the binary for its contract version. */
export function probeContractVersion(binary: string): string {
  const result = spawnSync(binary, ["--version", "--json"], { encoding: "utf8", windowsHide: true });
  if (result.error !== undefined || result.status !== 0) {
    throw new Error(
      `antakarsa --version failed for ${binary}: ${result.stderr || result.error || `exit status ${result.status}`}`,
    );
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

// Successful probe results, module-level and keyed by the probe function
// itself: the default probe is one stable function, so repeated plugin
// invocations in this process reuse its result instead of re-spawning
// `--version` every time. Tests inject a fresh probe function per plugin, so
// their expectations are never served a stale entry from another test. A
// probe that throws is not cached: a later invocation may retry it.
const probeResults = new WeakMap<(binary: string) => string, Map<string, string>>();

/** Runs a contract probe, serving repeated probes of one binary from the module cache. */
export function cachedProbeContractVersion(
  probe: (binary: string) => string,
  binary: string,
): string {
  let byBinary = probeResults.get(probe);
  if (byBinary === undefined) {
    byBinary = new Map<string, string>();
    probeResults.set(probe, byBinary);
  }
  const cached = byBinary.get(binary);
  if (cached !== undefined) {
    return cached;
  }
  const version = probe(binary);
  byBinary.set(binary, version);
  return version;
}

// Binaries already registered with each host's mcp object in this
// process. A host that re-invokes the plugin must not accumulate
// duplicate MCP registrations (observed live on the OpenCode host:
// repeated identical `mcp` children): only the first invocation per
// host registers, and a later one pointing at a different binary does.
const registeredBinaries = new WeakMap<object, string>();

export function createPlugin(
  options: PluginOptions,
  deps: Dependencies = { probeContractVersion },
): Plugin {
  return (host) => {
    checkContractVersion(options.contractVersion);
    const binary = resolveMcpBinary(locateBinary());
    // Probe the resolved binary itself; the caller-supplied
    // contractVersion above is not trusted on its own. A failed probe
    // or a version the binary reports that this shim does not support
    // fails here, before anything is registered.
    checkContractVersion(cachedProbeContractVersion(deps.probeContractVersion, binary));
    if (registeredBinaries.get(host.mcp) !== binary) {
      host.mcp.register("antakarsa", { command: binary, args: ["mcp"] });
      registeredBinaries.set(host.mcp, binary);
    }
    host.hooks.mapPath((inputPath) =>
      mapWorktreePath(options.repoRoot, options.worktreePath, inputPath),
    );
  };
}

export default createPlugin;
