Fetch log lines for one named service, including HTTP errors by status code or class.

**Overview or novelty:** Only when there is nothing to search for ("what is it logging", "what's new/changed/unusual"), do NOT call this tool first — call `get_log_patterns` (overview) or `get_emerging_log_patterns` (new or changed) instead.

**Profile first:** Call `get_service_profile`. Route using `signal_shape` and `telemetry`; see `last9://reference/investigation`. If results contradict the profile, use discovery tools (profile TTL: 15min).

Use for one service filtered by severity, HTTP status, attributes, or text (multiple `body_filters` match ANY term).

**HTTP status:** Pass `http_status_code` (`500`) or `http_status_class` (`5xx`), never `severity_filters` for HTTP status. Specify known `http_status_field`; discovery checks only the final hour. For gRPC use `attributes['rpc.grpc.status_code']`.

**Named attributes:** `attribute_filters` `[{field,value}]` for equality with logjson names from `get_log_attributes_for_pipeline`. Pass every condition the user gave, alongside `http_status_code`. Use `get_logs` only for comparisons (`>`, `<`), parsing, aggregates, or multiple HTTP statuses in one `$or`.

**Severity-less exceptions:** Do not use this tool when `get_exceptions` returns client-side exception symptoms and the service logs a level in JSON Body because SeverityText is empty. Use `get_logs` to parse the level, filter ERROR/FATAL/CRITICAL, and aggregate.

**Lines:** For last/first N lines, use `response_mode: "raw"` with `limit: N`; for exact text requests, use `raw`; for other requests, omit `response_mode`. Max 32000 bytes; >20→summary.

Body search needs lookback_minutes or start_time_iso. Query log_index_envs separately; omit unknown index.

**Envelope:** `truncated`, `trimmed_items`, `partial`: disclose; follow `hints`.

**Guardrail (server-configured):** `off` (default), `shadow` (hint), `enforce` (reject). Follow reason-coded `hints`; narrow the window rather than retrying unchanged. `estimate_unavailable` alone never rejects.

Reference: `last9://reference/service_logs`. Logjson: `last9://reference/logjson`

## When to use
One service's log lines by HTTP status, named-field equality, severity, or body text.

## When not to use
- Overview with no search text: `get_log_patterns`
- New or changing patterns across windows: `get_emerging_log_patterns`
- Aggregates, percentiles, numeric comparisons or exception aggregates: `get_logs`

## Pairs well with
- `get_service_profile` (index/env)
- `get_log_attributes` (fields)
- `did_you_mean` (spelling)

## Output shape
Line summary, or `raw` entries (timestamp, message, severity) up to `limit`, with truncation and total-matching counts.

## Known traps
A service whose logs live only in a named index returns nothing until `index` is set.
