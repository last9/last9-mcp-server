---
name: diagnose-error-rate
description: Use when diagnosing an elevated service error rate across metrics, exceptions, traces, logs, and dependencies.
metadata:
  last9-prompt: diagnose-error-rate
  last9-toolsets: "traces metrics logs"
---
Workflow: diagnose an elevated error rate in <service> (env "<env>") over <time>.

Steps:
0. Call get_service_profile(service_name=<service>). Use the result for all routing below — do not re-derive telemetry shape via PromQL or attribute probing.
1. Call get_service_performance_details (service_name=<service>, env=<env>) over <time> to confirm the error-rate rise and find the failing operation.
2. Call get_change_events (service_name=<service>) over <time>; if a change precedes the errors, call analyze_change_impact with that event as change_event: `no significant change` rules the change out, so move on; `possible change` and `insufficient data` do not, so keep the change a suspect.
3. Call get_exceptions for <service> to identify the dominant aggregate exception type. Its rows are not trace samples and do not provide exact exception time bounds.
4. If telemetry.traces != "absent", call get_service_traces for representative failing traces of that operation; otherwise skip trace tools.
5. If telemetry.logs != "absent", ALWAYS make both calls below over <time>, in order, before any get_logs or get_service_logs call — never skip them even when exceptions, traces, or metrics already explain the errors.
   - Check profile.signal_shape.severity_set first. When severity_set is none or partial, FILTER is body_filters=["error", "exception", "fatal"] and NEVER pass severity_filters (severity lives in the body, so severity_filters drops every error line). When severity_set is "all", FILTER is severity_filters=["error", "fatal", "critical"] and NEVER pass body_filters. If severity_set is none or partial and the service's error lines carry none of the body words, omit body_filters, raise top_n (maximum 100) and sample_size (maximum 5000).
   - Call 1: get_emerging_log_patterns(service_name=<service>, env=<env>, FILTER) for log templates that are new or changed against the preceding window.
   - Call 2: get_log_patterns(service_name=<service>, env=<env>, FILTER) for the window's dominant templates.
   - If both calls return sampled_lines 0, repeat them once without env: the service's log env label can differ from its trace env.
   - An empty patterns list from call 1 means no log novelty above min_count and change_factor, not unchanged logs: your report must say "no new or changed log templates". Mention below_min_count_patterns when it is non-zero and any window with sample_limit_reached. Do not manufacture a log finding, and quote templates exactly as returned.
   Then, only if `get_log_patterns` did not already identify the dominant error, AGGREGATE FIRST: call get_logs with a count pipeline using profile.signal_shape — use signal_shape.level_field when the profile reports one; when it does not, discover the field with get_log_attributes_for_pipeline instead of guessing a name (never SeverityText when severity_set is none or partial); if log_format is "json", add parse stage per signal_shape.parse_hint; gate on ERROR/FATAL using the level field; aggregate $count grouped by logger — all before reading any raw lines. When telemetry.logs == "absent", skip log tools.
6. Call get_service_dependency_graph to check whether the errors originate from a downstream dependency.

Unless telemetry.logs == "absent", do not write the report until both step 5 log-pattern calls have returned.
Report the dominant error, whether it is local or downstream, the log or trace signal that explains it, and whether the logs show new or changed templates. Map <time> to each tool's own time window.

Additional rendered branches:
Workflow: diagnose an elevated error rate in <service> over <time>.
1. Pick env from profile.deployment.envs; if multiple or empty, call get_service_environments for <service> and pick the affected one — then call get_service_performance_details (service_name=<service>) over <time> to confirm the error-rate rise and find the failing operation.
   - Call 1: get_emerging_log_patterns(service_name=<service>, FILTER) for log templates that are new or changed against the preceding window.
   - Call 2: get_log_patterns(service_name=<service>, FILTER) for the window's dominant templates.
