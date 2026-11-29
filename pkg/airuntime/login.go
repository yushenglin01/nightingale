package airuntime

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
)

type LoginView struct {
	Status    string         `json:"status"`
	Prompt    map[string]any `json:"prompt,omitempty"`
	Error     string         `json:"error,omitempty"`
	ExpiresAt int64          `json:"expires_at"`
}
type Login struct {
	mu     sync.Mutex
	view   LoginView
	cancel context.CancelFunc
	input  io.WriteCloser
}

func (s *Store) StartLogin(id string) (LoginView, error) {
	c, err := s.Get(id)
	if err != nil {
		return LoginView{}, err
	}
	if c.Method != "subscription" {
		return LoginView{}, fmt.Errorf("select subscription login for this connection")
	}
	if c.Adapter != "codex_local" && c.Adapter != "claude_local" && c.Adapter != "grok_local" {
		return LoginView{}, fmt.Errorf("use the provider CLI to sign in, then choose local login")
	}
	s.CancelLogin(id)
	dir, _ := s.Home(id)
	s.mu.Lock()
	err = os.WriteFile(filepath.Join(dir, "test-reset"), []byte(fmt.Sprint(time.Now().UnixNano())), 0600)
	_ = os.Remove(filepath.Join(dir, "model-tests.json"))
	s.mu.Unlock()
	if err != nil {
		return LoginView{}, err
	}
	bridge, err := BridgePath()
	if err != nil {
		return LoginView{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	cmd := exec.CommandContext(ctx, "node", filepath.Join(filepath.Dir(bridge), "auth.mjs"))
	cmd.WaitDelay = 3 * time.Second
	cmd.Env = s.Environment(c)
	ConfigureProcess(cmd)
	input, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return LoginView{}, err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return LoginView{}, err
	}
	cmd.Stderr = io.Discard
	if err = cmd.Start(); err != nil {
		cancel()
		return LoginView{}, fmt.Errorf("cannot start AI login: check Node.js and provider CLI installation")
	}
	l := &Login{view: LoginView{Status: "starting", ExpiresAt: time.Now().Add(10 * time.Minute).Unix()}, cancel: cancel, input: input}
	s.mu.Lock()
	s.logins[id] = l
	s.mu.Unlock()
	_ = json.NewEncoder(input).Encode(map[string]string{"adapter": c.Adapter, "home": dir})
	go func() {
		defer cancel()
		defer input.Close()
		scanner := bufio.NewScanner(output)
		scanner.Buffer(make([]byte, 4096), 128*1024)
		for scanner.Scan() {
			var v LoginView
			if json.Unmarshal(scanner.Bytes(), &v) == nil && v.Status != "" {
				l.mu.Lock()
				if ctx.Err() == nil {
					v.ExpiresAt = l.view.ExpiresAt
					l.view = v
				}
				l.mu.Unlock()
			}
		}
		_ = cmd.Wait()
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.view.Status == "waiting" || l.view.Status == "starting" || l.view.Status == "syncing_models" {
			l.view.Status = "error"
			l.view.Error = "login_ended_or_expired"
			l.view.Prompt = nil
		}
	}()
	return l.snapshot(), nil
}
func (l *Login) snapshot() LoginView {
	l.mu.Lock()
	defer l.mu.Unlock()
	v := l.view
	v.Prompt = cloneMap(v.Prompt)
	return v
}
func cloneMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	v := map[string]any{}
	for k, x := range m {
		v[k] = x
	}
	return v
}
func (s *Store) LoginStatus(id string) (LoginView, error) {
	s.mu.Lock()
	l := s.logins[id]
	s.mu.Unlock()
	if l == nil {
		return LoginView{Status: "idle"}, nil
	}
	return l.snapshot(), nil
}
func (s *Store) SubmitCode(id, code string) error {
	s.mu.Lock()
	l := s.logins[id]
	s.mu.Unlock()
	if l == nil {
		return fmt.Errorf("login not active")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.view.Status != "waiting" {
		return fmt.Errorf("login is not waiting")
	}
	return json.NewEncoder(l.input).Encode(map[string]string{"code": code})
}
func (s *Store) CancelLogin(id string) {
	s.mu.Lock()
	l := s.logins[id]
	delete(s.logins, id)
	s.mu.Unlock()
	if l != nil {
		l.cancel()
		l.mu.Lock()
		l.view.Status = "cancelled"
		l.view.Prompt = nil
		l.mu.Unlock()
	}
}
