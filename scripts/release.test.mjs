import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';

import {
  archiveName,
  binaryName,
  buildLdflags,
  formatSums,
  mcpBinaryName,
  parseSums,
  sha256File,
  sumsLine,
  verifyDir,
} from './release.mjs';

function tempDir(t) {
  const dir = mkdtempSync(join(tmpdir(), 'antakarsa-release-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  return dir;
}

function writeFile(dir, name, content) {
  writeFileSync(join(dir, name), content);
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
