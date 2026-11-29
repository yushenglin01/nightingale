package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/ccfos/nightingale/v6/aiagent"
	"github.com/ccfos/nightingale/v6/aiagent/tools/defs"
	"github.com/ccfos/nightingale/v6/models"
)

func init() { register(defs.CreateDataFreshnessRule, createDataFreshnessRule) }

// createDataFreshnessRule previews a bounded aggregate and asks for approval
// before delegating to the normal alert-rule creation and authorization path.
func createDataFreshnessRule(ctx context.Context, deps *aiagent.ToolDeps, args map[string]interface{}, params map[string]string) (string, error) {
	user, err := getUser(deps, params)
	if err != nil {
		return "", err
	}
	if err = checkPerm(deps, user, PermAlertRulesAdd); err != nil {
		return "", err
	}
	group := resolveCreationGroupID(args, params)
	if group <= 0 {
		return "", creationFormInterrupt(params["lang"], deps, user, "create-alert-rule", []string{"busi_group_id", "datasource_id"})
	}
	bg, err := models.BusiGroupGetById(deps.DBCtx, group)
	if err != nil {
		return "", err
	}
	if bg == nil {
		return "", fmt.Errorf("business group not found")
	}
	if err = checkBgRW(deps, user, bg); err != nil {
		return "", err
	}
	id := getArgInt64(args, "datasource_id")
	if id <= 0 {
		id = getDatasourceId(params)
	}
	if id <= 0 {
		return "", fmt.Errorf("datasource_id is required")
	}
	ds, err := models.DatasourceGet(deps.DBCtx, id)
	if err != nil {
		return "", err
	}
	if ds == nil {
		return "", fmt.Errorf("datasource not found")
	}
	if deps.FilterDatasources == nil || len(deps.FilterDatasources([]*models.Datasource{ds}, user)) == 0 {
		return "", fmt.Errorf("forbidden: datasource is not accessible")
	}
	if ds.PluginType != "mysql" && ds.PluginType != "pgsql" {
		return "", fmt.Errorf("only MySQL and PostgreSQL are supported")
	}
	name := strings.TrimSpace(getArgString(args, "name"))
	if name == "" || len([]rune(name)) > 128 {
		return "", fmt.Errorf("name is required and must be at most 128 characters")
	}
	mode := getArgString(args, "mode")
	schema := getArgString(args, "schema")
	if ds.PluginType == "pgsql" && schema == "" {
		schema = "public"
	}
	spec := freshnessSpec{Type: ds.PluginType, Database: getArgString(args, "database"), Schema: schema, Table: getArgString(args, "table"), TimeColumn: getArgString(args, "time_column"), Mode: mode, WindowSeconds: getArgInt(args, "window_seconds", 0), Threshold: getArgInt(args, "threshold", 0), Interval: getArgInt(args, "eval_interval", 300)}
	sql, expression, err := spec.query()
	if err != nil {
		return "", err
	}
	schedule, err := parseFreshnessSchedule(getArgString(args, "schedule_json"))
	if err != nil {
		return "", err
	}
	severity := getArgInt(args, "severity", 2)
	if severity < 1 || severity > 3 {
		return "", fmt.Errorf("severity must be 1, 2, or 3")
	}
	notification := getArgString(args, "notify_rule_ids")
	if notification != "" {
		var ids []int64
		if err = json.Unmarshal([]byte(notification), &ids); err != nil {
			return "", fmt.Errorf("notify_rule_ids must be a JSON integer array")
		}
	}
	if deps.GetSQLDatasource == nil {
		return "", fmt.Errorf("datasource query unavailable")
	}
	plug, ok := deps.GetSQLDatasource(ds.PluginType, id)
	if !ok || plug == nil {
		return "", fmt.Errorf("datasource connection unavailable")
	}
	previewCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	column := `"` + spec.TimeColumn + `"`
	if spec.Type == "mysql" {
		column = "`" + spec.TimeColumn + "`"
	}
	previewSQL := "SELECT MAX(" + column + ") AS latest_at, " + strings.TrimPrefix(sql, "SELECT ")
	rows, _, err := plug.QueryLog(previewCtx, map[string]interface{}{"sql": previewSQL, "database": spec.Database, "limit": 1})
	if err != nil {
		return "", fmt.Errorf("preview query failed; no rule created: %w", err)
	}
	if len(rows) != 1 {
		return "", fmt.Errorf("preview returned an unexpected result; no rule created")
	}
	row, ok := rows[0].(map[string]interface{})
	if !ok {
		return "", fmt.Errorf("preview returned invalid data; no rule created")
	}
	value, err := strconv.ParseFloat(fmt.Sprint(row["value"]), 64)
	if err != nil {
		return "", fmt.Errorf("preview value is not numeric")
	}
	state := "normal"
	if spec.Mode == "freshness" {
		if value == freshnessEmptyValue {
			state = "empty_or_missing_timestamps"
		} else if value < 0 {
			state = "future_timestamp"
		} else if value > float64(spec.Threshold) {
			state = "stale"
		}
	} else if value < float64(spec.Threshold) {
		state = "insufficient"
	}
	latest := "无"
	if row["latest_at"] != nil {
		latest = fmt.Sprint(row["latest_at"])
	}
	modeLabel := "最长未更新秒数"
	latestLabel := "表内最新时间"
	if spec.Mode == "count" {
		modeLabel = "窗口内最少新增条数"
		latestLabel = "窗口内最新时间"
	}
	stateLabel := map[string]string{"normal": "正常", "stale": "数据超时", "empty_or_missing_timestamps": "表为空或时间字段均为空", "future_timestamp": "时间字段晚于数据库当前时间", "insufficient": "窗口内数据不足"}[state]
	canonical := struct {
		Group      int64             `json:"group"`
		Datasource int64             `json:"datasource"`
		Name       string            `json:"name"`
		Spec       freshnessSpec     `json:"spec"`
		Severity   int               `json:"severity"`
		Notify     string            `json:"notify"`
		Schedule   freshnessSchedule `json:"schedule"`
	}{group, id, name, spec, severity, notification, schedule}
	scheduleJSON, _ := json.Marshal(schedule)
	hash := updateBaselineHash(canonical)
	if !getArgBool(args, "confirmed") && getArgString(args, "proposal_id") == "" {
		prompt := fmt.Sprintf("即将创建数据更新监控，尚未生效：\n\n- 规则：%s\n- 数据源：%s (%s, ID %d)\n- 业务组：%s (ID %d)\n- 表：%s%s%s\n- 时间字段：%s\n- 监控条件：%s；阈值：%d；统计窗口：%d 秒\n- 检查间隔：%d 秒；告警级别：%d\n- 生效时段（告警通知过滤，时区为空时采用服务端时区）：%s\n- 告警条件需持续一个检查间隔\n- 通知规则 ID：%s（空表示未绑定通知）\n- 当前试运行：%s，数值 %v；%s：%s\n- 查询：`%s`\n- 判断：`%s`\n\n数据库异常时试运行会失败；此规则本身不能替代数据库连接异常告警。回复「确认」创建，或回复「取消」。", name, ds.Name, ds.PluginType, id, bg.Name, group, spec.Database, func() string {
			if spec.Type == "pgsql" {
				return "." + spec.Schema
			}
			return ""
		}(), "."+spec.Table, spec.TimeColumn, modeLabel, spec.Threshold, spec.WindowSeconds, spec.Interval, severity, string(scheduleJSON), notification, stateLabel, value, latestLabel, latest, sql, expression)
		replay := map[string]interface{}{"group_id": group, "datasource_id": id, "name": name, "database": spec.Database, "schema": spec.Schema, "table": spec.Table, "time_column": spec.TimeColumn, "mode": spec.Mode, "threshold": spec.Threshold, "window_seconds": spec.WindowSeconds, "eval_interval": spec.Interval, "severity": severity, "notify_rule_ids": notification, "schedule_json": string(scheduleJSON)}
		return proposeUpdate(ctx, deps, params, &updateProposal{Kind: "data_freshness", TargetID: id, BaselineHash: hash}, prompt, replay)
	}
	if _, err := confirmUpdateGate(ctx, deps, params, "create_data_freshness_rule", "data_freshness", id, getArgString(args, "proposal_id"), getArgBool(args, "confirmed"), hash); err != nil {
		return "", err
	}
	keys := "value"
	config := map[string]interface{}{"queries": []interface{}{map[string]interface{}{"ref": "A", "sql": sql, "keys": map[string]string{"valueKey": keys, "labelKey": ""}, "interval": spec.Interval}}, "triggers": []interface{}{map[string]interface{}{"mode": 1, "exp": expression, "severity": severity, "recover_config": map[string]int{"judge_type": 1}}}}
	raw, _ := json.Marshal(config)
	note := "数据更新监控；数据库查询失败需单独配置连接告警。"
	if spec.Mode == "freshness" {
		note = "数据更新监控；表为空、时间字段为空或未来时间与数据过期统一触发，数据库查询失败需单独配置连接告警。"
	}
	result, err := createAlertRule(ctx, deps, map[string]interface{}{"group_id": float64(group), "name": name, "cate": ds.PluginType, "datasource_id": float64(id), "rule_config_json": string(raw), "severity": float64(severity), "eval_interval": float64(spec.Interval), "for_duration": float64(spec.Interval * 2), "notify_rule_ids": notification, "note": note, "effective_schedule_json": string(scheduleJSON), "append_tags": "monitor_type=data_freshness monitor_mode=" + spec.Mode}, params)
	if err != nil {
		return "", err
	}
	var created map[string]interface{}
	if err := json.Unmarshal([]byte(result), &created); err != nil {
		return "", err
	}
	created["applied"] = true
	created["changes"] = []string{fmt.Sprintf("规则 ID：%v；可在规则管理中按标签 monitor_type=data_freshness 查找", created["id"])}
	response, err := json.Marshal(created)
	return string(response), err
}
