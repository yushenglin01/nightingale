import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, writeFile, readFile, rm } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import { refreshCodexModels } from '../models.mjs';

async function fixture(t, mode) {
  const home = await mkdtemp(path.join(os.tmpdir(), 'n9e-models-'));
  t.after(() => rm(home, { recursive: true, force: true }));
  await writeFile(path.join(home, 'models_cache.json'), JSON.stringify({ fetched_at: new Date().toISOString(), models: [{ slug: 'old-account' }] }));
  const command = path.join(home, 'codex');
  await writeFile(command, `#!${process.execPath}
import { createInterface } from 'node:readline';
import { existsSync, writeFileSync } from 'node:fs';
import path from 'node:path';
const mode = ${JSON.stringify(mode)};
const cache = path.join(process.env.CODEX_HOME, 'models_cache.json');
if (existsSync(cache) || !process.argv.includes('app-server')) process.exit(2);
for await (const line of createInterface({ input: process.stdin })) {
  const q = JSON.parse(line);
  if (q.method === 'initialize') console.log(JSON.stringify({ id: q.id, result: {} }));
  if (q.method !== 'model/list') continue;
  if (mode === 'timeout') continue;
  if (mode === 'early-exit') process.exit(1);
  if (mode === 'error') { console.error('secret-token'); console.log(JSON.stringify({ id: q.id, error: { message: 'secret-token' } })); continue; }
  if (mode !== 'fallback') writeFileSync(cache, JSON.stringify({ fetched_at: mode === 'stale' ? '2000-01-01T00:00:00Z' : new Date().toISOString(), models: [{ slug: 'new-a', visibility: 'list' }, { slug: 'new-b', visibility: 'list' }] }));
  console.log(JSON.stringify({ id: q.id, result: { data: [{ model: 'new-a' }], nextCursor: 'second-page' } }));
}
`, { mode: 0o700 });
  return { home, command };
}

test('login discovery replaces a prior account catalog and keeps the full provider cache', async (t) => {
  const options = await fixture(t, 'success');
  const result = await refreshCodexModels(options);
  assert.ok(Date.parse(result.fetched_at));
  const cache = JSON.parse(await readFile(path.join(options.home, 'models_cache.json'), 'utf8'));
  assert.deepEqual(cache.models.map(m => m.slug), ['new-a', 'new-b']);
});

for (const mode of ['error', 'early-exit', 'fallback', 'stale', 'timeout']) {
  test(`discovery rejects ${mode} without exposing credentials or claiming fallback is fresh`, async (t) => {
    const options = await fixture(t, mode);
    await assert.rejects(refreshCodexModels({ ...options, timeoutMs: 1000 }), { message: 'model_catalog_refresh_failed' });
    await assert.rejects(readFile(path.join(options.home, 'models_cache.json')), { code: 'ENOENT' });
  });
}
