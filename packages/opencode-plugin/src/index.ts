import { spawnSync } from "node:child_process";
import { existsSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { mapWorktreePath } from "./binding.ts";
import { checkContractVersion, checkHostVersion } from "./version.ts";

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
  readonly hostVersion?: string;
}

export type Plugin = (host: HostApi) => void;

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

function bundledBinary(): string {
  const packageRoot = dirname(dirname(fileURLToPath(import.meta.url)));
  return bundledBinaryPath(packageRoot, process.platform, process.arch);
}

function isOnPath(): boolean {
  const result = spawnSync("antakarsa", ["--version", "--json"], { encoding: "utf8" });
  return result.error === undefined && result.status === 0;
}

export function locateBinary(): string {
  const fromEnv = process.env["ANTAKARSA_BIN"];
  if (fromEnv !== undefined && fromEnv !== "") {
    return fromEnv;
  }
  const bundled = bundledBinary();
  if (existsSync(bundled)) {
    return bundled;
  }
  if (isOnPath()) {
    return "antakarsa";
  }
  throw new Error("antakarsa binary not found: set ANTAKARSA_BIN or install the bundled package");
}

export function createPlugin(options: PluginOptions): Plugin {
  return (host) => {
    checkContractVersion(options.contractVersion);
    if (options.hostVersion !== undefined) {
      checkHostVersion(options.hostVersion);
    }
    const binary = locateBinary();
    host.mcp.register("antakarsa", { command: binary, args: ["mcp"] });
    host.hooks.mapPath((inputPath) =>
      mapWorktreePath(options.repoRoot, options.worktreePath, inputPath),
    );
  };
}

export default createPlugin;
