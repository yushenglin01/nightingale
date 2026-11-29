package tools

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/ccfos/nightingale/v6/aiagent"
	"github.com/ccfos/nightingale/v6/datasource"
	mysqlds "github.com/ccfos/nightingale/v6/datasource/mysql"
	pgds "github.com/ccfos/nightingale/v6/datasource/postgresql"
	mysqlkit "github.com/ccfos/nightingale/v6/dskit/mysql"
	pgkit "github.com/ccfos/nightingale/v6/dskit/postgres"
	"github.com/ccfos/nightingale/v6/models"
	"github.com/stretchr/testify/require"
)

func TestDataFreshnessRealDatasource(t *testing.T) {
	mysqlAddr, pgAddr := os.Getenv("FRESHNESS_MYSQL_ADDR"), os.Getenv("FRESHNESS_PG_ADDR")
	if mysqlAddr == "" || pgAddr == "" {
		t.Skip("temporary database addresses not configured")
	}
	for _, tc := range []struct {
		kind string
		ds   datasource.Datasource
	}{
		{"mysql", &mysqlds.MySQL{MySQL: mysqlkit.MySQL{Shards: []mysqlkit.Shard{{Addr: mysqlAddr, User: "root", Password: "codex_test_only"}}}}},
		{"pgsql", &pgds.PostgreSQL{Shards: []*pgkit.PostgreSQL{{Shard: pgkit.Shard{Addr: pgAddr, User: "postgres", Password: "codex_test_only", DB: "crawler"}}}}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			isolatedResourceProposals(t)
			deps := newResourceTestDeps(t, &models.BusiGroup{}, &models.AlertRule{}, &models.Datasource{})
			db := models.DB(deps.DBCtx)
			require.NoError(t, db.Create(&models.BusiGroup{Id: 1, Name: "Operations"}).Error)
			require.NoError(t, db.Create(&models.Datasource{Id: 3, Name: "Crawler", PluginType: tc.kind}).Error)
			deps.FilterDatasources = func(ds []*models.Datasource, _ *models.User) []*models.Datasource { return ds }
			deps.GetSQLDatasource = func(string, int64) (datasource.Datasource, bool) { return tc.ds, true }
			for _, mode := range []string{"freshness", "count"} {
				args := map[string]interface{}{"name": "integration-" + mode, "group_id": float64(1), "datasource_id": float64(3), "database": "crawler", "table": "articles", "time_column": "created_at", "mode": mode, "threshold": float64(1), "window_seconds": float64(3600), "eval_interval": float64(300)}
				params := map[string]string{"user_id": "1", "chat_id": "chat-" + mode, "seq_id": "1"}
				_, err := createDataFreshnessRule(context.Background(), deps, args, params)
				var interrupt *aiagent.ToolInterrupt
				require.ErrorAs(t, err, &interrupt)
				var replay map[string]interface{}
				require.NoError(t, json.Unmarshal([]byte(interrupt.ResumeArgs), &replay))
				params["seq_id"] = "2"
				out, err := createDataFreshnessRule(context.Background(), deps, replay, params)
				require.NoError(t, err)
				var result map[string]interface{}
				require.NoError(t, json.Unmarshal([]byte(out), &result))
				saved, err := models.AlertRuleGetById(deps.DBCtx, int64(result["id"].(float64)))
				require.NoError(t, err)
				raw, err := json.Marshal(saved.RuleConfigJson)
				require.NoError(t, err)
				var config struct {
					Queries []map[string]interface{} `json:"queries"`
				}
				require.NoError(t, json.Unmarshal(raw, &config))
				require.Len(t, config.Queries, 1)
				series, err := tc.ds.QueryData(context.Background(), config.Queries[0])
				require.NoError(t, err)
				require.NotEmpty(t, series)
			}
		})
	}
}
