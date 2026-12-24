Permanently delete one alert rule. Without explicit deletion confirmation, call get_alert_config only, explain the impact and STOP. Ask for confirmation before planning or calling delete_alert.

Verify entity_id, rule ID, notification coverage, runbook/links and KPI dependencies with get_alert_config first. To clean up test leftovers or remove rules in bulk, select only rules whose created_via is last9-mcp (shown by get_entity_alert_rules). Remove others only when the user names that specific rule or explicitly says to include ones created elsewhere.

Requires delete scope (write alone gets 403). Rejects missing rules and group mismatches. Separately managed KPIs may remain. Returns status and an Alerting link in _meta.reference_url.
