import assert from "node:assert/strict";
import { test } from "node:test";
import { SUPPORTED_CONTRACT_VERSIONS, checkContractVersion, checkHostVersion } from "../src/version.ts";

test("checkContractVersion accepts the shipped contract", () => {
  for (const version of SUPPORTED_CONTRACT_VERSIONS) {
    assert.doesNotThrow(() => checkContractVersion(version));
  }
});

test("checkContractVersion names both versions on a mismatch", () => {
  assert.throws(() => checkContractVersion("1.9.0"), /1\.11\.0/);
  assert.throws(() => checkContractVersion("1.9.0"), /"1\.9\.0"/);
  assert.throws(() => checkContractVersion(""), /contract mismatch/);
});

test("checkHostVersion accepts a v2 host", () => {
  assert.doesNotThrow(() => checkHostVersion("2.4.3"));
  assert.doesNotThrow(() => checkHostVersion("2.0.0"));
});

test("checkHostVersion refuses v1 and says v2 is required", () => {
  assert.throws(() => checkHostVersion("1.4.0"), /v2 is required/);
  assert.throws(() => checkHostVersion("1.4.0"), /"1\.4\.0"/);
});

test("checkHostVersion refuses an unknown major", () => {
  assert.throws(() => checkHostVersion("3.0.0"), /Unsupported OpenCode version "3\.0\.0"/);
  assert.throws(() => checkHostVersion("not-a-version"), /v2 is required/);
});
