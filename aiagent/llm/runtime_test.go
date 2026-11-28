package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ccfos/nightingale/v6/pkg/airuntime"
)

func TestRuntimeMCPToolsStayInNativeLoop(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("Node.js unavailable")
	}
	dir := t.TempDir()
	bridge := filepath.Join(dir, "bridge.mjs")
	code := `import {createInterface} from 'node:readline';
for await(const line of createInterface({input:process.stdin})) {
const q=JSON.parse(line);
const rpc=async(method,params)=>{const r=await fetch(q.mcp.url,{method:'POST',headers:{Authorization:'Bearer '+q.mcp.token,'Content-Type':'application/json'},body:JSON.stringify({jsonrpc:'2.0',id:1,method,params})});return r.json()};
const tools=await rpc('tools/list',{});
if(tools.result.tools[0].name!=='read_metrics')throw Error('wrong tools');
const response=await rpc('tools/call',{name:'read_metrics',arguments:{query:'up'}});
console.log(JSON.stringify({result:{content:response.result.content[0].text,finish_reason:'stop'}}));break;
}`
	if err := os.WriteFile(bridge, []byte(code), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("N9E_AI_RUNTIME_BRIDGE", bridge)
	s, _ := airuntime.NewStore(filepath.Join(dir, "accounts"))
	conn, _ := s.Create(airuntime.Connection{Name: "test", Adapter: "process", Method: "local", Config: map[string]any{"command": "node"}})
	client := &RuntimeLLM{cfg: Config{RuntimeConnectionID: conn.ID, Model: "default", Timeout: 10000}, store: s, runs: map[string]*runtimeRun{}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := &GenerateRequest{Messages: []Message{{Role: RoleUser, Content: "check metrics"}}, Tools: []ToolDefinition{{Name: "read_metrics", Parameters: map[string]any{"type": "object"}}}}
	first, err := client.Generate(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.ToolCalls) != 1 || first.ToolCalls[0].Name != "read_metrics" || first.Continuation == "" {
		t.Fatalf("missing native tool call: %+v", first)
	}
	req.Messages = append(req.Messages, Message{Role: RoleAssistant, ToolCalls: first.ToolCalls, Continuation: first.Continuation}, Message{Role: RoleTool, ToolCallID: first.ToolCalls[0].ID, ToolName: "read_metrics", Content: "up=1"})
	second, err := client.Generate(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if second.Content != "up=1" {
		t.Fatalf("tool result lost: %+v", second)
	}
}
func TestRuntimeMCPRejectsUnauthorizedAndUnknownTools(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	run := &runtimeRun{ctx: ctx, tools: []ToolDefinition{{Name: "allowed"}}, pending: map[string]*runtimeTool{}, calls: make(chan *runtimeTool, 1)}
	h := run.handler("secret")
	q := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"id":1,"method":"tools/list"}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, q)
	if w.Code != http.StatusUnauthorized {
		t.Fatal("unauthenticated MCP request accepted")
	}
	q = httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"dangerous","arguments":{}}}`))
	q.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, q)
	var result map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &result)
	if result["error"] == nil || len(run.calls) != 0 {
		t.Fatal("unknown tool reached native loop")
	}
}
func TestRuntimeCancellationStopsBridge(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("Node.js unavailable")
	}
	dir := t.TempDir()
	bridge := filepath.Join(dir, "bridge.mjs")
	_ = os.WriteFile(bridge, []byte(`setInterval(()=>{},1000)`), 0600)
	t.Setenv("N9E_AI_RUNTIME_BRIDGE", bridge)
	s, _ := airuntime.NewStore(filepath.Join(dir, "connections"))
	conn, _ := s.Create(airuntime.Connection{Name: "cancel", Adapter: "process", Method: "local"})
	client := &RuntimeLLM{cfg: Config{RuntimeConnectionID: conn.ID, Timeout: 5000}, store: s, runs: map[string]*runtimeRun{}}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := client.Generate(ctx, &GenerateRequest{})
	if err == nil || time.Since(start) > 2*time.Second {
		t.Fatal("cancellation did not stop pending runtime")
	}
}
