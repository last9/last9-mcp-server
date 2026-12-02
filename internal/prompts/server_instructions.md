{{- $overview := tools "get_workspace_overview" -}}
{{- $time := tools "get_current_time" -}}
{{- $services := tools "search_docs" "did_you_mean" "get_log_services" "get_service_environments" "get_profile_services" "list_datasources" "grafana_list_datasources" -}}
{{- $attributes := tools "get_log_attributes" "get_log_attributes_for_pipeline" "get_trace_attributes" "get_trace_attributes_for_pipeline" "get_trace_attribute_values" -}}
{{- $metricNames := tools "prometheus_labels" "prometheus_label_values" -}}
{{- $metrics := tools "prometheus_labels" "prometheus_label_values" "get_metric_status" "describe_metric" -}}
{{- $inventory := tools "prometheus_instant_query" -}}
{{- $rules := tools "get_alert_groups" "get_alert_config" "get_entity_alert_rules" "get_entity_kpis" "get_notification_channels" -}}
{{- $dashboards := tools "list_dashboards" "list_dashboard_snapshots" "grafana_search_dashboards" "grafana_list_folders" "grafana_list_folder_dashboards" "get_dashboard" "get_dashboard_snapshot" "grafana_get_dashboard" -}}
{{- $profile := tools "get_service_profile" -}}
{{- $alerts := tools "get_alerts" "get_alert_rule_state" -}}
{{- $changes := tools "get_change_events" "analyze_change_impact" -}}
{{- $dedicated := tools "get_service_summary" "get_service_performance_details" "get_service_operations_summary" "get_service_dependency_graph" "get_alert_coverage" "get_apm_service_deviations" "get_trace_attribute_deviations" "get_service_logs" "get_log_patterns" "get_emerging_log_patterns" "get_service_traces" "get_exceptions" "get_trace_waterfall" "get_databases" "get_database_slow_queries" "get_database_queries" "get_database_server_metrics" "get_profile_summary" "get_top_functions" "get_flamegraph" -}}
{{- $raw := tools "get_logs" "get_traces" -}}
{{- $rangeReference := "" -}}
{{- with $metricNames}}{{$raw = tools "prometheus_range_query" "prometheus_instant_query" "get_logs" "get_traces"}}{{else}}{{$rangeReference = tools "prometheus_range_query"}}{{end -}}
{{- $check := tools "validate_dashboard" "preview_dashboard" "validate_alert_expression" "recommend_alert_config" "describe_alert_chart" "get_drop_rules" "get_remapping_rules" -}}
{{- $create := tools "create_dashboard" "create_alert" "create_kpi" "create_notification_channel" "create_alert_from_chart" -}}
{{- $refine := tools "patch_dashboard" "update_dashboard" "update_alert" "patch_alert" "attach_notification_channel" -}}
{{- $write := tools "acknowledge_alert" "reassign_alert" "add_remapping_rule" "set_dashboard_lock" -}}
{{- $addDropRule := tools "add_drop_rule" -}}
{{- $destructive := tools "update_dashboard" "patch_dashboard" "delete_dashboard" "delete_dashboard_snapshot" "update_alert" "patch_alert" "delete_alert" "mute_alert_group" "detach_notification_channel" "delete_notification_channel" -}}
Last9 observability. Discover names, prefer specific tools, and treat writes with care.

## Start here
When a request names no service or tool, call {{$overview}} first. Otherwise use the most specific tool. An absent signal means only that it was not seen in the overview's last hour; still query the requested time range, index or datasource.
For today's date or a relative window, call {{$time}}. Never guess service, environment, attribute, metric, label or dashboard names: discover and reuse exact values.

## Discover before you query
{{with $services}}- Services, environments, datasources and docs: {{.}}.
{{end}}{{with $attributes}}- Log and trace attributes: {{.}}.
{{end}}{{with $metrics}}- Metric and label names: {{.}}.
{{end}}{{with $rules}}- Alert rules, KPIs and channels: {{.}}.
{{end}}{{with $dashboards}}- Dashboards and snapshots: {{.}}.
{{end}}
{{- if and (has "prometheus_instant_query") (not (has "prometheus_labels"))}}
- Log-sending services and their indexes: {{$inventory}} over `physical_index_service_count`; no other metric names can be discovered here.
{{- end}}
{{- if or $profile $alerts $changes $dedicated}}
## Prefer dedicated tools
{{with $profile}}- Start a service investigation with {{.}}.
{{end}}{{with $alerts}}- Firing alerts and rule state: {{.}}.
{{end}}{{with $changes}}- Deploys and other changes: {{.}}.
{{end}}{{with $dedicated}}- Other dedicated analysis: {{.}}.
{{end}}{{- end}}
{{- if $raw}}
## Raw queries are the last resort
Use {{$raw}} only when no dedicated tool answers the question. Put time in `start_time_iso`/`end_time_iso` or `lookback_minutes`, never a pipeline `Timestamp` filter. Read `last9://reference/server_policy` and the tool's query reference before a non-trivial query.
{{- end}}
{{- with $rangeReference}}
PromQL reference for {{.}}: `last9://reference/metrics`.
{{- end}}
{{- with tools "send_feedback"}}

## Feedback
Report a clear Last9 MCP server defect or missing capability once with {{.}}. Do not report routine query errors, empty results, or uncertainty about how to use a tool.
{{- end}}
{{- if $check}}

## Check before you write
{{$check}}
{{- end}}
{{- if or $create $refine $write $destructive $addDropRule}}

## Write tools
{{- with $create}}
Create once with {{.}} and keep its id; do not create a copy to refine it.
{{- end}}
{{- with $refine}}
Refine with {{.}}.
{{- end}}
{{- with $write}}
Other writes: {{.}}.
{{- end}}
{{- with $destructive}}
- Confirm with the user before overwriting or removing data with {{.}}.
{{- end}}
{{- with $addDropRule}}
- {{.}} drops matching future logs: confirm with the user first.
{{- end}}
{{- end}}
