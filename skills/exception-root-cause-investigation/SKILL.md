---
name: exception-root-cause-investigation
description: Use when continuing from observed exceptions into aggregate logs to identify root-cause signals.
metadata:
  last9-prompt: exception-root-cause-investigation
  last9-toolsets: "logs traces"
---
Workflow: exception root-cause investigation.

Use this workflow when investigating server-side exceptions, especially when
span errors may be a downstream symptom rather than the root cause.

Do not repeat a successful call or broaden an empty query. If a call fails, correct its arguments once; stop after the bounded line read and report what the data supports.

Steps:
1. Always call `get_exceptions` (even when the service and exception type are
   already named) to get counts, affected spans, and approximate
   `first_seen`/`last_seen` times before calling `get_service_traces`. Its rows
   are metric aggregates, not trace samples or exact time bounds.
2. Call `get_service_profile(service_name=<service from step 1>)`. Use the
   result for all routing below — do not re-derive telemetry shape via PromQL
   or attribute probing.
3. Unless telemetry.traces == "absent", call `get_service_traces`
   (service_name, the same requested start/end window, env when present) to
   inspect contextual traces. Do not represent those traces as exact samples of
   the aggregate exception row. Skip this step only when traces are absent.
4. Decide whether the exceptions are the ANSWER or a SYMPTOM. This is a
   verdict on what step 3 returned, not a second gate on fetching traces:
   - severity_set == "all" AND telemetry.traces != "absent"
     → exceptions are likely the answer; report and stop.
   - telemetry.logs != "absent" AND (severity_set in ("none", "partial") OR telemetry.traces == "absent")
     → exceptions are likely symptoms; continue to logs (step 5).
   - telemetry.logs == "absent" AND telemetry.traces == "absent"
     → report from `get_exceptions` only; do not call trace or log tools.
   - derivation.log_tier == "failed" OR signal fields == "unknown"
     → proceed with caution; use get_log_attributes_for_pipeline as fallback.
   - Results contradict profile → apply contradiction clause.
5. Continue into logs when step 4 routes to logs and telemetry.logs !=
   "absent", AGGREGATE FIRST: build the `get_logs` count pipeline using
   profile.signal_shape — use signal_shape.level_field when the profile reports one;
   when it does not, discover the field with get_log_attributes_for_pipeline
   rather than guessing a name (never SeverityText when severity_set is none
   or partial); if log_format is "json", add parse stage
   per signal_shape.parse_hint; gate on ERROR/FATAL/CRITICAL using the level field;
   aggregate `$count` grouped by logger. This is cheap and wide-window-safe.
   Never raw-fetch lines before this aggregate — an unnarrowed fetch times out
   over wide windows.
6. Once the aggregate isolates the hot logger, READ THE LINES: filter to that
   logger and always pass a `limit` (a handful of lines is enough). Use a
   non-aggregate `get_logs` pipeline for this bounded read — never
   `get_service_logs` during or after this investigation flow (HTTP status-class
   log search is a separate task, and does use `get_service_logs`). Report the
   actual root-cause error text you read — the count locates the problem, the
   lines explain it.

When `error_detection.recommended_ingest_fix` is present in the profile,
include it in the investigation report.
