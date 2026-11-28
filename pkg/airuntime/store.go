package airuntime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

type Connection struct {
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Adapter   string         `json:"adapter"`
	Method    string         `json:"method"`
	Config    map[string]any `json:"config,omitempty"`
	CreatedAt int64          `json:"created_at"`
}
type Summary struct {
	ID           string               `json:"id"`
	Name         string               `json:"name"`
	Adapter      string               `json:"adapter"`
	Method       string               `json:"method"`
	Status       string               `json:"status"`
	Installed    bool                 `json:"installed"`
	LoginCommand string               `json:"login_command,omitempty"`
	Tests        map[string]ModelTest `json:"tests,omitempty"`
}
type Store struct {
	root   string
	mu     sync.Mutex
	logins map[string]*Login
	runs   map[string]map[string]context.CancelFunc
}

var validID = regexp.MustCompile(`^[a-f0-9]{32}$`)
var defaultStore struct {
	sync.Once
	store *Store
	err   error
}

func Default() (*Store, error) {
	defaultStore.Do(func() {
		root := os.Getenv("N9E_AI_CONNECTIONS_DIR")
		if root == "" {
			root = "data/ai-connections"
		}
		defaultStore.store, defaultStore.err = NewStore(root)
	})
	return defaultStore.store, defaultStore.err
}
func NewStore(root string) (*Store, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(abs, 0700); err != nil {
		return nil, err
	}
	if err = os.Chmod(abs, 0700); err != nil {
		return nil, err
	}
	return &Store{root: abs, logins: map[string]*Login{}, runs: map[string]map[string]context.CancelFunc{}}, nil
}
func randomID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}
func (s *Store) Home(id string) (string, error) {
	if !validID.MatchString(id) {
		return "", fmt.Errorf("invalid AI connection id")
	}
	return filepath.Join(s.root, id), nil
}
func (s *Store) Get(id string) (*Connection, error) {
	dir, err := s.Home(id)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(filepath.Join(dir, "connection.json"))
	if err != nil {
		return nil, fmt.Errorf("AI connection not found")
	}
	var c Connection
	if err = json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("invalid AI connection")
	}
	return &c, nil
}
func (s *Store) Create(c Connection) (*Summary, error) {
	a, err := Lookup(c.Adapter)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(c.Name) == "" {
		return nil, fmt.Errorf("connection name is required")
	}
	if c.Method != "subscription" && c.Method != "api" && c.Method != "local" && c.Method != "remote" {
		return nil, fmt.Errorf("invalid connection method")
	}
	if a.Kind == "remote" && c.Method != "remote" {
		return nil, fmt.Errorf("remote adapter requires remote credentials")
	}
	if c.Config == nil {
		c.Config = map[string]any{}
	}
	if c.Method == "subscription" {
		if key, _ := c.Config["apiKey"].(string); key != "" {
			return nil, fmt.Errorf("subscription login does not accept API credentials")
		}
		if c.Config["env"] != nil {
			return nil, fmt.Errorf("subscription login uses only its isolated credentials")
		}
	}
	// Runtime credentials belong to this private store, never to LLM ExtraConfig.
	if len(c.Name) > 255 {
		return nil, fmt.Errorf("connection name is too long")
	}
	c.ID = randomID()
	c.CreatedAt = time.Now().Unix()
	dir, _ := s.Home(c.ID)
	if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	b, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	if err = os.WriteFile(filepath.Join(dir, "connection.json"), b, 0600); err != nil {
		return nil, err
	}
	if err = os.MkdirAll(filepath.Join(dir, "work"), 0700); err != nil {
		return nil, err
	}
	if c.Adapter == "codex_local" && c.Method != "local" {
		config := "cli_auth_credentials_store = \"file\"\n"
		if c.Method == "subscription" {
			config += "forced_login_method = \"chatgpt\"\n"
		}
		if err = os.WriteFile(filepath.Join(dir, "config.toml"), []byte(config), 0600); err != nil {
			return nil, err
		}
	}
	v := s.Summary(c)
	return &v, nil
}
func (s *Store) List() ([]Summary, error) {
	files, err := os.ReadDir(s.root)
	if err != nil {
		return nil, err
	}
	items := []Summary{}
	for _, f := range files {
		if validID.MatchString(f.Name()) {
			c, e := s.Get(f.Name())
			if e == nil {
				items = append(items, s.Summary(*c))
			}
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Name < items[j].Name })
	return items, nil
}
func (s *Store) Delete(id string) error {
	s.CancelLogin(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, cancel := range s.runs[id] {
		cancel()
	}
	delete(s.runs, id)
	dir, err := s.Home(id)
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// RegisterRun binds revocation to running CLI processes as well as future calls.
func (s *Store) RegisterRun(id string, cancel context.CancelFunc) (func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.Get(id); err != nil {
		return nil, err
	}
	key := randomID()
	if s.runs[id] == nil {
		s.runs[id] = map[string]context.CancelFunc{}
	}
	s.runs[id][key] = cancel
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.runs[id], key)
		if len(s.runs[id]) == 0 {
			delete(s.runs, id)
		}
	}, nil
}
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
func (s *Store) Summary(c Connection) Summary {
	a, _ := Lookup(c.Adapter)
	dir, _ := s.Home(c.ID)
	command := a.Command
	if v, ok := c.Config["command"].(string); ok && v != "" {
		command = v
	}
	_, err := exec.LookPath(command)
	v := Summary{ID: c.ID, Name: c.Name, Adapter: c.Adapter, Method: c.Method, Status: "configured", Installed: a.Kind == "remote" || err == nil}
	if a.Kind == "local" && !v.Installed {
		v.Status = "not_installed"
	}
	if c.Method == "subscription" || c.Method == "local" {
		if v.Installed {
			v.Status = "login_required"
		}
		if _, e := os.Stat(filepath.Join(dir, "login-complete")); e == nil {
			v.Status = "signed_in"
		}
	}
	if len(a.Login) > 0 && a.HomeEnv != "" {
		v.LoginCommand = "env " + a.HomeEnv + "=" + quote(dir) + " " + quote(command) + " " + strings.Join(a.Login, " ")
	}
	v.Tests = s.modelTests(c.ID)
	return v
}

// Environment removes unrelated API credentials before applying this connection.
// Local mode is an explicit opt-in to the CLI's existing user login.
func (s *Store) Environment(c *Connection) []string {
	a, _ := Lookup(c.Adapter)
	dir, _ := s.Home(c.ID)
	env := []string{}
	for _, v := range os.Environ() {
		k := strings.SplitN(v, "=", 2)[0]
		if k == "PATH" || k == "HOME" || k == "USER" || k == "LANG" || k == "TMPDIR" || strings.HasSuffix(strings.ToUpper(k), "_PROXY") {
			env = append(env, v)
		}
	}
	if c.Method != "local" && a.HomeEnv != "" {
		env = append(env, a.HomeEnv+"="+dir)
	}
	if raw, ok := c.Config["env"].(map[string]any); ok {
		for k, v := range raw {
			if allowedCredentialEnv(k) {
				if t, ok := v.(string); ok {
					env = append(env, k+"="+t)
				}
			}
		}
	}
	if key, ok := c.Config["apiKey"].(string); ok && key != "" && a.KeyEnv != "" {
		env = append(env, a.KeyEnv+"="+key)
	}
	if b, e := os.ReadFile(filepath.Join(dir, "login-env.json")); e == nil {
		var tokens map[string]string
		if json.Unmarshal(b, &tokens) == nil {
			for k, v := range tokens {
				if allowedCredentialEnv(k) {
					env = append(env, k+"="+v)
				}
			}
		}
	}
	return env
}
func allowedCredentialEnv(k string) bool {
	for _, a := range Catalog {
		if k != "" && k == a.KeyEnv {
			return true
		}
	}
	return k == "CLAUDE_CODE_OAUTH_TOKEN" || k == "CURSOR_AUTH_TOKEN" || k == "OPENAI_BASE_URL" || k == "ANTHROPIC_BASE_URL"
}
func BridgePath() (string, error) {
	p := os.Getenv("N9E_AI_RUNTIME_BRIDGE")
	if p == "" {
		p = "integrations/ai-runtime/bridge.mjs"
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if _, err = os.Stat(abs); err != nil {
		return "", fmt.Errorf("AI runtime bridge is not installed; set N9E_AI_RUNTIME_BRIDGE")
	}
	return abs, nil
}
