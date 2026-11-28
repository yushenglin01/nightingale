package router

import (
	"github.com/ccfos/nightingale/v6/pkg/airuntime"
	"github.com/ccfos/nightingale/v6/pkg/ginx"
	"github.com/gin-gonic/gin"
	"net/http"
)

func aiConnectionStore() *airuntime.Store {
	s, err := airuntime.Default()
	ginx.Dangerous(err)
	return s
}
func (rt *Router) configAIConnectionRoutes(r *gin.Engine) {
	api := r.Group("/api/n9e/ai-connections", rt.auth(), rt.admin(), func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Header("Referrer-Policy", "no-referrer")
		c.Next()
	})
	api.GET("/:id/models", func(c *gin.Context) {
		v, err := aiConnectionStore().Models(c.Param("id"))
		ginx.NewRender(c).Data(v, err)
	})
	api.GET("/adapters", func(c *gin.Context) { ginx.NewRender(c).Data(airuntime.Catalog, nil) })
	api.GET("", func(c *gin.Context) { items, err := aiConnectionStore().List(); ginx.NewRender(c).Data(items, err) })
	api.POST("", func(c *gin.Context) {
		var input airuntime.Connection
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 256*1024)
		ginx.BindJSON(c, &input)
		item, err := aiConnectionStore().Create(input)
		ginx.NewRender(c).Data(item, err)
	})
	api.DELETE("/:id", func(c *gin.Context) { ginx.NewRender(c).Message(aiConnectionStore().Delete(c.Param("id"))) })
	api.POST("/:id/login", func(c *gin.Context) {
		v, err := aiConnectionStore().StartLogin(c.Param("id"))
		ginx.NewRender(c).Data(v, err)
	})
	api.GET("/:id/login", func(c *gin.Context) {
		v, err := aiConnectionStore().LoginStatus(c.Param("id"))
		ginx.NewRender(c).Data(v, err)
	})
	api.POST("/:id/login/code", func(c *gin.Context) {
		var input struct {
			Code string `json:"code"`
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8192)
		ginx.BindJSON(c, &input)
		ginx.NewRender(c).Message(aiConnectionStore().SubmitCode(c.Param("id"), input.Code))
	})
	api.DELETE("/:id/login", func(c *gin.Context) { aiConnectionStore().CancelLogin(c.Param("id")); ginx.NewRender(c).Message(nil) })
}
