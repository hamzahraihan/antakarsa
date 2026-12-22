import assert from "node:assert/strict";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import test from "node:test";

import { checkVersions, extractVersions, root } from "./check-versions.mjs";

const CONTRACT = "1.7.0";
const BINARY = "0.9.1";

// A consistent fixture tree. An override of null removes that file.
function fixtureFiles(overrides = {}) {
  return {
    "schemas/contract.json": `${JSON.stringify({ contract_version: CONTRACT })}\n`,
    "internal/contract/contract.go": [
      "package contract",
      "",
      `var BinaryVersion = "${BINARY}"`,
      "",
      `const ContractVersion = "${CONTRACT}"`,
      "",
    ].join("\n"),
    "claude-plugin/plugin.json": `${JSON.stringify({ name: "antakarsa", version: BINARY, contract_version: CONTRACT }, null, 2)}\n`,
    "docs/mcp-tools.md": `# Tools\n\nThe contract version is \`${CONTRACT}\`; the binary version is \`${BINARY}\`.\n`,
    "docs/json-schema.md": `# Schema\n\nThe contract version is \`${CONTRACT}\` and the binary version is \`${BINARY}\`.\n`,
    "packages/opencode-v2-plugin/src/version.ts": `export const SUPPORTED_CONTRACT_VERSIONS = ["${CONTRACT}"] as const;\n`,
    "package.json": `${JSON.stringify({ name: "antakarsa", private: true })}\n`,
    ...overrides,
  };
}

function makeRepo(t, overrides = {}) {
  const dir = mkdtempSync(join(tmpdir(), "antakarsa-versions-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  for (const [rel, content] of Object.entries(fixtureFiles(overrides))) {
    if (content === null) continue;
    const path = join(dir, rel);
    mkdirSync(dirname(path), { recursive: true });
    writeFileSync(path, content);
  }
  return dir;
}

function assertFailsNaming(dir, file, value) {
  const { ok, errors } = checkVersions(dir);
  assert.equal(ok, false, "expected the check to fail");
  assert.ok(
    errors.some((error) => error.includes(file) && (value === undefined || error.includes(value))),
    `expected an error naming ${file}${value === undefined ? "" : ` and ${value}`}, got:\n${errors.join("\n")}`,
  );
}

test("the real repo is in lockstep", () => {
  assert.deepEqual(checkVersions(root), { ok: true, errors: [] });
});

test("a consistent fixture passes", (t) => {
  assert.deepEqual(checkVersions(makeRepo(t)), { ok: true, errors: [] });
});

test("extractVersions groups contract and binary sources", (t) => {
  const { groups } = extractVersions(makeRepo(t));
  assert.deepEqual(groups.contract.map((entry) => entry.file).sort(), [
    "claude-plugin/plugin.json",
    "docs/json-schema.md",
    "docs/mcp-tools.md",
    "internal/contract/contract.go",
    "packages/opencode-v2-plugin/src/version.ts",
    "schemas/contract.json",
  ]);
  assert.deepEqual(groups.binary.map((entry) => entry.file).sort(), [
    "claude-plugin/plugin.json",
    "docs/json-schema.md",
    "docs/mcp-tools.md",
    "internal/contract/contract.go",
  ]);
});

test("a divergent contract version in a docs sentence fails naming the file", (t) => {
  const dir = makeRepo(t, {
    "docs/json-schema.md": `The contract version is \`9.9.9\` and the binary version is \`${BINARY}\`.\n`,
  });
  assertFailsNaming(dir, "docs/json-schema.md", "9.9.9");
});

test("a divergent SUPPORTED_CONTRACT_VERSIONS entry fails naming the file", (t) => {
  const dir = makeRepo(t, {
    "packages/opencode-v2-plugin/src/version.ts": `export const SUPPORTED_CONTRACT_VERSIONS = ["${CONTRACT}", "9.9.9"] as const;\n`,
  });
  assertFailsNaming(dir, "packages/opencode-v2-plugin/src/version.ts", "9.9.9");
});

test("a divergent plugin contract_version fails naming the file", (t) => {
  const dir = makeRepo(t, {
    "claude-plugin/plugin.json": `${JSON.stringify({ version: BINARY, contract_version: "9.9.9" })}\n`,
  });
  assertFailsNaming(dir, "claude-plugin/plugin.json", "9.9.9");
});

test("a divergent Go ContractVersion fails naming the file", (t) => {
  const dir = makeRepo(t, {
    "internal/contract/contract.go": `package contract\n\nvar BinaryVersion = "${BINARY}"\n\nconst ContractVersion = "9.9.9"\n`,
  });
  assertFailsNaming(dir, "internal/contract/contract.go", "9.9.9");
});

test("a divergent binary version in the plugin manifest fails naming the file", (t) => {
  const dir = makeRepo(t, {
    "claude-plugin/plugin.json": `${JSON.stringify({ version: "9.9.9", contract_version: CONTRACT })}\n`,
  });
  assertFailsNaming(dir, "claude-plugin/plugin.json", "9.9.9");
});

test("a divergent Go BinaryVersion fails naming the file", (t) => {
  const dir = makeRepo(t, {
    "internal/contract/contract.go": `package contract\n\nvar BinaryVersion = "9.9.9"\n\nconst ContractVersion = "${CONTRACT}"\n`,
  });
  assertFailsNaming(dir, "internal/contract/contract.go", "9.9.9");
});

test("a divergent binary version in a docs sentence fails naming the file", (t) => {
  const dir = makeRepo(t, {
    "docs/mcp-tools.md": `The contract version is \`${CONTRACT}\`; the binary version is \`9.9.9\`.\n`,
  });
  assertFailsNaming(dir, "docs/mcp-tools.md", "9.9.9");
});

test("a package manifest that carries a version joins the binary group", (t) => {
  const dir = makeRepo(t, {
    "packages/pi-plugin/package.json": `${JSON.stringify({ name: "@antakarsa/pi-plugin", version: "9.9.9" })}\n`,
  });
  assertFailsNaming(dir, "packages/pi-plugin/package.json", "9.9.9");
});

test("a missing file fails clearly naming it", (t) => {
  const dir = makeRepo(t, { "docs/json-schema.md": null });
  assertFailsNaming(dir, "docs/json-schema.md");
});

test("malformed JSON fails clearly naming the file", (t) => {
  const dir = makeRepo(t, { "schemas/contract.json": "{ not json\n" });
  assertFailsNaming(dir, "schemas/contract.json", "malformed JSON");
});

test("a Go file without ContractVersion fails clearly", (t) => {
  const dir = makeRepo(t, {
    "internal/contract/contract.go": `package contract\n\nvar BinaryVersion = "${BINARY}"\n`,
  });
  assertFailsNaming(dir, "internal/contract/contract.go", "no ContractVersion found");
});

test("an empty SUPPORTED_CONTRACT_VERSIONS fails clearly", (t) => {
  const dir = makeRepo(t, {
    "packages/opencode-v2-plugin/src/version.ts": "export const SUPPORTED_CONTRACT_VERSIONS = [] as const;\n",
  });
  assertFailsNaming(dir, "packages/opencode-v2-plugin/src/version.ts", "is empty");
});
