---
name: on-call-runbook
description: Use for symptom-routed on-call triage of latency, errors, databases, or fleet-wide incidents.
metadata:
  last9-prompt: on-call-runbook
  last9-toolsets: "alerts investigate"
---
Workflow: on-call triage for symptom "{{.symptom}}"{{if .service}} on {{.service}}{{end}}{{if .env}} (env "{{.env}}"){{end}} over {{.time}}.

{{if not .service}}No service given, so start with fleet triage: call get_alerts to find firing alerts, then get_service_summary as a volume leaderboard (unless sort_by names an error class) to identify high-traffic services, and scope the branch below to the worst offender. Once the target service is identified, call get_service_profile(service_name=<service>) before symptom routing.
{{else}}Call get_service_profile(service_name={{.service}}) before symptom routing. Use the result for all routing below — do not re-derive telemetry shape via PromQL or attribute probing.{{if not .env}} Pick a single env from profile.deployment.envs; if multiple or empty, call get_service_environments and pick the one affected — investigate that env only.{{end}}
{{end}}Route by symptom (honor profile.telemetry — skip trace/log tools when absent):
{{if eq .symptom "latency"}}Latency: get_service_performance_details, then get_change_events (service_name={{.service}}) over {{.time}}; if a change precedes the slowdown, call analyze_change_impact with that event as change_event (`no significant change` rules the change out, so move on; `insufficient data` does not, so keep the change a suspect), then get_apm_service_deviations, then get_service_traces only if telemetry.traces != "absent", then get_service_dependency_graph. Decide whether the slowness is local or downstream.
{{else if eq .symptom "errors"}}Errors: get_service_performance_details, then get_change_events (service_name={{.service}}) over {{.time}}; if a change precedes the errors, call analyze_change_impact with that event as change_event (`no significant change` rules the change out, so move on; `insufficient data` does not, so keep the change a suspect), then get_exceptions, then get_service_traces only if telemetry.traces != "absent". {{template "errorLogTemplates" .}} For HTTP 5xx/4xx log search use get_service_logs (http_status_class or http_status_code)—do not write logjson. For severity-less logger counts, aggregate get_logs only if telemetry.logs != "absent" (count by logger; use signal_shape.level_field when the profile reports one, else discover it with get_log_attributes_for_pipeline instead of guessing a name (never SeverityText when severity_set is none or partial); gate on ERROR/FATAL) before reading raw lines.
{{else if eq .symptom "database"}}Database: get_database_slow_queries, then get_database_server_metrics. Separate query-shape problems from server-resource pressure.
{{else}}Unknown symptom: call get_alerts first to see what is actually firing, then follow the matching branch above (latency, errors, or database). If it matches latency or database, do not call the log-pattern tools. If it matches errors: {{template "errorLogTemplates" .}}
{{end}}
Report the single most likely root cause and the one signal that supports it. Map {{.time}} to each tool's own time window.
{{- define "errorLogTemplates"}}Before the first log search (only when telemetry.logs != "absent"), {{template "logNovelty" .}} Before reading raw lines, call get_log_patterns, with the same severity_filters and body_filters rules, for the window's dominant templates.{{end}}
