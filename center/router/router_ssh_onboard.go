package router

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ccfos/nightingale/v6/aiagent"
	"github.com/ccfos/nightingale/v6/center/router/agentassets"
	"github.com/ccfos/nightingale/v6/models"
	"github.com/ccfos/nightingale/v6/pkg/ginx"
	"github.com/ccfos/nightingale/v6/pkg/sshonboard"
	"github.com/gin-gonic/gin"
)

func (rt *Router) configSSHOnboardRoutes(r *gin.Engine) {
	api := r.Group("/api/n9e/ssh-onboarding", rt.auth(), rt.admin(), func(c *gin.Context) { c.Header("Cache-Control", "no-store"); c.Next() })
	api.GET("/meta", func(c *gin.Context) {
		ginx.NewRender(c).Data(map[string]interface{}{"server_url": rt.n9eBaseURL(c), "datasource_ids": rt.metricDatasourceIDs()}, nil)
	})
	api.GET("/:id", func(c *gin.Context) {
		s, e := sshonboard.Default.Get(c.Param("id"), c.MustGet("userid").(int64))
		ginx.NewRender(c).Data(s, e)
	})
	api.DELETE("/:id", func(c *gin.Context) {
		ginx.NewRender(c).Message(sshonboard.Default.Cancel(c.Param("id"), c.MustGet("userid").(int64)))
	})
	api.POST("/:id/probe", func(c *gin.Context) {
		var in struct {
			Host string `json:"host"`
			Port int    `json:"port"`
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
		ginx.BindJSON(c, &in)
		s, e := sshonboard.Default.Probe(c.Request.Context(), c.Param("id"), c.MustGet("userid").(int64), in.Host, in.Port)
		ginx.NewRender(c).Data(s, e)
	})
	api.POST("/:id/start", rt.startSSHOnboard)
}

type sshStartRequest struct {
	sshonboard.Credentials
	Fingerprint  string `json:"fingerprint"`
	ServerURL    string `json:"server_url"`
	DatasourceID int64  `json:"datasource_id"`
	GroupID      int64  `json:"group_id"`
}

func (rt *Router) startSSHOnboard(c *gin.Context) {
	var in sshStartRequest
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 96*1024)
	ginx.BindJSON(c, &in)
	owner := c.MustGet("userid").(int64)
	ginx.Dangerous(sshonboard.ValidateCredentials(in.Credentials))
	base, ok := normalizeBaseURL(in.ServerURL)
	if !ok {
		ginx.Bomb(400, "ssh_invalid_server_url")
	}
	deps := rt.buildToolDeps()
	if in.DatasourceID <= 0 || deps.GetPromClient(in.DatasourceID) == nil {
		ginx.Bomb(400, "ssh_datasource_required")
	}
	if in.GroupID > 0 {
		bg, e := models.BusiGroupGetById(rt.Ctx, in.GroupID)
		ginx.Dangerous(e)
		if bg == nil {
			ginx.Bomb(400, "ssh_group_not_found")
		}
	}
	s, e := sshonboard.Default.Get(c.Param("id"), owner)
	ginx.Dangerous(e)
	target, e := models.TargetGet(rt.Ctx, "ident=?", s.Ident)
	ginx.Dangerous(e)
	if target != nil {
		ginx.Bomb(409, "ssh_ident_exists")
	}
	// No API credential is sent to the model or browser. Only the operator's
	// explicitly approved monitoring endpoint receives agent credentials.
	usernames := make([]string, 0, len(rt.HTTP.APIForAgent.BasicAuth))
	for k := range rt.HTTP.APIForAgent.BasicAuth {
		usernames = append(usernames, k)
	}
	sort.Strings(usernames)
	user, pass := "", ""
	if len(usernames) > 0 {
		user = usernames[0]
		pass = rt.HTTP.APIForAgent.BasicAuth[user]
	}
	script, e := sshInstallScript(base, s.Ident, user, pass)
	ginx.Dangerous(e)
	packages := map[string]string{}
	for arch, name := range categrafPkgs {
		path := filepath.Join(rt.agentsDir(), name)
		if st, e := os.Stat(path); e == nil && st.Mode().IsRegular() {
			packages[arch] = path
		}
	}
	cred := in.Credentials
	ds, group := in.DatasourceID, in.GroupID
	s, e = sshonboard.Default.Start(s.ID, owner, in.Fingerprint, func(ctx context.Context, s sshonboard.Snapshot, progress func(string, bool, bool)) error {
		started := time.Now().Unix()
		err := sshonboard.InstallWithPackages(ctx, s, cred, script, packages, progress)
		cred = sshonboard.Credentials{}
		script = ""
		if err != nil {
			return err
		}
		progress("verifying", false, false)
		verifyCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
		defer cancel()
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		args, _ := json.Marshal(map[string]interface{}{"ident": s.Ident, "datasource_id": ds})
		params := map[string]string{"user_id": strconv.FormatInt(owner, 10)}
		for {
			select {
			case <-verifyCtx.Done():
				return &sshonboard.Failure{Code: "ssh_verification_failed"}
			case <-ticker.C:
			}
			probeCtx, stop := context.WithTimeout(verifyCtx, 10*time.Second)
			out, _, err := aiagent.ExecuteBuiltinTool(probeCtx, deps, "probe_target_onboard_status", params, string(args))
			stop()
			if err != nil {
				continue
			}
			var p struct {
				DB   bool  `json:"in_target_db"`
				Beat int64 `json:"redis_beat_time"`
				Hits int   `json:"prom_metrics_hit"`
			}
			if json.Unmarshal([]byte(out), &p) != nil {
				continue
			}
			beat := p.DB && p.Beat >= started
			metrics := p.Hits > 0
			progress("verifying", beat, metrics)
			if beat && metrics {
				if group > 0 {
					if e := models.TargetBindBgids(rt.Ctx, []string{s.Ident}, []int64{group}, nil); e != nil {
						return &sshonboard.Failure{Code: "ssh_group_failed"}
					}
				}
				return nil
			}
		}
	})
	ginx.NewRender(c).Data(s, e)
}

func sshQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
func sshInstallScript(base, ident, user, pass string) (string, error) {
	normalized, ok := normalizeBaseURL(base)
	if !ok || normalized != base || !strings.HasPrefix(ident, "n9e-") || strings.ContainsAny(ident, "'\"\n\r\\$` ") {
		return "", fmt.Errorf("ssh_invalid_install_config")
	}
	var buf bytes.Buffer
	if err := installCategrafTpl.Execute(&buf, map[string]string{"BaseURL": base, "DownloadBase": "", "Arches": "", "Version": agentassets.CategrafVersion(), "GitHubBase": categrafGitHubBase, "Ident": ident}); err != nil {
		return "", err
	}
	// Fresh installs only. Keep scripts and credentials off command arguments.
	prefix := "umask 077\n[ \"$(uname -s)\" = Linux ] || exit 41\n[ ! -e /opt/categraf ] || exit 40\n"
	script := strings.Replace(buf.String(), "AUTH_USER=\"\"", "AUTH_USER="+sshQuote(user), 1)
	script = strings.Replace(script, "AUTH_PASS=\"\"", "AUTH_PASS="+sshQuote(pass), 1)
	return prefix + script, nil
}
