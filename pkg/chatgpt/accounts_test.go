package chatgpt

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type oauthFixture struct {
	m                               *Manager
	nonce, subject, audience, scope string
	tokenCalls                      atomic.Int32
	refreshCalls                    atomic.Int32
	revokeStatus                    int
	lastForm                        url.Values
}

func newOAuthFixture(t *testing.T) *oauthFixture {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	f := &oauthFixture{subject: "user-one", audience: "issued-client", scope: "openid resource.invoke " + planScope, revokeStatus: 200}
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]any{"issuer": server.URL, "jwks_uri": server.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}, "revocation_endpoint": server.URL + "/revoke"})
		case "/keys":
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]any{"kty": "RSA", "kid": "test", "alg": "RS256", "use": "sig", "n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()), "e": "AQAB"}}})
		case "/api/accounts/oauth/token":
			f.tokenCalls.Add(1)
			_ = r.ParseForm()
			f.lastForm = r.PostForm
			if r.Form.Get("grant_type") == "refresh_token" {
				f.refreshCalls.Add(1)
				_ = json.NewEncoder(w).Encode(tokenResponse{AccessToken: "refreshed-access", RefreshToken: "rotated-refresh", TokenType: "Bearer", ExpiresIn: 3600})
				return
			}
			claims, _ := json.Marshal(map[string]any{"iss": server.URL, "sub": f.subject, "aud": f.audience, "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "nonce": f.nonce, "email": "account@example.test"})
			header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","kid":"test"}`))
			unsigned := header + "." + base64.RawURLEncoding.EncodeToString(claims)
			digest := sha256.Sum256([]byte(unsigned))
			sig, _ := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
			_ = json.NewEncoder(w).Encode(tokenResponse{AccessToken: "private-access", RefreshToken: "private-refresh", IDToken: unsigned + "." + base64.RawURLEncoding.EncodeToString(sig), TokenType: "Bearer", ExpiresIn: 3600, Scope: f.scope})
		case "/revoke":
			w.WriteHeader(f.revokeStatus)
		case "/v1/models":
			if r.Header.Get("Authorization") != "Bearer private-access" {
				w.WriteHeader(401)
				return
			}
			_, _ = w.Write([]byte(`{"models":[{"slug":"second","display_name":"Second","visibility":"list"},{"slug":"hidden","visibility":"hide"},{"slug":"first","display_name":"First","visibility":"list"}]}`))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(server.Close)
	f.m, err = NewManager(filepath.Join(t.TempDir(), "credentials"), "http://127.0.0.1:17000"+CallbackPath)
	require.NoError(t, err)
	f.m.issuer, f.m.resource = server.URL, server.URL+"/v1"
	return f
}

func (f *oauthFixture) start(t *testing.T, id string) url.Values {
	t.Helper()
	login, err := f.m.Start(id, "My account")
	require.NoError(t, err)
	u, err := url.Parse(login.AuthorizationURL)
	require.NoError(t, err)
	q := u.Query()
	f.nonce = q.Get("nonce")
	return q
}

func (f *oauthFixture) complete(t *testing.T, q url.Values) PublicAccount {
	t.Helper()
	a, err := f.m.Complete(context.Background(), url.Values{"state": {q.Get("state")}, "code": {"one-use-code"}, "client_id": {"issued-client"}})
	require.NoError(t, err)
	return a
}

func TestLoginIdentityPKCEAndPrivateStorage(t *testing.T) {
	f := newOAuthFixture(t)
	q := f.start(t, "")
	require.Equal(t, "dynamic_agent_client", q.Get("client_id"))
	require.Equal(t, "Nightingale", q.Get("agent_name_hint"))
	require.Equal(t, "S256", q.Get("code_challenge_method"))
	a := f.complete(t, q)
	require.True(t, a.Connected)
	require.Equal(t, "account@example.test", a.Email)
	require.Equal(t, "issued-client", f.lastForm.Get("client_id"))
	hash := sha256.Sum256([]byte(f.lastForm.Get("code_verifier")))
	require.Equal(t, base64.RawURLEncoding.EncodeToString(hash[:]), q.Get("code_challenge"))
	require.Equal(t, f.m.redirectURI, f.lastForm.Get("redirect_uri"))
	_, err := f.m.Complete(context.Background(), url.Values{"state": {q.Get("state")}, "code": {"replay"}})
	require.Error(t, err)
	require.Equal(t, int32(1), f.tokenCalls.Load())
	info, err := os.Stat(f.m.file)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), info.Mode().Perm())
	info, err = os.Stat(filepath.Dir(f.m.file))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0700), info.Mode().Perm())
	accounts, err := f.m.Accounts()
	require.NoError(t, err)
	b, err := json.Marshal(accounts)
	require.NoError(t, err)
	require.NotContains(t, string(b), "private-")
	require.NotContains(t, string(b), "id_token")
	returning := f.start(t, a.ID)
	require.Equal(t, "issued-client", returning.Get("client_id"))
	require.Empty(t, returning.Get("agent_name_hint"))
	require.Equal(t, q.Get("ext_agent_host_id"), returning.Get("ext_agent_host_id"))
	require.NotEqual(t, q.Get("state"), returning.Get("state"))
	models, err := f.m.Models(context.Background(), a.ID)
	require.NoError(t, err)
	require.Equal(t, []Model{{ID: "second", Name: "Second"}, {ID: "first", Name: "First"}}, models)
}

func TestLoginRejectsInvalidGrants(t *testing.T) {
	for _, kind := range []string{"nonce", "audience", "scope", "state", "expired", "declined"} {
		t.Run(kind, func(t *testing.T) {
			f := newOAuthFixture(t)
			q := f.start(t, "")
			callback := url.Values{"state": {q.Get("state")}, "code": {"code"}, "client_id": {"issued-client"}}
			switch kind {
			case "nonce":
				f.nonce = "wrong"
			case "audience":
				f.audience = "wrong"
			case "scope":
				f.scope = "openid resource.invoke"
			case "state":
				callback.Set("state", "unknown")
			case "expired":
				p := f.m.pending[q.Get("state")]
				p.ExpiresAt = time.Now().Add(-time.Minute)
				f.m.pending[q.Get("state")] = p
			case "declined":
				callback.Set("error", "access_denied-private-payload")
			}
			_, err := f.m.Complete(context.Background(), callback)
			require.Error(t, err)
			require.NotContains(t, err.Error(), "private")
			accounts, err := f.m.Accounts()
			require.NoError(t, err)
			require.Empty(t, accounts)
		})
	}
}

func TestReconnectBindsClientAndSubject(t *testing.T) {
	f := newOAuthFixture(t)
	a := f.complete(t, f.start(t, ""))
	q := f.start(t, a.ID)
	_, err := f.m.Complete(context.Background(), url.Values{"state": {q.Get("state")}, "code": {"code"}, "client_id": {"other-client"}})
	require.Error(t, err)
	require.Equal(t, int32(1), f.tokenCalls.Load())
	q = f.start(t, a.ID)
	f.subject = "other-user"
	_, err = f.m.Complete(context.Background(), url.Values{"state": {q.Get("state")}, "code": {"code"}})
	require.Error(t, err)
}

func TestConcurrentRefreshRotatesOnceAndPreservesScope(t *testing.T) {
	f := newOAuthFixture(t)
	a := f.complete(t, f.start(t, ""))
	s, err := f.m.load()
	require.NoError(t, err)
	s.Accounts[0].ExpiresAt = time.Now().Add(-time.Minute)
	require.NoError(t, f.m.save(s))
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			token, err := f.m.AccessToken(context.Background(), a.ID)
			require.NoError(t, err)
			require.Equal(t, "refreshed-access", token)
		}()
	}
	wg.Wait()
	require.Equal(t, int32(1), f.refreshCalls.Load())
	require.Empty(t, f.lastForm.Get("scope"))
	s, err = f.m.load()
	require.NoError(t, err)
	require.Equal(t, "rotated-refresh", s.Accounts[0].RefreshToken)
	require.True(t, hasScope(s.Accounts[0].Scopes, planScope))
}

func TestDisconnectClearsLocalCredentialsEvenOnRemoteFailure(t *testing.T) {
	for _, status := range []int{200, 500} {
		f := newOAuthFixture(t)
		q := f.start(t, "")
		a := f.complete(t, q)
		f.revokeStatus = status
		pending := f.start(t, a.ID)
		revoked, err := f.m.Disconnect(context.Background(), a.ID)
		require.NoError(t, err)
		require.Equal(t, status == 200, revoked)
		_, err = f.m.AccessToken(context.Background(), a.ID)
		require.Error(t, err)
		s, err := f.m.load()
		require.NoError(t, err)
		require.Empty(t, s.Accounts[0].AccessToken)
		require.Empty(t, s.Accounts[0].RefreshToken)
		require.Empty(t, s.Accounts[0].IDToken)
		require.Equal(t, q.Get("ext_agent_host_id"), s.HostID)
		require.Equal(t, "issued-client", s.Accounts[0].ClientID)
		require.NotContains(t, f.m.pending, pending.Get("state"))
		_, err = NewManager(filepath.Dir(f.m.file), f.m.redirectURI)
		require.NoError(t, err)
	}
}

func TestRejectsUnsafeCredentialFilesAndRedirects(t *testing.T) {
	for _, redirect := range []string{"http://localhost:17000" + CallbackPath, "https://evil.test/callback", "http://127.0.0.1:17000/wrong"} {
		_, err := NewManager(t.TempDir(), redirect)
		require.Error(t, err)
	}
	f := newOAuthFixture(t)
	require.NoError(t, os.Chmod(f.m.file, 0644))
	_, err := f.m.Accounts()
	require.Error(t, err)
	require.NoError(t, os.Remove(f.m.file))
	require.NoError(t, os.Symlink(filepath.Join(t.TempDir(), "missing"), f.m.file))
	_, err = f.m.Accounts()
	require.Error(t, err)
}
