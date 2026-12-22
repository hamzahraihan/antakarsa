#!/usr/bin/env node
import { spawnSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { cpSync, mkdirSync, readdirSync, readFileSync, rmSync, statSync, writeFileSync, existsSync } from 'node:fs';
import { dirname, join, relative, resolve } from 'node:path';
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

// Per-platform npm packages carry one target's binaries each, esbuild-style:
// @antakarsa/<goos>-<goarch>. Their os/cpu fields let npm install only the
// one that matches the host out of a plugin's optionalDependencies.
export const PLATFORM_SCOPE = '@antakarsa';
export const PACKAGE_LICENSE = 'UNLICENSED';
const platformTemplatePath = join(repoRoot, 'scripts', 'platform-package.json');

export function platformPackageName(goos, goarch) {
  return `${PLATFORM_SCOPE}/${goos}-${goarch}`;
}

// npm speaks Node's platform/arch names, not Go's: win32, x64.
export function npmPlatform(goos, goarch) {
  const os = goos === 'windows' ? 'win32' : goos;
  const cpu = goarch === 'amd64' ? 'x64' : goarch;
  return { os, cpu };
}

// renderPlatformManifest fills the JSON template. Every {{placeholder}} must
// be known, so a typo in the template fails loudly instead of shipping.
export function renderPlatformManifest(template, { version, goos, goarch }) {
  const { os, cpu } = npmPlatform(goos, goarch);
  const values = {
    name: platformPackageName(goos, goarch),
    version,
    goos,
    goarch,
    os,
    cpu,
    license: PACKAGE_LICENSE,
    binary: binaryName(goos),
    mcpBinary: mcpBinaryName(goos),
  };
  return template.replace(/\{\{(\w+)\}\}/g, (match, key) => {
    if (!(key in values)) {
      throw new Error(`unknown platform package template placeholder: ${key}`);
    }
    return values[key];
  });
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

// SHA256SUMS names are platform-relative paths with forward slashes, so a
// sums file verifies the same release tree on every host. Listed names read
// back may use either separator; normalize before comparing.
export function toPosixPath(path) {
  return path.split(/[\\/]+/).join('/');
}

function walkFiles(root) {
  const files = [];
  const walk = (current) => {
    const entries = readdirSync(current, { withFileTypes: true })
      .sort((a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0));
    for (const entry of entries) {
      const path = join(current, entry.name);
      if (entry.isDirectory()) {
        walk(path);
      } else if (entry.isFile()) {
        files.push(path);
      } else {
        // Symlinks and friends: follow once, so a linked file under bin/
        // cannot hide from the unlisted-file check.
        try {
          if (statSync(path).isDirectory()) {
            walk(path);
          } else if (statSync(path).isFile()) {
            files.push(path);
          }
        } catch {
          // Broken link: nothing to hash or list.
        }
      }
    }
  };
  walk(root);
  return files;
}

// collectSumsEntries hashes every top-level file in dir plus, recursively,
// every file under bin/ (bin/<goos>-<goarch>/antakarsa[.exe] and its
// antakarsa-mcp[.exe] sibling), so the loose binaries install.mjs copies
// are covered by SHA256SUMS exactly like the archives. The top-level
// archive names and line format are unchanged; bin/ names sort in with them.
export function collectSumsEntries(dir) {
  const entries = [];
  for (const name of readdirSync(dir).sort()) {
    if (name === sumsName) {
      continue;
    }
    const path = join(dir, name);
    if (statSync(path).isFile()) {
      entries.push({ name, hash: sha256File(path) });
    }
  }
  const binDir = join(dir, 'bin');
  if (existsSync(binDir) && statSync(binDir).isDirectory()) {
    for (const path of walkFiles(binDir)) {
      entries.push({ name: toPosixPath(relative(dir, path)), hash: sha256File(path) });
    }
  }
  entries.sort((a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0));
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
    listed.add(toPosixPath(entry.name));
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
  // Loose binaries under bin/ are what install.mjs copies and later
  // executes, so they get the same fail-closed treatment as archives:
  // every file there must be listed, with or without a version. Listed
  // entries under subdirectories are already re-hashed by the loop above
  // via join(dir, entry.name), which accepts the forward-slash names
  // collectSumsEntries writes.
  const binDir = join(dir, 'bin');
  if (existsSync(binDir) && statSync(binDir).isDirectory()) {
    for (const path of walkFiles(binDir)) {
      const name = toPosixPath(relative(dir, path));
      if (!listed.has(name)) {
        problems.push(`unlisted artifact: ${name}`);
      }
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
  const options = { version: '', out: defaultOut, verify: '', targets: [] };
  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i];
    if (arg === '--target') {
      const value = argv[++i];
      if (value === undefined || value === '') {
        throw new Error('--target requires a value');
      }
      for (const name of value.split(',')) {
        if (name !== '') {
          options.targets.push(name);
        }
      }
      continue;
    }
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

// selectTargets resolves --target names (goos-goarch) against TARGETS.
// Without names every target is selected, which is the combined
// multi-platform release. With names only those platforms are built and
// staged, so a per-platform npm package carries just its own binaries.
export function selectTargets(names = []) {
  if (names.length === 0) {
    return TARGETS;
  }
  const selected = [];
  for (const name of names) {
    const target = TARGETS.find((candidate) => `${candidate.goos}-${candidate.goarch}` === name);
    if (target === undefined) {
      throw new Error(`unknown target: ${name} (expected ${TARGETS.map((candidate) => `${candidate.goos}-${candidate.goarch}`).join(', ')})`);
    }
    if (!selected.includes(target)) {
      selected.push(target);
    }
  }
  return selected;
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

// pluginManifestForRelease is what a release publishes: the source manifest
// with the release version and optionalDependencies on every platform package
// this release staged. Injecting them here rather than tracking them in the
// source manifests keeps the checked-in package-lock files in sync and keeps a
// local `npm install` from chasing packages that are not on the registry yet.
export function pluginManifestForRelease(manifest, version, targets = TARGETS) {
  const optionalDependencies = {};
  for (const { goos, goarch } of targets) {
    optionalDependencies[platformPackageName(goos, goarch)] = version;
  }
  return {
    ...manifest,
    version,
    optionalDependencies: { ...manifest.optionalDependencies, ...optionalDependencies },
  };
}

// stagePlatformPackage writes one @antakarsa/<goos>-<goarch> package: its
// manifest plus only that target's two binaries, in the bundled layout the
// plugins and doctor already resolve (bin/<goos>-<goarch>/).
export function stagePlatformPackage({ releaseDir, stagedDir, version, goos, goarch, template }) {
  rmSync(stagedDir, { recursive: true, force: true });
  mkdirSync(stagedDir, { recursive: true });
  writeFileSync(join(stagedDir, 'package.json'), renderPlatformManifest(template, { version, goos, goarch }));
  const stagedBin = join(stagedDir, 'bin', `${goos}-${goarch}`);
  mkdirSync(stagedBin, { recursive: true });
  for (const name of [binaryName(goos), mcpBinaryName(goos)]) {
    cpSync(join(releaseDir, 'bin', `${goos}-${goarch}`, name), join(stagedBin, name));
  }
  return stagedDir;
}

export function buildAndPackage(version, outDir, targets = TARGETS) {
  const releaseDir = join(outDir, version);
  mkdirSync(releaseDir, { recursive: true });
  for (const { goos, goarch } of targets) {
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
  // One npm package per target, so an install pulls only the platform it
  // runs on. The template is filled per target and packed next to the Go
  // archives; every tarball is later covered by SHA256SUMS like the rest.
  const platformTemplate = readFileSync(platformTemplatePath, 'utf8');
  for (const { goos, goarch } of targets) {
    const stage = join(outDir, '.stage', `platform-${goos}-${goarch}`);
    const staged = join(stage, 'package');
    stagePlatformPackage({
      releaseDir,
      stagedDir: staged,
      version,
      goos,
      goarch,
      template: platformTemplate,
    });
    run(npm.command, [...npm.args, 'pack', staged, '--pack-destination', releaseDir]);
    rmSync(stage, { recursive: true, force: true });
  }

  for (const pkg of ['packages/types', 'packages/opencode-v2-plugin', 'packages/pi-plugin']) {
    // A release ships a staged copy with the release version so npm can
    // name and pack it. Nothing tracked is modified.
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
    const isPlugin = pkg !== 'packages/types';
    const released = isPlugin
      ? pluginManifestForRelease(manifest, version, targets)
      : { ...manifest, version };
    writeFileSync(manifestPath, JSON.stringify(released, null, 2) + '\n');
    if (isPlugin) {
      // Bundled npm layout: drop the freshly built binaries (console and
      // GUI sibling) for the targets this release covers into the staged
      // package's bin/, replacing any stale dev-tree copy the source copy
      // carried along. A combined release stages every target; a
      // per-platform release stages only its own, since locateBinary
      // resolves one bin/<goos>-<goarch>/ pair at runtime.
      rmSync(join(staged, 'bin'), { recursive: true, force: true });
      for (const { goos, goarch } of targets) {
        const stagedBin = join(staged, 'bin', `${goos}-${goarch}`);
        mkdirSync(stagedBin, { recursive: true });
        for (const name of [binaryName(goos), mcpBinaryName(goos)]) {
          cpSync(join(releaseDir, 'bin', `${goos}-${goarch}`, name), join(stagedBin, name));
        }
      }
    }
    run(npm.command, [...npm.args, 'pack', staged, '--pack-destination', releaseDir]);
    rmSync(stage, { recursive: true, force: true });
  }

  const entries = collectSumsEntries(releaseDir);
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
  const releaseDir = buildAndPackage(options.version, options.out, selectTargets(options.targets));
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
