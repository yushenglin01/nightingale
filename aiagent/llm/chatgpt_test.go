package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/ccfos/nightingale/v6/pkg/chatgpt"
	"github.com/stretchr/testify/require"
)

type subscriptionTokenStub struct{}

func (subscriptionTokenStub) AccessToken(context.Context, string) (string, error) {
	return "secret-test-token", nil
}

type subscriptionTransport func(*http.Request) (*http.Response, error)

func (f subscriptionTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func subscriptionSSE(events ...string) string {
	return "data: " + strings.Join(events, "\n\ndata: ") + "\n\n"
}

const subscriptionCompleted = `{"type":"response.completed","response":{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hello"}]}],"usage":{"input_tokens":3,"output_tokens":1,"total_tokens":4}}}`

func TestSubscriptionRequestAndToolContinuation(t *testing.T) {
	c := &ChatGPT{config: &Config{Model: "available-model"}}
	tools := []ToolDefinition{{Name: "get_alerts", Parameters: map[string]any{"type": "object"}}}
	var chunks []StreamChunk
	err := consumeResponses(strings.NewReader(subscriptionSSE(`{"type":"response.completed","response":{"status":"completed","output":[{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"opaque-encrypted-reasoning"},{"type":"function_call","call_id":"call_1","namespace":"nightingale","name":"get_alerts","arguments":"{}"}]}}`)), tools, func(chunk StreamChunk) bool { chunks = append(chunks, chunk); return true })
	require.NoError(t, err)
	require.Len(t, chunks, 1)
	require.True(t, chunks[0].Done)
	req, err := c.convertRequest(&GenerateRequest{Messages: []Message{
		{Role: RoleSystem, Content: "Be helpful"}, {Role: RoleUser, Content: "List alerts"},
		{Role: RoleAssistant, ToolCalls: chunks[0].ToolCalls, Continuation: chunks[0].Continuation},
		{Role: RoleTool, ToolCallID: "call_1", Content: "[]"},
	}, Tools: tools})
	require.NoError(t, err)
	require.False(t, req.Store)
	require.True(t, req.Stream)
	require.Equal(t, "Be helpful", req.Instructions)
	require.Equal(t, []string{"reasoning.encrypted_content"}, req.Include)
	require.Len(t, req.Input, 4)
	require.Equal(t, "reasoning", req.Input[1].Type)
	require.Equal(t, "opaque-encrypted-reasoning", req.Input[1].EncryptedContent)
	require.Equal(t, "function_call", req.Input[2].Type)
	require.Equal(t, "nightingale", req.Input[2].Namespace)
	require.Equal(t, "function_call_output", req.Input[3].Type)
	require.Equal(t, "call_1", req.Input[3].CallID)
	b, err := json.Marshal(req)
	require.NoError(t, err)
	require.Contains(t, string(b), `"type":"namespace"`)
	require.NotContains(t, string(b), `"role":"system"`)
	for _, key := range []string{"temperature", "top_p", "max_tokens", "max_output_tokens", "previous_response_id"} {
		require.NotContains(t, string(b), `"`+key+`"`)
	}
	limit := 10
	_, err = c.convertRequest(&GenerateRequest{Messages: []Message{{Role: RoleUser, Content: "Hi"}}, MaxTokens: &limit})
	require.Error(t, err)
	_, err = c.convertRequest(&GenerateRequest{Messages: []Message{{Role: RoleAssistant, Continuation: "invalid"}}})
	require.Error(t, err)
}

func TestSubscriptionFailuresNeverReleaseToolCalls(t *testing.T) {
	for _, tc := range []struct{ name, end, message string }{
		{"quota", `{"type":"response.failed","response":{"error":{"code":"subscription_sharing_usage_limit_exceeded","message":"secret-provider-data"}}}`, "limit reached"},
		{"permission", `{"type":"error","code":"subscription_sharing_usage_unavailable"}`, "unavailable"},
		{"incomplete", `{"type":"response.incomplete"}`, "incomplete"},
		{"truncated", `[DONE]`, "without response.completed"},
		{"eof", ``, "without response.completed"},
		{"unknown_tool", `{"type":"response.completed","response":{"status":"completed","output":[{"type":"function_call","name":"delete_everything","call_id":"c","arguments":"{}"}]}}`, "invalid tool"},
		{"invalid_args", `{"type":"response.completed","response":{"status":"completed","output":[{"type":"function_call","name":"get_alerts","call_id":"c","arguments":"{truncated"}]}}`, "invalid tool"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := subscriptionSSE(`{"type":"response.output_text.delta","delta":"partial"}`, `{"type":"response.output_item.done","item":{"type":"function_call","name":"get_alerts","arguments":"{}"}}`, tc.end)
			err := consumeResponses(strings.NewReader(input), []ToolDefinition{{Name: "get_alerts"}}, func(chunk StreamChunk) bool {
				require.Empty(t, chunk.ToolCalls)
				require.False(t, chunk.Done)
				return true
			})
			require.ErrorContains(t, err, tc.message)
			require.NotContains(t, err.Error(), "secret-provider-data")
		})
	}
}

func TestSubscriptionHTTPContractAndAggregation(t *testing.T) {
	requests := 0
	c := &ChatGPT{config: &Config{Model: "available-model", SubscriptionAccountID: "account"}, tokens: subscriptionTokenStub{}, client: &http.Client{Transport: subscriptionTransport(func(r *http.Request) (*http.Response, error) {
		requests++
		require.Equal(t, chatgpt.Resource+"/responses", r.URL.String())
		require.Equal(t, "Bearer secret-test-token", r.Header.Get("Authorization"))
		var body map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		require.Equal(t, false, body["store"])
		require.Equal(t, true, body["stream"])
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(subscriptionSSE(`{"type":"response.output_text.delta","delta":"Hello"}`, subscriptionCompleted)))}, nil
	})}}
	result, err := c.Generate(context.Background(), &GenerateRequest{Messages: []Message{{Role: RoleUser, Content: "Hi"}}})
	require.NoError(t, err)
	require.Equal(t, "Hello", result.Content)
	require.Equal(t, "stop", result.FinishReason)
	require.Equal(t, &Usage{PromptTokens: 3, CompletionTokens: 1, TotalTokens: 4}, result.Usage)
	require.Equal(t, 1, requests)
}

func TestSubscriptionHTTPErrorIsSafeAndNotRetried(t *testing.T) {
	for _, status := range []int{400, 401, 403, 429, 503} {
		requests := 0
		c := &ChatGPT{config: &Config{Model: "model"}, tokens: subscriptionTokenStub{}, client: &http.Client{Transport: subscriptionTransport(func(r *http.Request) (*http.Response, error) {
			requests++
			return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{"code":"subscription_sharing_usage_limit_exceeded","message":"secret-test-token"}}`))}, nil
		})}}
		_, err := c.Generate(context.Background(), &GenerateRequest{Messages: []Message{{Role: RoleUser, Content: "Hi"}}})
		require.Error(t, err)
		require.NotContains(t, err.Error(), "secret-test-token")
		require.Equal(t, 1, requests)
		var structured *chatgpt.Error
		require.ErrorAs(t, err, &structured)
	}
}

type cancelledSubscriptionBody struct{ ctx context.Context }

func (b cancelledSubscriptionBody) Read([]byte) (int, error) { <-b.ctx.Done(); return 0, b.ctx.Err() }
func (b cancelledSubscriptionBody) Close() error             { return nil }

func TestSubscriptionCancellationAndTimeoutAreErrors(t *testing.T) {
	for _, cancelEarly := range []bool{true, false} {
		ctx, cancel := context.WithCancel(context.Background())
		c := &ChatGPT{config: &Config{Model: "model", Timeout: 10}, tokens: subscriptionTokenStub{}, client: &http.Client{Transport: subscriptionTransport(func(r *http.Request) (*http.Response, error) {
			if cancelEarly {
				cancel()
			}
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: cancelledSubscriptionBody{ctx: r.Context()}}, nil
		})}}
		_, err := c.Generate(ctx, &GenerateRequest{Messages: []Message{{Role: RoleUser, Content: "Hi"}}})
		require.Error(t, err)
		cancel()
	}
}

func TestSubscriptionRejectsUnsafeConfigBeforeCredentials(t *testing.T) {
	for _, cfg := range []*Config{
		{Model: "model"}, {SubscriptionAccountID: "a"},
		{Model: "model", SubscriptionAccountID: "a", BaseURL: "https://other.test"},
		{Model: "model", SubscriptionAccountID: "a", APIKey: "secret"},
		{Model: "model", SubscriptionAccountID: "a", SkipSSLVerify: true},
		{Model: "model", SubscriptionAccountID: "a", ExtraBody: map[string]any{"temperature": 1}},
	} {
		_, err := NewChatGPT(cfg, http.DefaultClient)
		require.Error(t, err)
	}
}

func TestSubscriptionClientPreservesTransportAndIsolatesAccounts(t *testing.T) {
	t.Setenv("N9E_CHATGPT_DIR", t.TempDir())
	cfg := &Config{Provider: chatgpt.Provider, Model: "model", SubscriptionAccountID: "one"}
	client := createHTTPClient(cfg)
	provider, err := NewChatGPT(cfg, client)
	require.NoError(t, err)
	transport := provider.client.Transport.(*http.Transport)
	require.NotSame(t, client.Transport, transport)
	require.NotNil(t, transport.Proxy)
	require.ErrorIs(t, provider.client.CheckRedirect(nil, nil), http.ErrUseLastResponse)
	cache := &ClientCache{}
	first := cache.fingerprint(cfg)
	cfg.SubscriptionAccountID = "two"
	require.NotEqual(t, first, cache.fingerprint(cfg))
}
