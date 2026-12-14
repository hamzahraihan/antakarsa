#!/usr/bin/env node
import { cpSync, existsSync, mkdirSync, readFileSync, renameSync, rmSync, writeFileSync } from 'node:fs';
import { join, resolve } from 'node:path';
import { pathToFileURL } from 'node:url';

import { binaryName, mcpBinaryName, parseSums, sha256File, toPosixPath, verifyDir } from './release.mjs';

function hostGoos(platform = process.platform) {
  if (platform === 'win32') {
    return 'windows';
  }
  return platform;
}

function hostGoarch(arch = process.arch) {
  if (arch === 'x64') {
    return 'amd64';
  }
  return arch;
}

export function parseInstallArgs(argv) {
  const options = { from: '', to: '', version: '', goos: '', goarch: '' };
  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i];
    if (arg === '--from' || arg === '--to' || arg === '--version' || arg === '--goos' || arg === '--goarch') {
      const value = argv[++i];
      if (value === undefined || value === '') {
        throw new Error(`${arg} requires a value`);
      }
      options[arg.slice(2)] = arg === '--version' ? value.replace(/^v/, '') : value;
      continue;
    }
    throw new Error(`unknown argument: ${arg}`);
  }
  return options;
}

function removeStage(stage) {
  rmSync(stage, { recursive: true, force: true });
}

function siblingStage(to) {
  return `${to}.install-${process.pid}-${Date.now()}`;
}

// looseBinaryProblem re-hashes one loose binary from the chosen platform
// directory against its SHA256SUMS entry and returns null when it matches.
// verifyDir already covers listed entries and unlisted bin/ files; this
// per-binary check is the install-side guarantee that the exact file about
// to be copied (and later executed) is the listed one, and it refuses a
// binary with no checksum entry at all rather than trusting it on sight.
function looseBinaryProblem(from, relativePath) {
  let entries;
  try {
    entries = parseSums(readFileSync(join(from, 'SHA256SUMS'), 'utf8'));
  } catch (error) {
    return error.message;
  }
  const wanted = toPosixPath(relativePath);
  const entry = entries.find((candidate) => toPosixPath(candidate.name) === wanted);
  if (entry === undefined) {
    return `missing checksum entry: ${wanted}`;
  }
  let actual;
  try {
    actual = sha256File(join(from, entry.name));
  } catch {
    return `missing file: ${wanted}`;
  }
  return actual === entry.hash ? null : `checksum mismatch: ${wanted}`;
}

// install verifies the release directory before it touches the target, then
// builds the whole package in a sibling directory and renames it into place.
// A failed verification or a failed copy therefore leaves no partial package
// and never removes an existing installation.
export function install(from, to, options = {}) {
  const version = options.version === undefined || options.version === '' ? undefined : options.version;
  const goos = options.goos === undefined || options.goos === '' ? hostGoos() : options.goos;
  const goarch = options.goarch === undefined || options.goarch === '' ? hostGoarch() : options.goarch;
  const binary = binaryName(goos);
  const relative = join('bin', `${goos}-${goarch}`, binary);
  const mcpBinary = mcpBinaryName(goos);
  const relativeMcp = join('bin', `${goos}-${goarch}`, mcpBinary);

  const verified = verifyDir(from, version);
  if (!verified.ok) {
    return { ok: false, problems: verified.problems };
  }
  const source = join(from, relative);
  if (!existsSync(source)) {
    return { ok: false, problems: [`missing platform package: ${relative}`] };
  }
  const sourceMcp = join(from, relativeMcp);
  // Re-hash the loose binaries from the chosen platform dir before any
  // copy. The mcp sibling is optional in older releases (absent file =
  // install as before), but a present sibling with a missing entry or a
  // mismatch is refused, never copied unverified.
  const looseProblem = looseBinaryProblem(from, relative)
    ?? (existsSync(sourceMcp) ? looseBinaryProblem(from, relativeMcp) : null);
  if (looseProblem !== null) {
    return { ok: false, problems: [looseProblem] };
  }

  const stage = siblingStage(to);
  try {
    mkdirSync(join(stage, 'bin', `${goos}-${goarch}`), { recursive: true });
    cpSync(source, join(stage, relative));
    cpSync(source, join(stage, binary));
    // The GUI-subsystem sibling ships alongside in current releases;
    // copy it to both places when present so an installed tree (and a
    // PATH holding only the install root) resolves it beside antakarsa.
    // Older release dirs without it install as before, on fallback. A
    // present sibling was already re-hashed above, so only verified
    // bytes reach either copy.
    if (existsSync(sourceMcp)) {
      cpSync(sourceMcp, join(stage, relativeMcp));
      cpSync(sourceMcp, join(stage, mcpBinary));
    }
    writeFileSync(join(stage, 'install.json'), `${JSON.stringify({
      version: version === undefined ? null : version,
      goos,
      goarch,
      binary: relative,
    }, null, 2)}\n`);
  } catch (error) {
    removeStage(stage);
    return { ok: false, problems: [`install failed: ${error.message}`] };
  }

  try {
    rmSync(to, { recursive: true, force: true });
    renameSync(stage, to);
  } catch (error) {
    removeStage(stage);
    return { ok: false, problems: [`install failed: ${error.message}`] };
  }
  return { ok: true, problems: [], binary: join(to, relative) };
}

function main(argv) {
  const options = parseInstallArgs(argv);
  if (options.from === '' || options.to === '') {
    throw new Error('install requires --from <release dir> and --to <install dir>');
  }
  const result = install(resolve(options.from), resolve(options.to), {
    version: options.version,
    goos: options.goos,
    goarch: options.goarch,
  });
  for (const problem of result.problems) {
    console.error(problem);
  }
  if (!result.ok) {
    process.exitCode = 1;
    return;
  }
  console.log(`installed ${result.binary}`);
  console.log(`run ${join(resolve(options.to), binaryName(options.goos === '' ? hostGoos() : options.goos))} or add it to PATH`);
}

const invoked = process.argv[1] !== undefined
  && import.meta.url === pathToFileURL(resolve(process.argv[1])).href;

if (invoked) {
  try {
    main(process.argv.slice(2));
  } catch (error) {
    console.error(`install: ${error.message}`);
    process.exitCode = 1;
  }
}
