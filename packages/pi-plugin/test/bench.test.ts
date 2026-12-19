// Performance benchmarks for the Pi shim. Not a CI gate yet: the numbers are
// logged as diagnostics and the assertions cover the coarse bounds a
// regression would blow through (PATH walks, probe count). Run with
// `npm run bench`.
import assert from "node:assert/strict";
import fs, { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { syncBuiltinESMExports } from "node:module";
import { tmpdir } from "node:os";
import { delimiter, join } from "node:path";
import { test } from "node:test";
import {
  createPlugin,
  mcpBinaryName,
  type HostApi,
  type McpServerConfig,
} from "../src/index.ts";

interface Registration {
  readonly name: string;
  readonly config: McpServerConfig;
}

interface CapturedHost {
  readonly host: HostApi;
  readonly registrations: Registration[];
}

function fakeHost(): CapturedHost {
  const registrations: Registration[] = [];
  const host: HostApi = {
    mcp: {
      register(name, config) {
        registrations.push({ name, config });
      },
    },
    hooks: {
      mapPath() {},
    },
  };
  return { host, registrations };
}

function fakeBinary(dir: string): string {
  const binary = join(dir, process.platform === "win32" ? "antakarsa.exe" : "antakarsa");
  writeFileSync(binary, "fake antakarsa binary");
  // A real install ships the GUI sibling beside the console binary.
  writeFileSync(join(dir, mcpBinaryName()), "fake gui binary");
  return binary;
}

test("three invocations on one host probe the contract version once", () => {
  const dir = mkdtempSync(join(tmpdir(), "antakarsa-pi-bench-probe-"));
  const previous = process.env["ANTAKARSA_BIN"];
  try {
    process.env["ANTAKARSA_BIN"] = fakeBinary(dir);
    let probes = 0;
    const captured = fakeHost();
    const plugin = createPlugin(
      { repoRoot: "/repo", worktreePath: "/repo/.ak/worktree-a", contractVersion: "1.15.0" },
      {
        probeContractVersion: () => {
          probes += 1;
          return "1.15.0";
        },
      },
    );
    plugin(captured.host);
    plugin(captured.host);
    plugin(captured.host);
    assert.equal(probes, 1, "the module-level probe cache serves repeated invocations");
    assert.equal(captured.registrations.length, 1, "the host is registered once");
  } finally {
    if (previous === undefined) {
      delete process.env["ANTAKARSA_BIN"];
    } else {
      process.env["ANTAKARSA_BIN"] = previous;
    }
    rmSync(dir, { recursive: true, force: true });
  }
});

test("a 50-dir PATH is walked once, and a repeated invocation walks it zero times", (t) => {
  const root = mkdtempSync(join(tmpdir(), "antakarsa-pi-bench-path-"));
  const dirs = Array.from({ length: 50 }, (_, index) => join(root, `dir${index}`));
  const hitDir = dirs[dirs.length - 1] as string;
  const sibling = join(hitDir, mcpBinaryName());
  const consoleBinary = join(hitDir, process.platform === "win32" ? "antakarsa.exe" : "antakarsa");
  const previousPath = process.env["PATH"];
  const previousPathTitle = process.env["Path"];
  const previousBin = process.env["ANTAKARSA_BIN"];
  const original = fs.existsSync;
  let calls = 0;
  try {
    process.env["PATH"] = dirs.join(delimiter);
    process.env["ANTAKARSA_BIN"] = "antakarsa";
    fs.existsSync = ((candidate: string) => {
      calls += 1;
      return candidate === sibling || candidate === consoleBinary;
    }) as typeof fs.existsSync;
    syncBuiltinESMExports();

    const captured = fakeHost();
    const plugin = createPlugin(
      { repoRoot: "/repo", worktreePath: "/repo/.ak/worktree-a", contractVersion: "1.15.0" },
      { probeContractVersion: () => "1.15.0" },
    );
    plugin(captured.host);
    // One scan of 50 dirs is ~50 sibling checks plus the console check in the
    // hit dir; two full scans would be ~150.
    assert.ok(calls <= 150, `PATH walk must stay bounded, got ${calls} existsSync calls`);
    t.diagnostic(`PATH scan existsSync calls: ${calls} over ${dirs.length} dirs`);
    assert.equal(captured.registrations[0]?.config.command, sibling);

    calls = 0;
    plugin(captured.host);
    assert.equal(calls, 0, "the second invocation must reuse the cached PATH walk");
  } finally {
    fs.existsSync = original;
    syncBuiltinESMExports();
    if (previousPath === undefined) {
      delete process.env["PATH"];
    } else {
      process.env["PATH"] = previousPath;
    }
    if (previousPathTitle === undefined) {
      delete process.env["Path"];
    } else {
      process.env["Path"] = previousPathTitle;
    }
    if (previousBin === undefined) {
      delete process.env["ANTAKARSA_BIN"];
    } else {
      process.env["ANTAKARSA_BIN"] = previousBin;
    }
    rmSync(root, { recursive: true, force: true });
  }
});
