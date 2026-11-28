package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/ccfos/nightingale/v6/pkg/chatgpt"
)

type subscriptionTokens interface {
	AccessToken(context.Context, string) (string, error)
}

// ChatGPT uses the public Responses API with an OAuth grant for ChatGPT plan
// usage. It never accepts an arbitrary inference URL or an API key.
type ChatGPT struct {
	config *Config
	client *http.Client
	tokens subscriptionTokens
}

func NewChatGPT(cfg *Config, client *http.Client) (*ChatGPT, error) {
	if cfg.SubscriptionAccountID == "" {
		return nil, errors.New("subscription_account_id is required")
	}
	if cfg.Model == "" {
		return nil, errors.New("model is required")
	}
	if cfg.BaseURL != "" && cfg.BaseURL != chatgpt.Resource {
		return nil, errors.New("ChatGPT subscription uses the official Responses endpoint")
	}
	if cfg.APIKey != "" || len(cfg.Headers) > 0 || cfg.SkipSSLVerify {
		return nil, errors.New("ChatGPT subscription does not accept API keys, custom headers, or disabled TLS verification")
	}
	if cfg.Temperature != nil || cfg.MaxTokens != nil || len(cfg.ExtraBody) > 0 {
		return nil, errors.New("ChatGPT subscription does not support temperature, token limits, or custom request parameters")
	}
	m, err := chatgpt.Default()
	if err != nil {
		return nil, err
	}
	// Do not follow redirects with an account credential.
	copyClient := *client
	copyClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if cfg.Proxy == "" {
		if transport, ok := client.Transport.(*http.Transport); ok {
			copyTransport := transport.Clone()
			copyTransport.Proxy = http.ProxyFromEnvironment
			copyClient.Transport = copyTransport
		}
	}
	return &ChatGPT{config: cfg, client: &copyClient, tokens: m}, nil
}

func (c *ChatGPT) Name() string { return chatgpt.Provider }

type responsesItem struct {
	Type             string          `json:"type,omitempty"`
	ID               string          `json:"id,omitempty"`
	Role             string          `json:"role,omitempty"`
	Content          json.RawMessage `json:"content,omitempty"`
	CallID           string          `json:"call_id,omitempty"`
	Name             string          `json:"name,omitempty"`
	Namespace        string          `json:"namespace,omitempty"`
	Arguments        string          `json:"arguments,omitempty"`
	Output           string          `json:"output,omitempty"`
	Summary          json.RawMessage `json:"summary,omitempty"`
	EncryptedContent string          `json:"encrypted_content,omitempty"`
}

type responsesRequest struct {
	Model        string          `json:"model"`
	Instructions string          `json:"instructions,omitempty"`
	Input        []responsesItem `json:"input"`
	Tools        []any           `json:"tools,omitempty"`
	Include      []string        `json:"include"`
	Store        bool            `json:"store"`
	Stream       bool            `json:"stream"`
}

const continuationPrefix = "chatgpt-responses-v1:"

func (c *ChatGPT) convertRequest(req *GenerateRequest) (*responsesRequest, error) {
	if req == nil || len(req.Messages) == 0 {
		return nil, errors.New("messages are required")
	}
	if req.MaxTokens != nil || req.Temperature != nil || req.TopP != 0 {
		return nil, errors.New("ChatGPT subscription does not support max_tokens, temperature, or top_p")
	}
	out := &responsesRequest{Model: c.config.Model, Input: []responsesItem{}, Stream: true, Include: []string{"reasoning.encrypted_content"}}
	var instructions []string
	for _, msg := range req.Messages {
		if msg.Role == RoleSystem {
			instructions = append(instructions, msg.Content)
			continue
		}
		if msg.Role == RoleTool {
			if msg.ToolCallID == "" {
				return nil, errors.New("tool output requires tool_call_id")
			}
			out.Input = append(out.Input, responsesItem{Type: "function_call_output", CallID: msg.ToolCallID, Output: msg.Content})
			continue
		}
		if msg.Role != RoleUser && msg.Role != RoleAssistant {
			return nil, errors.New("unsupported message role for ChatGPT subscription")
		}
		if msg.Role == RoleAssistant && msg.Continuation != "" {
			if !strings.HasPrefix(msg.Continuation, continuationPrefix) {
				return nil, errors.New("unsupported provider continuation")
			}
			b, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(msg.Continuation, continuationPrefix))
			var reasoning []responsesItem
			if err != nil || len(b) > 4<<20 || json.Unmarshal(b, &reasoning) != nil {
				return nil, errors.New("invalid provider continuation")
			}
			for _, item := range reasoning {
				if item.Type != "reasoning" || item.EncryptedContent == "" {
					return nil, errors.New("invalid reasoning continuation")
				}
				out.Input = append(out.Input, item)
			}
		}
		if msg.Content != "" {
			content, _ := json.Marshal(msg.Content)
			out.Input = append(out.Input, responsesItem{Role: msg.Role, Content: content})
		}
		for _, call := range msg.ToolCalls {
			if msg.Role != RoleAssistant || call.ID == "" || call.Name == "" || !json.Valid([]byte(call.Arguments)) {
				return nil, errors.New("invalid function call history")
			}
			out.Input = append(out.Input, responsesItem{Type: "function_call", CallID: call.ID, Name: call.Name, Namespace: "nightingale", Arguments: call.Arguments})
		}
	}
	out.Instructions = strings.Join(instructions, "\n\n")
	if len(req.Tools) > 0 {
		functions := make([]any, 0, len(req.Tools))
		for _, tool := range req.Tools {
			params := tool.Parameters
			if params == nil {
				params = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			functions = append(functions, map[string]any{"type": "function", "name": tool.Name, "description": tool.Description, "parameters": params, "strict": false})
		}
		out.Tools = []any{map[string]any{"type": "namespace", "name": "nightingale", "description": "Nightingale monitoring, alerting, and dashboard tools.", "tools": functions}}
	}
	return out, nil
}

func (c *ChatGPT) Generate(ctx context.Context, req *GenerateRequest) (*GenerateResponse, error) {
	stream, err := c.GenerateStream(ctx, req)
	if err != nil {
		return nil, err
	}
	result := &GenerateResponse{}
	completed := false
	for chunk := range stream {
		if chunk.Error != nil {
			return nil, chunk.Error
		}
		result.Content += chunk.Content
		result.ReasoningContent += chunk.Reasoning
		result.ToolCalls = append(result.ToolCalls, chunk.ToolCalls...)
		if chunk.Continuation != "" {
			result.Continuation = chunk.Continuation
		}
		if chunk.Usage != nil {
			result.Usage = chunk.Usage
		}
		if chunk.FinishReason != "" {
			result.FinishReason = chunk.FinishReason
		}
		completed = completed || chunk.Done
	}
	if !completed {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("ChatGPT stream ended without response.completed")
	}
	return result, nil
}

func (c *ChatGPT) GenerateStream(parent context.Context, req *GenerateRequest) (<-chan StreamChunk, error) {
	body, err := c.convertRequest(req)
	if err != nil {
		return nil, err
	}
	timeout := time.Duration(c.config.Timeout) * time.Millisecond
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	token, err := c.tokens.AccessToken(ctx, c.config.SubscriptionAccountID)
	if err != nil {
		cancel()
		return nil, err
	}
	b, err := json.Marshal(body)
	if err != nil {
		cancel()
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, chatgpt.Resource+"/responses", bytes.NewReader(b))
	if err != nil {
		cancel()
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	httpReq.Header.Set("Authorization", "Bearer "+token)
	httpReq.Header.Set("User-Agent", "Nightingale-ChatGPT/1.0")
	response, err := c.client.Do(httpReq)
	if err != nil {
		cancel()
		if parent.Err() != nil {
			return nil, parent.Err()
		}
		return nil, &chatgpt.Error{Kind: "transport", Code: "request_failed", Message: "ChatGPT request could not be completed; check the connection and retry.", Retryable: true}
	}
	if response.StatusCode != http.StatusOK {
		defer response.Body.Close()
		var body struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&body)
		cancel()
		return nil, subscriptionError(response.StatusCode, body.Error.Code)
	}
	if !strings.HasPrefix(response.Header.Get("Content-Type"), "text/event-stream") {
		response.Body.Close()
		cancel()
		return nil, &chatgpt.Error{Kind: "protocol", Code: "invalid_stream", Message: "ChatGPT did not return an event stream."}
	}
	ch := make(chan StreamChunk, 16)
	go func() {
		defer close(ch)
		defer cancel()
		defer response.Body.Close()
		emit := func(chunk StreamChunk) bool {
			select {
			case ch <- chunk:
				return true
			case <-ctx.Done():
				return false
			}
		}
		if err := consumeResponses(response.Body, req.Tools, emit); err != nil {
			if ctx.Err() != nil {
				err = ctx.Err()
			}
			// The buffer normally has room. On cancellation the caller may have
			// stopped reading, so do not leave a goroutine blocked on an error.
			select {
			case ch <- StreamChunk{Error: err, Done: true}:
			default:
				select {
				case ch <- StreamChunk{Error: err, Done: true}:
				case <-ctx.Done():
				}
			}
		}
	}()
	return ch, nil
}

func subscriptionError(status int, code string) error {
	e := &chatgpt.Error{Kind: "provider", Code: "request_failed", Message: "ChatGPT could not complete this request."}
	switch {
	case status == 401:
		e.Kind, e.Code, e.Message = "authentication", "sign_in_required", "ChatGPT authorization expired or was revoked. Reconnect the account in /plugins/chatgpt."
	case status == 403 || code == "subscription_sharing_usage_unavailable":
		e.Kind, e.Code, e.Message = "permission", "plan_unavailable", "ChatGPT plan usage is unavailable for this account or app. Review access at "+chatgpt.UsageURL
	case status == 429 || code == "subscription_sharing_usage_limit_exceeded":
		e.Kind, e.Code, e.Message = "quota", "plan_limit_reached", "ChatGPT plan usage limit reached. Manage usage at "+chatgpt.UsageURL
	case status >= 500:
		e.Kind, e.Code, e.Message, e.Retryable = "transport", "provider_unavailable", "ChatGPT is temporarily unavailable; retry later.", true
	}
	return e
}

type responsesEvent struct {
	Type     string `json:"type"`
	Delta    string `json:"delta"`
	Response struct {
		Status string          `json:"status"`
		Output []responsesItem `json:"output"`
		Error  struct {
			Code string `json:"code"`
		} `json:"error"`
		Usage *struct {
			Input  int `json:"input_tokens"`
			Output int `json:"output_tokens"`
			Total  int `json:"total_tokens"`
		} `json:"usage"`
	} `json:"response"`
	Code string `json:"code"`
}

// Do not release function calls until response.completed: quota failures and
// truncated arguments can arrive after text and tool events have already begun.
func consumeResponses(reader io.Reader, tools []ToolDefinition, emit func(StreamChunk) bool) error {
	allowed := make(map[string]bool, len(tools))
	for _, tool := range tools {
		allowed[tool.Name] = true
	}
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), 8<<20)
	var data strings.Builder
	textSeen, reasoningSeen := false, false
	handle := func(payload string) (bool, error) {
		if payload == "" {
			return false, nil
		}
		if strings.TrimSpace(payload) == "[DONE]" {
			return false, errors.New("ChatGPT stream ended without response.completed")
		}
		var event responsesEvent
		if json.Unmarshal([]byte(payload), &event) != nil {
			return false, errors.New("invalid ChatGPT stream event")
		}
		switch event.Type {
		case "response.output_text.delta":
			textSeen = true
			if !emit(StreamChunk{Content: event.Delta}) {
				return false, context.Canceled
			}
		case "response.reasoning_summary_text.delta":
			reasoningSeen = true
			if !emit(StreamChunk{Reasoning: event.Delta}) {
				return false, context.Canceled
			}
		case "response.failed":
			return false, subscriptionError(0, event.Response.Error.Code)
		case "error":
			return false, subscriptionError(0, event.Code)
		case "response.incomplete":
			return false, errors.New("ChatGPT response was incomplete; no tool calls were executed")
		case "response.completed":
			if event.Response.Status != "completed" {
				return false, errors.New("ChatGPT response did not complete successfully")
			}
			chunk := StreamChunk{Done: true, FinishReason: "stop"}
			var reasoning []responsesItem
			seenCalls := map[string]bool{}
			for _, item := range event.Response.Output {
				switch item.Type {
				case "function_call":
					if item.Namespace != "" && item.Namespace != "nightingale" {
						return false, errors.New("ChatGPT returned an unexpected tool namespace")
					}
					var args map[string]any
					if item.CallID == "" || seenCalls[item.CallID] || !allowed[item.Name] || json.Unmarshal([]byte(item.Arguments), &args) != nil || args == nil {
						return false, errors.New("ChatGPT returned an invalid tool call")
					}
					seenCalls[item.CallID] = true
					chunk.ToolCalls = append(chunk.ToolCalls, ToolCall{ID: item.CallID, Name: item.Name, Arguments: item.Arguments})
				case "reasoning":
					if item.EncryptedContent != "" {
						reasoning = append(reasoning, item)
					}
					if !reasoningSeen {
						var summary []struct {
							Text string `json:"text"`
						}
						_ = json.Unmarshal(item.Summary, &summary)
						for _, part := range summary {
							chunk.Reasoning += part.Text
						}
					}
				case "message":
					var content []struct {
						Type string `json:"type"`
						Text string `json:"text"`
					}
					if json.Unmarshal(item.Content, &content) != nil {
						return false, errors.New("invalid ChatGPT message content")
					}
					for _, part := range content {
						if part.Type == "refusal" {
							return false, errors.New("ChatGPT declined this request")
						}
						if part.Type == "output_text" && !textSeen {
							chunk.Content += part.Text
						}
					}
				}
			}
			if len(reasoning) > 0 {
				b, _ := json.Marshal(reasoning)
				chunk.Continuation = continuationPrefix + base64.RawStdEncoding.EncodeToString(b)
			}
			if len(chunk.ToolCalls) > 0 {
				chunk.FinishReason = "tool_calls"
			}
			if u := event.Response.Usage; u != nil {
				chunk.Usage = &Usage{PromptTokens: u.Input, CompletionTokens: u.Output, TotalTokens: u.Total}
			}
			if !emit(chunk) {
				return false, context.Canceled
			}
			return true, nil
		}
		return false, nil
	}
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			done, err := handle(strings.TrimSuffix(data.String(), "\n"))
			data.Reset()
			if err != nil || done {
				return err
			}
		} else if strings.HasPrefix(line, "data:") {
			data.WriteString(strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
			data.WriteByte('\n')
			if data.Len() > 8<<20 {
				return errors.New("ChatGPT stream event is too large")
			}
		}
	}
	if scanner.Err() != nil {
		return errors.New("ChatGPT stream was interrupted")
	}
	if data.Len() > 0 {
		done, err := handle(data.String())
		if err != nil || done {
			return err
		}
	}
	return fmt.Errorf("ChatGPT stream ended without response.completed")
}
