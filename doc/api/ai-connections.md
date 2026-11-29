# LLM subscription and Agent connections

Connections are managed inside **Nightingale AI → LLM management**, using the
existing create/edit LLM drawer. Select `Subscription / Agent`, create or select
a connection, enter a model ID (or `default`), test, and save. Existing API
configurations and the AI assistant's authorization/tool loop remain in place.

## Adapter inventory

The inventory follows Paperclip's usable adapters and native-runner profiles.
The retired `acpx_local` entry is represented by ACP; `paperclip_runner` is a
host implementation, so its individual provider profiles are exposed instead.

| Adapter | Authentication | Execution |
| --- | --- | --- |
| Codex / ChatGPT | Device login, local CLI login, API key | Paperclip Codex CLI adapter, read-only sandbox, native MCP |
| Claude Code | Setup-token browser login, local login, API key | Paperclip Claude adapter, restricted tools, native MCP |
| Cursor CLI | Local login or API key | ACP |
| Gemini CLI | Local Google login or API key | ACP |
| Grok Build | Device login, local login or API key | ACP |
| Kimi Code | Local login or API key | ACP |
| OpenCode | Client-managed providers and accounts | ACP |
| Pi | Client-managed providers/accounts or API key | ACP |
| Hermes Agent | Client-managed account or API key | Paperclip Hermes adapter, toolsets disabled |
| GitHub Copilot | Client login or personal access token | ACP; token is supplied through `COPILOT_GITHUB_TOKEN` |
| Google Antigravity | Client-managed account | Experimental ACP profile; requires a compatible installed runtime |
| ACP Agent | Operator-configured ACP command | ACP with dynamic Nightingale MCP tools |
| Cursor Cloud | Cursor API key and repository/environment | Paperclip cloud adapter |
| OpenClaw Gateway | Gateway URL and pairing credentials | Paperclip WebSocket adapter |
| Hermes Gateway | Gateway URL and credentials | Paperclip HTTP/SSE adapter |
| HTTP Agent | Endpoint and optional credentials | Nightingale generation JSON over HTTP |
| Process Agent | Operator-configured executable/arguments | Nightingale generation JSON over stdin/stdout |

OpenAI-compatible, Anthropic, Gemini, OpenRouter, and xAI APIs are available in
the original API form. A subscription account does not automatically grant
access to another provider or to paid API usage. No fallback from subscription
credentials to an inherited API key occurs.

Browser sign-in is currently managed in-page for Codex, Claude and Grok. Other
clients use the explicit **Use signed-in local CLI** option: first sign in with
their official client as the OS user running Nightingale. Antigravity is an
experimental upstream profile; selecting it is not evidence of account access.

## Installation

Requires Node.js 24.11+; browser login also requires Python 3 and a POSIX host.
Install the chosen official CLI separately. The adapter packages do not include
every vendor CLI or an account entitlement. Dependencies are locked in
`integrations/ai-runtime/package-lock.json` (Paperclip packages 2026.1117.0,
acpx 0.23.0).

```sh
npm ci --prefix integrations/ai-runtime --ignore-scripts
export N9E_AI_RUNTIME_BRIDGE="$PWD/integrations/ai-runtime/bridge.mjs"
export N9E_AI_CONNECTIONS_DIR="$PWD/data/ai-connections"
```

Use the patched official frontend prepared by `scripts/prepare-ai-frontend.sh`.
That script checks out a pinned official n9e/fe revision and applies the tracked
patch under `front/patches`. Frontend changes are not dependent on an untracked
nested Git checkout. For local development run its Vite server with
`PROXY=http://127.0.0.1:17001 VITE_DEV_LOCALE=zh_CN` and port 8765.
For deployment, build this frontend using its normal build procedure and embed
the resulting `pub` directory using `fe.sh`; the old prebuilt frontend does not
contain the new form. Set the HTTP write timeout above the configured model
probe timeout when using slow CLI startup.

## Storage and authorization

Connection endpoints require an authenticated Nightingale administrator.
The model's `extra_config` stores only `runtime_connection_id`, a timeout and
optional context length. Keys and CLI credentials stay in the private connection
directory (0700 directories, 0600 application credential files). Managed Codex
login forces file credential storage in its isolated home. Local-login mode is
an explicit opt-in to the service user's existing CLI login.

Connection APIs and login responses are excluded from body/query logging.
Only allowlisted credential environment variables and basic process/transport
environment are forwarded. CLI login output stays in memory; the browser sees
only validated authorization URLs, device codes, and status. Removing a
connection deletes its isolated credentials and cancels its running processes.
It does not revoke the vendor account or remove the user's global CLI login.

## HTTP API

All paths below are relative to `/api/n9e/ai-connections`.

| Method/path | Behavior |
| --- | --- |
| `GET /adapters` | Adapter inventory and required client |
| `GET /` | Redacted connection summaries |
| `POST /` | Create `{name, adapter, method, config}`; config is private |
| `DELETE /:id` | Remove isolated credentials and stop active runs |
| `POST /:id/login` | Start an isolated official CLI sign-in |
| `GET /:id/login` | Poll an active login, bounded to 10 minutes |
| `POST /:id/login/code` | Submit `{code}` for Claude's browser-code flow |
| `DELETE /:id/login` | Cancel sign-in |

`method` is `subscription`, `api`, `local`, or `remote`. `config.apiKey` is
accepted for an API connection; `config.env` can contain supported provider
credential variables. Subscription login rejects API credentials. Remote
configuration uses the corresponding published Paperclip adapter fields.
Examples: Cursor Cloud needs `repoUrl` and optional `runtimeEnvType`;
OpenClaw uses `url` plus its gateway credentials; Hermes Gateway uses its
endpoint/auth configuration. See the pinned adapter documentation for details.

An existing LLM configuration references a connection as follows:

```json
{
  "name": "ChatGPT subscription",
  "api_type": "agent_runtime",
  "api_url": "",
  "api_key": "",
  "model": "default",
  "enabled": true,
  "extra_config": {
    "runtime_connection_id": "connection-id",
    "timeout_seconds": 300
  }
}
```

Use the existing `/api/n9e/ai-llm-config/test` to verify credentials and model
access with a real, small generation. `configured`, `installed`, and
`signed_in` do not imply successful model access or remaining quota.

## Tool and response contract

Codex/Claude/ACP receive a per-run loopback MCP endpoint with a random bearer
token. Calls return to Nightingale's existing native tool loop; permissions,
confirmation behavior, page actions, write deduplication, skill injection and
transcripts remain governed by Nightingale. The waiting runtime receives the
tool result on the next generation round. Cancelling a run closes its MCP
server and child process group. ACP filesystem/terminal capabilities and
interactive permission approvals are disabled.

Gateways without dynamic MCP use a structured response envelope. They must
return only declared tool names; Nightingale executes the returned calls.
Model compliance with this envelope must be tested for the configured gateway.
Remote agent deployments retain their own access controls and permissions.

HTTP and Process agents receive `{model, messages, tools}` and return:

```json
{
  "content": "Answer or an empty string when requesting tools",
  "tool_calls": [{"name": "declared_tool", "arguments": {}}],
  "usage": {"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15}
}
```

`tool_calls` and `usage` are optional. Unsupported temperature/token settings
are rejected. Runtime responses currently arrive as complete chunks, rather
than token-by-token text. Usage is reported only when the provider supplies it;
subscription balances/costs are not fabricated.

## Validation

Contract tests cover all package imports, the real Paperclip Codex invocation
with a fake CLI, ACP initialization/MCP configuration, HTTP and Process calls,
tool round-trips, malformed/unknown tools, isolation, cancellation, revocation,
and the Codex PTY login lifecycle using isolated fixture credentials. They do
not establish access to paid models on real vendor accounts. Each deployment
must sign in and use Test Connection with its own account.

References: [Paperclip adapters](https://github.com/paperclipai/paperclip/tree/master/packages/adapters),
[Codex authentication](https://developers.openai.com/codex/auth).

### 登录引导与模型测试状态

设备授权先展示可复制的设备码，再打开官方授权页；复制被浏览器拒绝时保留手动复制入口。页面重新打开会恢复服务器仍在进行的登录，过期后隐藏设备码与授权链接。登录完成后提示测试当前模型。

连接列表的 `tests` 字段按模型 ID 保存最近测试结果（`success`、`tested_at`、`duration_ms`），用于展示历史验证状态。切换模型不会沿用其他模型的成功状态；重新登录会清空旧测试记录，登录前已开始的测试不能覆盖新凭据状态。记录不包含提示词、回复、凭据或供应商错误详情。

Codex / ChatGPT 订阅授权成功后，登录状态进入 `syncing_models`：清除旧账号的模型缓存，在该连接独立的凭据目录中通过 Codex `model/list` 拉取账号模型。同步最长等待 30 秒，不创建对话或发送生成请求。完成后，配置页和当前页面内的聊天模型选择器自动重新读取列表，不会改动已选模型。

登录成功但模型发现失败时仍返回 `signed_in`，同时返回 `error: model_catalog_refresh_failed`；页面单独提示同步失败，不把客户端的内置候选当作账号最新列表。其他运行器仍保留原有登录行为；模型发现目前仅支持 Codex。

### Manual model selection

The LLM configuration's `model` is the default for new conversations. For
Codex connections, the configuration form also offers the visible models from
that connection's CLI catalog. Administrators can enter another model ID and
use Test Connection to verify access. `default` retains the CLI default.

Authenticated chat users can fetch `GET /api/n9e/assistant/models`, which returns
`config_id`, `default_model`, and safe `{id, name}` model metadata for the current
chat configuration. Administrator-only `GET /api/n9e/ai-connections/:id/models`
returns the connection catalog. Discovery currently supports Codex; other
adapters and API configurations retain their configured model.

Each new message may include `query.model_selection` with `{config_id, model}`.
The server validates the choice against the active configuration and catalog,
then applies it to a copy of the configuration for that message. Switching
keeps conversation history and does not change the configured default. The
selection is saved with the message and restored when reopening the chat.
Omitting it uses the configured default. Unknown or stale selections are
rejected before accepting the message; they never silently fall back to a
different model. A catalog entry does not guarantee quota or account access.

### Reasoning effort

Codex model metadata includes `reasoning_efforts`, filtered from the connection's
visible model catalog. The LLM default is stored in `extra_config.reasoning_effort`.
Chat messages may override it with `query.model_selection.reasoning_effort`;
omitting this property inherits the LLM default, while an empty string uses the
provider default. Changing effort affects the next message, preserves history,
and never modifies the saved configuration. The chat UI offers a discrete slider
and a reset to the configured default. Configuration reset uses the provider default.

Unsupported model/effort combinations are rejected at configuration validation,
message acceptance, and runtime dispatch. The `default` model alias offers only
levels common to the visible catalog. Other adapters do not expose effort controls
until their capability and parameter mapping are implemented. Client cache keys
and connection-test results distinguish reasoning effort; a successful test for
one level is not displayed as verification for another. Codex receives the setting
as `model_reasoning_effort` through the Paperclip adapter.
