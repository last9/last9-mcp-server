Rank services by server spans per environment. For busiest use sort_by=request_count. Use sort_by=http_5xx_count for HTTP server errors. Cite only returned rows. Counts sum series over the interval. RPM is count/window minutes. Missing classes are zero. Never add HTTP and gRPC. Log-only services are absent.

Anchor env regex for exact matches. Prefer lookback_minutes unless both RFC3339 bounds are known. A single bound uses lookback for the other.

## When to use
Fleet ranking by volume, rpm, HTTP 4xx/5xx, or gRPC errors.

## When not to use
- Exceptions: `get_exceptions`
- Log-only services: `get_logs`
- Baseline comparison: `get_apm_service_deviations`
- One service's health: `get_service_performance_details`

## Pairs well with
- `get_service_environments`
- `get_service_performance_details`

## Output shape
Ranked `rows`, bounds, active sort/unit, queried window, scope, coverage, fingerprint and empty-result hint.

## Known traps
Read `last9://reference/tool_recipes` for language-to-sort routing and truncation handling.
