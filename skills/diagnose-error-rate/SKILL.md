---
name: diagnose-error-rate
description: Use when diagnosing an elevated service error rate across metrics, exceptions, traces, logs, and dependencies.
metadata:
  last9-prompt: diagnose-error-rate
  last9-toolsets: "traces metrics logs"
---
Workflow: diagnose an elevated error rate in {{.service}}{{if .env}} (env "{{.env}}"){{end}} over {{.time}}.

Steps:
0. Call get_service_profile(service_name={{.service}}). Use the result for all routing below — do not re-derive telemetry shape via PromQL or attribute probing.
1. {{if not .env}}Pick env from profile.deployment.envs; if multiple or empty, call get_service_environments for {{.service}} and pick the affected one — then call {{else}}Call {{end}}get_service_performance_details (service_name={{.service}}{{if .env}}, env={{.env}}{{end}}) over {{.time}} to confirm the error-rate rise and find the failing operation.
2. Call get_change_events (service_name={{.service}}) over {{.time}}; if a change precedes the errors, call analyze_change_impact with that event as change_event: `no significant change` rules the change out, so move on; `possible change` and `insufficient data` do not, so keep the change a suspect.
3. Call get_exceptions for {{.service}} to identify the dominant aggregate exception type. Its rows are not trace samples and do not provide exact exception time bounds.
4. If telemetry.traces != "absent", call get_service_traces for representative failing traces of that operation; otherwise skip trace tools.
5. If telemetry.logs != "absent", {{template "logNovelty" .}}
   Then, only if `get_log_patterns` did not already identify the dominant error, AGGREGATE FIRST: call get_logs with a count pipeline using profile.signal_shape — use signal_shape.level_field when the profile reports one; when it does not, discover the field with get_log_attributes_for_pipeline instead of guessing a name (never SeverityText when severity_set is none or partial); if log_format is "json", add parse stage per signal_shape.parse_hint; gate on ERROR/FATAL using the level field; aggregate $count grouped by logger — all before reading any raw lines. When telemetry.logs == "absent", skip log tools.
6. Call get_service_dependency_graph to check whether the errors originate from a downstream dependency.

Unless telemetry.logs == "absent", do not write the report until both step 5 log-pattern calls have returned.
Report the dominant error, whether it is local or downstream, the log or trace signal that explains it, and whether the logs show new or changed templates. Map {{.time}} to each tool's own time window.
