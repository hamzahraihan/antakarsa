import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { delimiter, join } from 'node:path';
import test from 'node:test';

import {
  archiveName,
  binaryName,
  buildAndPackage,
  buildLdflags,
  collectSumsEntries,
  formatSums,
  mcpBinaryName,
  npmPlatform,
  parseSums,
  platformPackageName,
  pluginManifestForRelease,
  renderPlatformManifest,
  selectTargets,
  sha256File,
  stagePlatformPackage,
  sumsLine,
  TARGETS,
  verifyDir,
} from './release.mjs';

const platformTemplate = readFileSync(new URL('./platform-package.json', import.meta.url), 'utf8');

function tempDir(t) {
  const dir = mkdtempSync(join(tmpdir(), 'antakarsa-release-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  return dir;
}

function writeFile(dir, name, content) {
  const path = join(dir, name);
  mkdirSync(join(path, '..'), { recursive: true });
  writeFileSync(path, content);
}

function hash(content) {
  return createHash('sha256').update(content).digest('hex');
}

test('names binaries and archives per target', () => {
  assert.equal(binaryName('linux'), 'antakarsa');
  assert.equal(binaryName('windows'), 'antakarsa.exe');
  assert.equal(mcpBinaryName('linux'), 'antakarsa-mcp');
  assert.equal(mcpBinaryName('windows'), 'antakarsa-mcp.exe');
  assert.equal(archiveName('1.4.0', 'darwin', 'arm64'), 'antakarsa-1.4.0-darwin-arm64.tar.gz');
});

test('windowsgui ldflags apply only to the GUI sibling build', () => {
  assert.match(buildLdflags('1.4.0', true), /-H=windowsgui/);
  assert.match(buildLdflags('1.4.0', true), /BinaryVersion=1\.4\.0/);
  assert.ok(!buildLdflags('1.4.0').includes('windowsgui'));
  assert.ok(!buildLdflags('1.4.0', false).includes('-H='));
});

test('selectTargets returns every target when none are named', () => {
  assert.deepEqual(selectTargets(), TARGETS);
  assert.deepEqual(selectTargets([]), TARGETS);
});

test('selectTargets resolves names in request order without duplicates', () => {
  assert.deepEqual(selectTargets(['windows-arm64', 'linux-amd64', 'windows-arm64']), [
    { goos: 'windows', goarch: 'arm64' },
    { goos: 'linux', goarch: 'amd64' },
  ]);
});

test('selectTargets rejects an unknown target and lists the known ones', () => {
  assert.throws(() => selectTargets(['linux-riscv64']), /unknown target: linux-riscv64/);
  assert.throws(() => selectTargets(['linux-riscv64']), /linux-amd64/);
});

// buildAndPackage shells out to go, tar and npm. The tests below swap in fakes
// (a JS npm through npm_execpath, shell scripts for go/tar on PATH) so the
// packaging layout is covered without building the real repo or paying the
// real toolchain's minutes.
const fakeNpm = `import { readFileSync, readdirSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

function walk(dir, prefix = '') {
  const files = [];
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const rel = prefix === '' ? entry.name : prefix + '/' + entry.name;
    if (entry.isDirectory()) files.push(...walk(join(dir, entry.name), rel));
    else files.push(rel);
  }
  return files;
}

const staged = process.argv[3];
const destination = process.argv[5];
const manifest = JSON.parse(readFileSync(join(staged, 'package.json'), 'utf8'));
const name = manifest.name.replace('@', '').replace('/', '-');
writeFileSync(join(destination, name + '-' + manifest.version + '.tgz'), JSON.stringify(manifest));
let binFiles = [];
try { binFiles = walk(join(staged, 'bin')).sort(); } catch { binFiles = []; }
if (process.env.FAKE_NPM_REPORT) {
  writeFileSync(join(process.env.FAKE_NPM_REPORT, name + '.json'), JSON.stringify({ name: manifest.name, manifest, binFiles }));
}
`;

function installFakeNpm(t, reportDir) {
  const script = join(tempDir(t), 'fake-npm.mjs');
  writeFileSync(script, fakeNpm);
  const previous = { npm_execpath: process.env.npm_execpath, FAKE_NPM_REPORT: process.env.FAKE_NPM_REPORT };
  process.env.npm_execpath = script;
  process.env.FAKE_NPM_REPORT = reportDir;
  t.after(() => {
    for (const [key, value] of Object.entries(previous)) {
      if (value === undefined) delete process.env[key];
      else process.env[key] = value;
    }
  });
}

// go and tar fakes write the file the real command would produce. Only usable
// where spawnSync can execute a shebang script (POSIX).
function installFakeBuildTools(t) {
  const bin = tempDir(t);
  writeFile(bin, 'go', `#!/bin/sh
out=""
prev=""
for arg in "$@"; do
  if [ "$prev" = "-o" ]; then out="$arg"; fi
  prev="$arg"
done
mkdir -p "$(dirname "$out")"
echo "fake binary $out" > "$out"
`);
  writeFile(bin, 'tar', `#!/bin/sh
mkdir -p "$(dirname "$2")"
echo "fake archive" > "$2"
`);
  chmodSync(join(bin, 'go'), 0o755);
  chmodSync(join(bin, 'tar'), 0o755);
  const previous = process.env.PATH;
  process.env.PATH = bin + delimiter + previous;
  t.after(() => {
    process.env.PATH = previous;
  });
}

test('buildAndPackage refuses an output directory it cannot create', (t) => {
  const dir = tempDir(t);
  const file = join(dir, 'not-a-directory');
  writeFileSync(file, 'x');
  assert.throws(
    () => buildAndPackage('1.4.0', join(file, 'out'), []),
    (error) => ['ENOTDIR', 'ENOENT'].includes(error.code),
  );
});

test('buildAndPackage stages the npm packages and their checksums', (t) => {
  const out = tempDir(t);
  const reportDir = tempDir(t);
  installFakeNpm(t, reportDir);
  const releaseDir = buildAndPackage('1.4.0', out, []);
  assert.equal(releaseDir, join(out, '1.4.0'));
  for (const name of ['antakarsa-types', 'antakarsa-opencode-v2-plugin', 'antakarsa-pi-plugin']) {
    assert.ok(existsSync(join(releaseDir, `${name}-1.4.0.tgz`)), `missing ${name} tarball`);
  }
  assert.deepEqual(verifyDir(releaseDir, '1.4.0'), { ok: true, problems: [] });
  const plugin = JSON.parse(readFileSync(join(reportDir, 'antakarsa-opencode-v2-plugin.json'), 'utf8'));
  assert.equal(plugin.manifest.version, '1.4.0');
  // No targets staged, so the bundled bin/ is dropped and nothing replaces it.
  assert.deepEqual(plugin.binFiles, []);
});

const posixOnly = process.platform === 'win32'
  ? { skip: 'spawnSync cannot execute shell-script fakes on Windows' }
  : {};

test('buildAndPackage builds, archives and stages a single target', posixOnly, (t) => {
  const out = tempDir(t);
  const reportDir = tempDir(t);
  installFakeNpm(t, reportDir);
  installFakeBuildTools(t);
  const releaseDir = buildAndPackage('1.4.0', out, [{ goos: 'linux', goarch: 'amd64' }]);
  assert.equal(releaseDir, join(out, '1.4.0'));
  for (const rel of [
    'bin/linux-amd64/antakarsa',
    'bin/linux-amd64/antakarsa-mcp',
    'antakarsa-1.4.0-linux-amd64.tar.gz',
    'antakarsa-linux-amd64-1.4.0.tgz',
  ]) {
    assert.ok(existsSync(join(releaseDir, rel)), `missing ${rel}`);
  }
  assert.deepEqual(verifyDir(releaseDir, '1.4.0'), { ok: true, problems: [] });
  const plugin = JSON.parse(readFileSync(join(reportDir, 'antakarsa-pi-plugin.json'), 'utf8'));
  assert.deepEqual(plugin.binFiles, ['linux-amd64/antakarsa', 'linux-amd64/antakarsa-mcp']);
});

test('checksum lines round-trip through parseSums', () => {
  const content = 'binary\n';
  const line = sumsLine(hash(content), 'antakarsa-linux-amd64.tar.gz');
  const parsed = parseSums(`${line}\n`);
  assert.deepEqual(parsed, [{ hash: hash(content), name: 'antakarsa-linux-amd64.tar.gz' }]);
  assert.equal(formatSums(parsed), `${line}\n`);
});

test('parseSums rejects a malformed line', () => {
  assert.throws(() => parseSums('not a checksum\n'), /malformed checksum line/);
});

test('verifyDir accepts matching files', (t) => {
  const dir = tempDir(t);
  writeFile(dir, 'a.txt', 'alpha');
  writeFile(dir, 'SHA256SUMS', formatSums([{ hash: sha256File(join(dir, 'a.txt')), name: 'a.txt' }]));
  const result = verifyDir(dir);
  assert.deepEqual(result, { ok: true, problems: [] });
});

test('verifyDir reports a checksum mismatch', (t) => {
  const dir = tempDir(t);
  writeFile(dir, 'a.txt', 'alpha');
  writeFile(dir, 'SHA256SUMS', formatSums([{ hash: hash('other'), name: 'a.txt' }]));
  const result = verifyDir(dir);
  assert.equal(result.ok, false);
  assert.deepEqual(result.problems, ['checksum mismatch: a.txt']);
});

test('verifyDir reports a missing file', (t) => {
  const dir = tempDir(t);
  writeFile(dir, 'SHA256SUMS', formatSums([{ hash: hash('alpha'), name: 'gone.txt' }]));
  const result = verifyDir(dir);
  assert.equal(result.ok, false);
  assert.deepEqual(result.problems, ['missing file: gone.txt']);
});

test('verifyDir rejects an unlisted archive and another release', (t) => {
  const dir = tempDir(t);
  writeFile(dir, 'antakarsa-1.3.0-linux-amd64.tar.gz', 'old');
  writeFile(dir, 'antakarsa-1.4.0-linux-amd64.tar.gz', 'new');
  writeFile(dir, 'SHA256SUMS', formatSums([
    { hash: sha256File(join(dir, 'antakarsa-1.4.0-linux-amd64.tar.gz')), name: 'antakarsa-1.4.0-linux-amd64.tar.gz' },
  ]));
  const result = verifyDir(dir, '1.4.0');
  assert.equal(result.ok, false);
  assert.ok(result.problems.includes('unlisted artifact: antakarsa-1.3.0-linux-amd64.tar.gz'));
  assert.ok(result.problems.includes('artifact from another release: antakarsa-1.3.0-linux-amd64.tar.gz'));
});

test('collectSumsEntries covers top-level archives and loose bin/ binaries', (t) => {
  const dir = tempDir(t);
  writeFile(dir, 'antakarsa-1.4.0-linux-amd64.tar.gz', 'archive');
  writeFile(dir, 'bin/linux-amd64/antakarsa', 'linux-binary');
  writeFile(dir, 'bin/linux-amd64/antakarsa-mcp', 'linux-mcp');
  writeFile(dir, 'bin/windows-amd64/antakarsa.exe', 'windows-binary');
  writeFile(dir, 'bin/windows-amd64/antakarsa-mcp.exe', 'windows-mcp');

  const entries = collectSumsEntries(dir);

  assert.deepEqual(entries.map((entry) => entry.name), [
    'antakarsa-1.4.0-linux-amd64.tar.gz',
    'bin/linux-amd64/antakarsa',
    'bin/linux-amd64/antakarsa-mcp',
    'bin/windows-amd64/antakarsa-mcp.exe',
    'bin/windows-amd64/antakarsa.exe',
  ]);
  writeFile(dir, 'SHA256SUMS', formatSums(entries));
  assert.deepEqual(verifyDir(dir, '1.4.0'), { ok: true, problems: [] });
  // Regenerating over an existing SHA256SUMS does not list the sums file.
  assert.ok(!collectSumsEntries(dir).some((entry) => entry.name === 'SHA256SUMS'));
});

test('verifyDir re-hashes listed entries under subdirectories', (t) => {
  const dir = tempDir(t);
  writeFile(dir, 'bin/linux-amd64/antakarsa', 'linux-binary');
  writeFile(dir, 'SHA256SUMS', formatSums([
    { hash: hash('tampered'), name: 'bin/linux-amd64/antakarsa' },
  ]));
  const result = verifyDir(dir);
  assert.equal(result.ok, false);
  assert.deepEqual(result.problems, ['checksum mismatch: bin/linux-amd64/antakarsa']);
});

test('verifyDir refuses an unlisted file under bin/ even without a version', (t) => {
  const dir = tempDir(t);
  writeFile(dir, 'bin/linux-amd64/antakarsa', 'linux-binary');
  writeFile(dir, 'bin/linux-amd64/antakarsa-mcp', 'linux-mcp');
  writeFile(dir, 'SHA256SUMS', formatSums([
    { hash: sha256File(join(dir, 'bin/linux-amd64/antakarsa')), name: 'bin/linux-amd64/antakarsa' },
  ]));
  const result = verifyDir(dir);
  assert.equal(result.ok, false);
  assert.deepEqual(result.problems, ['unlisted artifact: bin/linux-amd64/antakarsa-mcp']);
});

test('platform packages map Go targets onto npm package names and os/cpu', () => {
  assert.equal(platformPackageName('linux', 'amd64'), '@antakarsa/linux-amd64');
  assert.equal(platformPackageName('windows', 'arm64'), '@antakarsa/windows-arm64');
  assert.deepEqual(npmPlatform('windows', 'amd64'), { os: 'win32', cpu: 'x64' });
  assert.deepEqual(npmPlatform('darwin', 'arm64'), { os: 'darwin', cpu: 'arm64' });
  assert.deepEqual(npmPlatform('linux', 'arm64'), { os: 'linux', cpu: 'arm64' });
  for (const { goos, goarch } of TARGETS) {
    const { os, cpu } = npmPlatform(goos, goarch);
    assert.ok(['linux', 'darwin', 'win32'].includes(os));
    assert.ok(['x64', 'arm64'].includes(cpu));
  }
});

test('the platform template renders a valid manifest for every target', () => {
  for (const { goos, goarch } of TARGETS) {
    const manifest = JSON.parse(renderPlatformManifest(platformTemplate, { version: '1.4.0', goos, goarch }));
    assert.equal(manifest.name, platformPackageName(goos, goarch));
    assert.equal(manifest.version, '1.4.0');
    assert.equal(manifest.license, 'UNLICENSED');
    assert.deepEqual(manifest.os, [npmPlatform(goos, goarch).os]);
    assert.deepEqual(manifest.cpu, [npmPlatform(goos, goarch).cpu]);
    assert.deepEqual(manifest.files, ['bin']);
    assert.equal(manifest.bin.antakarsa, `bin/${goos}-${goarch}/${binaryName(goos)}`);
    assert.equal(manifest.bin['antakarsa-mcp'], `bin/${goos}-${goarch}/${mcpBinaryName(goos)}`);
  }
});

test('renderPlatformManifest rejects an unknown placeholder', () => {
  assert.throws(
    () => renderPlatformManifest('{"name":"{{nope}}"}', { version: '1.4.0', goos: 'linux', goarch: 'amd64' }),
    /unknown platform package template placeholder: nope/,
  );
});

test('stagePlatformPackage writes its manifest and only its target binaries', (t) => {
  const releaseDir = tempDir(t);
  const staged = join(tempDir(t), 'package');
  writeFile(releaseDir, 'bin/linux-amd64/antakarsa', 'linux-binary');
  writeFile(releaseDir, 'bin/linux-amd64/antakarsa-mcp', 'linux-mcp');
  writeFile(releaseDir, 'bin/darwin-arm64/antakarsa', 'darwin-binary');

  stagePlatformPackage({
    releaseDir,
    stagedDir: staged,
    version: '1.4.0',
    goos: 'linux',
    goarch: 'amd64',
    template: platformTemplate,
  });

  const manifest = JSON.parse(readFileSync(join(staged, 'package.json'), 'utf8'));
  assert.equal(manifest.name, '@antakarsa/linux-amd64');
  assert.equal(readFileSync(join(staged, 'bin/linux-amd64/antakarsa'), 'utf8'), 'linux-binary');
  assert.equal(readFileSync(join(staged, 'bin/linux-amd64/antakarsa-mcp'), 'utf8'), 'linux-mcp');
  assert.throws(() => readFileSync(join(staged, 'bin/darwin-arm64/antakarsa')), /ENOENT/);
});

test('pluginManifestForRelease versions the manifest and its platform deps', () => {
  const source = {
    name: '@antakarsa/opencode-v2-plugin',
    type: 'module',
    dependencies: { '@opentui/solid': '^0.4.5' },
  };
  const manifest = pluginManifestForRelease(source, '1.4.0', [
    { goos: 'linux', goarch: 'amd64' },
    { goos: 'windows', goarch: 'arm64' },
  ]);
  assert.equal(manifest.version, '1.4.0');
  assert.deepEqual(manifest.optionalDependencies, {
    '@antakarsa/linux-amd64': '1.4.0',
    '@antakarsa/windows-arm64': '1.4.0',
  });
  assert.deepEqual(manifest.dependencies, { '@opentui/solid': '^0.4.5' });
  // The source manifest is never mutated.
  assert.equal(source.version, undefined);
  assert.equal(source.optionalDependencies, undefined);
});

test('pluginManifestForRelease keeps unrelated optional dependencies and defaults to every target', () => {
  const manifest = pluginManifestForRelease(
    { optionalDependencies: { 'some-other-package': '^1.0.0' } },
    '2.0.0',
    [{ goos: 'darwin', goarch: 'arm64' }],
  );
  assert.deepEqual(manifest.optionalDependencies, {
    'some-other-package': '^1.0.0',
    '@antakarsa/darwin-arm64': '2.0.0',
  });

  const all = pluginManifestForRelease({}, '2.0.0');
  assert.equal(Object.keys(all.optionalDependencies).length, TARGETS.length);
});
