Compare trace attribute cohorts for latency, errors, or a changed window. `latency` and `errors` split spans within the same target window. Only `time` compares separate target and baseline windows. Correlation is not cause.

Required: `comparison_mode` (`latency`, `errors`, `time`), exact `service_name`, exact `environment`. Optional: exact `operation`; `population` (`service` or `operation`, defaults from `operation`, rejects mismatches); `filters` (discover via `get_trace_attributes_for_pipeline`); `candidate_attributes` (max 8; omit for discovery; sensitive/id fields rejected).

`latency` requires one of positive `latency_threshold_ms` or whole-number `latency_percentile` in (0, 100) over the same scoped population and normalized window; omit both otherwise. Use `lookback_minutes` (default/max 15) or RFC3339 `start_time_iso`+`end_time_iso`. `time` needs equal-duration non-overlapping `baseline_start_time_iso`+`baseline_end_time_iso`.

`minimum_cohort_size` default 100 (min 20). `minimum_value_support` default 20 (min 10). `limit` default 5; legacy 6-10 capped at 5 with `ranked_result_limit_reduced_to_five`. Preserve `evidence_quality`, `partial`, `truncated`, `warnings`, `target_cohort`/`control_cohort`, `normalized_population_count`, `candidate_coverage`, `threshold`, `backend_duration_ms`, `target_missing`/`control_missing`, `target_share`/`control_share`, `percentage_point_delta`, nullable `ratio`, `rank`. Unsupported, partial, truncated, or insufficient evidence is terminal: report it and never reconstruct cohorts, thresholds, or rankings client-side.

Warnings: `candidate_limit_reached`, `minimum_cohort_size_not_met`, `attribute_value_limit_reached` (`distinct_value_limit_exceeded`), `sensitive_or_high_cardinality_policy`.

## When to use
Find trace dimensions whose values differ between current and baseline performance.

## When not to use
- Service/operation APM comparison: `get_apm_service_deviations`
- Raw trace search or exact ids: `get_service_traces`
- One-window fleet ranking: `get_service_summary`

## Pairs well with
- `get_trace_attributes`
- `get_service_traces`
- `get_change_events`

## Output shape
Sanitized comparison evidence with ranked attribute/value cohorts, windows, quality and warnings.

## Known traps
Read `last9://reference/tool_recipes` before interpreting cohorts or choosing follow-up queries.
