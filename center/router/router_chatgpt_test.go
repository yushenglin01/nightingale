package router

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ccfos/nightingale/v6/models"
	"github.com/ccfos/nightingale/v6/pkg/aop"
	"github.com/ccfos/nightingale/v6/pkg/chatgpt"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestChatGPTPluginRoutesRequireAdminAndServeEmbeddedAssets(t *testing.T) {
	t.Setenv("N9E_CHATGPT_DIR", t.TempDir())
	rt := identityRouter(t, &models.User{})
	for _, user := range []models.User{{Username: "admin", Roles: models.AdminRole}, {Username: "viewer", Roles: "Viewer"}} {
		require.NoError(t, rt.Ctx.DB.Create(&user).Error)
	}
	rt.HTTP.ProxyAuth.Enable = true
	rt.HTTP.ProxyAuth.HeaderUserNameKey = "X-Test-User"
	r := gin.New()
	r.Use(aop.Recovery())
	rt.configChatGPTRoutes(r)
	for _, tc := range []struct {
		method, path, user, body string
		status                   int
	}{
		{"GET", "/plugins/chatgpt", "", "", 200},
		{"GET", "/plugins/chatgpt/app.js", "", "", 200},
		{"GET", "/plugins/chatgpt/style.css", "", "", 200},
		{"GET", "/api/n9e/chatgpt/accounts", "", "", 401},
		{"GET", "/api/n9e/chatgpt/accounts", "viewer", "", 403},
		{"POST", "/api/n9e/chatgpt/login", "viewer", `{}`, 403},
		{"GET", "/api/n9e/chatgpt/accounts", "admin", "", 200},
		{"POST", "/api/n9e/chatgpt/login", "admin", `{"label":"test"}`, 200},
		{"GET", chatgpt.CallbackPath + "?state=unknown&code=private-code", "", "", 400},
	} {
		request := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Test-User", tc.user)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, request)
		require.Equal(t, tc.status, w.Code, "%s %s %s: %s", tc.method, tc.path, tc.user, w.Body.String())
		require.NotContains(t, w.Body.String(), "private-code")
		if tc.status == 200 {
			require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		}
	}
}

func TestSubscriptionConfigCRUDAndProviderSwitchClearAPIKey(t *testing.T) {
	rt := identityRouter(t, &models.AILLMConfig{})
	user := &models.User{Username: "operator"}
	old := models.AILLMConfig{Name: "model", APIType: "openai", APIURL: "https://api.openai.com/v1", APIKey: "private-api-key", Model: "old", Enabled: true}
	require.NoError(t, old.Create(rt.Ctx, user.Username))
	ref := models.AILLMConfig{Name: "model", APIType: chatgpt.Provider, Model: "available-model", Enabled: true, ExtraConfig: models.LLMExtraConfig{SubscriptionAccountID: "account-id"}}
	w := identityRequest(t, rt, rt.aiLLMConfigPut, ref, "1", user)
	require.Empty(t, identityReply(t, w, nil))
	saved, err := models.AILLMConfigGetById(rt.Ctx, old.Id)
	require.NoError(t, err)
	require.Empty(t, saved.APIKey)
	require.Equal(t, "account-id", saved.ExtraConfig.SubscriptionAccountID)
	w = identityRequest(t, rt, rt.aiLLMConfigGet, nil, "1", user)
	require.NotContains(t, w.Body.String(), "private-api-key")
	ref.ExtraConfig.SubscriptionAccountID = ""
	w = identityRequest(t, rt, rt.aiLLMConfigPut, ref, "1", user)
	require.Contains(t, w.Body.String(), "subscription_account_id is required")
	ref.APIType = "openai"
	ref.APIURL = "https://api.openai.com/v1"
	w = identityRequest(t, rt, rt.aiLLMConfigPut, ref, "1", user)
	require.Contains(t, w.Body.String(), "api_key is required")
}
