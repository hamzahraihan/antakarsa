// Bundled-binary freshness: the OpenCode plugin falls back to
// packages/opencode-v2-plugin/bin/<os>-<arch>/antakarsa[.exe] when
// ANTAKARSA_BIN is unset and antakarsa is not on PATH, and accepts it on
// existence alone (index.ts bundledBinaryPath). A stale bundled copy —
// built before a contract bump — then fails plugin startup with a
// mismatch. Release builds produce this binary fresh, but a dev tree's
// copy is built ad hoc and nothing checked it. This step probes the
// bundled binary when present and fails when its contract version is not
// one the plugin supports, or when it is older than the newest non-test
// Go source under cmd/antakarsa or internal/ — the contract version
// cannot see changes that do not bump it (the procutil hide-window fix
// was one), so mtime is the only signal that such a rebuild is due.
// Absent bundled binary is a skip, so CI (which never builds one into
// the tree) is unaffected.
//
// When the bundled console binary exists, its antakarsa-mcp GUI sibling
// (the binary hosts actually spawn for MCP/events on Windows, where a
// console binary would allocate a window) is assessed the same way:
// contract probe plus mtime against cmd/antakarsa-mcp and internal/.

import { spawnSync } from "node:child_process";
import { existsSync, readFileSync, readdirSync, statSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

export const root = dirname(dirname(fileURLToPath(import.meta.url)));

const GOOS = { win32: "windows", darwin: "darwin", linux: "linux" };
const GOARCH = { x64: "amd64", arm64: "arm64" };

export function bundledBinaryPath(rootDir, platform = process.platform, arch = process.arch) {
  const goos = GOOS[platform] ?? platform;
  const goarch = GOARCH[arch] ?? arch;
  const name = goos === "windows" ? "antakarsa.exe" : "antakarsa";
  return join(rootDir, "packages", "opencode-v2-plugin", "bin", `${goos}-${goarch}`, name);
}

export function bundledMcpBinaryPath(rootDir, platform = process.platform, arch = process.arch) {
  const goos = GOOS[platform] ?? platform;
  const goarch = GOARCH[arch] ?? arch;
  const name = goos === "windows" ? "antakarsa-mcp.exe" : "antakarsa-mcp";
  return join(rootDir, "packages", "opencode-v2-plugin", "bin", `${goos}-${goarch}`, name);
}

// The exact rebuild command for a bundled binary. The GUI sibling is a
// Windows GUI-subsystem build (-H=windowsgui) when its path is a Windows
// one; a plain build on other platforms needs no ldflags.
function rebuildCommand(path, pkg) {
  const gui = path.endsWith(".exe") || path.includes("windows-");
  const ldflags = gui && pkg === "./cmd/antakarsa-mcp" ? ` -ldflags "-H=windowsgui"` : "";
  return `CGO_ENABLED=0 go build${ldflags} -o "${path}" ${pkg}`;
}

export function supportedContracts(versionTsText) {
  const match = versionTsText.match(/SUPPORTED_CONTRACT_VERSIONS\s*=\s*\[([^\]]*)\]/);
  if (!match) return [];
  return [...match[1].matchAll(/"([^"]+)"/g)].map((m) => m[1]);
}

// Newest mtime among non-test .go sources. Test files are excluded: they
// are never compiled into the binary, so editing one does not stale it.
export function newestGoMtimeMs(sources) {
  let newest = null;
  for (const source of sources ?? []) {
    if (!source.path.endsWith(".go") || source.path.endsWith("_test.go")) continue;
    if (typeof source.mtimeMs !== "number") continue;
    if (newest === null || source.mtimeMs > newest) newest = source.mtimeMs;
  }
  return newest;
}

// Pure assessment so the rules are testable without a real binary or any
// filesystem timing: callers pass the exe and newest-source mtimes in.
// Mtimes are optional; without them only the contract rules apply.
export function assessBundled({
  path,
  exists,
  contractVersion,
  supported,
  exeMtimeMs,
  newestSourceMtimeMs,
  mcpPath,
  mcpExists,
  mcpContractVersion,
  mcpExeMtimeMs,
  mcpNewestSourceMtimeMs,
}) {
  if (!exists) return [];
  const problems = assessOne({
    label: "bundled binary",
    path,
    contractVersion,
    supported,
    exeMtimeMs,
    newestSourceMtimeMs,
    pkg: "./cmd/antakarsa",
  });
  // The GUI sibling is assessed only when the caller names its path
  // (main() does whenever the bundled layout is present); callers that
  // pass no mcpPath keep the console-only assessment.
  if (mcpPath !== undefined) {
    if (!mcpExists) {
      problems.push(
        `bundled MCP binary at ${mcpPath} is missing beside the bundled binary, so hosts spawn the console binary instead. ` +
          `Rebuild it: ${rebuildCommand(mcpPath, "./cmd/antakarsa-mcp")}`,
      );
    } else {
      problems.push(
        ...assessOne({
          label: "bundled MCP binary",
          path: mcpPath,
          contractVersion: mcpContractVersion,
          supported,
          exeMtimeMs: mcpExeMtimeMs,
          newestSourceMtimeMs: mcpNewestSourceMtimeMs,
          pkg: "./cmd/antakarsa-mcp",
        }),
      );
    }
  }
  return problems;
}

function assessOne({ label, path, contractVersion, supported, exeMtimeMs, newestSourceMtimeMs, pkg }) {
  const problems = [];
  if (!contractVersion) {
    problems.push(`${label} at ${path} did not report a contract_version (--version --json)`);
  } else if (!supported.includes(contractVersion)) {
    problems.push(
      `${label} at ${path} reports contract ${contractVersion}; the plugin supports ${supported.join(", ")}. ` +
        `Rebuild it: ${rebuildCommand(path, pkg)}`,
    );
  }
  if (typeof exeMtimeMs === "number" && typeof newestSourceMtimeMs === "number" && exeMtimeMs < newestSourceMtimeMs) {
    const fmt = (ms) => {
      const date = new Date(ms);
      return Number.isNaN(date.getTime()) ? String(ms) : date.toISOString();
    };
    problems.push(
      `${label} at ${path} is older than its newest Go source (exe ${fmt(exeMtimeMs)} < source ${fmt(newestSourceMtimeMs)}), ` +
        `so it predates the current sources — the contract version alone cannot see this. ` +
        `Rebuild it: ${rebuildCommand(path, pkg)}`,
    );
  }
  return problems;
}

function goSourcesUnder(dir) {
  const found = [];
  let entries;
  try {
    entries = readdirSync(dir, { withFileTypes: true });
  } catch {
    return found;
  }
  for (const entry of entries) {
    const entryPath = join(dir, entry.name);
    if (entry.isDirectory()) found.push(...goSourcesUnder(entryPath));
    else if (entry.isFile() && entry.name.endsWith(".go")) found.push(entryPath);
  }
  return found;
}

function probeContractVersion(binaryPath) {
  const probe = spawnSync(binaryPath, ["--version", "--json"], { encoding: "utf8", windowsHide: true });
  if (probe.error || probe.status !== 0) {
    return "";
  }
  try {
    return JSON.parse(probe.stdout).contract_version ?? "";
  } catch {
    return "";
  }
}

function main() {
  const path = bundledBinaryPath(root);
  if (!existsSync(path)) {
    console.log(`SKIP bundled binary contract (none at packages/opencode-v2-plugin/bin for this platform)`);
    return;
  }
  const versionTs = readFileSync(join(root, "packages", "opencode-v2-plugin", "src", "version.ts"), "utf8");
  const supported = supportedContracts(versionTs);
  const contractVersion = probeContractVersion(path);
  const exeMtimeMs = statSync(path).mtimeMs;
  const withMtimes = (dirs) =>
    dirs.flatMap((dir) => goSourcesUnder(join(root, ...dir))).map((sourcePath) => ({
      path: sourcePath,
      mtimeMs: statSync(sourcePath).mtimeMs,
    }));
  const internalSources = withMtimes([["internal"]]);
  const sources = [...withMtimes([["cmd", "antakarsa"]]), ...internalSources];
  const mcpSources = [...withMtimes([["cmd", "antakarsa-mcp"]]), ...internalSources];

  const mcpPath = bundledMcpBinaryPath(root);
  const mcpExists = existsSync(mcpPath);
  const mcpContractVersion = mcpExists ? probeContractVersion(mcpPath) : "";
  const mcpExeMtimeMs = mcpExists ? statSync(mcpPath).mtimeMs : undefined;

  const problems = assessBundled({
    path,
    exists: true,
    contractVersion,
    supported,
    exeMtimeMs,
    newestSourceMtimeMs: newestGoMtimeMs(sources),
    mcpPath,
    mcpExists,
    mcpContractVersion,
    mcpExeMtimeMs,
    mcpNewestSourceMtimeMs: newestGoMtimeMs(mcpSources),
  });
  if (problems.length > 0) {
    for (const p of problems) console.error(`FAIL bundled binary contract: ${p}`);
    process.exit(1);
  }
  console.log(
    mcpExists
      ? `PASS bundled binary contract (${contractVersion}, mcp ${mcpContractVersion})`
      : `PASS bundled binary contract (${contractVersion})`,
  );
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  main();
}
