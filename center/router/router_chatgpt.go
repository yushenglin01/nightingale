package router

import (
	"embed"
	"html"
	"net/http"

	"github.com/ccfos/nightingale/v6/pkg/chatgpt"
	"github.com/ccfos/nightingale/v6/pkg/ginx"
	"github.com/gin-gonic/gin"
)

// Separate embedded assets keep the plugin usable without rebuilding n9e/fe.
//
//go:embed chatgpt_plugin/*
var chatGPTAssets embed.FS

func pluginHeaders(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
}

func (rt *Router) configChatGPTRoutes(r *gin.Engine) {
	r.GET("/plugins/chatgpt", func(c *gin.Context) {
		pluginHeaders(c)
		b, _ := chatGPTAssets.ReadFile("chatgpt_plugin/index.html")
		c.Data(http.StatusOK, "text/html; charset=utf-8", b)
	})
	for _, file := range []struct{ name, mime string }{{"app.js", "text/javascript; charset=utf-8"}, {"style.css", "text/css; charset=utf-8"}} {
		file := file
		r.GET("/plugins/chatgpt/"+file.name, func(c *gin.Context) {
			pluginHeaders(c)
			b, _ := chatGPTAssets.ReadFile("chatgpt_plugin/" + file.name)
			c.Data(http.StatusOK, file.mime, b)
		})
	}
	// OAuth callbacks cannot carry Nightingale's JWT; a one-use state and PKCE
	// bind this route to a login started by an authenticated administrator.
	r.GET(chatgpt.CallbackPath, rt.chatGPTCallback)
	api := r.Group("/api/n9e/chatgpt", rt.auth(), rt.admin(), pluginHeaders)
	api.GET("/accounts", rt.chatGPTAccounts)
	api.POST("/login", rt.chatGPTLogin)
	api.POST("/accounts/:id/disconnect", rt.chatGPTDisconnect)
	api.GET("/accounts/:id/models", rt.chatGPTModels)
}

func pluginManager() *chatgpt.Manager {
	m, err := chatgpt.Default()
	ginx.Dangerous(err)
	return m
}

func (rt *Router) chatGPTAccounts(c *gin.Context) {
	accounts, err := pluginManager().Accounts()
	ginx.NewRender(c).Data(accounts, err)
}

func (rt *Router) chatGPTLogin(c *gin.Context) {
	var body struct {
		AccountID string `json:"account_id"`
		Label     string `json:"label"`
	}
	ginx.BindJSON(c, &body)
	login, err := pluginManager().Start(body.AccountID, body.Label)
	ginx.NewRender(c).Data(login, err)
}

func (rt *Router) chatGPTCallback(c *gin.Context) {
	pluginHeaders(c)
	query := c.Request.URL.Query()
	// Do not retain authorization codes in application access logs.
	c.Request.URL.RawQuery = ""
	c.Request.RequestURI = chatgpt.CallbackPath
	m, err := chatgpt.Default()
	if err == nil {
		_, err = m.Complete(c.Request.Context(), query)
	}
	if err == nil {
		c.Redirect(http.StatusSeeOther, "/plugins/chatgpt?connected=1")
		return
	}
	c.Data(http.StatusBadRequest, "text/html; charset=utf-8", []byte("<!doctype html><html lang=\"zh-CN\"><meta charset=\"utf-8\"><title>ChatGPT 登录未完成</title><h1>ChatGPT 登录未完成</h1><p>"+html.EscapeString(err.Error())+"</p><a href=\"/plugins/chatgpt\">返回插件设置，重新登录</a></html>"))
}

func (rt *Router) chatGPTDisconnect(c *gin.Context) {
	revoked, err := pluginManager().Disconnect(c.Request.Context(), c.Param("id"))
	ginx.NewRender(c).Data(gin.H{"revoked": revoked}, err)
}

func (rt *Router) chatGPTModels(c *gin.Context) {
	models, err := pluginManager().Models(c.Request.Context(), c.Param("id"))
	ginx.NewRender(c).Data(models, err)
}
