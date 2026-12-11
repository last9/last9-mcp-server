Fetch log lines for one service (`service_name`, optional `severity_filters`, `body_filters`, `http_status_class`/`http_status_code`, `attribute_filters`, `env`, `index`, `limit`).

**Profile first:** Call `get_service_profile`. Route using `signal_shape` and `telemetry`; see `last9://reference/investigation`. If results contradict the profile, use discovery tools (profile TTL: 15min).

**Use this tool when:** filtering a known service by severity, HTTP status, named attributes, or body text. Multiple `body_filters` match ANY term.

**HTTP status:** Pass `http_status_class` (`5xx`) or `http_status_code` (`500`). Discovery checks at most the final hour. If the field is known, pass `http_status_field`; otherwise inspect a scoped raw sample. Severity is not an HTTP-error proxy (5xx often INFO)—do not use `severity_filters` for status.

**Named attributes:** `attribute_filters` is `[{field, value}]` equality. For comparisons (`>`, `<`, ranges), grouping, or aggregation, use `get_logs` instead. `field` uses logjson syntax (`attributes['user_id']`). Invalid syntax is rejected; unknown org fields are allowed. Discover names with `get_log_attributes` / `get_log_attributes_for_pipeline` if unsure.

**gRPC status:** use `attributes['rpc.grpc.status_code']` (e.g. `14` for UNAVAILABLE).

**Prefer `get_logs` when:** you need parse/aggregate/`window_aggregate`, multiple HTTP statuses in one `$or`, numeric/range comparisons, or an ad-hoc pipeline.

**Severity-less exceptions:** Do not use this tool when `get_exceptions` returns client-side exception symptoms and the service logs a level in JSON Body because SeverityText is empty. Use `get_logs` to parse the level, filter ERROR/FATAL/CRITICAL, and aggregate.

**Lines:** For last/first N lines, use `response_mode: "raw"` with `limit: N`; for exact text requests, use `raw`; for other requests, omit `response_mode`. Max 32000 bytes; >20→summary.

**Time/index:** `lookback_minutes` default 60, min 1; `body_filters` requires explicit `lookback_minutes` or `start_time_iso`. Use `start_time_iso`+`end_time_iso` (RFC3339) for absolute windows. Use `index` (`physical_index:<name_or_id>` / `rehydration_index:<block_or_id>` / `physical:<id>` / `rehydration:<id>`) or one from `get_service_profile`. Match env via `log_index_envs`; query matching indexes separately. Omit `index` for `default` or unknown.

Full service-logs reference: `last9://reference/service_logs`. Logjson: `last9://reference/logjson`

## When to use
Lines for one known service, filtered by severity, HTTP status, named attributes or body text.

## When not to use
- Aggregates, percentiles, numeric comparisons or exception aggregates: `get_logs`
- Root-cause lines after `get_exceptions`: `get_logs` with a small limit

## Pairs well with
- `get_service_profile` (index/env)
- `get_log_attributes` (fields)
- `did_you_mean` (spelling)

## Output shape
Line summary, or `raw` entries (timestamp, message, severity) up to `limit`, with truncation and total-matching counts.

## Known traps
A service whose logs live only in a named index returns nothing until `index` is set.
