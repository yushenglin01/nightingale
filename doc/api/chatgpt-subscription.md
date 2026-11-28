# ChatGPT 订阅插件

本分支新增 `chatgpt_subscription` 模型提供商，通过 OpenAI 官方 Sign in with ChatGPT 授权使用账号的 ChatGPT 订阅额度。原有 OpenAI、Claude、Gemini 等 API 配置继续保留。此功能由本分支实现，并非夜莺上游 `main` 自带功能。

适用范围：本地运行的开源 Nightingale 实例。账号需要具备可用的订阅权限，并在 OpenAI 授权页面允许本应用使用订阅额度；可用模型和限额取决于账号及服务端返回结果。付费或远程托管应用需要按照 [OpenAI 官方说明](https://developers.openai.com/siwc/token-sharing-open-source)申请相应接入。本实现使用 loopback 回调，不支持直接把远程服务器 URL 当作回调地址。

## 使用

1. 构建本分支：`go build -o n9e ./cmd/center`。原来的官方 Docker 镜像不会自动包含本地修改。
2. 按正常方式启动 Nightingale，例如 `./n9e --configs etc.local`，保留原有数据库、Redis 等配置。
3. 在运行服务的同一台电脑上，用 `http://127.0.0.1:17000` 登录夜莺管理员账号。建议始终使用 `127.0.0.1`，与 OAuth 回调保持同源。
4. 打开 `http://127.0.0.1:17000/plugins/chatgpt`，点击 **Continue with ChatGPT**。在当前标签页完成 OpenAI 登录及额度授权，然后返回插件页面。
5. 从账号实际返回的列表选择模型，填写配置名称，按需要设为默认模型，保存配置。可点击 **测试连接**验证真实推理，此操作消耗少量订阅额度。
6. 在现有 AI 助手或 Agent 中使用该模型配置。配置为默认模型后，本实例中使用默认模型的请求会消耗所选账号额度；这不是每个夜莺用户独立的订阅登录。

插件页独立嵌入 Go 二进制，不依赖 `n9e/fe` 重打包。订阅配置请通过此页面编辑；现有前端的普通模型表单尚未增加订阅账号字段。设置、更新默认模型后，现有配置缓存最多约 2 分钟更新。

## 运行配置及凭据

| 环境变量 | 默认值 | 用途 |
| --- | --- | --- |
| `N9E_CHATGPT_DIR` | `data/chatgpt`，相对进程工作目录 | 账号注册信息、稳定 host ID、OAuth 凭据 |
| `N9E_CHATGPT_REDIRECT_URI` | `http://127.0.0.1:17000/api/n9e/chatgpt/callback` | 必须与本地 HTTP 监听端口一致；域名必须为 `127.0.0.1`，路径固定 |

修改环境变量需要重启服务。使用 Docker 自构建镜像时，需要将凭据目录挂载为持久化卷，且本地浏览器可以访问对应的 loopback 映射端口。

凭据文件 `accounts.json` 权限为 `0600`，目录为 `0700`，以临时文件加原子替换方式更新。文件包含敏感凭据，应按密钥保护，不要提交、复制到新主机或分享；文件权限不等于磁盘加密。一个运行目录只能由一个 Nightingale 进程拥有，不能在多个副本间共享（刷新令牌会轮换）。默认 `data*` 目录已被 `.gitignore` 排除。

数据库只保存 `subscription_account_id`，不保存 OAuth token。页面只接收账号备注、邮箱、连接状态及一次性授权地址；不读取或保存 ChatGPT token。后端应用日志跳过该 OAuth 接口族的 URL 和请求/响应体；如有反向代理，也应关闭回调 query 和授权响应体的日志。授权时不需要向夜莺提供 ChatGPT 密码。

重新登录复用已签发的 client ID 和稳定 host ID，并校验相同账号身份。断开连接会尝试撤销 refresh token，同时清除本地凭据，保留账号注册信息；远端撤销失败时页面会明确提示前往 [ChatGPT 用量设置](https://chatgpt.com/settings/usage)检查。依赖该账号的模型配置保留，但后续调用会要求重新登录。

## API

管理接口需要夜莺管理员身份，复用现有 JWT 或代理认证。JSON 使用项目统一格式 `{"dat": ..., "err": ""}`。OAuth 回调由一次性 `state`、nonce、PKCE 和签名 ID token 验证，不要求夜莺 JWT。

| 方法 | 路径 | 功能 |
| --- | --- | --- |
| GET | `/plugins/chatgpt` | 插件设置页面 |
| GET | `/api/n9e/chatgpt/accounts` | 账号摘要列表，不返回凭据 |
| POST | `/api/n9e/chatgpt/login` | `{"label":"我的账号"}` 开始新账号授权；`{"account_id":"..."}` 重新授权。返回 `authorization_url`、`expires_at` |
| GET | `/api/n9e/chatgpt/callback` | OpenAI OAuth 回调；成功后跳转插件页面 |
| GET | `/api/n9e/chatgpt/accounts/:id/models` | 当前账号可见模型，保留服务端排序 |
| POST | `/api/n9e/chatgpt/accounts/:id/disconnect` | 清除本地凭据，返回 `{"revoked":true/false}` 表示是否确认远端撤销 |

模型配置沿用 `/api/n9e/ai-llm-configs`、`/api/n9e/ai-llm-config/:id` 和 `/api/n9e/ai-llm-config/test`。示例：

```json
{
  "name": "ChatGPT 订阅",
  "api_type": "chatgpt_subscription",
  "api_url": "https://api.openai.com/v1",
  "api_key": "",
  "model": "<从账号模型列表选择的 id>",
  "extra_config": {
    "subscription_account_id": "<已连接账号的 id>",
    "timeout_seconds": 120
  },
  "enabled": true,
  "is_default": false
}
```

## 调用契约与限制

- 使用公开的 `POST https://api.openai.com/v1/responses`，固定 `store:false`、`stream:true`；不使用 ChatGPT 私有 backend-api、浏览器 cookie 或 Codex 私有凭据。
- 提示词映射到 `instructions`，工具以 `nightingale` namespace 传递；原生工具调用需等 `response.completed` 后才会执行。推理续接内容以不透明状态保留，供工具多轮及历史回放使用。
- 连接测试与普通生成均读取完整终止事件；额度错误、拒绝、截断和取消不会被报告成成功，不自动重试计费请求。
- 不接受 API Key、第三方 API URL、自定义请求头、关闭 TLS 校验、temperature、top_p、max_tokens 或自定义请求体；不支持的参数明确报错。额度及模型列表来自对应账号，不能将 Plus/Pro 订阅视为无限 API 额度。
- 账号刷新与模型目录请求使用进程环境代理；推理请求优先使用该模型配置的 `proxy`，未设置时也使用环境代理。
- 当前仅为本地单进程中心节点接入。独立 alert/edge 节点没有该中心的本地凭据，不应直接绑定此订阅配置用于其独立执行的模型任务。

官方协议参考：[登录](https://developers.openai.com/siwc/token-sharing-open-source/sign-in)、[账号与会话](https://developers.openai.com/siwc/token-sharing-open-source/profiles-and-sessions)、[模型与推理](https://developers.openai.com/siwc/token-sharing-open-source/models-and-inference)、[预览限制](https://developers.openai.com/siwc/token-sharing-open-source/preview-limitations)。

## 验证

```sh
go test -race ./pkg/chatgpt ./aiagent/llm
go test ./pkg/aop ./models ./center/router ./aiagent ./aiagent/llmconfig
node --check center/router/chatgpt_plugin/app.js
go build -o n9e ./cmd/center
```

自动化测试使用本地 OAuth/JWKS 模拟服务和 Responses 流式固定数据，覆盖状态重放、nonce/audience/身份校验、权限拒绝、并发刷新、凭据文件权限、撤销失败、工具多轮回放、额度失败、取消及脱敏；不消耗真实订阅额度。真实账号授权及可用额度需要通过插件页面验证。
