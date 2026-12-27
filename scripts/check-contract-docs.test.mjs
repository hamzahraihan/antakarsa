import assert from "node:assert/strict";
import test from "node:test";
import { cellTokens, checkAll, checkDocument, DOC_PATHS, loadSchemas, parseToolTable, root } from "./check-contract-docs.mjs";

test("documented tables match schemas/ (no drift)", () => {
  assert.deepEqual(checkAll(root), []);
});

test("the claude-plugin duplicated skill table is checked", () => {
  assert.ok(DOC_PATHS.includes("claude-plugin/skills/antakarsa/SKILL.md"));
});

test("parseToolTable extracts backticked args/results, strips []", () => {
  const rows = parseToolTable("| `wait` | `task_ids[]`, `timeout` | `finished[]`, `outcome` | x |");
  assert.deepEqual(rows.get("wait"), { args: ["task_ids", "timeout"], result: ["finished", "outcome"] });
});

test("cellTokens treats a lone `none` as no arguments", () => {
  assert.deepEqual(cellTokens("none"), []);
  assert.deepEqual(cellTokens("optional `warning`"), ["warning"]);
});

test("checkDocument flags a stale argument and an invented result field", () => {
  const schemas = loadSchemas(root);
  const stale = "| `wait` | `task_ids[]` | `outcome`, `finished[]`, `pending[]`, `tasks[]`, `bogus` | x |";
  const errors = checkDocument("synthetic.md", stale, schemas);
  assert.ok(errors.some((e) => e.includes("wait arguments drift")), errors.join("\n"));
  assert.ok(errors.some((e) => e.includes("wait result drift")), errors.join("\n"));
});
