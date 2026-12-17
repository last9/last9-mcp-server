---
name: author-alert
description: Use when authoring or refining a Last9 alert rule, including alerts based on dashboard panels.
metadata:
  last9-prompt: author-alert
  last9-toolsets: "all"
---
Workflow: author a Last9 alert rule for: <goal> (alert group "<alert_group>").

Before starting, confirm this session exposes the tools needed for this workflow: `get_alert_groups`, `get_entity_kpis`, `prometheus_range_query`, `recommend_alert_config`, `validate_alert_expression`, `create_alert`, `get_entity_alert_rules` and `patch_alert`. `create_alert_group` is needed only when no suitable group exists; `create_kpi` is needed only if no suitable KPI exists; `get_dashboard` is also needed when `dashboard_id` is provided. If a required tool is unavailable, tell the user which toolset or permission is needed and stop without attempting that call.

Read last9://reference/alerting first for the expression grammar, the static vs adaptive fields, units and rule templates. Each gate below is mandatory; do not skip one to save a call.

Scope: this workflow authors rules on alert-group KPIs, including custom dashboard panels. An alert on a Discover chart (service or exceptions page) is not authored here: use describe_alert_chart, then create_alert_from_chart with one of its signal_key values; if this session does not expose them, tell the user and stop. Never rebuild a Discover chart's query with create_kpi or create_alert, even when the user supplies a custom query; those tools refuse it. If no signal fits, tell the user the chart alert supports only its catalog signals.

Steps:
1. Find the alert group: call get_alert_groups(alert_group_name="<alert_group>") and take the matching group's id as entity_id. If no suitable group exists and the user wants a new one, confirm its name and optional data_source_id, call create_alert_group once, and keep the returned id as entity_id.
2. Alert from a dashboard panel: call get_dashboard(id="<dashboard_id>"), pick the panel "<panel>", take its PromQL expr and resolve any dashboard variables ($service, $env, ...) to concrete values. Then call get_entity_kpis(entity_id) and reuse a KPI with the same query; only if none exists, call create_kpi once with that PromQL and the panel's unit, and keep the returned id. Never invent a KPI id.
3. Ground the threshold in real data: call prometheus_range_query on each KPI's query over a representative window (at least the last 24h) and note typical and peak values in the KPI's unit. The threshold compares against the raw query value; the unit converts nothing.
4. Call recommend_alert_config(signal, objective) for the design checklist, and choose a static or adaptive rule.
5. Call validate_alert_expression(entity_id, expression=<inner metric expression, never the adaptive_std_cmp wrapper>, indicators_used={KPI name: KPI id}); key each indicator by its KPI's exact name, as create_alert requires the same names in expression_args. If it returns valid:false, fix the cause and call it again. Do not continue until it returns {"valid":true}. If a multi-indicator expression returns "data source client not in context", do not retry; run the expression with each indicator replaced by its KPI's query through prometheus_range_query over the last hour, and continue once it returns at least one series.
6. Call create_alert once with entity_id and the full alert_rule. It saves a disabled draft; keep the returned rule id. To change the rule afterwards use update_alert (keep the replacement id it returns) or patch_alert on that id; never call create_alert again for this rule.
7. Read it back: call get_entity_alert_rules(entity_id) and confirm the saved expression, condition, alert_condition, eval_window and indicators match what you intended. Fix any difference with update_alert.
8. Show the user the draft: rule id, expression, threshold with its unit, and evaluation window. Call patch_alert(entity_id, id, is_disabled=false) only after the user explicitly confirms; otherwise stop and report the draft id.

Do not call mute_alert_group, and do not change notification channels, in this workflow.

Additional rendered branches:
Workflow: author a Last9 alert rule for: <goal>.
1. Find the alert group: call get_alert_groups and pick the group that owns this signal as entity_id; if more than one fits, ask the user. If no suitable group exists and the user wants a new one, confirm its name and optional data_source_id, call create_alert_group once, and keep the returned id as entity_id.
2. Call get_entity_kpis(entity_id) and pick the KPI(s) whose query measures the goal. Only if none fits, check the query you need returns data with prometheus_range_query, then call create_kpi once and keep the returned id. Never invent a KPI id.
2. Alert from a dashboard panel: call get_dashboard(id="<dashboard_id>"), pick the panel, take its PromQL expr and resolve any dashboard variables ($service, $env, ...) to concrete values. Then call get_entity_kpis(entity_id) and reuse a KPI with the same query; only if none exists, call create_kpi once with that PromQL and the panel's unit, and keep the returned id. Never invent a KPI id.
