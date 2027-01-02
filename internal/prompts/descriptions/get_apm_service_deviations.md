For recovery, regressions or improvements across two equal windows (latency is p95 only), call this tool first and by itself. Do not call `get_service_profile` first. Do not batch speculative corroboration.

Treat `stable`, `no_data`, and `unsupported_workload_shape` as terminal and do not automatically call follow-up tools. For a stable comparison, answer from the returned windows and limitations, then stop. Stability alone cannot prove a return to an earlier baseline.

Compare server-request workloads against the preceding equal-duration baseline. Omit service_name for fleet. Environments remain separate. Prefer lookback_minutes or paired minute-aligned bounds. Short lookbacks are unreliable. Override baseline with baseline_start_time_iso and baseline_end_time_iso. Omit datasource for default. `max_services` and `max_operations` each default to 10 and cannot exceed 10.

Use returned deltas unchanged. State the returned evidence quality or limitations. With partial_errors successful evidence remains usable, but explicitly qualify conclusions. If all metric queries fail, the tool returns an error.

operation_apdex_reconciliations shows unexplained_delta over reported coverage. It does not establish contribution, attribution, cause, or root cause.

## When to use
Equal-window APM comparison for a fleet or service.

## When not to use
- p99 or halves of one window: `get_service_performance_details`
- Latency spike within one window: `get_service_performance_details`
- One-window fleet ranking: `get_service_summary`
- Trace cohorts: `get_trace_attribute_deviations`

## Pairs well with
- `get_change_events`
- `get_service_performance_details`

## Output shape
Outcome plus regressions, improvements, shifts, evidence, reconciliation, warnings and follow-ups.

## Known traps
Read `last9://reference/tool_recipes` before interpreting reconciliation or claiming cause.
