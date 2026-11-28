package aop

import (
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"io"
	"net/http/httptest"
	"testing"
)

func TestChatGPTOAuthNeverCapturesBodiesOrQueries(t *testing.T) {
	r := gin.New()
	r.Use(LoggerWithConfig(LoggerConfig{Output: io.Discard,
		PrintAccessLog: func() bool { t.Fatal("OAuth logging must be skipped before configuration"); return true },
		PrintBodyPaths: func() map[string]struct{} { t.Fatal("OAuth bodies must not be captured"); return nil },
	}))
	r.GET("/api/n9e/chatgpt/callback", func(c *gin.Context) { require.Equal(t, "private-code", c.Query("code")); c.String(200, "ok") })
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/api/n9e/chatgpt/callback?code=private-code", nil))
	require.Equal(t, 200, w.Code)
}

func TestAIConnectionsNeverLogCredentials(t *testing.T) {
	r := gin.New()
	r.Use(LoggerWithConfig(LoggerConfig{Output: io.Discard, PrintAccessLog: func() bool { t.Fatal("AI credential paths must not be logged"); return true }}))
	r.POST("/api/n9e/ai-connections", func(c *gin.Context) { c.String(200, "ok") })
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/api/n9e/ai-connections", nil))
	require.Equal(t, 200, w.Code)
}
