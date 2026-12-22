// Version lockstep check: every version-bearing value that is bumped by hand
// must agree with the rest of its group. A release stamps the binary version
// at link time (ldflags) and rewrites the staged package manifests, but the
// source defaults and the docs are edited by hand, so one missed file would
// ship a mismatched contract or binary version. Two independent groups:
//
//   contract - the tool argument/result contract. schemas/contract.json is the
//              source of truth; shims refuse a mismatch at startup.
//   binary   - the release version shared by the binary and every package.
//
// Dependency-free (node builtins only). Run directly, via
// `npm run check:versions`, or from CI.

import { readFileSync, readdirSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

export const root = dirname(dirname(fileURLToPath(import.meta.url)));

// Docs that spell the two versions out in prose.
const DOCS = ["docs/mcp-tools.md", "docs/json-schema.md"];

function readText(rootDir, rel, errors) {
  try {
    return readFileSync(join(rootDir, rel), "utf8");
  } catch (error) {
    errors.push(`${rel}: cannot read (${error.code ?? error.message})`);
    return undefined;
  }
}

function readJson(rootDir, rel, errors, optional = false) {
  let text;
  try {
    text = readFileSync(join(rootDir, rel), "utf8");
  } catch (error) {
    // A package directory without a manifest carries no version; only a
    // manifest that exists and cannot be parsed is an error.
    if (!optional || error.code !== "ENOENT") {
      errors.push(`${rel}: cannot read (${error.code ?? error.message})`);
    }
    return undefined;
  }
  try {
    return JSON.parse(text);
  } catch (error) {
    errors.push(`${rel}: malformed JSON (${error.message})`);
    return undefined;
  }
}

function matchValue(text, pattern, file, label, errors) {
  const match = text.match(pattern);
  if (match === null) {
    errors.push(`${file}: no ${label} found`);
    return undefined;
  }
  return match[1];
}

function collectContractJson(rootDir, contract, errors) {
  const file = "schemas/contract.json";
  const json = readJson(rootDir, file, errors);
  if (json === undefined) return;
  const value = json.contract_version;
  if (typeof value !== "string" || value === "") {
    errors.push(`${file}: missing contract_version`);
    return;
  }
  contract.push({ file, label: "contract_version", value });
}

function collectContractGo(rootDir, groups, errors) {
  const file = "internal/contract/contract.go";
  const text = readText(rootDir, file, errors);
  if (text === undefined) return;
  const binary = matchValue(text, /\bBinaryVersion\s*=\s*"([^"]+)"/, file, "BinaryVersion", errors);
  if (binary !== undefined) groups.binary.push({ file, label: "BinaryVersion", value: binary });
  const contract = matchValue(text, /\bContractVersion\s*=\s*"([^"]+)"/, file, "ContractVersion", errors);
  if (contract !== undefined) groups.contract.push({ file, label: "ContractVersion", value: contract });
}

function collectPluginJson(rootDir, groups, errors) {
  const file = "claude-plugin/plugin.json";
  const json = readJson(rootDir, file, errors);
  if (json === undefined) return;
  for (const [key, group] of [["version", "binary"], ["contract_version", "contract"]]) {
    const value = json[key];
    if (typeof value !== "string" || value === "") {
      errors.push(`${file}: missing ${key}`);
      continue;
    }
    groups[group].push({ file, label: key, value });
  }
}

function collectDocs(rootDir, groups, errors) {
  for (const file of DOCS) {
    const text = readText(rootDir, file, errors);
    if (text === undefined) continue;
    const contract = matchValue(text, /contract version is `([^`]+)`/i, file, "contract version sentence", errors);
    if (contract !== undefined) groups.contract.push({ file, label: "contract version", value: contract });
    const binary = matchValue(text, /binary version is `([^`]+)`/i, file, "binary version sentence", errors);
    if (binary !== undefined) groups.binary.push({ file, label: "binary version", value: binary });
  }
}

function collectVersionTs(rootDir, contract, errors) {
  const file = "packages/opencode-v2-plugin/src/version.ts";
  const text = readText(rootDir, file, errors);
  if (text === undefined) return;
  const match = text.match(/SUPPORTED_CONTRACT_VERSIONS\s*=\s*\[([^\]]*)\]/);
  if (match === null) {
    errors.push(`${file}: no SUPPORTED_CONTRACT_VERSIONS found`);
    return;
  }
  const values = [...match[1].matchAll(/["']([^"']+)["']/g)].map((value) => value[1]);
  if (values.length === 0) {
    errors.push(`${file}: SUPPORTED_CONTRACT_VERSIONS is empty`);
    return;
  }
  for (const value of values) contract.push({ file, label: "SUPPORTED_CONTRACT_VERSIONS", value });
}

// Package manifests that carry a version join the binary group: the release
// stages a copy of each with the release version, so a source manifest that
// already pins one must not drift from it.
function collectPackageManifests(rootDir, binary, errors) {
  const files = ["package.json"];
  let entries = [];
  try {
    entries = readdirSync(join(rootDir, "packages"), { withFileTypes: true });
  } catch (error) {
    if (error.code !== "ENOENT") errors.push(`packages/: cannot read (${error.code ?? error.message})`);
  }
  for (const entry of entries) {
    if (entry.isDirectory()) files.push(`packages/${entry.name}/package.json`);
  }
  for (const file of files) {
    const json = readJson(rootDir, file, errors, true);
    if (json === undefined || json.version === undefined) continue;
    if (typeof json.version !== "string" || json.version === "") {
      errors.push(`${file}: malformed version`);
      continue;
    }
    binary.push({ file, label: "version", value: json.version });
  }
}

// extractVersions reads every source and returns the entries per group plus
// the read/parse errors. The first entry of each group is its reference value
// (schemas/contract.json for contract, contract.go for binary).
export function extractVersions(rootDir = root) {
  const errors = [];
  const groups = { contract: [], binary: [] };
  collectContractJson(rootDir, groups.contract, errors);
  collectContractGo(rootDir, groups, errors);
  collectPluginJson(rootDir, groups, errors);
  collectDocs(rootDir, groups, errors);
  collectVersionTs(rootDir, groups.contract, errors);
  collectPackageManifests(rootDir, groups.binary, errors);
  return { groups, errors };
}

// checkGroup compares every entry against the group's first entry.
export function checkGroup(name, entries) {
  if (entries.length === 0) {
    return [`${name} version: no source values found`];
  }
  const reference = entries[0];
  const errors = [];
  for (const entry of entries.slice(1)) {
    if (entry.value !== reference.value) {
      errors.push(
        `${entry.file}: ${entry.label} is ${entry.value}, expected ${reference.value} (${reference.file} ${reference.label})`,
      );
    }
  }
  return errors;
}

export function checkVersions(rootDir = root) {
  const { groups, errors } = extractVersions(rootDir);
  const problems = [
    ...errors,
    ...checkGroup("contract", groups.contract),
    ...checkGroup("binary", groups.binary),
  ];
  return { ok: problems.length === 0, errors: problems };
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const { ok, errors } = checkVersions();
  if (!ok) {
    console.error(`version drift (${errors.length}):\n${errors.map((error) => `- ${error}`).join("\n")}`);
    process.exit(1);
  }
  console.log("versions: contract and binary values are in lockstep");
}
