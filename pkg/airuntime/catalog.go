// Package airuntime manages isolated credentials for local and remote AI adapters.
package airuntime

import "fmt"

const Provider = "agent_runtime"

type Adapter struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Kind    string   `json:"kind"`
	Command string   `json:"command,omitempty"`
	Login   []string `json:"login,omitempty"`
	KeyEnv  string   `json:"key_env,omitempty"`
	HomeEnv string   `json:"home_env,omitempty"`
	Help    string   `json:"help"`
}

// These are the usable Paperclip adapters. Retired acpx_local is represented by
// ACP below; paperclip_runner is a host, with its provider profiles listed here.
var Catalog = []Adapter{
	{"codex_local", "Codex · ChatGPT", "local", "codex", []string{"login", "--device-auth"}, "OPENAI_API_KEY", "CODEX_HOME", "ChatGPT Plus / Pro / Business 登录，或 OpenAI API Key"},
	{"claude_local", "Claude Code", "local", "claude", []string{"setup-token"}, "ANTHROPIC_API_KEY", "CLAUDE_CONFIG_DIR", "Claude 订阅登录，或 Anthropic API Key"},
	{"cursor", "Cursor CLI", "local", "cursor-agent", []string{"login"}, "CURSOR_API_KEY", "", "Cursor 账号登录或 API Key"},
	{"gemini_local", "Gemini CLI", "local", "gemini", nil, "GEMINI_API_KEY", "GEMINI_CLI_HOME", "Google 账号登录或 Gemini API Key"},
	{"grok_local", "Grok Build", "local", "grok", []string{"login", "--device-auth"}, "XAI_API_KEY", "XDG_CONFIG_HOME", "Grok 订阅登录或 xAI API Key"},
	{"kimi_local", "Kimi Code", "local", "kimi", []string{"login"}, "KIMI_API_KEY", "KIMI_HOME", "Kimi Code 登录或 API Key"},
	{"opencode_local", "OpenCode", "local", "opencode", []string{"auth", "login"}, "", "XDG_DATA_HOME", "使用 OpenCode 支持的账号和模型供应商"},
	{"pi_local", "Pi", "local", "pi", nil, "OPENROUTER_API_KEY", "PI_CODING_AGENT_DIR", "使用 Pi 支持的订阅或 API 供应商"},
	{"hermes_local", "Hermes Agent", "local", "hermes", []string{"login"}, "OPENROUTER_API_KEY", "HERMES_HOME", "使用 Hermes 支持的账号和模型供应商"},
	{"copilot", "GitHub Copilot", "local", "copilot", nil, "COPILOT_GITHUB_TOKEN", "XDG_CONFIG_HOME", "GitHub Copilot 登录或个人访问令牌"},
	{"antigravity", "Google Antigravity（实验性）", "local", "agy_acp_server.par", nil, "", "XDG_CONFIG_HOME", "通过 ACP 接入；需要可用的 Antigravity 运行环境"},
	{"acp", "ACP Agent", "local", "", nil, "", "", "Paperclip 原生运行器使用的 ACP 协议，可配置兼容 Agent 命令"},
	{"cursor_cloud", "Cursor Cloud", "remote", "", nil, "CURSOR_API_KEY", "", "Cursor Cloud Agent，需要 API Key 和远程环境配置"},
	{"openclaw_gateway", "OpenClaw Gateway", "remote", "", nil, "", "", "使用 OpenClaw WebSocket Gateway 和配对凭据"},
	{"hermes_gateway", "Hermes Gateway", "remote", "", nil, "", "", "使用 Hermes HTTP / SSE Gateway"},
	{"http", "HTTP Agent", "remote", "", nil, "", "", "POST 标准夜莺生成请求，返回 content / tool_calls / usage"},
	{"process", "Process Agent", "local", "", nil, "", "", "通过 stdin / stdout 交换标准夜莺生成请求和响应"},
}

func Lookup(id string) (Adapter, error) {
	for _, a := range Catalog {
		if a.ID == id {
			return a, nil
		}
	}
	return Adapter{}, fmt.Errorf("unknown AI adapter: %s", id)
}
