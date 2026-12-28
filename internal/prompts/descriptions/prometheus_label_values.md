List label values. Required: label (name) and match_query (PromQL selector). Explicit RFC3339 start_time_iso and end_time_iso override lookback_minutes. Omit lookback_minutes by default; one named metric with no data retries 60 to 5760 minutes for sparse metrics.

## When to use
Find values before filtering.

## When not to use
- Names: `prometheus_labels`
- Environments: `get_service_environments`
- Spelling: `did_you_mean`

## Pairs well with
- `prometheus_range_query`
- `prometheus_instant_query`

## Output shape
String array plus a window note after retry.

## Known traps
Check empty selectors. Explicit windows and unnamed metrics never retry.
