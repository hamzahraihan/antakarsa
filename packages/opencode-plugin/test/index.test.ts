import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import assert from "node:assert/strict";
import { test } from "node:test";
import { mapWorktreePath } from "../src/binding.ts";
import { bundledBinaryPath, createPlugin } from "../src/index.ts";
import type { HostApi, McpServerConfig } from "../src/index.ts";
import { checkContractVersion, checkHostVersion } from "../src/version.ts";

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
  return path;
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

test("registers the MCP server with the exact command and args", () => {
  withFakeBinary((binary) => {
    const captured = fakeHost();
    createPlugin({
      repoRoot: "/repo",
      worktreePath: "/repo/.ak/worktree-a",
      contractVersion: "1.10.0",
    })(captured.host);
    assert.equal(captured.registrations.length, 1);
    const registration = captured.registrations[0];
    assert.ok(registration !== undefined);
    assert.equal(registration.name, "antakarsa");
    assert.equal(registration.config.command, binary);
    assert.deepEqual(registration.config.args, ["mcp"]);
  });
});

test("contract mismatch names the detected and supported versions", () => {
  assert.throws(
    () => checkContractVersion("9.9.9"),
    (error: unknown) => {
      assert.ok(error instanceof Error);
      assert.match(error.message, /9\.9\.9/);
      assert.match(error.message, /1\.10\.0/);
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

test("OpenCode v2 is refused and names the detected version", () => {
  assert.throws(
    () => checkHostVersion("2.1.0"),
    (error: unknown) => {
      assert.ok(error instanceof Error);
      assert.match(error.message, /2\.1\.0/);
      assert.match(error.message, /OpenCode v1/);
      return true;
    },
  );
  assert.doesNotThrow(() => checkHostVersion("1.4.0"));
});

test("plugin checks the host version at startup", () => {
  withFakeBinary(() => {
    const captured = fakeHost();
    assert.throws(
      () =>
        createPlugin({
          repoRoot: "/repo",
          worktreePath: "/repo/.ak/worktree-a",
          contractVersion: "1.10.0",
          hostVersion: "2.0.0",
        })(captured.host),
      /2\.0\.0/,
    );
    assert.equal(captured.registrations.length, 0);
  });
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

test("plugin registers a path mapper into the worktree", () => {
  withFakeBinary(() => {
    const captured = fakeHost();
    const repoRoot = resolve("/repo");
    const worktreePath = resolve("/repo/.ak/worktree-a");
    createPlugin({ repoRoot, worktreePath, contractVersion: "1.10.0" })(captured.host);
    assert.equal(captured.mappers.length, 1);
    const mapper = captured.mappers[0];
    assert.ok(mapper !== undefined);
    assert.equal(mapper(join(repoRoot, "src", "tool.ts")), join(worktreePath, "src", "tool.ts"));
  });
});

