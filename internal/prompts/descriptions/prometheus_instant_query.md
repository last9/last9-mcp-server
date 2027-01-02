Query PromQL at one instant. Use a range rollup such as avg_over_time for a window. Prefer time_iso over time or lookback_minutes. Evaluation uses whole seconds.

Percentiles are not composable: never average precomputed percentile series. With suitable Prometheus histogram buckets, use histogram_quantile(..., rate(...)) or histogram_quantile(..., increase(...)). Otherwise use get_logs/get_traces to aggregate raw values. Use a precomputed percentile metric only when its recorded window exactly matches the requested window.

## When to use
One value per series.

## When not to use
- Trends: `prometheus_range_query`
- Ranking: `get_service_summary`

## Pairs well with
- `prometheus_labels` and `prometheus_label_values`
- `list_datasources`

## Output shape
Metric labels and [timestamp, "value"].

## Known traps
Without rollup only the latest sample counts.
