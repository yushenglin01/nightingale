# MySQL and PostgreSQL data update monitoring

The assistant can propose freshness and recent-row-count rules backed by the existing SQL alert engine. Configure an accessible MySQL or PostgreSQL datasource and a notification rule first. Example request: “Create a crawler data update alert for database crawler, table articles, timestamp created_at; alert if older than 30 minutes, evaluate every 5 minutes.” The assistant should discover the datasource, schema and column rather than inventing them. Confirm whether the timestamp means ingestion or publication time.

`create_data_freshness_rule` performs a bounded read-only preview, displays the query, current result, threshold, notification target, and effective time window, and requests confirmation. It checks user/business-group/datasource permissions again on replay and creates the standard SQL alert rule only after confirmation. Rules carry `monitor_type=data_freshness` and `monitor_mode` tags and can be edited in the existing alert-rule interface.

- `freshness`: `MAX(timestamp)` age in seconds. No non-null timestamp or a timestamp in the future also fires; these conditions currently share the same alert rather than separate status cards.
- `count`: number of records with timestamps between now minus the requested window and now. The alert fires when count is below the chosen minimum.
- `schedule_json` specifies a timezone and weekly windows. It controls alert notification effectiveness, not whether database queries are performed. Overnight windows are split across weekdays. Trading calendars and holidays are not built in.
- An empty notification-rule list creates a rule without a notification destination. Database connection or SQL failures are surfaced as evaluation errors; they do not become a “stale data” event. Set up independent datasource availability monitoring.
- Use a read-only database account scoped to the intended tables. Index the timestamp column, particularly for frequent checks or large datasets. Verify the database timezone and the meaning of the column before enabling an alert. The current PostgreSQL datasource sets the session timezone to Asia/Shanghai; timestamps without timezone must use the same convention. PostgreSQL identifiers are limited to simple database/schema/table names supported by the datasource's existing SQL rewriter.
- Each generated rule requires the condition to persist for one evaluation interval between observations before firing; its configured duration is two intervals because the engine counts the first observation as one interval. Review the settings and test delivery in the alert-rule interface after creation.

## Verification

Run `go test ./aiagent/chat ./aiagent/tools ./alert/eval`. The optional `TestDataFreshnessRealDatasource` requires isolated fixture databases and the test-only addresses in `FRESHNESS_MYSQL_ADDR` and `FRESHNESS_PG_ADDR`; see the test for fixture details. Production databases must not be used for that test.
