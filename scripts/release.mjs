#!/usr/bin/env node
import { spawnSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { cpSync, mkdirSync, readdirSync, readFileSync, rmSync, statSync, writeFileSync, existsSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

const repoRoot = resolve(fileURLToPath(new URL('..', import.meta.url)));
const defaultOut = join(repoRoot, 'dist');
const sumsName = 'SHA256SUMS';

// Every target is built with CGO_ENABLED=0 so the binary is static. The
// layout matches doctor.locateBinary: bin/<goos>-<goarch>/antakarsa[.exe].
export const TARGETS = [
  { goos: 'linux', goarch: 'amd64' },
  { goos: 'linux', goarch: 'arm64' },
  { goos: 'darwin', goarch: 'amd64' },
  { goos: 'darwin', goarch: 'arm64' },
  { goos: 'windows', goarch: 'amd64' },
  { goos: 'windows', goarch: 'arm64' },
];

export function binaryName(goos) {
  return goos === 'windows' ? 'antakarsa.exe' : 'antakarsa';
}

// The GUI-subsystem sibling built from cmd/antakarsa-mcp. It serves MCP,
// events, list-tasks and --version exactly like antakarsa, but built with
// -H=windowsgui on Windows it allocates no console window (and no paired
// conhost) when a host spawns it, even one that ignores windowsHide.
export function mcpBinaryName(goos) {
  return goos === 'windows' ? 'antakarsa-mcp.exe' : 'antakarsa-mcp';
}

export function archiveName(version, goos, goarch) {
  return `antakarsa-${version}-${goos}-${goarch}.tar.gz`;
}

export function sha256File(path) {
  return createHash('sha256').update(readFileSync(path)).digest('hex');
}

export function sumsLine(hash, name) {
  return `${hash}  ${name}`;
}

export function formatSums(entries) {
  return `${entries.map((entry) => sumsLine(entry.hash, entry.name)).join('\n')}\n`;
}

export function parseSums(text) {
  const entries = [];
  for (const raw of text.split(/\r?\n/)) {
    const line = raw.trim();
    if (line === '') {
      continue;
    }
    const match = /^([0-9a-f]{64}) {2}(.+)$/.exec(line);
    if (match === null) {
      throw new Error(`malformed checksum line: ${JSON.stringify(raw)}`);
    }
    entries.push({ hash: match[1], name: match[2] });
  }
  return entries;
}

// verifyDir re-hashes every file named in <dir>/SHA256SUMS and reports each
// missing file or mismatch. With a version, archives from another release are
// rejected too, so a mixed-version artifact set never installs.
export function verifyDir(dir, version) {
  const sumsPath = join(dir, sumsName);
  let entries;
  try {
    entries = parseSums(readFileSync(sumsPath, 'utf8'));
  } catch (error) {
    return { ok: false, problems: [error.message] };
  }
  const problems = [];
  const listed = new Set();
  for (const entry of entries) {
    listed.add(entry.name);
    const path = join(dir, entry.name);
    let actual;
    try {
      if (!statSync(path).isFile()) {
        problems.push(`not a file: ${entry.name}`);
        continue;
      }
      actual = sha256File(path);
    } catch {
      problems.push(`missing file: ${entry.name}`);
      continue;
    }
    if (actual !== entry.hash) {
      problems.push(`checksum mismatch: ${entry.name}`);
    }
  }
  if (version !== undefined) {
    for (const name of readdirSync(dir)) {
      const path = join(dir, name);
      if (!statSync(path).isFile() || name === sumsName) {
        continue;
      }
      if (!name.endsWith('.tar.gz') && !name.endsWith('.tgz')) {
        continue;
      }
      if (!listed.has(name)) {
        problems.push(`unlisted artifact: ${name}`);
      }
      // Go archives end -<version>-<goos>, npm shims end -<version>.tgz.
      if (!name.includes(`-${version}-`) && !name.includes(`-${version}.`)) {
        problems.push(`artifact from another release: ${name}`);
      }
    }
  }
  return { ok: problems.length === 0, problems };
}

export function parseArgs(argv) {
  const options = { version: '', out: defaultOut, verify: '' };
  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i];
    if (arg === '--version') {
      const value = argv[++i];
      if (value === undefined || value === '') {
        throw new Error('--version requires a value');
      }
      options.version = value.replace(/^v/, '');
      continue;
    }
    if (arg === '--out') {
      const value = argv[++i];
      if (value === undefined || value === '') {
        throw new Error('--out requires a path');
      }
      options.out = resolve(value);
      continue;
    }
    if (arg === '--verify') {
      const value = argv[++i];
      if (value === undefined || value === '') {
        throw new Error('--verify requires a directory');
      }
      options.verify = resolve(value);
      continue;
    }
    throw new Error(`unknown argument: ${arg}`);
  }
  return options;
}

function run(command, args, options) {
  const result = spawnSync(command, args, { stdio: 'inherit', windowsHide: true, ...options });
  if (result.error !== undefined) {
    throw new Error(`${command}: ${result.error.message}`);
  }
  if (result.status !== 0) {
    throw new Error(`${command} exited ${result.status}`);
  }
}

// npmInvocation returns a spawnable command and leading args for npm. Node 22+
// refuses to spawn npm.cmd/.bat without a shell, so the JavaScript CLI shipped
// next to the running node binary is the safe path on Windows; POSIX keeps a
// plain npm lookup.
function npmInvocation() {
  const candidates = [
    process.env.npm_execpath,
    join(dirname(process.execPath), 'node_modules', 'npm', 'bin', 'npm-cli.js'),
  ].filter((candidate) => candidate !== undefined && candidate !== '');
  for (const candidate of candidates) {
    if (existsSync(candidate)) {
      return { command: process.execPath, args: [candidate] };
    }
  }
  if (process.platform !== 'win32') {
    return { command: 'npm', args: [] };
  }
  throw new Error('cannot locate npm-cli.js next to the running node; run this with npm installed');
}

// binaryVersionSymbol is the link-time variable a release stamps, so the
// binary reports the release version it shipped in rather than the source
// default. It must stay in step with internal/contract.BinaryVersion's package
// path, which is the module path in go.mod.
const binaryVersionSymbol = 'github.com/hamzahraihan/antakarsa/internal/contract.BinaryVersion';

// The -ldflags value for a release build: strip symbols and stamp the
// release version. gui adds -H=windowsgui, which release builds set only
// for Windows targets of the antakarsa-mcp sibling (never the console
// antakarsa binary, never a default/source build).
export function buildLdflags(version, gui = false) {
  return `-s -w${gui ? ' -H=windowsgui' : ''} -X ${binaryVersionSymbol}=${version}`;
}

function buildAndPackage(version, outDir) {
  const releaseDir = join(outDir, version);
  mkdirSync(releaseDir, { recursive: true });
  for (const { goos, goarch } of TARGETS) {
    const binDir = join(releaseDir, 'bin', `${goos}-${goarch}`);
    mkdirSync(binDir, { recursive: true });
    const buildEnv = { ...process.env, CGO_ENABLED: '0', GOOS: goos, GOARCH: goarch };
    run('go', [
      'build', '-trimpath',
      '-ldflags', buildLdflags(version),
      '-o', join(binDir, binaryName(goos)),
      './cmd/antakarsa',
    ], { cwd: repoRoot, env: buildEnv });
    // The GUI-subsystem sibling ships beside antakarsa in every tarball
    // and bundled layout, so hosts find it next to the resolved binary.
    // windowsgui is a Windows-only subsystem flag.
    run('go', [
      'build', '-trimpath',
      '-ldflags', buildLdflags(version, goos === 'windows'),
      '-o', join(binDir, mcpBinaryName(goos)),
      './cmd/antakarsa-mcp',
    ], { cwd: repoRoot, env: buildEnv });
    run('tar', [
      '-czf', join(releaseDir, archiveName(version, goos, goarch)),
      '-C', releaseDir, join('bin', `${goos}-${goarch}`),
    ]);
  }

  const npm = npmInvocation();
  for (const pkg of ['packages/opencode-v2-plugin', 'packages/pi-plugin']) {
    // The packages in this repo are private and unversioned in source; a
    // release ships a staged copy with the release version so npm can name
    // and pack it. Nothing tracked is modified.
    const source = join(repoRoot, pkg);
    const stage = join(outDir, '.stage', pkg.replace(/[\\/]/g, '-'));
    const staged = join(stage, 'package');
    rmSync(stage, { recursive: true, force: true });
    mkdirSync(stage, { recursive: true });
    cpSync(source, staged, {
      recursive: true,
      filter: (path) => !/[\\/](node_modules|\.git)([\\/]|$)/.test(path),
    });
    const manifestPath = join(staged, 'package.json');
    const manifest = JSON.parse(readFileSync(manifestPath, 'utf8'));
    manifest.version = version;
    writeFileSync(manifestPath, JSON.stringify(manifest, null, 2) + '\n');
    // Bundled npm layout: drop the freshly built binaries (console and
    // GUI sibling, every target) into the staged package's bin/, over
    // any stale dev-tree copy the source copy carried along.
    for (const { goos, goarch } of TARGETS) {
      const stagedBin = join(staged, 'bin', `${goos}-${goarch}`);
      mkdirSync(stagedBin, { recursive: true });
      for (const name of [binaryName(goos), mcpBinaryName(goos)]) {
        cpSync(join(releaseDir, 'bin', `${goos}-${goarch}`, name), join(stagedBin, name));
      }
    }
    run(npm.command, [...npm.args, 'pack', staged, '--pack-destination', releaseDir]);
    rmSync(stage, { recursive: true, force: true });
  }

  const entries = readdirSync(releaseDir)
    .filter((name) => name !== sumsName && statSync(join(releaseDir, name)).isFile())
    .sort()
    .map((name) => ({ name, hash: sha256File(join(releaseDir, name)) }));
  writeFileSync(join(releaseDir, sumsName), formatSums(entries));
  return releaseDir;
}

function main(argv) {
  const options = parseArgs(argv);
  if (options.verify !== '') {
    const result = verifyDir(options.verify, options.version === '' ? undefined : options.version);
    for (const problem of result.problems) {
      console.error(problem);
    }
    if (!result.ok) {
      process.exitCode = 1;
      return;
    }
    console.log(`checksums verified in ${options.verify}`);
    return;
  }
  if (options.version === '') {
    throw new Error('release requires --version <version>');
  }
  const releaseDir = buildAndPackage(options.version, options.out);
  const result = verifyDir(releaseDir, options.version);
  if (!result.ok) {
    for (const problem of result.problems) {
      console.error(problem);
    }
    process.exitCode = 1;
    return;
  }
  console.log(`release ${options.version} written to ${releaseDir}`);
}

const invoked = process.argv[1] !== undefined
  && import.meta.url === pathToFileURL(resolve(process.argv[1])).href;

if (invoked) {
  try {
    main(process.argv.slice(2));
  } catch (error) {
    console.error(`release: ${error.message}`);
    process.exitCode = 1;
  }
}
