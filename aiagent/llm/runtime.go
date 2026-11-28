package llm

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ccfos/nightingale/v6/pkg/airuntime"
)

type RuntimeLLM struct {
	cfg   Config
	store *airuntime.Store
	mu    sync.Mutex
	runs  map[string]*runtimeRun
}
type runtimeResult struct {
	Result *GenerateResponse `json:"result"`
	Error  string            `json:"error"`
}
type runtimeTool struct {
	call   ToolCall
	result chan string
}
type runtimeRun struct {
	id      string
	ctx     context.Context
	cancel  context.CancelFunc
	calls   chan *runtimeTool
	result  chan runtimeResult
	mu      sync.Mutex
	tools   []ToolDefinition
	pending map[string]*runtimeTool
	server  *http.Server
}

func runtimeID() string { var b [16]byte; _, _ = rand.Read(b[:]); return hex.EncodeToString(b[:]) }
func NewRuntime(cfg *Config) (LLM, error) {
	s, err := airuntime.Default()
	if err != nil {
		return nil, err
	}
	if _, err = s.Get(cfg.RuntimeConnectionID); err != nil {
		return nil, err
	}
	return &RuntimeLLM{cfg: *cfg, store: s, runs: map[string]*runtimeRun{}}, nil
}
func (r *RuntimeLLM) Name() string { return airuntime.Provider }
func (r *RuntimeLLM) Generate(ctx context.Context, req *GenerateRequest) (*GenerateResponse, error) {
	if req.Temperature != nil || req.MaxTokens != nil || req.TopP != 0 {
		return nil, fmt.Errorf("Agent runtime does not support temperature, token limits, or top_p")
	}
	var run *runtimeRun
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if strings.HasPrefix(req.Messages[i].Continuation, "n9e-runtime:") {
			id := strings.TrimPrefix(req.Messages[i].Continuation, "n9e-runtime:")
			r.mu.Lock()
			run = r.runs[id]
			r.mu.Unlock()
			break
		}
	}
	if run != nil {
		run.mu.Lock()
		run.tools = append([]ToolDefinition(nil), req.Tools...)
		for _, m := range req.Messages {
			if m.Role == RoleTool {
				if pending := run.pending[m.ToolCallID]; pending != nil {
					delete(run.pending, m.ToolCallID)
					pending.result <- m.Content
				}
			}
		}
		run.mu.Unlock()
	} else {
		var err error
		run, err = r.start(ctx, req)
		if err != nil {
			return nil, err
		}
	}
	select {
	case <-ctx.Done():
		run.cancel()
		return nil, ctx.Err()
	case <-run.ctx.Done():
		return nil, fmt.Errorf("AI runtime stopped or timed out")
	case call := <-run.calls:
		return &GenerateResponse{ToolCalls: []ToolCall{call.call}, FinishReason: "tool_calls", Continuation: "n9e-runtime:" + run.id}, nil
	case result := <-run.result:
		run.cancel()
		if result.Error != "" {
			return nil, fmt.Errorf("AI runtime: %s", result.Error)
		}
		if result.Result == nil {
			return nil, fmt.Errorf("AI runtime returned an empty response")
		}
		return result.Result, nil
	}
}
func (r *RuntimeLLM) GenerateStream(ctx context.Context, req *GenerateRequest) (<-chan StreamChunk, error) {
	out := make(chan StreamChunk, 1)
	go func() {
		defer close(out)
		response, err := r.Generate(ctx, req)
		var chunk StreamChunk
		if err != nil {
			chunk.Error = err
		} else {
			chunk = StreamChunk{Content: response.Content, ToolCalls: response.ToolCalls, Continuation: response.Continuation, Usage: response.Usage, FinishReason: response.FinishReason, Done: true}
		}
		select {
		case out <- chunk:
		case <-ctx.Done():
		}
	}()
	return out, nil
}
func (r *RuntimeLLM) start(ctx context.Context, req *GenerateRequest) (*runtimeRun, error) {
	c, err := r.store.Get(r.cfg.RuntimeConnectionID)
	if err != nil {
		return nil, err
	}
	if err := r.store.ValidateReasoning(c.ID, r.cfg.Model, r.cfg.ReasoningEffort); err != nil {
		return nil, err
	}
	if c.Method == "subscription" {
		home, _ := r.store.Home(c.ID)
		if _, err := os.Stat(filepath.Join(home, "login-complete")); err != nil {
			return nil, fmt.Errorf("subscription sign-in is required for this connection")
		}
	}
	bridge, err := airuntime.BridgePath()
	if err != nil {
		return nil, err
	}
	timeout := time.Duration(r.cfg.Timeout) * time.Millisecond
	if timeout <= 0 {
		timeout = 300 * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	unregister, err := r.store.RegisterRun(c.ID, cancel)
	if err != nil {
		cancel()
		return nil, err
	}
	go func() { <-runCtx.Done(); unregister() }()
	run := &runtimeRun{id: runtimeID(), ctx: runCtx, cancel: cancel, calls: make(chan *runtimeTool, 32), result: make(chan runtimeResult, 1), pending: map[string]*runtimeTool{}, tools: append([]ToolDefinition(nil), req.Tools...)}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		cancel()
		return nil, err
	}
	token := runtimeID() + runtimeID()
	run.server = &http.Server{Handler: run.handler(token), ReadHeaderTimeout: 5 * time.Second, MaxHeaderBytes: 8192}
	go run.server.Serve(listener)
	dir, _ := r.store.Home(c.ID)
	config := map[string]any{}
	for k, v := range c.Config {
		config[k] = v
	}
	// Bind managed homes explicitly because some adapters sanitize inherited env.
	env := map[string]string{}
	for _, kv := range r.store.Environment(c) {
		parts := strings.SplitN(kv, "=", 2)
		env[parts[0]] = parts[1]
	}
	config["env"] = env
	payload := map[string]any{"connection_id": c.ID, "adapter": c.Adapter, "config": config, "cwd": filepath.Join(dir, "work"), "model": r.cfg.Model, "reasoning_effort": r.cfg.ReasoningEffort, "request": req, "timeout_sec": int(timeout.Seconds()), "mcp": map[string]string{"url": "http://" + listener.Addr().String() + "/mcp", "token": token}}
	body, err := json.Marshal(payload)
	if err != nil {
		cancel()
		run.server.Close()
		return nil, err
	}
	cmd := exec.CommandContext(runCtx, "node", bridge)
	cmd.WaitDelay = 3 * time.Second
	cmd.Env = r.store.Environment(c)
	cmd.Stdin = strings.NewReader(string(body) + "\n")
	cmd.Stderr = io.Discard
	airuntime.ConfigureProcess(cmd)
	output, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		run.server.Close()
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		cancel()
		run.server.Close()
		return nil, fmt.Errorf("AI runtime needs Node.js 24.11+ and installed adapter dependencies")
	}
	r.mu.Lock()
	r.runs[run.id] = run
	r.mu.Unlock()
	go func() { <-runCtx.Done(); _ = run.server.Close(); r.mu.Lock(); delete(r.runs, run.id); r.mu.Unlock() }()
	go func() {
		scanner := bufio.NewScanner(output)
		scanner.Buffer(make([]byte, 4096), 8*1024*1024)
		var result runtimeResult
		found := false
		for scanner.Scan() {
			if json.Unmarshal(scanner.Bytes(), &result) == nil && (result.Result != nil || result.Error != "") {
				found = true
				break
			}
		}
		// A successful response is terminal only after the bridge has exited.
		waitErr := cmd.Wait()
		if !found || waitErr != nil {
			result = runtimeResult{Error: "runtime_process_failed"}
		}
		run.result <- result
	}()
	return run, nil
}
func (r *runtimeRun) handler(token string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.URL.Path != "/mcp" || subtle.ConstantTimeCompare([]byte(q.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			http.Error(w, "unauthorized", 401)
			return
		}
		if q.Method == http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if q.Method == http.MethodDelete {
			w.WriteHeader(http.StatusOK)
			return
		}
		if q.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var rpc struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, q.Body, 1024*1024)).Decode(&rpc) != nil {
			http.Error(w, "invalid request", 400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if len(rpc.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		respond := func(v any) {
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "result": v})
		}
		fail := func(msg string) {
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "error": map[string]any{"code": -32602, "message": msg}})
		}
		switch rpc.Method {
		case "initialize":
			respond(map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]string{"name": "nightingale", "version": "1.0"}})
		case "ping":
			respond(map[string]any{})
		case "tools/list":
			r.mu.Lock()
			tools := make([]map[string]any, 0, len(r.tools))
			for _, t := range r.tools {
				schema := t.Parameters
				if schema == nil {
					schema = map[string]any{"type": "object", "properties": map[string]any{}}
				}
				tools = append(tools, map[string]any{"name": t.Name, "description": t.Description, "inputSchema": schema})
			}
			r.mu.Unlock()
			respond(map[string]any{"tools": tools})
		case "tools/call":
			var p struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			}
			if json.Unmarshal(rpc.Params, &p) != nil {
				fail("invalid tool arguments")
				return
			}
			r.mu.Lock()
			known := false
			for _, t := range r.tools {
				if t.Name == p.Name {
					known = true
					break
				}
			}
			if !known {
				r.mu.Unlock()
				fail("unknown tool")
				return
			}
			args, _ := json.Marshal(p.Arguments)
			call := &runtimeTool{call: ToolCall{ID: runtimeID(), Name: p.Name, Arguments: string(args)}, result: make(chan string, 1)}
			r.pending[call.call.ID] = call
			r.mu.Unlock()
			select {
			case r.calls <- call:
			case <-r.ctx.Done():
				return
			}
			select {
			case value := <-call.result:
				respond(map[string]any{"content": []map[string]string{{"type": "text", "text": value}}})
			case <-r.ctx.Done():
				return
			case <-q.Context().Done():
				return
			}
		default:
			fail("unsupported method")
		}
	})
}
