package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ccfos/nightingale/v6/aiagent"
	"github.com/ccfos/nightingale/v6/datasource"
	"github.com/ccfos/nightingale/v6/models"
	"github.com/stretchr/testify/require"
)

func TestDataFreshnessRuleProposalAndConfirmation(t *testing.T) {
	for _, kind := range []string{"mysql", "pgsql"} {
		t.Run(kind, func(t *testing.T) {
			isolatedResourceProposals(t)
			deps := newResourceTestDeps(t, &models.BusiGroup{}, &models.AlertRule{}, &models.Datasource{})
			db := models.DB(deps.DBCtx)
			require.NoError(t, db.Create(&models.BusiGroup{Id: 1, Name: "Operations"}).Error)
			require.NoError(t, db.Create(&models.Datasource{Id: 3, Name: "Crawler", PluginType: kind}).Error)
			fake := &queryRound3Datasource{logs: []interface{}{map[string]interface{}{"value": int64(180), "valid_count": int64(3)}}}
			deps.FilterDatasources = func(ds []*models.Datasource, _ *models.User) []*models.Datasource { return ds }
			deps.GetSQLDatasource = func(typ string, id int64) (datasource.Datasource, bool) {
				require.Equal(t, kind, typ)
				return fake, true
			}
			args := map[string]interface{}{"name": "Crawler freshness", "group_id": float64(1), "datasource_id": float64(3), "database": "crawler", "table": "articles", "time_column": "created_at", "mode": "freshness", "threshold": float64(1800), "eval_interval": float64(300), "schedule_json": `{"timezone":"Asia/Shanghai","windows":[{"start":"21:00","end":"02:00","days":[1]}]}`}
			params := map[string]string{"user_id": "1", "chat_id": "chat", "seq_id": "1", "lang": "zh_CN"}
			out, err := createDataFreshnessRule(context.Background(), deps, args, params)
			require.Empty(t, out)
			var interruption *aiagent.ToolInterrupt
			require.ErrorAs(t, err, &interruption)
			require.Contains(t, interruption.Prompt, "正常")
			var count int64
			require.NoError(t, db.Model(&models.AlertRule{}).Count(&count).Error)
			require.Zero(t, count)
			var replay map[string]interface{}
			require.NoError(t, json.Unmarshal([]byte(interruption.ResumeArgs), &replay))
			_, err = createDataFreshnessRule(context.Background(), deps, replay, params)
			require.ErrorContains(t, err, "later turn")
			params["seq_id"] = "2"
			tampered := make(map[string]interface{}, len(replay))
			for k, v := range replay {
				tampered[k] = v
			}
			tampered["threshold"] = float64(10)
			_, err = createDataFreshnessRule(context.Background(), deps, tampered, params)
			require.ErrorContains(t, err, "changed")
			out, err = createDataFreshnessRule(context.Background(), deps, replay, params)
			require.NoError(t, err)
			var result map[string]interface{}
			require.NoError(t, json.Unmarshal([]byte(out), &result))
			saved, err := models.AlertRuleGetById(deps.DBCtx, int64(result["id"].(float64)))
			require.NoError(t, err)
			b, err := json.Marshal(saved.RuleConfigJson)
			require.NoError(t, err)
			require.Contains(t, string(b), "$A.value")
			require.Contains(t, string(b), "1800")
			require.Equal(t, 600, saved.PromForDuration) // The engine counts the first evaluation interval.
			require.Equal(t, "Asia/Shanghai", saved.TimeZone)
			require.Equal(t, []string{"21:00", "00:00"}, saved.EnableStimesJSON)
			require.Equal(t, [][]string{{"1"}, {"2"}}, saved.EnableDaysOfWeeksJSON)
			_, err = createDataFreshnessRule(context.Background(), deps, replay, params)
			require.Error(t, err)
		})
	}
}
func TestDataFreshnessPreviewFailsClosed(t *testing.T) {
	deps := newResourceTestDeps(t, &models.BusiGroup{}, &models.AlertRule{}, &models.Datasource{})
	db := models.DB(deps.DBCtx)
	require.NoError(t, db.Create(&models.BusiGroup{Id: 1}).Error)
	require.NoError(t, db.Create(&models.Datasource{Id: 3, PluginType: "mysql"}).Error)
	deps.FilterDatasources = func(d []*models.Datasource, _ *models.User) []*models.Datasource { return d }
	fake := &queryRound3Datasource{err: errors.New("connection failed")}
	deps.GetSQLDatasource = func(string, int64) (datasource.Datasource, bool) { return fake, true }
	args := map[string]interface{}{"name": "check", "group_id": float64(1), "datasource_id": float64(3), "database": "crawler", "table": "articles", "time_column": "created_at", "mode": "freshness", "threshold": float64(1800)}
	_, err := createDataFreshnessRule(context.Background(), deps, args, map[string]string{"user_id": "1"})
	require.ErrorContains(t, err, "preview query failed")
	var count int64
	require.NoError(t, db.Model(&models.AlertRule{}).Count(&count).Error)
	require.Zero(t, count)
	args["table"] = "articles;DROP TABLE users"
	_, err = createDataFreshnessRule(context.Background(), deps, args, map[string]string{"user_id": "1"})
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), "identifiers"))
}

func TestDataFreshnessRejectsInaccessibleDatasource(t *testing.T) {
	deps := newResourceTestDeps(t, &models.BusiGroup{}, &models.AlertRule{}, &models.Datasource{})
	db := models.DB(deps.DBCtx)
	require.NoError(t, db.Create(&models.BusiGroup{Id: 1}).Error)
	require.NoError(t, db.Create(&models.Datasource{Id: 3, PluginType: "mysql"}).Error)
	deps.FilterDatasources = func(_ []*models.Datasource, _ *models.User) []*models.Datasource { return nil }
	deps.GetSQLDatasource = func(string, int64) (datasource.Datasource, bool) {
		t.Fatal("must not query inaccessible datasource")
		return nil, false
	}
	args := map[string]interface{}{"name": "check", "group_id": float64(1), "datasource_id": float64(3), "database": "crawler", "table": "articles", "time_column": "created_at", "mode": "freshness", "threshold": float64(1800)}
	_, err := createDataFreshnessRule(context.Background(), deps, args, map[string]string{"user_id": "1"})
	require.ErrorContains(t, err, "forbidden")
	var count int64
	require.NoError(t, db.Model(&models.AlertRule{}).Count(&count).Error)
	require.Zero(t, count)
}
