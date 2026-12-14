import assert from 'node:assert/strict';
import { existsSync, mkdirSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import test from 'node:test';

import { install } from './install.mjs';
import { formatSums, sha256File } from './release.mjs';

function tempDir(t) {
  const dir = join(process.env.TEMP ?? process.env.TMPDIR ?? '.', `antakarsa-install-${process.pid}-${Date.now()}-${Math.random().toString(16).slice(2)}`);
  mkdirSync(dir, { recursive: true });
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  return dir;
}

function release(t, files, extra = []) {
  const dir = tempDir(t);
  for (const [name, content] of Object.entries(files)) {
    const path = join(dir, name);
    mkdirSync(join(path, '..'), { recursive: true });
    writeFileSync(path, content);
  }
  const entries = Object.keys(files).sort().map((name) => ({ name, hash: sha256File(join(dir, name)) }));
  for (const { name, content } of extra) {
    const path = join(dir, name);
    mkdirSync(join(path, '..'), { recursive: true });
    writeFileSync(path, content);
  }
  writeFileSync(join(dir, 'SHA256SUMS'), formatSums(entries));
  return dir;
}

const platform = join('bin', 'linux-amd64', 'antakarsa');
const platformMcp = join('bin', 'linux-amd64', 'antakarsa-mcp');

test('installs the platform binary and a launcher copy atomically', (t) => {
  const from = release(t, { [platform]: 'linux-binary' });
  const to = tempDir(t);
  const target = join(to, 'install');

  const result = install(from, target, { goos: 'linux', goarch: 'amd64' });

  assert.equal(result.ok, true, result.problems.join('; '));
  assert.equal(readFileSync(join(target, platform), 'utf8'), 'linux-binary');
  assert.equal(readFileSync(join(target, 'antakarsa'), 'utf8'), 'linux-binary');
  const manifest = JSON.parse(readFileSync(join(target, 'install.json'), 'utf8'));
  assert.deepEqual(manifest, { version: null, goos: 'linux', goarch: 'amd64', binary: platform });
});

test('installs the antakarsa-mcp sibling beside the binary when the release ships it', (t) => {
  const from = release(t, { [platform]: 'linux-binary', [platformMcp]: 'linux-mcp-binary' });
  const to = join(tempDir(t), 'install');

  const result = install(from, to, { goos: 'linux', goarch: 'amd64' });

  assert.equal(result.ok, true, result.problems.join('; '));
  assert.equal(readFileSync(join(to, platformMcp), 'utf8'), 'linux-mcp-binary');
  assert.equal(readFileSync(join(to, 'antakarsa-mcp'), 'utf8'), 'linux-mcp-binary');
});

test('records the requested release version in the manifest', (t) => {
  const from = release(t, {
    [platform]: 'linux-binary',
    'antakarsa-1.4.0-linux-amd64.tar.gz': 'archive',
  });
  const to = join(tempDir(t), 'install');

  const result = install(from, to, { version: '1.4.0', goos: 'linux', goarch: 'amd64' });

  assert.equal(result.ok, true, result.problems.join('; '));
  const manifest = JSON.parse(readFileSync(join(to, 'install.json'), 'utf8'));
  assert.equal(manifest.version, '1.4.0');
});

test('refuses a checksum mismatch and leaves no partial package', (t) => {
  const from = release(t, { [platform]: 'linux-binary' });
  writeFileSync(join(from, platform), 'tampered');
  const to = join(tempDir(t), 'install');

  const result = install(from, to, { goos: 'linux', goarch: 'amd64' });

  assert.equal(result.ok, false);
  assert.deepEqual(result.problems, [`checksum mismatch: ${platform}`]);
  assert.equal(existsSync(to), false);
  const leftovers = readdirSync(join(to, '..')).filter((name) => name.startsWith('install.install-'));
  assert.deepEqual(leftovers, []);
});

test('refuses a missing file and never removes an existing installation', (t) => {
  const from = release(t, { [platform]: 'linux-binary' });
  rmSync(join(from, platform));
  const root = tempDir(t);
  const to = join(root, 'install');
  mkdirSync(to, { recursive: true });
  writeFileSync(join(to, 'sentinel'), 'keep');

  const result = install(from, to, { goos: 'linux', goarch: 'amd64' });

  assert.equal(result.ok, false);
  assert.equal(result.problems.length, 1);
  assert.match(result.problems[0], /missing file:/);
  assert.equal(readFileSync(join(to, 'sentinel'), 'utf8'), 'keep');
});

test('refuses a tampered antakarsa-mcp sibling and leaves no partial package', (t) => {
  const from = release(t, { [platform]: 'linux-binary', [platformMcp]: 'linux-mcp-binary' });
  writeFileSync(join(from, platformMcp), 'tampered');
  const to = join(tempDir(t), 'install');

  const result = install(from, to, { goos: 'linux', goarch: 'amd64' });

  assert.equal(result.ok, false);
  assert.deepEqual(result.problems, [`checksum mismatch: ${platformMcp}`]);
  assert.equal(existsSync(to), false);
});

test('refuses a loose binary with no checksum entry', (t) => {
  // Old-style sums: only the archive is listed; the loose bin/ binary the
  // install would copy has no entry and must not be trusted on sight.
  const from = release(
    t,
    { 'antakarsa-1.4.0-linux-amd64.tar.gz': 'archive' },
    [{ name: platform, content: 'linux-binary' }],
  );
  const to = join(tempDir(t), 'install');

  const result = install(from, to, { goos: 'linux', goarch: 'amd64' });

  assert.equal(result.ok, false);
  assert.ok(result.problems.some((problem) => /unlisted artifact: bin\/linux-amd64\/antakarsa$/.test(problem)), result.problems.join('; '));
  assert.equal(existsSync(to), false);
});

test('refuses a platform the release does not contain', (t) => {
  const from = release(t, { [platform]: 'linux-binary' });
  const to = join(tempDir(t), 'install');

  const result = install(from, to, { goos: 'windows', goarch: 'amd64' });

  assert.equal(result.ok, false);
  assert.deepEqual(result.problems, [`missing platform package: ${join('bin', 'windows-amd64', 'antakarsa.exe')}`]);
  assert.equal(existsSync(to), false);
});
