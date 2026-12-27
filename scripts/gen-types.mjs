#!/usr/bin/env node
import { mkdirSync, readdirSync, readFileSync, writeFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const repoRoot = resolve(fileURLToPath(new URL('..', import.meta.url)));
const schemasDir = join(repoRoot, 'schemas');
const defaultOutput = join(repoRoot, 'packages', 'types', 'src', 'generated.ts');
const header = '// Generated from schemas/ by npm run gen-types — do not edit by hand.';

function parseArgs(argv) {
  let output = defaultOutput;
  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i];
    if (arg !== '--out') {
      throw new Error(`unknown argument: ${arg}`);
    }
    const value = argv[++i];
    if (value === undefined || value === '') {
      throw new Error('--out requires a path');
    }
    output = resolve(value);
  }
  return output;
}

function literal(value) {
  return JSON.stringify(value);
}

function propertyKey(key) {
  return /^[A-Za-z_$][A-Za-z0-9_$]*$/.test(key) ? key : literal(key);
}

function needsParentheses(type) {
  return type.includes(' | ') || type.startsWith('{');
}

function mapType(schema) {
  if (schema === null || typeof schema !== 'object') {
    throw new Error(`invalid property schema: ${JSON.stringify(schema)}`);
  }
  if ('const' in schema) {
    return literal(schema.const);
  }
  if (Array.isArray(schema.enum)) {
    if (schema.enum.length === 0) {
      throw new Error('empty enum');
    }
    return schema.enum.map(literal).join(' | ');
  }
  if (schema.type === 'object') {
    return objectType(schema);
  }
  if (schema.type === 'array') {
    const item = mapType(schema.items);
    return `${needsParentheses(item) ? `(${item})` : item}[]`;
  }
  if (Array.isArray(schema.type)) {
    const parts = schema.type
      .filter((type) => type !== 'null')
      .map((type) => mapType({ ...schema, type }));
    if (schema.type.includes('null')) {
      parts.push('null');
    }
    return parts.join(' | ');
  }
  switch (schema.type) {
    case 'string':
    case 'number':
    case 'integer':
    case 'boolean':
    case 'null':
      return schema.type === 'integer' ? 'number' : schema.type === 'null' ? 'null' : schema.type;
    default:
      throw new Error(`unsupported schema type: ${JSON.stringify(schema.type)}`);
  }
}

function objectType(schema) {
  const properties = schema.properties ?? {};
  const keys = Object.keys(properties).sort();
  if (keys.length === 0) {
    return '{}';
  }
  const required = new Set(schema.required ?? []);
  const members = keys.map(
    (key) => `${propertyKey(key)}${required.has(key) ? '' : '?'}: ${mapType(properties[key])}`,
  );
  return `{ ${members.join('; ')} }`;
}

function interfaceBody(schema) {
  const properties = schema.properties ?? {};
  const keys = Object.keys(properties).sort();
  const required = new Set(schema.required ?? []);
  return keys.map(
    (key) => `  ${propertyKey(key)}${required.has(key) ? '' : '?'}: ${mapType(properties[key])};`,
  );
}

function pascalCase(name) {
  return name
    .split('_')
    .filter(Boolean)
    .map((part) => part.charAt(0).toUpperCase() + part.slice(1))
    .join('');
}

function generate() {
  const contract = JSON.parse(readFileSync(join(schemasDir, 'contract.json'), 'utf8'));
  const contractVersion = contract.contract_version;
  if (typeof contractVersion !== 'string') {
    throw new Error('schemas/contract.json must contain a string contract_version');
  }

  const nonToolSchemas = new Set(['common.json', 'config.json', 'contract.json', 'doctor.json', 'event.json', 'prune.json', 'version.json']);
  const tools = readdirSync(schemasDir)
    .filter((file) => file.endsWith('.json') && !nonToolSchemas.has(file))
    .sort()
    .map((file) => {
      const name = file.slice(0, -'.json'.length);
      const schema = JSON.parse(readFileSync(join(schemasDir, file), 'utf8'));
      return { name, schema };
    });

  const lines = [header, ''];
  lines.push(`export const CONTRACT_VERSION = ${literal(contractVersion)} as const;`, '');
  lines.push('export const TOOL_NAMES = [');
  for (const { name } of tools) {
    lines.push(`  ${literal(name)},`);
  }
  lines.push('] as const;');
  lines.push('export type ToolName = typeof TOOL_NAMES[number];', '');

  for (const { name, schema } of tools) {
    const prefix = pascalCase(name);
    const argsBody = interfaceBody(schema);
    lines.push(`export interface ${prefix}Args {`);
    if (argsBody.length > 0) {
      lines.push(...argsBody);
    }
    lines.push('}', '');

    const result = schema.$defs?.result;
    if (result === undefined) {
      throw new Error(`${name}: missing $defs.result`);
    }
    const resultBody = interfaceBody(result);
    lines.push(`export interface ${prefix}Result {`);
    if (resultBody.length > 0) {
      lines.push(...resultBody);
    }
    lines.push('}', '');
  }

  return { output: lines.join('\n'), toolCount: tools.length };
}

const outputPath = parseArgs(process.argv.slice(2));
const { output, toolCount } = generate();
mkdirSync(dirname(outputPath), { recursive: true });
writeFileSync(outputPath, output, 'utf8');
process.stdout.write(`generated ${outputPath} from ${toolCount} tool schemas\n`);
