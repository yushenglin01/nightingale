import { spawn } from 'node:child_process';
import { createInterface } from 'node:readline';
import { fileURLToPath } from 'node:url';
import { writeFile, access } from 'node:fs/promises';
import path from 'node:path';
import { parseDeviceLoginPrompt } from '@paperclipai/adapter-codex-local/server';
import { parseSetupTokenPrompt, parseSetupTokenCredential } from '@paperclipai/adapter-claude-local/server';
import { parseGrokDeviceLoginPrompt } from '@paperclipai/adapter-grok-local/server';
import { refreshCodexModels } from './models.mjs';

const send = value => process.stdout.write(JSON.stringify(value) + '\n');
const input = createInterface({ input: process.stdin });
let child;
let buffer = '';
let lastPrompt = '';
let token;
let adapter;
let home;
input.on('line', async line => {
  try {
    const request = JSON.parse(line);
    if (child) {
      if (typeof request.code === 'string' && request.code.length < 4096 && !/[\r\n\x00]/.test(request.code)) child.stdin.write(request.code + '\r');
      return;
    }
    ({ adapter, home } = request);
    const specs = {
      codex_local: ['codex', 'login', '--device-auth'],
      claude_local: ['claude', 'setup-token'],
      grok_local: ['grok', 'login', '--device-auth'],
    };
    if (!specs[adapter]) throw new Error('unsupported');
    child = spawn('python3', [fileURLToPath(new URL('./login_pty.py', import.meta.url)), ...specs[adapter]], { env: process.env, stdio: ['pipe', 'pipe', 'pipe'] });
    child.on('error', () => { send({ status: 'error', error: 'login_command_unavailable' }); process.exit(1); });
    child.stdout.on('data', chunk => {
      buffer = (buffer + chunk.toString()).slice(-131072);
      let prompt;
      if (adapter === 'codex_local') prompt = parseDeviceLoginPrompt(buffer);
      if (adapter === 'grok_local') prompt = parseGrokDeviceLoginPrompt(buffer);
      if (adapter === 'claude_local') {
        prompt = parseSetupTokenPrompt(buffer);
        token = parseSetupTokenCredential(buffer) || token;
      }
      if (prompt) {
        const key = JSON.stringify(prompt);
        if (key !== lastPrompt) {
          lastPrompt = key;
          send({ status: 'waiting', prompt });
        }
      }
    });
    // Raw CLI output can contain credentials; it must never reach application logs.
    child.stderr.resume();
    child.on('close', async code => {
      try {
        if (code !== 0) throw new Error('failed');
        if (adapter === 'codex_local') await access(path.join(home, 'auth.json'));
        if (adapter === 'claude_local') {
          const credential = typeof token === 'string' ? token : token?.token;
          if (!credential) throw new Error('missing token');
          await writeFile(path.join(home, 'login-env.json'), JSON.stringify({ CLAUDE_CODE_OAUTH_TOKEN: credential }), { mode: 0o600 });
        }
        let catalogError;
        if (adapter === 'codex_local') {
          send({ status: 'syncing_models' });
          try {
            await refreshCodexModels({ home });
          } catch {
            // Authentication succeeded; discovery failure must not misreport it.
            catalogError = 'model_catalog_refresh_failed';
          }
        }
        await writeFile(path.join(home, 'login-complete'), new Date().toISOString(), { mode: 0o600 });
        send({ status: 'signed_in', ...(catalogError ? { error: catalogError } : {}) });
        process.exit(0);
      } catch {
        send({ status: 'error', error: 'login_incomplete' });
        process.exit(1);
      }
    });
  } catch {
    send({ status: 'error', error: 'login_start_failed' });
    process.exit(1);
  }
});
