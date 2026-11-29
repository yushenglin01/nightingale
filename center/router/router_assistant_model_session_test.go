package router

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ccfos/nightingale/v6/models"
	"github.com/gin-gonic/gin"
)

func callChatModel(rt *Router, user int64, body string, set bool) (w *httptest.ResponseRecorder, recovered any) {
	w = httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/", bytes.NewBufferString(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set("user", &models.User{Id: user})
	defer func() { recovered = recover() }()
	if set {
		rt.assistantChatModelSet(c)
	} else {
		rt.assistantChatModelGet(c)
	}
	return
}

func TestAssistantChatModelSessionStorage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rt, ctx := setupAssistantChatRenameTest(t)
	chat := models.AssistantChat{ChatID: "owned", UserID: 100, Title: "title"}
	if err := models.AssistantChatSet(ctx, chat); err != nil {
		t.Fatal(err)
	}
	w, panicValue := callChatModel(rt, 100, `{"chat_id":"owned","model_selection":null}`, true)
	if panicValue != nil || w.Code != 200 {
		t.Fatalf("save default: %v %s", panicValue, w.Body.String())
	}
	// Updating the chat metadata must not erase the independent selection.
	chat.Title = "new title"
	if err := models.AssistantChatSet(ctx, chat); err != nil {
		t.Fatal(err)
	}
	w, panicValue = callChatModel(rt, 100, `{"chat_id":"owned"}`, false)
	if panicValue != nil || !bytes.Contains(w.Body.Bytes(), []byte(`"saved":true`)) || !bytes.Contains(w.Body.Bytes(), []byte(`"model_selection":null`)) {
		t.Fatalf("read: %v %s", panicValue, w.Body.String())
	}
	_, panicValue = callChatModel(rt, 101, `{"chat_id":"owned"}`, false)
	if panicValue == nil {
		t.Fatal("foreign user read allowed")
	}
	_, panicValue = callChatModel(rt, 101, `{"chat_id":"owned","model_selection":null}`, true)
	if panicValue == nil {
		t.Fatal("foreign user write allowed")
	}
}

func TestAssistantChatModelPersistsSelectedModel(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rt, ctx := setupAssistantChatRenameTest(t)
	if err := ctx.DB.AutoMigrate(&models.AIAgent{}, &models.AILLMConfig{}); err != nil {
		t.Fatal(err)
	}
	config := models.AILLMConfig{Name: "test", APIType: "openai", Model: "model-a", Enabled: true, IsDefault: true}
	if err := ctx.DB.Create(&config).Error; err != nil {
		t.Fatal(err)
	}
	if err := models.AssistantChatSet(ctx, models.AssistantChat{ChatID: "owned", UserID: 100}); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"chat_id":"owned","model_selection":{"config_id":%d,"model":"model-a"}}`, config.Id)
	w, panicValue := callChatModel(rt, 100, body, true)
	if panicValue != nil || w.Code != 200 {
		t.Fatalf("save model: %v %s", panicValue, w.Body.String())
	}
	w, panicValue = callChatModel(rt, 100, `{"chat_id":"owned"}`, false)
	if panicValue != nil || !bytes.Contains(w.Body.Bytes(), []byte(`"model":"model-a"`)) {
		t.Fatalf("read model: %v %s", panicValue, w.Body.String())
	}
}
