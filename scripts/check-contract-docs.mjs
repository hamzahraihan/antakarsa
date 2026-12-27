// Contract drift check: the tool tables in docs/mcp-tools.md and
// skills/*/SKILL.md must match schemas/ exactly (tool set, argument names,
// result field names, contract version). schemas/ is the source of truth
// (see AGENTS.md, "The contract"). Run directly or via npm test (CI).

import { readFileSync, readdirSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

export const root = dirname(dirname(fileURLToPath(import.meta.url)));

// schemas/ files that are not MCP tools.
const NON_TOOL_SCHEMAS = new Set(["common", "config", "contract", "doctor", "event", "prune", "version"]);

export function loadSchemas(rootDir) {
  const tools = new Map();
  for (const file of readdirSync(join(rootDir, "schemas"))) {
    if (!file.endsWith(".json")) continue;
    const base = file.slice(0, -".json".length);
    if (NON_TOOL_SCHEMAS.has(base)) continue;
    const schema = JSON.parse(readFileSync(join(rootDir, "schemas", file), "utf8"));
    tools.set(schema.title ?? base, {
      args: new Set(Object.keys(schema.properties ?? {})),
      result: new Set(Object.keys(schema.$defs?.result?.properties ?? {})),
    });
  }
  const contract = JSON.parse(readFileSync(join(rootDir, "schemas", "contract.json"), "utf8"));
  return { tools, contractVersion: contract.contract_version };
}

// Backticked identifiers in a table cell, `[]` suffixes stripped.
export function cellTokens(cell) {
  const tokens = [...cell.matchAll(/`([^`]+)`/g)].map((m) => m[1].trim().replace(/\[\]$/, ""));
  return tokens.length === 1 && tokens[0] === "none" ? [] : tokens;
}

// Rows of the form: | `tool` | arguments | result | ... |
export function parseToolTable(markdown) {
  const rows = new Map();
  for (const line of markdown.split(/\r?\n/)) {
    const match = line.match(/^\|\s*`(\w+)`\s*\|([^|]*)\|([^|]*)\|/);
    if (match) rows.set(match[1], { args: cellTokens(match[2]), result: cellTokens(match[3]) });
  }
  return rows;
}

function setDiff(a, b) {
  return [...a].filter((x) => !b.has(x)).sort();
}

export function checkDocument(label, markdown, schemas) {
  const errors = [];
  const rows = parseToolTable(markdown);
  for (const tool of schemas.tools.keys()) {
    if (!rows.has(tool)) errors.push(`${label}: missing tool row ${tool}`);
  }
  for (const tool of rows.keys()) {
    if (!schemas.tools.has(tool)) errors.push(`${label}: documents unknown tool ${tool}`);
  }
  for (const [tool, row] of rows) {
    const schema = schemas.tools.get(tool);
    if (!schema) continue;
    const documentedArgs = new Set(row.args);
    if (setDiff(documentedArgs, schema.args).length || setDiff(schema.args, documentedArgs).length) {
      errors.push(
        `${label}: ${tool} arguments drift (documented-only: ${setDiff(documentedArgs, schema.args) || "none"}; schema-only: ${setDiff(schema.args, documentedArgs) || "none"})`,
      );
    }
    const documentedResult = new Set(row.result);
    if (setDiff(documentedResult, schema.result).length || setDiff(schema.result, documentedResult).length) {
      errors.push(
        `${label}: ${tool} result drift (documented-only: ${setDiff(documentedResult, schema.result) || "none"}; schema-only: ${setDiff(schema.result, documentedResult) || "none"})`,
      );
    }
  }
  return errors;
}

// Tool tables that document the MCP contract. The claude-plugin copy is a
// duplicate of the skill table and is checked too so it cannot drift.
export const DOC_PATHS = [
  "docs/mcp-tools.md",
  "skills/antakarsa/SKILL.md",
  "skills/opencode/SKILL.md",
  "claude-plugin/skills/antakarsa/SKILL.md",
];

export function checkAll(rootDir = root) {
  const schemas = loadSchemas(rootDir);
  const errors = [];
  for (const doc of DOC_PATHS) {
    errors.push(...checkDocument(doc, readFileSync(join(rootDir, doc), "utf8"), schemas));
  }
  const mcpTools = readFileSync(join(rootDir, "docs/mcp-tools.md"), "utf8");
  const versionMatch = mcpTools.match(/contract version is `([^`]+)`/);
  if (!versionMatch) {
    errors.push("docs/mcp-tools.md: no contract version found");
  } else if (versionMatch[1] !== schemas.contractVersion) {
    errors.push(`docs/mcp-tools.md: contract version ${versionMatch[1]} != schemas ${schemas.contractVersion}`);
  }
  return errors;
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const errors = checkAll();
  if (errors.length > 0) {
    console.error(`contract docs drift (${errors.length}):\n${errors.map((e) => `- ${e}`).join("\n")}`);
    process.exit(1);
  }
  console.log("contract docs: no drift vs schemas/");
}
