import fs, { mkdirSync, mkdtempSync, rmSync, symlinkSync, unlinkSync, writeFileSync } from "node:fs";
import { syncBuiltinESMExports } from "node:module";
import { tmpdir } from "node:os";
import { delimiter, dirname, join, resolve } from "node:path";
import assert from "node:assert/strict";
import { test } from "node:test";
import { mapWorktreePath } from "../src/binding.ts";
import {
  createPlugin,
  bundledBinaryPath,
  bundledMcpBinaryPath,
  locateBinary,
  mcpBinaryName,
  probeContractVersion,
  resolveMcpBinary,
} from "../src/index.ts";
import type { HostApi, McpServerConfig } from "../src/index.ts";
import { checkContractVersion } from "../src/version.ts";

interface Registration {
  readonly name: string;
  readonly config: McpServerConfig;
}

interface CapturedHost {
  readonly host: HostApi;
  readonly registrations: Registration[];
  readonly mappers: Array<(inputPath: string) => string>;
}

function fakeHost(): CapturedHost {
  const registrations: Registration[] = [];
  const mappers: Array<(inputPath: string) => string> = [];
  const host: HostApi = {
    mcp: {
      register(name, config) {
        registrations.push({ name, config });
      },
    },
    hooks: {
      mapPath(mapper) {
        mappers.push(mapper);
      },
    },
  };
  return { host, registrations, mappers };
}

function fakeBinary(dir: string): string {
  const path = join(dir, process.platform === "win32" ? "antakarsa.exe" : "antakarsa");
  writeFileSync(path, "fake antakarsa binary");
  // A real install ships the GUI sibling beside the console binary, and
  // registration must use it — including on Windows, where a
  // sibling-missing binary now refuses instead of falling back.
  writeFileSync(join(dir, mcpBinaryName()), "fake gui binary");
  return path;
}

function siblingOf(binary: string): string {
  return join(dirname(binary), mcpBinaryName());
}

function withFakeBinary(run: (binary: string) => void): void {
  const dir = mkdtempSync(join(tmpdir(), "antakarsa-shim-"));
  const previous = process.env["ANTAKARSA_BIN"];
  try {
    const binary = fakeBinary(dir);
    process.env["ANTAKARSA_BIN"] = binary;
    run(binary);
  } finally {
    if (previous === undefined) {
      delete process.env["ANTAKARSA_BIN"];
    } else {
      process.env["ANTAKARSA_BIN"] = previous;
    }
    rmSync(dir, { recursive: true, force: true });
  }
}

const okProbe = { probeContractVersion: () => "1.14.0" };

test("registers the MCP server with the exact command and args", () => {
  withFakeBinary((binary) => {
    const captured = fakeHost();
    createPlugin(
      {
        repoRoot: "/repo",
        worktreePath: "/repo/.ak/worktree-a",
        contractVersion: "1.14.0",
      },
      okProbe,
    )(captured.host);
    assert.equal(captured.registrations.length, 1);
    const registration = captured.registrations[0];
    assert.ok(registration !== undefined);
    assert.equal(registration.name, "antakarsa");
    assert.equal(registration.config.command, siblingOf(binary));
    assert.deepEqual(registration.config.args, ["mcp"]);
  });
});

test("registers the antakarsa-mcp sibling when one sits beside the binary", () => {
  withFakeBinary((binary) => {
    const sibling = join(
      dirname(binary),
      process.platform === "win32" ? "antakarsa-mcp.exe" : "antakarsa-mcp",
    );
    writeFileSync(sibling, "fake gui binary");
    const captured = fakeHost();
    createPlugin(
      {
        repoRoot: "/repo",
        worktreePath: "/repo/.ak/worktree-a",
        contractVersion: "1.14.0",
      },
      okProbe,
    )(captured.host);
    assert.equal(captured.registrations.length, 1);
    assert.equal(captured.registrations[0]?.config.command, sibling);
    assert.deepEqual(captured.registrations[0]?.config.args, ["mcp"]);
  });
});

test("repeated invocation on one host registers the MCP server only once", () => {
  withFakeBinary((binary) => {
    const captured = fakeHost();
    let probes = 0;
    const plugin = createPlugin(
      {
        repoRoot: "/repo",
        worktreePath: "/repo/.ak/worktree-a",
        contractVersion: "1.14.0",
      },
      {
        probeContractVersion: () => {
          probes += 1;
          return "1.14.0";
        },
      },
    );
    plugin(captured.host);
    plugin(captured.host);
    assert.equal(probes, 1, "second invocation must not re-spawn the version probe");
    assert.equal(captured.registrations.length, 1);
    assert.equal(captured.registrations[0]?.config.command, siblingOf(binary));
  });
});

test("bundled MCP binary path uses the Go platform names a release ships", () => {
  assert.equal(
    bundledMcpBinaryPath("/pkg", "linux", "x64"),
    join("/pkg", "bin", "linux-amd64", "antakarsa-mcp"),
  );
  assert.equal(
    bundledMcpBinaryPath("/pkg", "win32", "x64"),
    join("/pkg", "bin", "windows-amd64", "antakarsa-mcp.exe"),
  );
});

test("contract mismatch names the detected and supported versions", () => {
  assert.throws(
    () => checkContractVersion("9.9.9"),
    (error: unknown) => {
      assert.ok(error instanceof Error);
      assert.match(error.message, /9\.9\.9/);
      assert.match(error.message, /1\.14\.0/);
      return true;
    },
  );
});

test("plugin refuses a mismatched contract version at startup", () => {
  withFakeBinary(() => {
    const captured = fakeHost();
    assert.throws(
      () =>
        createPlugin({
          repoRoot: "/repo",
          worktreePath: "/repo/.ak/worktree-a",
          contractVersion: "2.0.0",
        })(captured.host),
      /2\.0\.0/,
    );
    assert.equal(captured.registrations.length, 0);
  });
});

test("plugin probes the resolved binary and refuses a reported contract mismatch", () => {
  withFakeBinary((binary) => {
    const captured = fakeHost();
    const probed: string[] = [];
    assert.throws(
      () =>
        createPlugin(
          {
            repoRoot: "/repo",
            worktreePath: "/repo/.ak/worktree-a",
            contractVersion: "1.14.0",
          },
          {
            probeContractVersion: (candidate) => {
              probed.push(candidate);
              return "9.9.9";
            },
          },
        )(captured.host),
      /9\.9\.9/,
    );
    assert.deepEqual(probed, [siblingOf(binary)], "the probe must target the resolved binary");
    assert.equal(captured.registrations.length, 0);
  });
});

test("plugin refuses to register when the version probe fails", () => {
  withFakeBinary(() => {
    const captured = fakeHost();
    assert.throws(
      () =>
        createPlugin(
          {
            repoRoot: "/repo",
            worktreePath: "/repo/.ak/worktree-a",
            contractVersion: "1.14.0",
          },
          {
            probeContractVersion: () => {
              throw new Error("antakarsa --version failed for fake: boom");
            },
          },
        )(captured.host),
      /--version failed/,
    );
    assert.equal(captured.registrations.length, 0);
  });
});

test("probeContractVersion fails clearly for a missing binary", () => {
  assert.throws(
    () => probeContractVersion(join(tmpdir(), "antakarsa-definitely-missing-binary")),
    /--version (failed|did not)/,
  );
});

test("bundled binary path uses the Go platform names a release ships", () => {
  assert.equal(
    bundledBinaryPath("/pkg", "linux", "x64"),
    join("/pkg", "bin", "linux-amd64", "antakarsa"),
  );
  assert.equal(
    bundledBinaryPath("/pkg", "win32", "x64"),
    join("/pkg", "bin", "windows-amd64", "antakarsa.exe"),
  );
  assert.equal(
    bundledBinaryPath("/pkg", "darwin", "arm64"),
    join("/pkg", "bin", "darwin-arm64", "antakarsa"),
  );
});

test("binding maps an exact prefix and rejects escapes", () => {
  const repoRoot = join(tmpdir(), "antakarsa-repo");
  const worktree = join(tmpdir(), "antakarsa-worktree");
  assert.equal(
    mapWorktreePath(repoRoot, worktree, join(repoRoot, "src", "a.ts")),
    join(worktree, "src", "a.ts"),
  );
  assert.equal(mapWorktreePath(repoRoot, worktree, repoRoot), worktree);
  assert.throws(
    () => mapWorktreePath(repoRoot, worktree, join(tmpdir(), "antakarsa-repo-evil", "a.ts")),
    /escapes/,
  );
});

test("binding rejects a symlink escape even when the candidate does not exist yet", () => {
  const dir = mkdtempSync(join(tmpdir(), "antakarsa-pi-binding-"));
  const repoRoot = join(dir, "repo");
  const outside = join(dir, "outside");
  const worktree = join(dir, "worktree");
  const link = join(repoRoot, "link");
  try {
    mkdirSync(repoRoot);
    mkdirSync(outside);
    mkdirSync(worktree);
    writeFileSync(join(outside, "evil.ts"), "outside");
    symlinkSync(outside, link, process.platform === "win32" ? "junction" : "dir");
    assert.throws(() => mapWorktreePath(repoRoot, worktree, join(link, "evil.ts")), /escapes/);
    assert.throws(() => mapWorktreePath(repoRoot, worktree, join(link, "new.ts")), /escapes/);
    assert.equal(
      mapWorktreePath(repoRoot, worktree, join(repoRoot, "src", "a.ts")),
      join(worktree, "src", "a.ts"),
    );
  } finally {
    try {
      unlinkSync(link);
    } catch {
      // best effort; rmSync below removes the rest
    }
    rmSync(dir, { recursive: true, force: true });
  }
});

test("binding maps through a symlink that stays inside the repo", () => {
  const dir = mkdtempSync(join(tmpdir(), "antakarsa-pi-binding-"));
  const repoRoot = join(dir, "repo");
  const worktree = join(dir, "worktree");
  const realSub = join(repoRoot, "real");
  const link = join(repoRoot, "link");
  try {
    mkdirSync(repoRoot);
    mkdirSync(realSub);
    mkdirSync(worktree);
    writeFileSync(join(realSub, "a.ts"), "inside");
    symlinkSync(realSub, link, process.platform === "win32" ? "junction" : "dir");
    assert.equal(
      mapWorktreePath(repoRoot, worktree, join(link, "a.ts")),
      join(worktree, "real", "a.ts"),
    );
  } finally {
    try {
      unlinkSync(link);
    } catch {
      // best effort
    }
    rmSync(dir, { recursive: true, force: true });
  }
});

test("resolveMcpBinary throws on win32 when no antakarsa-mcp.exe sibling exists", () => {
  const dir = mkdtempSync(join(tmpdir(), "antakarsa-pi-resolve-"));
  try {
    const binary = join(dir, "antakarsa.exe");
    writeFileSync(binary, "console binary");
    assert.throws(() => resolveMcpBinary(binary, {}, "win32"), /antakarsa-mcp\.exe/);
    assert.throws(() => resolveMcpBinary(binary, {}, "win32"), /ANTAKARSA_BIN/);
    assert.throws(() => resolveMcpBinary(binary, {}, "win32"), /[Rr]einstall\/update Antakarsa/);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("resolveMcpBinary falls back to the console binary off win32 when the sibling is missing", () => {
  const dir = mkdtempSync(join(tmpdir(), "antakarsa-pi-resolve-"));
  try {
    const binary = join(dir, "antakarsa");
    writeFileSync(binary, "console binary");
    assert.equal(resolveMcpBinary(binary, {}, "linux"), binary);
    assert.equal(resolveMcpBinary(binary, {}, "darwin"), binary);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("resolveMcpBinary finds antakarsa-mcp.exe on PATH for a bare binary on win32", () => {
  const dir = mkdtempSync(join(tmpdir(), "antakarsa-pi-path-"));
  try {
    writeFileSync(join(dir, "antakarsa.exe"), "console binary");
    const sibling = join(dir, "antakarsa-mcp.exe");
    writeFileSync(sibling, "gui binary");
    assert.equal(resolveMcpBinary("antakarsa", { PATH: dir }, "win32"), sibling);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("resolveMcpBinary ignores a sibling-only PATH dir for a bare binary on win32", () => {
  const dir = mkdtempSync(join(tmpdir(), "antakarsa-pi-path-"));
  try {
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
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("resolveMcpBinary throws on win32 when only the console exe is on PATH for a bare binary", () => {
  const dir = mkdtempSync(join(tmpdir(), "antakarsa-pi-path-"));
  try {
    writeFileSync(join(dir, "antakarsa.exe"), "console binary");
    assert.throws(() => resolveMcpBinary("antakarsa", { PATH: dir }, "win32"), /antakarsa-mcp\.exe/);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("registers the sibling on PATH for a PATH-only binary", () => {
  const dir = mkdtempSync(join(tmpdir(), "antakarsa-pi-path-only-"));
  const previousBin = process.env["ANTAKARSA_BIN"];
  const previousPath = process.env["PATH"];
  const previousPathTitle = process.env["Path"];
  try {
    writeFileSync(join(dir, "antakarsa"), "console binary");
    const sibling = join(dir, mcpBinaryName());
    writeFileSync(sibling, "gui binary");
    const existing = previousPath ?? previousPathTitle ?? "";
    process.env["ANTAKARSA_BIN"] = "antakarsa";
    process.env["PATH"] = existing === "" ? dir : `${dir}${delimiter}${existing}`;
    const captured = fakeHost();
    createPlugin(
      {
        repoRoot: "/repo",
        worktreePath: "/repo/.ak/worktree-a",
        contractVersion: "1.14.0",
      },
      okProbe,
    )(captured.host);
    assert.equal(captured.registrations.length, 1);
    assert.equal(captured.registrations[0]?.config.command, sibling);
    assert.deepEqual(captured.registrations[0]?.config.args, ["mcp"]);
  } finally {
    if (previousBin === undefined) {
      delete process.env["ANTAKARSA_BIN"];
    } else {
      process.env["ANTAKARSA_BIN"] = previousBin;
    }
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

test("plugin registers a path mapper into the worktree", () => {
  withFakeBinary(() => {
    const captured = fakeHost();
    const repoRoot = resolve("/repo");
    const worktreePath = resolve("/repo/.ak/worktree-a");
    createPlugin({ repoRoot, worktreePath, contractVersion: "1.14.0" }, okProbe)(captured.host);
    assert.equal(captured.mappers.length, 1);
    const mapper = captured.mappers[0];
    assert.ok(mapper !== undefined);
    assert.equal(mapper(join(repoRoot, "src", "tool.ts")), join(worktreePath, "src", "tool.ts"));
  });
});

test("a second PATH lookup reuses the cached sibling path instead of walking PATH again", () => {
  const root = mkdtempSync(join(tmpdir(), "antakarsa-pi-path-cache-"));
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
