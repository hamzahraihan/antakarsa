import assert from "node:assert/strict";
import fs, { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { syncBuiltinESMExports } from "node:module";
import { tmpdir } from "node:os";
import { delimiter, join } from "node:path";
import { test } from "node:test";
import type { StreamOptions } from "../src/events.ts";
import {
  bundledBinaryPath,
  bundledMcpBinaryPath,
  createPlugin,
  locateBinary,
  mcpBinaryName,
  readOptions,
  resolveMcpBinary,
  siblingMcpBinary,
  type ServerContext,
} from "../src/index.ts";

interface Captured {
  readonly name: string;
  readonly config: { readonly type: string; readonly command: readonly string[] };
}

// A fake install holding both the console binary and its GUI sibling, as a
// real install does. Tests that pass "/opt/antakarsa" are pointed at this
// pair so their expectations hold on every host — including Windows, where
// a sibling-missing binary now refuses to spawn instead of falling back.
const fakeInstallDir = mkdtempSync(join(tmpdir(), "antakarsa-fake-install-"));
const fakeBinary = join(fakeInstallDir, process.platform === "win32" ? "antakarsa.exe" : "antakarsa");
const fakeSibling = join(fakeInstallDir, mcpBinaryName());
writeFileSync(fakeBinary, "console binary");
writeFileSync(fakeSibling, "gui binary");

function withTempDir(run: (dir: string) => void): void {
  const dir = mkdtempSync(join(tmpdir(), "antakarsa-resolve-"));
  try {
    run(dir);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

function fakeContext(
  version: string,
  options: Readonly<Record<string, unknown>> = {},
  directory?: string,
): { context: ServerContext; sets: Captured[]; reloads: () => number; disposes: () => number } {
  const sets: Captured[] = [];
  let reloads = 0;
  let disposes = 0;
  const resolvedOptions =
    options.binary === "/opt/antakarsa" ? { ...options, binary: fakeBinary } : options;
  const context: ServerContext = {
    app: { version },
    ...(directory === undefined ? {} : { location: { directory } }),
    options: resolvedOptions,
    mcp: {
      async transform(edit) {
        edit({
          set(name, config) {
            sets.push({ name, config });
          },
        });
        return {
          async dispose() {
            disposes += 1;
          },
        };
      },
      async reload() {
        reloads += 1;
      },
    },
  };
  return { context, sets, reloads: () => reloads, disposes: () => disposes };
}

test("setup registers a local MCP server and reloads", async () => {
  const { context, sets, reloads } = fakeContext("2.4.3", {
    binary: "/opt/antakarsa",
    followEvents: false,
  });
  await createPlugin({ probeContractVersion: () => "1.15.0" }).setup(context);

  assert.equal(sets.length, 1);
  assert.equal(sets[0]?.name, "antakarsa");
  assert.equal(sets[0]?.config.type, "local");
  assert.deepEqual(sets[0]?.config.command, [fakeSibling, "mcp"]);
  assert.equal(reloads(), 1);
});

test("setup refuses a contract mismatch before registering anything", async () => {
  const { context, sets } = fakeContext("2.4.3", { binary: "/opt/antakarsa", followEvents: false });
  await assert.rejects(
    createPlugin({ probeContractVersion: () => "1.9.0" }).setup(context),
    /contract mismatch/,
  );
  assert.equal(sets.length, 0);
});

test("setup refuses an OpenCode v1 host", async () => {
  const { context, sets } = fakeContext("1.4.0", { binary: "/opt/antakarsa", followEvents: false });
  await assert.rejects(
    createPlugin({ probeContractVersion: () => "1.15.0" }).setup(context),
    /v2 is required/,
  );
  assert.equal(sets.length, 0);
});

test("the cleanup disposes the registration and reloads", async () => {
  const { context, reloads } = fakeContext("2.4.3", { binary: "/opt/antakarsa", followEvents: false });
  const cleanup = await createPlugin({ probeContractVersion: () => "1.15.0" }).setup(context);
  assert.equal(typeof cleanup, "function");
  await cleanup?.();
  assert.equal(reloads(), 2);
});

test("readOptions accepts known keys and refuses anything else", () => {
  assert.deepEqual(readOptions({ binary: "/x", repoRoot: "/repo", followEvents: false }), {
    binary: "/x",
    repoRoot: "/repo",
    followEvents: false,
  });
  assert.throws(() => readOptions({ binary: "" }), /non-empty string/);
  assert.throws(() => readOptions({ followEvents: "yes" }), /must be a boolean/);
  assert.throws(() => readOptions({ sandbox: true }), /unknown antakarsa plugin option sandbox/);
});

test("repeated setup probes once, registers once, and only the owning cleanup disposes", async () => {
  const { context, sets, reloads, disposes } = fakeContext("2.4.3", {
    binary: "/opt/antakarsa",
    followEvents: false,
  });
  let probes = 0;
  const plugin = createPlugin({
    probeContractVersion: () => {
      probes += 1;
      return "1.15.0";
    },
  });

  const cleanup1 = await plugin.setup(context);
  const cleanup2 = await plugin.setup(context);

  assert.equal(probes, 1, "second setup must not re-spawn the version probe");
  assert.equal(sets.length, 1, "second setup must not re-register the MCP server");
  assert.equal(reloads(), 1, "second setup must not reload the MCP server");

  await cleanup2?.();
  assert.equal(disposes(), 0, "a non-owning cleanup must not dispose the shared registration");
  assert.equal(reloads(), 1);

  await cleanup1?.();
  assert.equal(disposes(), 1, "the owning cleanup disposes the registration");
  assert.equal(reloads(), 2, "the owning cleanup still reloads after disposing");
});

test("setup spawns the antakarsa-mcp sibling for probe, registration and events when it exists", async () => {
  const dir = mkdtempSync(join(tmpdir(), "antakarsa-sibling-"));
  try {
    const binary = join(dir, process.platform === "win32" ? "antakarsa.exe" : "antakarsa");
    const sibling = join(dir, process.platform === "win32" ? "antakarsa-mcp.exe" : "antakarsa-mcp");
    writeFileSync(binary, "console binary");
    writeFileSync(sibling, "gui binary");
    assert.equal(siblingMcpBinary(binary), sibling);

    const probed: string[] = [];
    const { context, sets } = fakeContext("2.4.3", { binary, followEvents: false });
    await createPlugin({
      probeContractVersion: (candidate) => {
        probed.push(candidate);
        return "1.15.0";
      },
    }).setup(context);

    assert.deepEqual(probed, [sibling], "the version probe must use the sibling");
    assert.deepEqual(sets[0]?.config.command, [sibling, "mcp"], "registration must use the sibling");
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("resolveMcpBinary throws on win32 when no antakarsa-mcp.exe sibling exists", () => {
  withTempDir((dir) => {
    const binary = join(dir, "antakarsa.exe");
    writeFileSync(binary, "console binary");
    assert.throws(() => resolveMcpBinary(binary, {}, "win32"), /antakarsa-mcp\.exe/);
    assert.throws(() => resolveMcpBinary(binary, {}, "win32"), /ANTAKARSA_BIN/);
    assert.throws(() => resolveMcpBinary(binary, {}, "win32"), /[Rr]einstall\/update Antakarsa/);
  });
});

test("resolveMcpBinary falls back to the console binary off win32 when the sibling is missing", () => {
  withTempDir((dir) => {
    const binary = join(dir, "antakarsa");
    writeFileSync(binary, "console binary");
    assert.equal(resolveMcpBinary(binary, {}, "linux"), binary);
    assert.equal(resolveMcpBinary(binary, {}, "darwin"), binary);
  });
});

test("resolveMcpBinary finds antakarsa-mcp.exe on PATH for a bare binary on win32", () => {
  withTempDir((dir) => {
    writeFileSync(join(dir, "antakarsa.exe"), "console binary");
    const sibling = join(dir, "antakarsa-mcp.exe");
    writeFileSync(sibling, "gui binary");
    assert.equal(resolveMcpBinary("antakarsa", { PATH: dir }, "win32"), sibling);
  });
});

test("resolveMcpBinary ignores a sibling-only PATH dir for a bare binary on win32", () => {
  withTempDir((dir) => {
    const siblingOnlyDir = join(dir, "sibling-only");
    const bothDir = join(dir, "both");
    mkdirSync(siblingOnlyDir);
    mkdirSync(bothDir);
    writeFileSync(join(siblingOnlyDir, "antakarsa-mcp.exe"), "planted gui binary");
    assert.throws(
      () => resolveMcpBinary("antakarsa", { PATH: siblingOnlyDir }, "win32"),
      /antakarsa-mcp\.exe/,
    );
    writeFileSync(join(bothDir, "antakarsa.exe"), "console binary");
    const sibling = join(bothDir, "antakarsa-mcp.exe");
    writeFileSync(sibling, "gui binary");
    assert.equal(
      resolveMcpBinary("antakarsa", { PATH: `${siblingOnlyDir}${delimiter}${bothDir}` }, "win32"),
      sibling,
      "a later PATH dir holding both binaries wins over an earlier sibling-only dir",
    );
  });
});

test("resolveMcpBinary throws on win32 when only the console exe is on PATH for a bare binary", () => {
  withTempDir((dir) => {
    writeFileSync(join(dir, "antakarsa.exe"), "console binary");
    assert.throws(() => resolveMcpBinary("antakarsa", { PATH: dir }, "win32"), /antakarsa-mcp\.exe/);
  });
});

test("setup resolves a PATH-only binary to the sibling on PATH for probe and registration", async () => {
  const dir = mkdtempSync(join(tmpdir(), "antakarsa-path-only-"));
  const previousPath = process.env["PATH"];
  const previousPathTitle = process.env["Path"];
  try {
    writeFileSync(join(dir, "antakarsa"), "console binary");
    const sibling = join(dir, mcpBinaryName());
    writeFileSync(sibling, "gui binary");
    const existing = previousPath ?? previousPathTitle ?? "";
    process.env["PATH"] = existing === "" ? dir : `${dir}${delimiter}${existing}`;
    const probed: string[] = [];
    const { context, sets } = fakeContext("2.4.3", { binary: "antakarsa", followEvents: false });
    await createPlugin({
      probeContractVersion: (candidate) => {
        probed.push(candidate);
        return "1.15.0";
      },
    }).setup(context);
    assert.deepEqual(probed, [sibling], "the version probe must use the PATH sibling");
    assert.deepEqual(sets[0]?.config.command, [sibling, "mcp"], "registration must use the PATH sibling");
  } finally {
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
    rmSync(dir, { recursive: true, force: true });
  }
});

test("bundledMcpBinaryPath uses the Go platform names", () => {
  assert.equal(
    bundledMcpBinaryPath("/pkg", "win32", "x64").split(/[\\/]/).join("/"),
    "/pkg/bin/windows-amd64/antakarsa-mcp.exe",
  );
  assert.equal(
    bundledMcpBinaryPath("/pkg", "linux", "arm64").split(/[\\/]/).join("/"),
    "/pkg/bin/linux-arm64/antakarsa-mcp",
  );
});

test("bundledBinaryPath uses the Go platform names", () => {
  assert.equal(
    bundledBinaryPath("/pkg", "win32", "x64").split(/[\\/]/).join("/"),
    "/pkg/bin/windows-amd64/antakarsa.exe",
  );
  assert.equal(
    bundledBinaryPath("/pkg", "linux", "arm64").split(/[\\/]/).join("/"),
    "/pkg/bin/linux-arm64/antakarsa",
  );
});

test("setup awaits a promise-returning version probe", async () => {
  const { context, sets } = fakeContext("2.4.3", { binary: "/opt/antakarsa", followEvents: false });
  let probed = false;
  await createPlugin({
    probeContractVersion: async () => {
      probed = true;
      return "1.15.0";
    },
  }).setup(context);
  assert.equal(probed, true);
  assert.equal(sets.length, 1);

  const mismatch = fakeContext("2.4.3", { binary: "/opt/antakarsa", followEvents: false });
  await assert.rejects(
    createPlugin({ probeContractVersion: async () => "1.9.0" }).setup(mismatch.context),
    /contract mismatch/,
  );
  assert.equal(mismatch.sets.length, 0);
});

test("setup starts no event stream without an indicator sink, and starts one with it", async () => {
  const started: StreamOptions[] = [];
  const startStream = (options: StreamOptions) => {
    started.push(options);
    return { stop() {}, done: Promise.resolve() };
  };

  const noSink = fakeContext("2.4.3", { binary: "/opt/antakarsa" }, "/repo");
  await createPlugin({ probeContractVersion: () => "1.15.0", startStream }).setup(noSink.context);
  assert.equal(started.length, 0, "without an indicator sink the follower is dead weight");

  const indicators: string[] = [];
  const withSink = fakeContext("2.4.3", { binary: "/opt/antakarsa" }, "/repo");
  const cleanup = await createPlugin({
    probeContractVersion: () => "1.15.0",
    startStream,
    onIndicator: (indicator) => indicators.push(indicator.text),
  }).setup(withSink.context);
  assert.equal(started.length, 1, "with an indicator sink the follower starts");
  started[0]?.onEvent({
    id: 1,
    task_id: "t_123456789",
    seq: 1,
    at: "2026-12-07T00:00:00Z",
    kind: "lifecycle",
    message: "finished status=completed outcome=clean_exit",
  });
  assert.deepEqual(indicators, ["t_123456 completed (clean_exit)"]);
  await cleanup?.();
});

test("a second PATH lookup reuses the cached sibling path instead of walking PATH again", () => {
  const root = mkdtempSync(join(tmpdir(), "antakarsa-path-cache-"));
  const dirs = Array.from({ length: 6 }, (_, index) => join(root, `dir${index}`));
  const env = { PATH: dirs.join(delimiter) };
  const original = fs.existsSync;
  let calls = 0;
  try {
    fs.existsSync = ((candidate: string) => {
      calls += 1;
      return dirs.some((dir) => candidate === join(dir, "antakarsa.exe"));
    }) as typeof fs.existsSync;
    syncBuiltinESMExports();

    // arch s390x keeps the bundled-binary check away from any real install.
    assert.equal(locateBinary(env, "win32", "s390x"), "antakarsa");
    assert.ok(calls > dirs.length, `the first lookup must walk PATH (${calls} calls)`);

    calls = 0;
    assert.equal(locateBinary(env, "win32", "s390x"), "antakarsa");
    assert.ok(calls <= 1, `the second lookup must not walk PATH again (${calls} calls)`);

    calls = 0;
    assert.throws(() => resolveMcpBinary("antakarsa", env, "win32"), /antakarsa-mcp\.exe/);
    assert.equal(calls, 0, "resolving the sibling must reuse the cached PATH walk");
  } finally {
    fs.existsSync = original;
    syncBuiltinESMExports();
    rmSync(root, { recursive: true, force: true });
  }
});
