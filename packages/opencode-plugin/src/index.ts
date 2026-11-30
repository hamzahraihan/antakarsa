import { spawnSync } from "node:child_process";
import { existsSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { mapWorktreePath } from "./binding.ts";
import { checkContractVersion, checkHostVersion } from "./version.ts";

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

function bundledBinary(): string {
  const packageRoot = dirname(dirname(fileURLToPath(import.meta.url)));
  const executable = process.platform === "win32" ? "antakarsa.exe" : "antakarsa";
  return join(packageRoot, "bin", `${process.platform}-${process.arch}`, executable);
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
