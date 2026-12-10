import assert from "node:assert/strict";
import { test } from "node:test";
import { bundledBinaryPath, createPlugin, readOptions, type ServerContext } from "../src/index.ts";

interface Captured {
  readonly name: string;
  readonly config: { readonly type: string; readonly command: readonly string[] };
}

function fakeContext(
  version: string,
  options: Readonly<Record<string, unknown>> = {},
  directory?: string,
): { context: ServerContext; sets: Captured[]; reloads: () => number } {
  const sets: Captured[] = [];
  let reloads = 0;
  const context: ServerContext = {
    app: { version },
    ...(directory === undefined ? {} : { location: { directory } }),
    options,
    mcp: {
      async transform(edit) {
        edit({
          set(name, config) {
            sets.push({ name, config });
          },
        });
        return { async dispose() {} };
      },
      async reload() {
        reloads += 1;
      },
    },
  };
  return { context, sets, reloads: () => reloads };
}

test("setup registers a local MCP server and reloads", async () => {
  const { context, sets, reloads } = fakeContext("2.4.3", {
    binary: "/opt/antakarsa",
    followEvents: false,
  });
  await createPlugin({ probeContractVersion: () => "1.11.0" }).setup(context);

  assert.equal(sets.length, 1);
  assert.equal(sets[0]?.name, "antakarsa");
  assert.equal(sets[0]?.config.type, "local");
  assert.deepEqual(sets[0]?.config.command, ["/opt/antakarsa", "mcp"]);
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
    createPlugin({ probeContractVersion: () => "1.11.0" }).setup(context),
    /v2 is required/,
  );
  assert.equal(sets.length, 0);
});

test("the cleanup disposes the registration and reloads", async () => {
  const { context, reloads } = fakeContext("2.4.3", { binary: "/opt/antakarsa", followEvents: false });
  const cleanup = await createPlugin({ probeContractVersion: () => "1.11.0" }).setup(context);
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
