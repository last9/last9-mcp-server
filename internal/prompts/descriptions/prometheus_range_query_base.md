Get metrics over time. Pass PromQL in `query` (required). Prefer `lookback_minutes` for relative windows. RFC3339 `start_time_iso` and `end_time_iso` override lookback. Retry invalid lookbacks with explicit bounds.

Use the coarsest useful step in integer seconds, at most the window and 11000 points. Omitted or 0 uses default resolution. See `last9://reference/metrics`.

Percentiles are not composable: never average precomputed percentile series. With suitable Prometheus histogram buckets, use histogram_quantile(..., rate(...)) or histogram_quantile(..., increase(...)). Otherwise use get_logs/get_traces to aggregate raw values. Use a precomputed percentile metric only when its recorded window exactly matches the requested window.

**Envelope:** `truncated`/`limit`, `trimmed_items`, `partial`/`skipped` mean incomplete: disclose; follow `hints`.

## When to use
Trends without dedicated tools.

## When not to use
- Snapshot: `prometheus_instant_query`
- Ranking: `get_service_summary`
- Service RED: `get_service_performance_details`
- Baseline: `get_apm_service_deviations`

## Pairs well with
- `prometheus_labels` and `prometheus_label_values`
- `list_datasources`

## Output shape
Series with metric labels and timestamp/string pairs.

## Known traps
Parse values numerically. Unknown metrics return empty results.
