// Package chatgpt implements Sign in with ChatGPT for a local, self-hosted
// Nightingale installation. OAuth credentials never enter LLM configuration rows.
package chatgpt

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	oidc "github.com/coreos/go-oidc"
	"github.com/google/uuid"
	"golang.org/x/oauth2"
)

const (
	Provider     = "chatgpt_subscription"
	Resource     = "https://api.openai.com/v1"
	Issuer       = "https://auth.openai.com"
	CallbackPath = "/api/n9e/chatgpt/callback"
	UsageURL     = "https://chatgpt.com/settings/usage"
	planScope    = "chatgpt.tokens.use.direct"
)

// Error deliberately contains no provider response, authorization URL, or token.
type Error struct {
	Kind      string `json:"kind"`
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

func (e *Error) Error() string { return e.Message }

func failure(kind, code, message string, retryable bool) error {
	return &Error{Kind: kind, Code: code, Message: message, Retryable: retryable}
}

// PublicAccount is the only account representation returned to browsers.
type PublicAccount struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	Email     string `json:"email"`
	Connected bool   `json:"connected"`
}

type account struct {
	ID           string    `json:"id"`
	Label        string    `json:"label"`
	Email        string    `json:"email"`
	Subject      string    `json:"subject"`
	ClientID     string    `json:"client_id"`
	AccessToken  string    `json:"access_token,omitempty"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	IDToken      string    `json:"id_token,omitempty"`
	Scopes       string    `json:"scopes,omitempty"`
	ExpiresAt    time.Time `json:"expires_at"`
}

type stateFile struct {
	HostID   string    `json:"ext_agent_host_id"`
	Accounts []account `json:"accounts"`
}

type pendingLogin struct {
	AccountID, Label, ClientID, Subject, Verifier, Nonce string
	ExpiresAt                                            time.Time
}

type Login struct {
	AuthorizationURL string    `json:"authorization_url"`
	ExpiresAt        time.Time `json:"expires_at"`
}

// Manager owns one private runtime directory. Do not share that directory
// between Nightingale processes: rotating refresh tokens require a single owner.
type Manager struct {
	mu                sync.Mutex
	file, redirectURI string
	issuer, resource  string
	client            *http.Client
	pending           map[string]pendingLogin
}

var defaultManager struct {
	sync.Once
	m   *Manager
	err error
}

func Default() (*Manager, error) {
	defaultManager.Do(func() {
		dir := os.Getenv("N9E_CHATGPT_DIR")
		if dir == "" {
			dir = filepath.Join("data", "chatgpt")
		}
		redirect := os.Getenv("N9E_CHATGPT_REDIRECT_URI")
		if redirect == "" {
			redirect = "http://127.0.0.1:17000" + CallbackPath
		}
		defaultManager.m, defaultManager.err = NewManager(dir, redirect)
	})
	return defaultManager.m, defaultManager.err
}

func NewManager(dir, redirectURI string) (*Manager, error) {
	u, err := url.Parse(redirectURI)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Path != CallbackPath || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return nil, errors.New("ChatGPT redirect URI must be http://127.0.0.1:<port>" + CallbackPath)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, errors.New("cannot create ChatGPT credential directory")
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("invalid ChatGPT credential directory")
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return nil, errors.New("cannot protect ChatGPT credential directory")
	}
	m := &Manager{file: filepath.Join(dir, "accounts.json"), redirectURI: redirectURI, issuer: Issuer, resource: Resource,
		client: &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, pending: make(map[string]pendingLogin)}
	if _, err := m.load(); err != nil {
		return nil, err
	}
	return m, nil
}

func (m *Manager) load() (*stateFile, error) {
	info, err := os.Lstat(m.file)
	if os.IsNotExist(err) {
		s := &stateFile{HostID: "urn:uuid:" + uuid.NewString(), Accounts: []account{}}
		return s, m.save(s)
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("ChatGPT credential file must be a regular owner-only file (0600)")
	}
	b, err := os.ReadFile(m.file)
	if err != nil {
		return nil, errors.New("cannot read ChatGPT credentials")
	}
	var s stateFile
	if json.Unmarshal(b, &s) != nil || !strings.HasPrefix(s.HostID, "urn:uuid:") {
		return nil, errors.New("invalid ChatGPT credential file")
	}
	return &s, nil
}

func (m *Manager) save(s *stateFile) error {
	b, err := json.Marshal(s)
	if err != nil {
		return errors.New("cannot encode ChatGPT credentials")
	}
	f, err := os.CreateTemp(filepath.Dir(m.file), ".accounts-*")
	if err != nil {
		return errors.New("cannot save ChatGPT credentials")
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(b)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(f.Name(), m.file)
	}
	if err != nil {
		return errors.New("cannot save ChatGPT credentials")
	}
	return nil
}

func randomValue() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func accountIndex(s *stateFile, id string) int {
	for i := range s.Accounts {
		if s.Accounts[i].ID == id {
			return i
		}
	}
	return -1
}

func public(a account) PublicAccount {
	return PublicAccount{ID: a.ID, Label: a.Label, Email: a.Email, Connected: a.RefreshToken != "" && a.AccessToken != "" && hasScope(a.Scopes, planScope)}
}

func (m *Manager) Accounts() ([]PublicAccount, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.load()
	if err != nil {
		return nil, err
	}
	result := make([]PublicAccount, 0, len(s.Accounts))
	for _, a := range s.Accounts {
		result = append(result, public(a))
	}
	return result, nil
}

func (m *Manager) Start(accountID, label string) (*Login, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.load()
	if err != nil {
		return nil, err
	}
	p := pendingLogin{AccountID: accountID, Label: strings.TrimSpace(label), ExpiresAt: time.Now().Add(10 * time.Minute)}
	q := url.Values{"client_id": {"dynamic_agent_client"}, "agent_name_hint": {"Nightingale"}, "ext_agent_host_id": {s.HostID},
		"response_type": {"code"}, "redirect_uri": {m.redirectURI}, "scope": {"openid profile email offline_access resource.invoke " + planScope}, "resource": {m.resource}, "code_challenge_method": {"S256"}}
	if accountID != "" {
		i := accountIndex(s, accountID)
		if i < 0 {
			return nil, errors.New("ChatGPT account not found")
		}
		a := s.Accounts[i]
		p.ClientID, p.Subject, p.Label = a.ClientID, a.Subject, a.Label
		q.Set("client_id", a.ClientID)
		q.Del("agent_name_hint")
		// login_hint is enough to select the returning identity; never send
		// stored ID tokens back to the settings page in an authorization URL.
		if a.Email != "" {
			q.Set("login_hint", a.Email)
		}
	} else {
		p.AccountID = uuid.NewString()
		if p.Label == "" {
			p.Label = "ChatGPT " + p.AccountID[:8]
		}
		if len(p.Label) > 120 {
			return nil, errors.New("account label is too long")
		}
	}
	state, err := randomValue()
	if err != nil {
		return nil, err
	}
	p.Verifier, err = randomValue()
	if err != nil {
		return nil, err
	}
	p.Nonce, err = randomValue()
	if err != nil {
		return nil, err
	}
	for key, old := range m.pending {
		if time.Now().After(old.ExpiresAt) {
			delete(m.pending, key)
		}
	}
	if len(m.pending) >= 20 {
		return nil, errors.New("too many pending ChatGPT sign-ins")
	}
	hash := sha256.Sum256([]byte(p.Verifier))
	q.Set("state", state)
	q.Set("nonce", p.Nonce)
	q.Set("code_challenge", base64.RawURLEncoding.EncodeToString(hash[:]))
	m.pending[state] = p
	return &Login{AuthorizationURL: m.issuer + "/api/accounts/authorize?" + q.Encode(), ExpiresAt: p.ExpiresAt}, nil
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	Scope        string `json:"scope"`
}

func (m *Manager) exchange(ctx context.Context, form url.Values) (*tokenResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.issuer+"/api/accounts/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r, err := m.client.Do(req)
	if err != nil {
		return nil, failure("transport", "token_unavailable", "ChatGPT authorization service is unavailable; retry sign-in.", true)
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusOK {
		return nil, failure("authentication", "token_rejected", "ChatGPT authorization expired or was revoked; sign in again.", false)
	}
	var t tokenResponse
	if json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&t) != nil || t.AccessToken == "" || t.ExpiresIn <= 0 || !strings.EqualFold(t.TokenType, "Bearer") {
		return nil, failure("protocol", "invalid_token_response", "ChatGPT returned an invalid authorization response.", false)
	}
	return &t, nil
}

func hasScope(scopes, scope string) bool {
	for _, item := range strings.Fields(scopes) {
		if item == scope {
			return true
		}
	}
	return false
}

func (m *Manager) validateIdentity(ctx context.Context, token, clientID, nonce, subject string) (string, string, error) {
	ctx = context.WithValue(ctx, oauth2.HTTPClient, m.client)
	p, err := oidc.NewProvider(ctx, m.issuer)
	if err != nil {
		return "", "", errors.New("cannot verify ChatGPT identity")
	}
	id, err := p.Verifier(&oidc.Config{ClientID: clientID}).Verify(ctx, token)
	if err != nil || id.Subject == "" || (nonce != "" && id.Nonce != nonce) || (subject != "" && id.Subject != subject) {
		return "", "", errors.New("ChatGPT identity verification failed; sign in again")
	}
	var claims struct {
		Email string `json:"email"`
	}
	if id.Claims(&claims) != nil {
		return "", "", errors.New("invalid ChatGPT identity")
	}
	return id.Subject, claims.Email, nil
}

func (m *Manager) Complete(ctx context.Context, query url.Values) (PublicAccount, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.pending[query.Get("state")]
	if !ok {
		return PublicAccount{}, errors.New("invalid or already used ChatGPT sign-in state")
	}
	delete(m.pending, query.Get("state"))
	if time.Now().After(p.ExpiresAt) {
		return PublicAccount{}, errors.New("ChatGPT sign-in expired; start again")
	}
	if query.Get("error") != "" {
		return PublicAccount{}, errors.New("ChatGPT sign-in was declined or cancelled")
	}
	clientID := query.Get("client_id")
	if p.ClientID != "" {
		if clientID != "" && clientID != p.ClientID {
			return PublicAccount{}, errors.New("ChatGPT client registration changed unexpectedly")
		}
		clientID = p.ClientID
	}
	if clientID == "" || clientID == "dynamic_agent_client" || len(clientID) > 256 || query.Get("code") == "" {
		return PublicAccount{}, errors.New("ChatGPT registration is incomplete")
	}
	t, err := m.exchange(ctx, url.Values{"grant_type": {"authorization_code"}, "client_id": {clientID}, "code": {query.Get("code")}, "code_verifier": {p.Verifier}, "redirect_uri": {m.redirectURI}, "resource": {m.resource}})
	if err != nil {
		return PublicAccount{}, err
	}
	if !hasScope(t.Scope, planScope) || !hasScope(t.Scope, "resource.invoke") || t.RefreshToken == "" {
		return PublicAccount{}, errors.New("ChatGPT plan usage was not authorized; enable plan access and sign in again")
	}
	subject, email, err := m.validateIdentity(ctx, t.IDToken, clientID, p.Nonce, p.Subject)
	if err != nil {
		return PublicAccount{}, err
	}
	s, err := m.load()
	if err != nil {
		return PublicAccount{}, err
	}
	i := accountIndex(s, p.AccountID)
	// A second new-registration flow can return an already registered client.
	// Update that registration rather than creating competing rotating sessions.
	for j, a := range s.Accounts {
		if a.ClientID == clientID && a.Subject == subject {
			i = j
			p.AccountID = a.ID
			p.Label = a.Label
			break
		}
	}
	a := account{ID: p.AccountID, Label: p.Label, Email: email, Subject: subject, ClientID: clientID, AccessToken: t.AccessToken, RefreshToken: t.RefreshToken, IDToken: t.IDToken, Scopes: t.Scope, ExpiresAt: time.Now().Add(time.Duration(t.ExpiresIn) * time.Second)}
	if i < 0 {
		s.Accounts = append(s.Accounts, a)
	} else {
		s.Accounts[i] = a
	}
	if err := m.save(s); err != nil {
		return PublicAccount{}, err
	}
	return public(a), nil
}

func (m *Manager) AccessToken(ctx context.Context, accountID string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.load()
	if err != nil {
		return "", err
	}
	i := accountIndex(s, accountID)
	if i < 0 || !public(s.Accounts[i]).Connected {
		return "", failure("authentication", "sign_in_required", "Connect your ChatGPT account in /plugins/chatgpt before using this model.", false)
	}
	a := &s.Accounts[i]
	if time.Until(a.ExpiresAt) > time.Minute {
		return a.AccessToken, nil
	}
	t, err := m.exchange(ctx, url.Values{"grant_type": {"refresh_token"}, "client_id": {a.ClientID}, "refresh_token": {a.RefreshToken}, "resource": {m.resource}})
	if err != nil {
		return "", err
	}
	if t.Scope == "" {
		t.Scope = a.Scopes
	}
	if !hasScope(t.Scope, planScope) || !hasScope(t.Scope, "resource.invoke") {
		return "", failure("permission", "plan_permission_missing", "ChatGPT plan access was revoked; sign in again.", false)
	}
	if t.IDToken != "" {
		_, email, err := m.validateIdentity(ctx, t.IDToken, a.ClientID, "", a.Subject)
		if err != nil {
			return "", err
		}
		a.IDToken, a.Email = t.IDToken, email
	}
	a.AccessToken, a.Scopes, a.ExpiresAt = t.AccessToken, t.Scope, time.Now().Add(time.Duration(t.ExpiresIn)*time.Second)
	if t.RefreshToken != "" {
		a.RefreshToken = t.RefreshToken
	}
	if err := m.save(s); err != nil {
		return "", err
	}
	return a.AccessToken, nil
}

// Disconnect always clears local credentials. False means the caller must tell
// the user that remote revocation was not confirmed.
func (m *Manager) Disconnect(ctx context.Context, accountID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.load()
	if err != nil {
		return false, err
	}
	i := accountIndex(s, accountID)
	if i < 0 {
		return false, errors.New("ChatGPT account not found")
	}
	a := &s.Accounts[i]
	revoked := a.RefreshToken == ""
	if !revoked {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, m.issuer+"/.well-known/openid-configuration", nil)
		if r, e := m.client.Do(req); e == nil {
			var discovery struct {
				RevocationEndpoint string `json:"revocation_endpoint"`
			}
			decodeErr := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&discovery)
			r.Body.Close()
			endpoint, parseErr := url.Parse(discovery.RevocationEndpoint)
			issuer, _ := url.Parse(m.issuer)
			if r.StatusCode == http.StatusOK && decodeErr == nil && parseErr == nil && endpoint.Scheme == issuer.Scheme && endpoint.Host == issuer.Host && endpoint.User == nil {
				form := url.Values{"token": {a.RefreshToken}, "token_type_hint": {"refresh_token"}, "client_id": {a.ClientID}}
				req, _ = http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), strings.NewReader(form.Encode()))
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				if reply, e := m.client.Do(req); e == nil {
					revoked = reply.StatusCode == http.StatusOK
					reply.Body.Close()
				}
			}
		}
	}
	a.AccessToken, a.RefreshToken, a.IDToken, a.Scopes = "", "", "", ""
	a.ExpiresAt = time.Time{}
	for state, p := range m.pending {
		if p.AccountID == accountID {
			delete(m.pending, state)
		}
	}
	return revoked, m.save(s)
}

type Model struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (m *Manager) Models(ctx context.Context, accountID string) ([]Model, error) {
	token, err := m.AccessToken(ctx, accountID)
	if err != nil {
		return nil, err
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, m.resource+"/models", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	r, err := m.client.Do(req)
	if err != nil {
		return nil, errors.New("cannot load ChatGPT models; retry later")
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ChatGPT model catalog unavailable (HTTP %d); check sign-in and plan access", r.StatusCode)
	}
	var body struct {
		Models []struct {
			Slug        string `json:"slug"`
			DisplayName string `json:"display_name"`
			Visibility  string `json:"visibility"`
		} `json:"models"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&body) != nil {
		return nil, errors.New("invalid ChatGPT model catalog")
	}
	result := make([]Model, 0)
	for _, model := range body.Models {
		if model.Visibility == "list" && model.Slug != "" {
			result = append(result, Model{ID: model.Slug, Name: model.DisplayName})
		}
	}
	return result, nil
}
