---
name: on-call-runbook
description: Use for symptom-routed on-call triage of latency, errors, databases, or fleet-wide incidents.
metadata:
  last9-prompt: on-call-runbook
  last9-toolsets: "all"
---
Workflow: on-call triage for symptom "<symptom>" on <service> (env "<env>") over <time>.

Call get_service_profile(service_name=<service>) before symptom routing. Use the result for all routing below — do not re-derive telemetry shape via PromQL or attribute probing.
Route by symptom (honor profile.telemetry — skip trace/log tools when absent):
Unknown symptom: call get_alerts first to see what is actually firing, then follow the matching branch above (latency, errors, or database). If it matches latency or database, do not call the log-pattern tools. If it matches errors: Only when telemetry.logs != "absent", ALWAYS make both calls below over <time>, in order, before any get_logs or get_service_logs call — never skip them even when exceptions, traces, or metrics already explain the errors.
   - Check profile.signal_shape.severity_set first. When severity_set is none or partial, FILTER is body_filters=["error", "exception", "fatal"] and NEVER pass severity_filters (severity lives in the body, so severity_filters drops every error line). When severity_set is "all", FILTER is severity_filters=["error", "fatal", "critical"] and NEVER pass body_filters. If severity_set is none or partial and the service's error lines carry none of the body words, omit body_filters, raise top_n (maximum 100) and sample_size (maximum 5000).
   - Call 1: get_emerging_log_patterns(service_name=<service>, env=<env>, FILTER) for log templates that are new or changed against the preceding window.
   - Call 2: get_log_patterns(service_name=<service>, env=<env>, FILTER) for the window's dominant templates.
   - If both calls return sampled_lines 0, repeat them once without env: the service's log env label can differ from its trace env.
   - An empty patterns list from call 1 means no log novelty above min_count and change_factor, not unchanged logs: your report must say "no new or changed log templates". Mention below_min_count_patterns when it is non-zero and any window with sample_limit_reached. Do not manufacture a log finding, and quote templates exactly as returned.

Report the single most likely root cause and the one signal that supports it. Map <time> to each tool's own time window.

Additional rendered branches:
Workflow: on-call triage for symptom "<symptom>" on <service> over <time>.
Call get_service_profile(service_name=<service>) before symptom routing. Use the result for all routing below — do not re-derive telemetry shape via PromQL or attribute probing. Pick a single env from profile.deployment.envs; if multiple or empty, call get_service_environments and pick the one affected — investigate that env only.
   - Call 1: get_emerging_log_patterns(service_name=<service>, FILTER) for log templates that are new or changed against the preceding window.
   - Call 2: get_log_patterns(service_name=<service>, FILTER) for the window's dominant templates.
Workflow: on-call triage for symptom "<symptom>" (env "<env>") over <time>.
No service given, so start with fleet triage: call get_alerts to find firing alerts (or explain_alert when a firing rule is known), then get_service_summary as a volume leaderboard (unless sort_by names an error class) to identify high-traffic services, and scope the branch below to the worst offender. Once the target service is identified, call get_service_profile(service_name=<service>) before symptom routing.
Workflow: on-call triage for symptom "latency" on <service> (env "<env>") over <time>.
Latency: get_service_performance_details, then get_change_events (service_name=<service>) over <time>; if a change precedes the slowdown, call analyze_change_impact with that event as change_event (`no significant change` rules the change out, so move on; `possible change` and `insufficient data` do not, so keep the change a suspect), then get_apm_service_deviations, then get_service_traces only if telemetry.traces != "absent", then get_service_dependency_graph. Decide whether the slowness is local or downstream.
Workflow: on-call triage for symptom "errors" on <service> (env "<env>") over <time>.
Errors: get_service_performance_details, then get_change_events (service_name=<service>) over <time>; if a change precedes the errors, call analyze_change_impact with that event as change_event (`no significant change` rules the change out, so move on; `possible change` and `insufficient data` do not, so keep the change a suspect), then get_exceptions, then get_service_traces only if telemetry.traces != "absent". Only when telemetry.logs != "absent", ALWAYS make both calls below over <time>, in order, before any get_logs or get_service_logs call — never skip them even when exceptions, traces, or metrics already explain the errors.
For HTTP 5xx/4xx log search use get_service_logs (http_status_class or http_status_code)—do not write logjson. For severity-less logger counts, aggregate get_logs only if telemetry.logs != "absent" (count by logger; use signal_shape.level_field when the profile reports one, else discover it with get_log_attributes_for_pipeline instead of guessing a name (never SeverityText when severity_set is none or partial); gate on ERROR/FATAL) before reading raw lines.
Report the single most likely root cause and the one signal that supports it, and whether the logs show new or changed templates. Map <time> to each tool's own time window.
Workflow: on-call triage for symptom "database" on <service> (env "<env>") over <time>.
Database: get_database_slow_queries, then get_database_server_metrics. Separate query-shape problems from server-resource pressure.
