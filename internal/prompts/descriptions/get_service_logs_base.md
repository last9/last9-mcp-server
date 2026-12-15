Fetch log lines for one service.

**Profile first:** Call `get_service_profile`. Route using `signal_shape` and `telemetry`; see `last9://reference/investigation`. If results contradict the profile, use discovery tools (profile TTL: 15min).

Discover structured fields before body search. Multiple `body_filters` match ANY term.

Pass `http_status_class` or `http_status_code`, never severity_filters for HTTP status. Specify known http_status_field. Discovery checks only the final hour. For gRPC use `attributes['rpc.grpc.status_code']`.

Use attribute_filters [{field,value}] for equality with logjson names discovered via get_log_attributes_for_pipeline. Use `get_logs` for comparisons, parsing, aggregates or multiple HTTP statuses in one `$or`.

**Severity-less exceptions:** Do not use this tool when `get_exceptions` returns client-side exception symptoms and the service logs a level in JSON Body because SeverityText is empty. Use `get_logs` to parse the level, filter ERROR/FATAL/CRITICAL, and aggregate.

**Lines:** For last/first N lines, use `response_mode: "raw"` with `limit: N`; for exact text requests, use `raw`; for other requests, omit `response_mode`. Max 32000 bytes; >20→summary.

Body search requires lookback_minutes or start_time_iso. Prefer RFC3339 bounds for absolute time. Query indexes matching log_index_envs separately. Omit default or unknown index.

Reference: `last9://reference/service_logs`. Logjson: `last9://reference/logjson`

## When to use
Lines for one known service, filtered by severity, HTTP status, named attributes or body text.

## When not to use
- Aggregates, percentiles, numeric comparisons or exception aggregates: `get_logs`

## Pairs well with
- `get_service_profile` (index/env)
- `get_log_attributes` (fields)
- `did_you_mean` (spelling)

## Output shape
Line summary, or `raw` entries (timestamp, message, severity) up to `limit`, with truncation and total-matching counts.

## Known traps
A service whose logs live only in a named index returns nothing until `index` is set.
