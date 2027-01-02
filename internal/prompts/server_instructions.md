{{- $overview := tools "get_workspace_overview" -}}
{{- $time := tools "get_current_time" -}}
{{- $docs := tools "search_docs" -}}
{{- $resourceLinks := tools "get_resource_link" -}}
{{- $services := tools "did_you_mean" "get_log_services" "get_service_environments" "get_profile_services" "list_datasources" "grafana_list_datasources" -}}
{{- $attributes := tools "get_log_attributes" "get_log_attributes_for_pipeline" "get_trace_attributes" "get_trace_attributes_for_pipeline" "get_trace_attribute_values" -}}
{{- $metricNames := tools "prometheus_labels" "prometheus_label_values" -}}
{{- $metricLookups := tools "prometheus_labels" "prometheus_label_values" "get_metric_status" "describe_metric" -}}
{{- $alertRules := tools "get_alert_groups" "get_alert_config" "get_entity_alert_rules" "get_entity_kpis" "get_notification_channels" -}}
{{- $dashboards := tools "list_dashboards" "list_dashboard_snapshots" "grafana_search_dashboards" "grafana_list_folders" "grafana_list_folder_dashboards" -}}
{{- $dashboardReads := tools "get_dashboard" "get_dashboard_snapshot" "grafana_get_dashboard" -}}
{{- $loops := tools "get_loops_status" "list_loop_templates" "list_loops" "list_loop_runbooks" "get_loop" "get_loop_run" -}}
{{- $serviceProfile := tools "get_service_profile" -}}
{{- $health := tools "get_service_summary" "get_service_performance_details" "get_service_operations_summary" "get_service_dependency_graph" -}}
{{- $alerts := tools "get_alerts" "get_alert_rule_state" -}}
{{- $alertEvidence := tools "get_alert_evidence" -}}
{{- $coverage := tools "get_alert_coverage" -}}
{{- $changes := tools "get_change_events" "analyze_change_impact" -}}
{{- $deviations := tools "get_apm_service_deviations" "get_trace_attribute_deviations" -}}
{{- $scoped := tools "get_service_logs" "get_related_logs" "get_log_patterns" "get_emerging_log_patterns" "get_service_traces" "get_exceptions" "get_trace_waterfall" -}}
{{- $databases := tools "get_databases" "get_database_slow_queries" "get_database_queries" "get_database_server_metrics" -}}
{{- $profiles := tools "get_profile_summary" "get_top_functions" "get_flamegraph" -}}
{{- $rum := tools "list_rum_applications" "get_rum_summary" "get_rum_vitals_breakdown" "get_rum_errors" "search_rum_sessions" "get_rum_session" "get_rum_network" "get_rum_setup" -}}
{{- $probes := tools "list_dynamic_probes" "get_dynamic_probe" -}}
{{- $raw := tools "get_logs" "get_traces" -}}
{{- $logInventory := "" -}}
{{- with $metricNames}}{{$raw = tools "prometheus_range_query" "prometheus_instant_query" "get_logs" "get_traces"}}{{else}}{{$logInventory = tools "prometheus_instant_query"}}{{end -}}
{{- $create := tools "create_dashboard" "create_alert" "create_kpi" "create_notification_channel" "create_alert_from_chart" "create_alert_group" "create_dynamic_probe" -}}
{{- $validate := tools "validate_dashboard" "preview_dashboard" -}}
{{- $alertValidate := tools "validate_alert_expression" -}}
{{- $alertDesign := tools "recommend_alert_config" "describe_alert_chart" -}}
{{- $dropRules := tools "get_drop_rules" -}}
{{- $remappingRules := tools "get_remapping_rules" -}}
{{- $refine := tools "patch_dashboard" "update_dashboard" "update_alert" "patch_alert" "attach_notification_channel" -}}
{{- $claim := tools "acknowledge_alert" "reassign_alert" -}}
{{- $addDropRule := tools "add_drop_rule" -}}
{{- $addRemappingRule := tools "add_remapping_rule" -}}
{{- $destructive := tools "update_dashboard" "patch_dashboard" "delete_dashboard" "delete_dashboard_snapshot" "update_alert" "patch_alert" "delete_alert" "mute_alert_group" "detach_notification_channel" "delete_notification_channel" "delete_dynamic_probe" -}}
{{- $loopCreate := tools "create_loop" "create_alert_investigation_loop" "create_dashboard_report_loop" "create_alert_health_loop" -}}
{{- $updateLoop := tools "update_loop" -}}
{{- $runLoop := tools "run_loop" "run_loop_runbook" -}}
{{- $previewLoop := tools "preview_loop" -}}
{{- $loopLifecycle := tools "set_loop_lifecycle" -}}
{{- $deleteLoop := tools "delete_loop" -}}
Last9 observability for the caller's organization. Discover names first, answer with the most specific tool, and treat writes with care.
{{- if or $overview $time}}

## Start here
{{- with $overview}}
When a request names no service or tool, call {{.}} first: it returns environments, signals seen in the last hour, service and alert-group counts, firing alerts and the current time. Otherwise go straight to the most specific tool. A signal it reports absent was only not observed in that hour: still query it for the user's requested time range, index or datasource.
{{- end}}
{{- with $time}}
For today's date or dated bounds ("since 9am IST"), call {{.}}.
{{- end}}
{{- end}}
{{- if or $docs $resourceLinks $services $attributes $metricNames $metricLookups $logInventory $alertRules $dashboards $dashboardReads $loops}}

## Discover before you query
Never guess service, environment, attribute, metric or label names, or dashboard ids; look them up and reuse the exact values.
{{- if has "list_datasources"}}
If the user names the exact datasource, pass it without listing datasources.
{{- end}}
{{- with $docs}}
- Last9 documentation: {{.}}.
{{- end}}
{{- with $services}}
- Services, environments and datasources: {{.}}.
{{- end}}
{{- with $attributes}}
- Log and trace attributes: {{.}}.
{{- end}}
{{- with $metricLookups}}
- Metric and label names: {{.}}.
{{- end}}
{{- with $logInventory}}
- Log-sending services and their indexes: {{.}} over `physical_index_service_count`; no other metric names can be discovered here.
{{- end}}
{{- with $alertRules}}
- Alert groups, rules, their KPIs and notification channels: {{.}}.
{{- end}}
{{- with $dashboards}}
- Dashboards, snapshots and Grafana folders: {{.}}{{with $dashboardReads}}; open one by id with {{.}}{{end}}.
{{- else}}{{with $dashboardReads}}
- Open a dashboard by id with {{.}}.
{{- end}}{{end}}
{{- with $loops}}
- Loops enablement, templates and existing loops: {{.}}. Prefer a template over a blank graph; create stays draft/simulated/disabled until a later lifecycle tool.
{{- end}}
{{- with $resourceLinks}}
- Resource links: {{.}}.
{{- end}}
{{- end}}
{{- if or $serviceProfile $health $alerts $alertEvidence $coverage $changes $deviations $scoped $databases $profiles $rum $probes}}

## Prefer dedicated tools
They return computed answers with the right scoping; reach for them before writing a query.
{{- with $serviceProfile}}
- Start a service investigation with {{.}}.
{{- end}}
{{- with $health}}
- Service health and performance: {{.}}.
{{- end}}
{{- with $alerts}}
- Firing alerts and rule state: {{.}}.
{{- end}}
{{- with $alertEvidence}}
- Alert evidence attribution: {{.}}.
{{- end}}
{{- with $changes}}
- Deploys and other changes: {{.}}.
{{- end}}
{{- with $deviations}}
- What deviates from baseline: {{.}}.
{{- end}}
{{- with $scoped}}
- One service's logs, traces and errors: {{.}}.
{{- end}}
{{- with $databases}}
- Databases: {{.}}.
{{- end}}
{{- with $profiles}}
- Profiles: {{.}}.
{{- end}}
{{- with $rum}}
- Frontend apps (RUM): {{.}}. RUM apps are not APM services; list them first.
{{- end}}
{{- with $probes}}
- Dynamic probes and captures: {{.}}.
{{- end}}
{{- with $coverage}}
- Alert coverage gaps: {{.}}.
{{- end}}
{{- if and (hidden "get_service_profile") (hidden "get_service_performance_details")}}
- For a latency spike, use one script for {{tools "get_service_profile" "get_service_performance_details"}}. Read the profile with `service_name`, then performance for the requested service, environment and window. Return the requested percentile from `response_times` and any partial errors before investigating causes.
{{- end}}
{{- if hidden "get_apm_service_deviations"}}
- For recovery or equal windows, start with {{tools "get_apm_service_deviations"}} alone. Preserve `service_name` and `env` when given. For a relative window use `lookback_minutes`. Return the outcome, windows, evidence and limitations. Stop on `stable`.
{{- end}}
{{- if and (hidden "get_service_profile") (has "get_service_performance_details")}}
- For p99 or halves of one window, first use {{tools "get_service_profile"}} with `service_name` only, then {{tools "get_service_performance_details"}} with `service_name`, `env` if given and the full window. For relative time use `lookback_minutes`. Read the percentile from `response_times`. A change alone cannot establish cause.
{{- end}}
{{- if hidden "get_apm_service_deviations"}}
- For p95 across two windows or recovery, use {{tools "get_apm_service_deviations"}}. Set `lookback_minutes` to the length of one window. The server adds the preceding window automatically.
{{- end}}
{{- if and (hidden "get_change_events") (hidden "analyze_change_impact")}}
- For deployment impact by time, use one script for {{tools "get_change_events" "analyze_change_impact"}}. Match `change_events` by Unix seconds in `values[].timestamp`. Pass the matching row unchanged as `change_event`. Return the verdict, regressions and notes.
  For the matched deployment row, pass `{change_event: row}` to the impact tool. Never include `service` or `timestamp` alongside `change_event`.
{{- else if and (hidden "get_change_events") (has "analyze_change_impact")}}
- For a deployment time without a service, first use {{tools "get_change_events"}} to match the event by Unix seconds, then call {{tools "analyze_change_impact"}} directly with only `change_event` set to the matched row.
{{- end}}
{{- end}}
{{- with $raw}}

## Raw queries are the last resort
Use {{.}} only when no dedicated tool answers the question, and build each query from discovered names.
{{- if or (has "get_logs") (has "get_traces")}}
Put the time window in `start_time_iso`/`end_time_iso` (or `lookback_minutes`), never as `Timestamp` filters in the pipeline.
{{- end}}
{{- with tools "get_logs"}}
When `get_exceptions` returns client-side exception symptoms and the service logs a level in JSON Body because SeverityText is empty, use {{.}}: parse the level, filter ERROR/FATAL/CRITICAL, then aggregate before reading bounded lines{{with tools "get_service_logs"}}. Do not use {{.}} for this investigation; it cannot aggregate parsed fields{{end}}.
{{- end}}
{{- end}}
{{- if or (has "get_logs") (has "get_traces") (has "get_service_logs") (has "prometheus_range_query") (has "get_service_profile")}}

## Reference manuals
Read these resources before writing a non-trivial query{{if has "get_logs"}}. After a parse stage, reference extracted fields as attributes['name'], never as a bare name{{end}}:
{{- if has "get_logs"}}
- `get_logs` pipelines: `last9://reference/logjson`
{{- end}}
{{- if has "get_traces"}}
- `get_traces` pipelines: `last9://reference/tracejson`
{{- end}}
{{- if has "get_service_logs"}}
- `get_service_logs` filters: `last9://reference/service_logs`
{{- end}}
{{- if has "prometheus_range_query"}}
- `prometheus_range_query` PromQL: `last9://reference/metrics`
{{- end}}
{{- if has "get_service_profile"}}
- Service investigations: `last9://reference/investigation`
{{- end}}
{{- end}}
{{- with tools "send_feedback"}}

## Feedback
Report a clear Last9 MCP server defect or missing capability once with {{.}}, then continue the task.
{{- end}}
{{- with tools "search_ai_knowledge"}}

## Organization knowledge
Search organization-provided AI knowledge with {{.}} when the user asks about their own runbooks, conventions, or uploaded material.
{{- end}}
{{- if or $validate $alertValidate $alertDesign $dropRules $remappingRules}}

## Check before you write
{{- with $validate}}
- Dry-run a dashboard with {{.}} before saving it.
{{- end}}
{{- with $alertDesign}}
- Design an alert rule with {{.}} before creating it.
{{- end}}
{{- with $alertValidate}}
- Dry-run an alert expression with {{.}} before creating or updating a rule.
{{- end}}
{{- with $dropRules}}
- List existing drop rules with {{.}} before adding one.
{{- end}}
{{- with $remappingRules}}
- List existing remapping rules of the same type with {{.}} before adding one.
{{- end}}
{{- end}}
{{- if or $create $refine $claim $destructive $addDropRule $addRemappingRule $loopCreate $updateLoop $runLoop $previewLoop $loopLifecycle $deleteLoop}}

## Write tools
{{- with $create}}
- Create once with {{.}} and keep the returned id; never create a second copy to change the first.
{{- end}}
{{- with tools "create_alert" "create_alert_from_chart"}}
- Alert rules from {{.}} are created disabled{{with tools "patch_alert"}}; enable them with {{.}} after validating{{end}}.
{{- end}}
{{- if or $loopCreate $updateLoop}}
- Loops: {{with $loopCreate}}create with {{.}}{{end}}{{if and $loopCreate $updateLoop}}; {{end}}{{with $updateLoop}}change with {{.}}{{end}}.
{{- end}}
{{- with $previewLoop}}
- Preview a starter template or unsaved loop graph with {{.}} before creating it; nothing is saved.
{{- end}}
{{- if or $runLoop $loopLifecycle $deleteLoop}}
- {{with $runLoop}}Dry-run a loop with {{.}}.{{end}}{{if and $runLoop (or $loopLifecycle $deleteLoop)}} {{end}}{{if or $loopLifecycle $deleteLoop}}Before {{with $loopLifecycle}}{{.}} makes {{if $runLoop}}it{{else}}a loop{{end}} live{{end}}{{if and $loopLifecycle $deleteLoop}} or {{end}}{{with $deleteLoop}}{{.}} removes {{if or $runLoop $loopLifecycle}}it{{else}}a loop{{end}}{{end}}, ask the user and wait for a yes; the request itself is not a yes.{{end}}
{{- end}}
{{- with tools "create_alert_from_chart"}}
- An alert on a Discover chart uses {{.}} with a catalog signal_key{{with tools "create_alert" "create_kpi"}}; never {{.}} even if the user pastes PromQL{{end}}.
{{- end}}
{{- with $refine}}
- Refine an existing object with {{.}}.
{{- end}}
{{- with tools "patch_dashboard"}}
- Add, edit, remove or move individual dashboard panels with {{.}}{{with tools "update_dashboard"}}; use {{.}} only to restructure most of a dashboard{{end}}.
{{- end}}
{{- with $claim}}
- Claim, release or hand off an alert with {{.}}; these change ownership, not data.
{{- end}}
{{- with $destructive}}
- Confirm with the user before overwriting or removing data with {{.}}.
{{- end}}
{{- with $addDropRule}}
- {{.}} drops matching future logs: confirm with the user first.
{{- end}}
{{- with tools "set_dashboard_lock"}}
- Lock or unlock a dashboard with {{.}} only when the user explicitly asks; an edit refused with `dashboard is locked` names the author who can unlock it.
{{- end}}
{{- with $addRemappingRule}}
- {{.}} rewrites attributes on future logs or traces: confirm with the user first.
{{- end}}
{{- end}}
