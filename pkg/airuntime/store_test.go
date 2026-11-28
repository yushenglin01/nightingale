package airuntime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPrivateConnectionsAndCredentialIsolation(t *testing.T) {
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENAI_API_KEY", "unrelated-global-secret")
	summary, err := s.Create(Connection{Name: "test", Adapter: "codex_local", Method: "api", Config: map[string]any{"apiKey": "connection-secret"}})
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.Get(summary.ID)
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := s.Home(summary.ID)
	for _, p := range []string{dir, filepath.Join(dir, "connection.json")} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0077 != 0 {
			t.Fatalf("credentials are not private: %s", p)
		}
	}
	env := strings.Join(s.Environment(c), "\n")
	if strings.Contains(env, "unrelated-global-secret") || !strings.Contains(env, "OPENAI_API_KEY=connection-secret") || !strings.Contains(env, "CODEX_HOME="+dir) {
		t.Fatal("incorrect credential environment")
	}
	items, _ := s.List()
	b, _ := json.Marshal(items)
	if strings.Contains(string(b), "secret") || strings.Contains(string(b), `"config":`) {
		t.Fatal("connection list exposes credentials")
	}
	if _, err = s.Get("../connection.json"); err == nil {
		t.Fatal("path traversal accepted")
	}
	if err = s.Delete(summary.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Get(summary.ID); err == nil {
		t.Fatal("deleted connection remains accessible")
	}
}
func TestSubscriptionDoesNotInheritOtherProviderCredentials(t *testing.T) {
	s, _ := NewStore(t.TempDir())
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "global-secret")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "global-secret")
	item, err := s.Create(Connection{Name: "isolated", Adapter: "claude_local", Method: "subscription"})
	if err != nil {
		t.Fatal(err)
	}
	c, _ := s.Get(item.ID)
	if strings.Contains(strings.Join(s.Environment(c), "\n"), "global-secret") {
		t.Fatal("inherited unrelated login")
	}
}

func TestConnectionRevocationStopsActiveRuns(t *testing.T) {
	s, _ := NewStore(t.TempDir())
	item, _ := s.Create(Connection{Name: "revocation", Adapter: "codex_local", Method: "subscription"})
	stopped := false
	unregister, err := s.RegisterRun(item.ID, func() { stopped = true })
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Delete(item.ID); err != nil {
		t.Fatal(err)
	}
	unregister()
	if !stopped {
		t.Fatal("active run survived revocation")
	}
	if _, err = s.Create(Connection{Name: "mixed billing", Adapter: "codex_local", Method: "subscription", Config: map[string]any{"apiKey": "must-not-be-used"}}); err == nil {
		t.Fatal("subscription accepted API credentials")
	}
}
