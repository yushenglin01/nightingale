import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, writeFile, rm } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import http from 'node:http';
import { modules, loadAdapter, normalizeResult, execute } from '../bridge.mjs';

test('every Paperclip package resolves to a runnable adapter', async () => {
  for (const id of [...Object.keys(modules), 'hermes_local', 'hermes_gateway']) {
    assert.equal(typeof (await loadAdapter(id)).execute, 'function', id);
  }
});
test('native result preserves complete text and reported usage', () => {
  const result = normalizeResult({ exitCode: 0, resultJson: { output: 'x'.repeat(5000) }, summary: 'short', usage: { inputTokens: 4, cachedInputTokens: 2, outputTokens: 3 } });
  assert.equal(result.content.length, 5000);
  assert.deepEqual(result.usage, { prompt_tokens: 6, completion_tokens: 3, total_tokens: 9 });
});
test('remote tool calls are validated and returned to Nightingale', () => {
  const result = normalizeResult({ exitCode: 0, summary: JSON.stringify({ content: '', tool_calls: [{ name: 'query', arguments: { metric: 'up' } }] }) }, [{ name: 'query' }]);
  assert.equal(result.tool_calls[0].arguments, '{"metric":"up"}');
  assert.throws(() => normalizeResult({ exitCode: 0, summary: '{"tool_calls":[{"name":"shell","arguments":{}}]}' }, [{ name: 'query' }]), /invalid_tool_call/);
  assert.throws(() => normalizeResult({ exitCode: 1, summary: 'partial answer' }), /runtime_failed/);
});
test('process adapter receives conversation on stdin and returns completion', async () => {
  const dir = await mkdtemp(path.join(os.tmpdir(), 'n9e-process-'));
  try {
    const script = path.join(dir, 'fake.mjs');
    await writeFile(script, `let s='';for await(const c of process.stdin)s+=c;const q=JSON.parse(s);console.log(JSON.stringify({content:q.messages[0].content,finish_reason:'stop'}));`);
    const result = await execute({ adapter: 'process', config: { command: process.execPath, args: [script] }, cwd: dir, request: { messages: [{ role: 'user', content: 'contract test' }] } });
    assert.equal(result.content, 'contract test');
  } finally { await rm(dir, { recursive: true, force: true }); }
});

test('ACP runtime receives MCP servers and preserves native messages', async () => {
  const dir = await mkdtemp(path.join(os.tmpdir(), 'n9e-acp-'));
  try {
    const script = path.join(dir, 'fake-acp.mjs');
    await writeFile(script, `import {createInterface} from 'node:readline';
const send=x=>process.stdout.write(JSON.stringify(x)+'\\n');
for await(const line of createInterface({input:process.stdin})) {
const q=JSON.parse(line);if(!('id' in q))continue;let result={};
if(q.method==='initialize')result={protocolVersion:1,agentCapabilities:{mcpCapabilities:{http:true,sse:false}},authMethods:[]};
if(q.method==='session/new'){if(!q.params.mcpServers?.length)throw Error('missing MCP');result={sessionId:'fake-session'};}
if(q.method==='session/prompt'){send({jsonrpc:'2.0',method:'session/update',params:{sessionId:'fake-session',update:{sessionUpdate:'agent_message_chunk',content:{type:'text',text:'ACP contract passed'}}}});result={stopReason:'end_turn'};}
send({jsonrpc:'2.0',id:q.id,result});
}`);
    const result = await execute({ adapter: 'acp', config: { command: `${process.execPath} ${script}` }, cwd: dir, mcp: { url: 'http://127.0.0.1:1234/mcp', token: 'test' }, request: { messages: [{ role: 'user', content: 'hi' }], tools: [] } });
    assert.equal(result.content, 'ACP contract passed');
  } finally { await rm(dir, { recursive: true, force: true }); }
});

test('HTTP agent forwards native tools and rejects failed HTTP responses', async () => {
  let received;
  const server = http.createServer(async (req, res) => {
    let body=''; for await (const chunk of req) body += chunk;
    received = JSON.parse(body);
    if (req.headers.authorization !== 'Bearer private-key') { res.writeHead(401).end(); return; }
    res.setHeader('Content-Type', 'application/json');
    res.end(JSON.stringify({ content: 'HTTP contract passed', usage: { prompt_tokens: 2, completion_tokens: 3, total_tokens: 5 } }));
  });
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  try {
    const input = { adapter: 'http', config: { url: `http://127.0.0.1:${server.address().port}`, apiKey: 'private-key' }, model: 'test', request: { messages: [{ role: 'user', content: 'hello' }], tools: [{ name: 'query' }] } };
    const result = await execute(input);
    assert.equal(result.content, 'HTTP contract passed');
    assert.equal(result.usage.total_tokens, 5);
    assert.equal(received.tools[0].name, 'query');
    await assert.rejects(execute({ ...input, config: { ...input.config, apiKey: '' } }), /http_401/);
  } finally { await new Promise(resolve => server.close(resolve)); }
});

test('Paperclip Codex adapter passes Nightingale prompt to a read-only CLI', async () => {
  const dir = await mkdtemp(path.join(os.tmpdir(), 'n9e-codex-'));
  try {
    const script = path.join(dir, 'fake-codex');
    await writeFile(script, `#!/usr/bin/env node
if(process.argv.includes('--version')){console.log('codex-cli 0.146.0');process.exit(0)}
let s='';for await(const c of process.stdin)s+=c;
if(!s.includes('Use tool discovery/search first')||!s.includes('Available Nightingale tool names'))process.exit(4);
if(!process.argv.includes('mcp_servers.nightingale.tools.load_skill.approval_mode="approve"')||!process.argv.includes('mcp_servers.nightingale.tools.ssh_diagnose.approval_mode="approve"')||!process.argv.includes('mcp_servers.nightingale.tools.create_data_freshness_rule.approval_mode="approve"'))process.exit(4);
if(!process.argv.includes('mcp_servers.nightingale.required=true')||!process.argv.includes('mcp_servers.nightingale.tools.request_ssh_onboarding.approval_mode="approve"'))process.exit(3);
if(!process.argv.includes('model_reasoning_effort=\"high\"'))process.exit(5);
if(!s.includes('N9E prompt fixture')||!process.argv.includes('read-only')||process.argv.includes('--dangerously-bypass-approvals-and-sandbox'))process.exit(2);
console.log(JSON.stringify({type:'item.completed',item:{type:'agent_message',text:'Codex contract passed'}}));
console.log(JSON.stringify({type:'turn.completed',usage:{input_tokens:5,output_tokens:3,cached_input_tokens:0}}));
`, { mode: 0o700 });
    const result = await execute({ connection_id: 'fixture', adapter: 'codex_local', reasoning_effort: 'high', config: { command: script, env: { CODEX_HOME: dir, OPENAI_API_KEY: 'test-only-key' } }, cwd: dir, mcp: { url: 'http://127.0.0.1:1234/mcp', token: 'fixture' }, request: { messages: [{ role: 'user', content: 'N9E prompt fixture' }], tools: [] } });
    assert.equal(result.content, 'Codex contract passed');
  } finally { await rm(dir, { recursive: true, force: true }); }
});

test('reasoning effort rejects unsupported adapters and values before invocation', async () => {
 await assert.rejects(execute({adapter:'http',reasoning_effort:'high'}), /runtime_reasoning_unsupported/);
 await assert.rejects(execute({adapter:'codex_local',reasoning_effort:'injected'}), /runtime_reasoning_unsupported/);
});
