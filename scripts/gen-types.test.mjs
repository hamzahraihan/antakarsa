import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';

const repoRoot = resolve(fileURLToPath(new URL('..', import.meta.url)));
const generator = join(repoRoot, 'scripts', 'gen-types.mjs');
const committed = join(repoRoot, 'packages', 'types', 'src', 'generated.ts');

function generateInto(target) {
  const result = spawnSync(process.execPath, [generator, '--out', target], {
    cwd: repoRoot,
    encoding: 'utf8',
  });
  assert.equal(result.status, 0, `generator failed: ${result.stderr}`);
  return readFileSync(target);
}

test('gen-types is deterministic and drift-free', () => {
  const tempDir = mkdtempSync(join(tmpdir(), 'antakarsa-gen-types-'));
  try {
    const target = join(tempDir, 'generated.ts');
    const first = generateInto(target);
    const second = generateInto(target);
    assert.deepEqual(second, first, 'two consecutive runs must be byte-identical');
    assert.deepEqual(first, readFileSync(committed), 'committed generated.ts must match generator output');
  } finally {
    rmSync(tempDir, { recursive: true, force: true });
  }
});
