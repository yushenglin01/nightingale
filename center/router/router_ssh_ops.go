package router

import (
	"errors"
	"github.com/ccfos/nightingale/v6/models"
	"github.com/ccfos/nightingale/v6/pkg/ginx"
	"github.com/ccfos/nightingale/v6/pkg/sshonboard"
	"github.com/ccfos/nightingale/v6/pkg/sshops"
	"github.com/gin-gonic/gin"
	"github.com/toolkits/pkg/runner"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
)

func (rt *Router) configSSHOpsRoutes(r *gin.Engine) {
	sshops.HostDirectory = os.Getenv("N9E_SSH_HOSTS_DIR")
	if sshops.HostDirectory == "" {
		sshops.HostDirectory = filepath.Join(runner.Cwd, "data", "ssh-hosts")
	}
	taskDirectory := os.Getenv("N9E_SSH_TASKS_DIR")
	if taskDirectory == "" {
		taskDirectory = filepath.Join(runner.Cwd, "data", "ssh-tasks")
	}
	if err := sshops.Default.ConfigureHistory(taskDirectory); err != nil {
		panic(err)
	}
	api := r.Group("/api/n9e/ssh-ops", rt.auth(), rt.admin(), func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 96*1024)
		c.Next()
	})
	owner := func(c *gin.Context) int64 { return c.MustGet("userid").(int64) }
	api.GET("/hosts", func(c *gin.Context) {
		s, e := sshops.Hosts()
		ginx.Dangerous(e)
		ginx.NewRender(c).Data(s.List(owner(c)), nil)
	})
	api.GET("/target-connection", func(c *gin.Context) {
		target, e := models.TargetGetByIdent(rt.Ctx, c.Query("ident"))
		ginx.Dangerous(e)
		if target == nil {
			ginx.Dangerous(errors.New("ssh_target_not_found"))
			return
		}
		store, e := sshops.Hosts()
		ginx.Dangerous(e)
		ginx.NewRender(c).Data(store.ForTarget(owner(c), target.Ident, target.Id), nil)
	})
	api.PUT("/hosts/:id/target", func(c *gin.Context) {
		var in struct {
			TargetIdent string `json:"target_ident"`
		}
		ginx.BindJSON(c, &in)
		var targetID int64
		if in.TargetIdent != "" {
			target, e := models.TargetGetByIdent(rt.Ctx, in.TargetIdent)
			ginx.Dangerous(e)
			if target == nil {
				ginx.Dangerous(errors.New("ssh_target_not_found"))
				return
			}
			targetID = target.Id
		}
		store, e := sshops.Hosts()
		ginx.Dangerous(e)
		v, e := store.SetTarget(c.Param("id"), owner(c), in.TargetIdent, targetID)
		ginx.NewRender(c).Data(v, e)
	})
	api.POST("/hosts/probe", func(c *gin.Context) {
		var in struct {
			Host string `json:"host"`
			Port int    `json:"port"`
		}
		ginx.BindJSON(c, &in)
		v, e := sshonboard.Fingerprint(c.Request.Context(), in.Host, in.Port)
		ginx.NewRender(c).Data(map[string]string{"fingerprint": v}, e)
	})
	api.POST("/hosts", func(c *gin.Context) {
		var in sshops.HostInput
		ginx.BindJSON(c, &in)
		s, e := sshops.Hosts()
		ginx.Dangerous(e)
		v, e := s.Save(c.Request.Context(), owner(c), in)
		ginx.NewRender(c).Data(v, e)
	})
	api.PUT("/hosts/:id/enabled", func(c *gin.Context) {
		var in struct {
			Enabled bool `json:"enabled"`
		}
		ginx.BindJSON(c, &in)
		s, e := sshops.Hosts()
		ginx.Dangerous(e)
		ginx.NewRender(c).Message(s.SetEnabled(c.Param("id"), owner(c), in.Enabled))
	})
	api.DELETE("/hosts/:id", func(c *gin.Context) {
		s, e := sshops.Hosts()
		ginx.Dangerous(e)
		ginx.NewRender(c).Message(s.Delete(c.Param("id"), owner(c)))
	})

	api.GET("/sessions/:id", func(c *gin.Context) {
		v, e := sshops.Default.Get(c.Param("id"), owner(c), "")
		ginx.NewRender(c).Data(v, e)
	})
	api.DELETE("/sessions/:id", func(c *gin.Context) { ginx.NewRender(c).Message(sshops.Default.Close(c.Param("id"), owner(c), "")) })
	api.POST("/sessions/:id/probe", func(c *gin.Context) {
		var in struct {
			Host string `json:"host"`
			Port int    `json:"port"`
		}
		ginx.BindJSON(c, &in)
		v, e := sshops.Default.Probe(c.Request.Context(), c.Param("id"), owner(c), in.Host, in.Port)
		ginx.NewRender(c).Data(v, e)
	})
	api.POST("/sessions/:id/connect", func(c *gin.Context) {
		var in struct {
			sshonboard.Credentials
			Fingerprint string `json:"fingerprint"`
		}
		ginx.BindJSON(c, &in)
		v, e := sshops.Default.Connect(c.Request.Context(), c.Param("id"), owner(c), in.Fingerprint, in.Credentials)
		ginx.NewRender(c).Data(v, e)
	})
	api.GET("/commands", func(c *gin.Context) {
		offset, _ := strconv.Atoi(c.Query("offset"))
		limit, _ := strconv.Atoi(c.Query("limit"))
		ginx.NewRender(c).Data(sshops.Default.Tasks(owner(c), offset, limit), nil)
	})
	api.POST("/commands/:id/stop", func(c *gin.Context) {
		v, e := sshops.Default.StopProposal(c.Param("id"), owner(c))
		ginx.NewRender(c).Data(v, e)
	})
	api.GET("/commands/:id", func(c *gin.Context) {
		v, e := sshops.Default.Proposal(c.Param("id"), owner(c), "")
		ginx.NewRender(c).Data(v, e)
	})
	api.POST("/commands/:id/approve", func(c *gin.Context) {
		v, e := sshops.Default.Approve(c.Param("id"), owner(c))
		ginx.NewRender(c).Data(v, e)
	})
	api.DELETE("/commands/:id", func(c *gin.Context) {
		ginx.NewRender(c).Message(sshops.Default.CancelProposal(c.Param("id"), owner(c)))
	})
}
