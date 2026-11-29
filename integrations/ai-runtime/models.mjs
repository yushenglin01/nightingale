import { spawn } from 'node:child_process';
import { readFile, rm, stat } from 'node:fs/promises';
import path from 'node:path';

// Discovery only: no thread, prompt, generation or tool execution is started.
// Invalidate the prior account's cache after login so the CLI must fetch again.
export async function refreshCodexModels({ home, command = 'codex', env = process.env, timeoutMs = 30000 }) {
  const cachePath = path.join(home, 'models_cache.json');
  const started = Date.now();
  try {
    await rm(cachePath, { force: true });
    await new Promise((resolve, reject) => {
      const child = spawn(command, ['app-server', '--listen', 'stdio://'], {
        cwd: home,
        env: { ...env, CODEX_HOME: home },
        stdio: ['pipe', 'pipe', 'pipe'],
      });
      let buffer = '';
      let bytes = 0;
      let settled = false;
      let initialized = false;
      const finish = (error) => {
        if (settled) return;
        settled = true;
        clearTimeout(timer);
        child.stdin.destroy();
        child.kill('SIGKILL');
        if (error) reject(new Error('model_catalog_refresh_failed'));
        else resolve();
      };
      const timer = setTimeout(() => finish(true), timeoutMs);
      const send = (message) => child.stdin.write(JSON.stringify(message) + '\n');
      child.on('error', () => finish(true));
      child.on('close', () => finish(true));
      child.stdin.on('error', () => finish(true));
      // Provider output can contain account details; never forward it to logs.
      child.stderr.resume();
      child.stdout.on('data', (chunk) => {
        bytes += chunk.length;
        if (bytes > 8 * 1024 * 1024) return finish(true);
        buffer += chunk.toString();
        let end;
        while (!settled && (end = buffer.indexOf('\n')) >= 0) {
          const line = buffer.slice(0, end);
          buffer = buffer.slice(end + 1);
          try {
            const message = JSON.parse(line);
            if (message.id === 1 && !initialized) {
              if (message.error || !message.result) return finish(true);
              initialized = true;
              send({ method: 'initialized', params: {} });
              // model/list refreshes and persists the full catalog, even when
              // returning one page. The existing Go reader filters safe fields.
              send({ id: 2, method: 'model/list', params: { includeHidden: false, limit: 1 } });
            } else if (message.id === 2 && initialized) {
              finish(message.error || !Array.isArray(message.result?.data));
            }
          } catch {
            finish(true);
          }
        }
      });
      send({ id: 1, method: 'initialize', params: { clientInfo: { name: 'nightingale-model-catalog', version: '1.0.0' } } });
    });
    if ((await stat(cachePath)).size > 8 * 1024 * 1024) throw new Error('oversized');
    const cache = JSON.parse(await readFile(cachePath, 'utf8'));
    // The CLI can return built-in models on network failure. Only a freshly
    // persisted provider catalog proves that account discovery succeeded.
    if (!Array.isArray(cache.models) || !(Date.parse(cache.fetched_at) >= started - 1000)) throw new Error('not refreshed');
    return { fetched_at: cache.fetched_at };
  } catch {
    // Never leave an unverified catalog from the previous login or a fallback.
    await rm(cachePath, { force: true }).catch(() => {});
    throw new Error('model_catalog_refresh_failed');
  }
}
