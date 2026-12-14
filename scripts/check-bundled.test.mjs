import assert from "node:assert/strict";
import { join } from "node:path";
import test from "node:test";
import {
  assessBundled,
  bundledBinaryPath,
  bundledMcpBinaryPath,
  newestGoMtimeMs,
  supportedContracts,
} from "./check-bundled.mjs";

test("bundledBinaryPath maps Node platform/arch onto the Go layout", () => {
  assert.equal(
    bundledBinaryPath("root", "win32", "x64"),
    join("root", "packages", "opencode-v2-plugin", "bin", "windows-amd64", "antakarsa.exe"),
  );
  assert.equal(
    bundledBinaryPath("root", "darwin", "arm64"),
    join("root", "packages", "opencode-v2-plugin", "bin", "darwin-arm64", "antakarsa"),
  );
  assert.equal(
    bundledBinaryPath("root", "linux", "x64"),
    join("root", "packages", "opencode-v2-plugin", "bin", "linux-amd64", "antakarsa"),
  );
});

test("bundledMcpBinaryPath maps Node platform/arch onto the bundled GUI sibling layout", () => {
  assert.equal(
    bundledMcpBinaryPath("root", "win32", "x64"),
    join("root", "packages", "opencode-v2-plugin", "bin", "windows-amd64", "antakarsa-mcp.exe"),
  );
  assert.equal(
    bundledMcpBinaryPath("root", "linux", "x64"),
    join("root", "packages", "opencode-v2-plugin", "bin", "linux-amd64", "antakarsa-mcp"),
  );
});

test("assessBundled assesses the MCP sibling beside a bundled console binary", () => {
  const base = {
    path: "p",
    exists: true,
    contractVersion: "1.13.0",
    supported: ["1.13.0"],
    mcpPath: "mcp/antakarsa-mcp.exe",
    mcpContractVersion: "1.13.0",
  };
  // Fresh sibling with matching contract passes.
  assert.deepEqual(assessBundled({ ...base, mcpExists: true }), []);
  // Missing sibling fails beside a present console binary, naming the
  // exact windowsgui rebuild command.
  const missing = assessBundled({ ...base, mcpExists: false });
  assert.equal(missing.length, 1);
  assert.match(missing[0], /bundled MCP binary at mcp\/antakarsa-mcp\.exe is missing/);
  assert.match(missing[0], /go build -ldflags "-H=windowsgui" -o "mcp\/antakarsa-mcp\.exe" \.\/cmd\/antakarsa-mcp/);
  // Stale sibling fails on mtime even when its contract matches.
  const stale = assessBundled({ ...base, mcpExists: true, mcpExeMtimeMs: 1000, mcpNewestSourceMtimeMs: 2000 });
  assert.equal(stale.length, 1);
  assert.match(stale[0], /bundled MCP binary at .* is older than its newest Go source/);
  assert.match(stale[0], /\.\/cmd\/antakarsa-mcp/);
  // Wrong-contract sibling fails on contract.
  const wrong = assessBundled({ ...base, mcpExists: true, mcpContractVersion: "1.10.0" });
  assert.equal(wrong.length, 1);
  assert.match(wrong[0], /bundled MCP binary at .* reports contract 1\.10\.0/);
  // No mcpPath named: console-only assessment, as before.
  assert.deepEqual(
    assessBundled({ path: "p", exists: true, contractVersion: "1.13.0", supported: ["1.13.0"] }),
    [],
  );
});

test("supportedContracts reads the plugin's supported list", () => {
  assert.deepEqual(supportedContracts(`export const SUPPORTED_CONTRACT_VERSIONS = ["1.13.0"] as const;`), ["1.13.0"]);
  assert.deepEqual(supportedContracts(`SUPPORTED_CONTRACT_VERSIONS = ["1.10.0", "1.13.0"]`), ["1.10.0", "1.13.0"]);
  assert.deepEqual(supportedContracts(`const x = 1;`), []);
});

test("assessBundled skips when no bundled binary exists", () => {
  assert.deepEqual(assessBundled({ path: "p", exists: false, contractVersion: "", supported: ["1.13.0"] }), []);
});

test("newestGoMtimeMs takes the newest non-test .go source and ignores the rest", () => {
  assert.equal(
    newestGoMtimeMs([
      { path: "cmd/antakarsa/main.go", mtimeMs: 1000 },
      { path: "internal/procutil/procutil_windows.go", mtimeMs: 3000 },
      { path: "internal/procutil/procutil_windows_test.go", mtimeMs: 9000 },
      { path: "internal/contract/contract.go", mtimeMs: 2000 },
      { path: "go.mod", mtimeMs: 8000 },
    ]),
    3000,
  );
  assert.equal(newestGoMtimeMs([]), null);
  assert.equal(newestGoMtimeMs([{ path: "x_test.go", mtimeMs: 5 }]), null);
});

test("assessBundled fails an exe older than its Go sources even when the contract matches", () => {
  const stale = assessBundled({
    path: "p",
    exists: true,
    contractVersion: "1.13.0",
    supported: ["1.13.0"],
    exeMtimeMs: 1000,
    newestSourceMtimeMs: 2000,
  });
  assert.equal(stale.length, 1);
  assert.match(stale[0], /is older than its newest Go source/);
  assert.match(stale[0], /go build -o "p" \.\/cmd\/antakarsa/);
});

test("assessBundled passes an exe at least as new as its Go sources", () => {
  const base = { path: "p", exists: true, contractVersion: "1.13.0", supported: ["1.13.0"] };
  assert.deepEqual(assessBundled({ ...base, exeMtimeMs: 2000, newestSourceMtimeMs: 1000 }), []);
  assert.deepEqual(assessBundled({ ...base, exeMtimeMs: 1000, newestSourceMtimeMs: 1000 }), []);
  assert.deepEqual(assessBundled({ ...base, exeMtimeMs: 1000, newestSourceMtimeMs: null }), []);
});

test("assessBundled skips a missing exe even with stale-looking mtimes, and reports contract and staleness together", () => {
  assert.deepEqual(
    assessBundled({ path: "p", exists: false, contractVersion: "", supported: ["1.13.0"], exeMtimeMs: 1, newestSourceMtimeMs: 2 }),
    [],
  );
  const both = assessBundled({
    path: "p",
    exists: true,
    contractVersion: "1.10.0",
    supported: ["1.13.0"],
    exeMtimeMs: 1000,
    newestSourceMtimeMs: 2000,
  });
  assert.equal(both.length, 2);
  assert.match(both[0], /reports contract 1\.10\.0/);
  assert.match(both[1], /is older than its newest Go source/);
});

test("assessBundled passes a fresh bundled binary and names the rebuild for a stale one", () => {
  assert.deepEqual(assessBundled({ path: "p", exists: true, contractVersion: "1.13.0", supported: ["1.13.0"] }), []);
  const stumped = assessBundled({ path: "p", exists: true, contractVersion: "", supported: ["1.13.0"] });
  assert.equal(stumped.length, 1);
  assert.match(stumped[0], /did not report a contract_version/);
  const stale = assessBundled({ path: "p", exists: true, contractVersion: "1.10.0", supported: ["1.13.0"] });
  assert.equal(stale.length, 1);
  assert.match(stale[0], /reports contract 1\.10\.0; the plugin supports 1\.13\.0/);
  assert.match(stale[0], /go build -o "p" \.\/cmd\/antakarsa/);
});
