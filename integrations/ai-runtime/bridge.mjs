// Paperclip adapter boundary. Only normalized results leave this process.
import { randomUUID } from 'node:crypto';
import { createInterface } from 'node:readline';
import { spawn } from 'node:child_process';
import { writeFile, rm } from 'node:fs/promises';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

export const modules = {
  codex_local: '@paperclipai/adapter-codex-local/server',
  claude_local: '@paperclipai/adapter-claude-local/server',
  cursor: '@paperclipai/adapter-cursor-local/server',
  gemini_local: '@paperclipai/adapter-gemini-local/server',
  grok_local: '@paperclipai/adapter-grok-local/server',
  kimi_local: '@paperclipai/adapter-kimi-local/server',
  opencode_local: '@paperclipai/adapter-opencode-local/server',
  pi_local: '@paperclipai/adapter-pi-local/server',
  cursor_cloud: '@paperclipai/adapter-cursor-cloud/server',
  openclaw_gateway: '@paperclipai/adapter-openclaw-gateway/server',
};
export async function loadAdapter(id) {
  if (id === 'hermes_local' || id === 'hermes_gateway') {
    const module = await import('@paperclipai/hermes-paperclip-adapter');
    return id === 'hermes_local' ? module.createHermesLocalServerAdapter() : module.createHermesGatewayServerAdapter();
  }
  if (!modules[id]) throw new Error('unknown_adapter');
  return import(modules[id]);
}
export function normalizeResult(result, tools = []) {
  if (result.timedOut) throw new Error('runtime_timeout');
  if (result.errorMessage || result.errorCode || (result.exitCode != null && result.exitCode !== 0)) {
    const detail = String(result.errorMessage || result.errorCode || '').toLowerCase();
    if (/quota|rate.limit|usage.limit/.test(detail)) throw new Error('runtime_quota_exceeded');
    if (/auth|login|sign.in|credential|api.key/.test(detail)) throw new Error('runtime_auth_required');
    if (/model.*(not.found|unavailable|invalid|unsupported)/.test(detail)) throw new Error('runtime_model_unavailable');
    throw new Error(result.errorFamily || 'runtime_failed');
  }
  const raw = result.resultJson;
  let content = raw?.output ?? raw?.result ?? result.summary ?? '';
  if (typeof content !== 'string') content = result.summary ?? '';
  let response = { content, finish_reason: 'stop' };
  // Gateways without dynamic MCP use a structured completion envelope. Calls
  // still run through Nightingale's native authorization and transcript loop.
  const trimmed = content.trim().replace(/^```(?:json)?\s*/, '').replace(/\s*```$/, '');
  if (trimmed.startsWith('{')) {
    try {
      const value = JSON.parse(trimmed);
      if (value.error) throw new Error('runtime_failed');
      if (typeof value.content === 'string') response.content = value.content;
      if (value.usage && ['prompt_tokens', 'completion_tokens', 'total_tokens'].every(k => Number.isFinite(value.usage[k]) && value.usage[k] >= 0)) response.usage = value.usage;
      if (Array.isArray(value.tool_calls) && value.tool_calls.length) {
        const names = new Set(tools.map(t => t.name));
        response.tool_calls = value.tool_calls.map(t => {
          if (!names.has(t.name)) throw new Error('invalid_tool_call');
          const args = typeof t.arguments === 'string' ? JSON.parse(t.arguments) : t.arguments;
          if (!args || typeof args !== 'object' || Array.isArray(args)) throw new Error('invalid_tool_arguments');
          return { id: randomUUID(), name: t.name, arguments: JSON.stringify(args) };
        });
        response.finish_reason = 'tool_calls';
      }
    } catch (error) {
      if (['invalid_tool_call', 'invalid_tool_arguments', 'runtime_failed'].includes(error.message)) throw error;
    }
  }
  if (!response.content && !response.tool_calls?.length) throw new Error('runtime_no_content');
  if (result.usage) {
    const input = result.usage.inputTokens + (result.usage.cachedInputTokens || 0);
    response.usage = { prompt_tokens: input, completion_tokens: result.usage.outputTokens, total_tokens: input + result.usage.outputTokens };
  }
  return response;
}
async function runCommand(command, args, input, cwd) {
  return new Promise((resolve, reject) => {
    const child = spawn(command, args, { cwd, env: process.env, stdio: ['pipe', 'pipe', 'pipe'] });
    let output = '';
    child.stdout.on('data', chunk => { output += chunk; if (output.length > 8 * 1024 * 1024) { child.kill('SIGKILL'); reject(new Error('runtime_output_too_large')); } });
    child.stderr.resume();
    child.on('error', () => reject(new Error('runtime_command_unavailable')));
    child.on('close', code => code === 0 ? resolve(output) : reject(new Error('runtime_failed')));
    child.stdin.end(input);
  });
}
async function acp(request, prompt) {
  const names = { cursor: 'cursor', gemini_local: 'gemini', grok_local: 'grok-build', kimi_local: 'kimi', opencode_local: 'opencode', pi_local: 'pi', copilot: 'copilot', antigravity: 'antigravity' };
  const file = path.join(request.cwd, `mcp-${randomUUID()}.json`);
  await writeFile(file, JSON.stringify({ mcpServers: [{ name: 'nightingale', type: 'http', url: request.mcp.url, headers: [{ name: 'Authorization', value: `Bearer ${request.mcp.token}` }] }] }), { mode: 0o600 });
  try {
    const args = [fileURLToPath(new URL('./node_modules/acpx/dist/cli.js', import.meta.url)), '--format', 'json', '--json-strict', '--no-fs', '--no-terminal', '--non-interactive-permissions', 'deny', '--mcp-config', file, '--cwd', request.cwd];
    // Approval requests for external tools are denied; Nightingale MCP tools are
    // separately authorized inside the existing agent loop.
    args.push('--deny-all');
    if (request.model && request.model !== 'default') args.push('--model', request.model);
    if (request.adapter === 'acp') {
      if (!request.config.command) throw new Error('runtime_command_required');
      args.push('--agent', request.config.command, 'exec', '--file', '-');
    } else args.push(names[request.adapter], 'exec', '--file', '-');
    const output = await runCommand(process.execPath, args, prompt, request.cwd);
    let text = '';

    for (const line of output.split('\n')) {
      try {
        const event = JSON.parse(line);
        const update = event.params?.update ?? event.update ?? event;
        if (update.sessionUpdate === 'agent_message_chunk' && update.content?.type === 'text') text += update.content.text;
        if (event.type === 'text' && typeof event.text === 'string') text += event.text;

      } catch { /* non-protocol diagnostics are discarded */ }
    }
    if (!text) throw new Error('runtime_no_content');
    return { exitCode: 0, summary: text };
  } finally { await rm(file, { force: true }); }
}
export async function execute(request) {
  if (request.reasoning_effort && (request.adapter !== "codex_local" || !["none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra"].includes(request.reasoning_effort))) throw new Error("runtime_reasoning_unsupported");
  const config = { ...(request.config || {}), cwd: request.cwd, model: request.model === 'default' ? undefined : request.model, timeoutSec: request.timeout_sec || 300, graceSec: 2, dangerouslySkipPermissions: false, dangerouslyBypassApprovalsAndSandbox: false };
  const conversation = JSON.stringify(request.request.messages);
  const native = !['hermes_local', 'cursor_cloud', 'hermes_gateway', 'openclaw_gateway'].includes(request.adapter);
  const guidance = native
    ? 'You are the Nightingale monitoring assistant. Use Nightingale MCP tools to perform monitoring operations. Use tool discovery/search first when a Nightingale tool is deferred or not visible. Do not use shell, filesystem, browser, or unrelated tools. Conversation messages below include system instructions and tool results. Continue the conversation with the next assistant response.'
    : 'You are the Nightingale monitoring assistant. Do not execute local tools or modify files. Respond with a JSON object {"content":"answer", "tool_calls":[{"name":"tool name","arguments":{}}]}. Use only the declared Nightingale tools. Nightingale will execute these calls with the current user permissions and provide results in the next request.';
  const investigation = ' For incident investigation, continue relevant authorized read-only checks until evidence supports the cause or a concrete blocker. Do not ask whether to continue routine diagnostics. After approved changes, inspect actual results and automatically verify fresh service/log/metric evidence. Never bypass command approval or claim capabilities absent from the declared tools.';
  const prompt = guidance + investigation + '\nConversation:\n' + conversation + (native ? '\nAvailable Nightingale tool names (discover them when deferred):\n' + JSON.stringify((request.request.tools || []).map(tool => tool.name)) : '\nTools:\n' + JSON.stringify(request.request.tools || []));
  if (request.adapter === 'http') {
    const url = new URL(config.url);
    if (!['http:', 'https:'].includes(url.protocol) || url.username || url.password) throw new Error('invalid_endpoint');
    const response = await fetch(url, { method: 'POST', redirect: 'error', headers: { 'Content-Type': 'application/json', ...(config.apiKey ? { Authorization: `Bearer ${config.apiKey}` } : {}), ...config.headers }, body: JSON.stringify({ ...request.request, model: request.model }), signal: AbortSignal.timeout((request.timeout_sec || 300) * 1000) });
    if (!response.ok) throw new Error(`http_${response.status}`);
    const body = await response.text();
    if (body.length > 8 * 1024 * 1024) throw new Error('runtime_output_too_large');
    return normalizeResult({ exitCode: 0, summary: body }, request.request.tools);
  }
  if (request.adapter === 'process') {
    if (!config.command || (config.args && !Array.isArray(config.args))) throw new Error('invalid_process_config');
    const output = await runCommand(config.command, config.args || [], JSON.stringify({ ...request.request, model: request.model }) + '\n', request.cwd);
    return normalizeResult({ exitCode: 0, summary: output }, request.request.tools);
  }
  if (['cursor', 'gemini_local', 'grok_local', 'kimi_local', 'opencode_local', 'pi_local', 'copilot', 'antigravity', 'acp'].includes(request.adapter)) return normalizeResult(await acp(request, prompt), request.request.tools);
  const adapter = await loadAdapter(request.adapter);
  config.engine = 'cli';
  if (request.adapter === 'codex_local') config.modelReasoningEffort = request.reasoning_effort || undefined;
  config.promptTemplate = '{{context.n9ePrompt}}';
  if (request.adapter === 'codex_local') {
    // Wait for the tool catalog. SSH tools enforce chat-bound grants in the
    // server; proposals cannot execute without authenticated UI approval.
    config.extraArgs = ['--skip-git-repo-check', '--sandbox', 'read-only',
      '-c', 'mcp_servers.nightingale.required=true',
      '-c', 'mcp_servers.nightingale.tools.request_ssh_onboarding.approval_mode="approve"',
      '-c', 'mcp_servers.nightingale.tools.get_ssh_onboarding_status.approval_mode="approve"',
      ...['list_ssh_hosts', 'connect_ssh_host', 'request_ssh_access', 'list_ssh_sessions', 'ssh_diagnose', 'propose_ssh_command', 'get_ssh_command_result', 'load_skill', 'list_targets', 'get_target_realtime_status', 'query_host_metrics_window', 'list_datasources', 'query_prometheus', 'query_log', 'create_data_freshness_rule'].flatMap(name => ['-c', `mcp_servers.nightingale.tools.${name}.approval_mode="approve"`])];
  }
  if (request.adapter === 'claude_local') config.extraArgs = ['--allowedTools', 'mcp__nightingale__*', '--disallowedTools', 'Bash,Read,Write,Edit,Glob,Grep,WebFetch,WebSearch,Agent'];
  if (request.adapter === 'openclaw_gateway') config.payloadTemplate = { ...config.payloadTemplate, message: prompt };
  if (request.adapter === 'hermes_local') config.toolsets = 'none';
  if (request.adapter === 'hermes_gateway') { config.payloadTemplate = { ...config.payloadTemplate, input: prompt }; config.instructions = guidance; }
  const children = [];
  const stopChildren = () => { for (const child of children) { try { process.kill(child.processGroupId ? -child.processGroupId : child.pid, 'SIGKILL'); } catch {} } };
  process.once('SIGTERM', () => { stopChildren(); process.exit(143); });
  const result = await adapter.execute({
    runId: randomUUID(), agent: { id: request.connection_id, companyId: 'nightingale', name: 'Nightingale', adapterType: request.adapter, adapterConfig: config },
    runtime: { sessionId: null, sessionParams: null, sessionDisplayId: null, taskKey: null }, config,
    context: { n9ePrompt: prompt, conversationMode: true, prompt, message: prompt },
    runtimeMcp: { getServers: () => [{ name: 'nightingale', url: request.mcp.url, token: request.mcp.token, connectionId: request.connection_id }] },
    onLog: async () => {}, onMeta: async () => {}, onSpawn: async (child) => { children.push(child); },
  });
  return normalizeResult(result, request.request.tools);
}
if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const reader = createInterface({ input: process.stdin });
  for await (const line of reader) {
    try {
      const request = JSON.parse(line);
      const result = await execute(request);
      process.stdout.write(JSON.stringify({ result }) + '\n');
    } catch (error) {
      // Never forward raw provider errors: they may contain credentials or URLs.
      const safe = /^(runtime_[a-z_]+|invalid_[a-z_]+|unknown_adapter|http_\d{3}|provider_quota|configuration|transient_upstream)$/.test(error.message) ? error.message : 'runtime_failed';
      process.stdout.write(JSON.stringify({ error: safe }) + '\n');
    }
    process.exit(0);
  }
}
