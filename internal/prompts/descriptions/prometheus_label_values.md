List values of label for a PromQL selector (match_query). For daily or sparse metrics, leave time unset. An empty 60-minute result for one named metric retries once over 5760 minutes (4 days).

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
