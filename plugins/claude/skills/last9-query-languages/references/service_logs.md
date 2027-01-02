Use this tool to fetch log entries for a single service using structured filters. Do not write a `logjson_query`.

## When to use this tool vs `get_logs`

**Use `get_service_logs` when:** the question is about one known service and you can express it with `severity_filters`, `http_status_class` / `http_status_code`, `attribute_filters`, or `body_filters`.

**Use `get_logs` when:** you need parse/aggregate/`window_aggregate`, or an ad-hoc pipeline the structured args cannot express.

**Do not** send HTTP status or named-attribute questions to `get_logs` by default. This tool compiles those filters server-side.

## HTTP status

Pass `http_status_class` (`2xx`/`3xx`/`4xx`/`5xx`) or `http_status_code` (`500`, `401`). The server discovers the status field in at most the final hour of the requested window via the same path as `get_log_attributes_for_pipeline`.

If you know the exact status field, pass `http_status_field`. If discovery finds none, inspect a small raw sample for the same service, environment and index in the interval of interest. If the status is in the body, parse its token with `get_logs`. If discovery finds several candidates, choose the intended field from the list.

`http_status_code` takes precedence over `http_status_class` when both are set.

**Severity is not an HTTP-error proxy** — access logs commonly carry INFO severity even for 5xx responses, and severity can be empty. `severity_filters: ["error"]` returns 0 for such services. Use `http_status_class` / `http_status_code` instead.

## Named attributes

`attribute_filters` is an array of `{field, value}` equality matches compiled into logjson `$eq`. `field` must use logjson syntax: `attributes['user_id']`, `resources['k8s.namespace.name']`, or a simple name that this tool wraps as `attributes['name']`.

Invalid syntax (double quotes, `resource_` prefixes) is a local error. An unknown org field is not rejected — it is forwarded and may match nothing.

Do not invent org-specific attribute names. Discover fields with `get_log_attributes` / `get_log_attributes_for_pipeline` if you are unsure of the key. Entries marked `source: "body"` live inside the log `Body` and need a parse stage; prefer `get_logs` with the hint pipeline for those.

`body_filters` is a last resort for plaintext that is not stored as a structured attribute.

Multiple `body_filters` match ANY term, not ALL terms. Raw rows include `matched_terms`, and summaries include `matched_term_counts`, so check which terms the returned lines contain. Counts cover the returned lines only, not every line in the requested window. To require ALL terms in each row, use `get_logs` with an `$and` of `$containsWords` filters on `Body`. `$containsWords` uses word matching; `body_filters` use substring matching, so the results can differ.

## Parameters

- `service_name` (required): Service name to query.
- `start_time_iso` / `end_time_iso` (optional): Absolute time range in RFC3339 / ISO8601 format. Use these when the user gives explicit timestamps or dates.
- `lookback_minutes` (optional, default 60, minimum 1): Relative time range only when the user did not give explicit timestamps. Required with `body_filters` unless `start_time_iso` is set.
- `limit` (optional): Maximum number of log entries to return. Default: 100 in `summary` mode, 20 in `raw` mode.
- `severity_filters` (optional): Array of severity strings such as `["error", "fatal", "critical"]`.
- `http_status_class` (optional): `2xx`, `3xx`, `4xx`, or `5xx`.
- `http_status_code` (optional): Exact 3-digit HTTP status such as `500` or `401`.
- `http_status_field` (optional): Explicit logjson field when discovery is ambiguous or empty.
- `attribute_filters` (optional): Array of `{field, value}` equality filters.
- `body_filters` (optional): Array of substrings; a row matches when its body contains ANY term, case-insensitively. Last resort only.
- `env` (optional): Deployment environment string.
- `index` (optional): Explicit log index: `physical_index:<name>`, `rehydration_index:<block_name>`, `physical:<id>`, or `rehydration:<id>`. UUID-shaped names are treated as IDs; pass any other ID only as `physical:<id>` or `rehydration:<id>`.
- `response_mode` (optional): `summary` (default) or `raw`. Over 20 lines, `summary` replaces `rows` with a `summary` object: `lines_summarized`, `severity_counts`, `first_time`/`last_time`, a 10-bucket `histogram`, and the top `patterns` (`template`, `count`, up to two `{time, text}` samples), at most 4000 characters; `truncated: true` when the limit cut the result. `raw` returns `rows`; 20 lines or fewer also return `rows` in summary mode. Entry responses are capped at 32000 serialized MCP-result bytes, including metadata. `logs_truncated` and the hint identify omitted entries. If no whole entry fits, the tool returns an error; narrow the query or use summary mode.
- `message_field` (optional): Attribute used as each row's message and for summary patterns, in logjson syntax such as `attributes['message']`. Empty values fall back to Body. When every summarized Body is identical, `message_field_hint` may suggest a message-like attribute.
- `include_attributes` (optional): Up to 10 attributes to include when the response contains raw rows; summaries omit them. Use a bare simple name, `attributes['x']`, or `resources['x']` (returned as `resource_x`). Projected names are capped at 1024 bytes and whole values at 4096 bytes per row. Omitted attributes remain excluded.
- Ranges over 336 hours (only when the server operator enabled server-side log search; otherwise no `pieces` are reported): read as contiguous pieces of at most 336 hours, newest first, merged up to `limit`. `search_stats.pieces` lists each piece's `start`, `end` and `status` (`complete`, `partial` when rows were cut, `failed` with `error`); report a `failed` piece's span as not searched.

## Log service inventory and index selection

- When the user has not named an exact service, do not use this raw-log tool for broad discovery.
- Use `prometheus_instant_query` first with `sum by (name, service_name, env) (physical_index_service_count{destination="logs"})`.
- Use `service_name` as the service argument, `env` as the environment when present, and `name` as the physical index name.
- If `name="default"`, omit the `index` parameter. For a non-default physical index selected by the user or reported by `get_service_profile`, use `index: "physical_index:<name>"`. Match the requested environment using `log_index_envs`; query matching indexes separately.
- If the backend rejects explicit physical index filtering, retry without `index` and tell the user that explicit physical index filtering is unavailable for that backend.
- Prefer `get_logs` for aggregate counts. Use this tool after the service/env/index and pattern are already narrowed, and request a small `limit` for samples.

## Coverage metadata for clients

`tools/list` advertises `_meta: {"last9/coverage": true}` for this tool. Successful
calls may return `_meta["last9/coverage"]` with `version: 1`, `subject: "logs"`,
`attempted_scope`, `covered_scope`, `status` (`complete` or `partial`), and
`result_state` (`data` or `empty`). The scope identifies the resolved UTC time
bounds, selected index, and SHA-256 of the compiled filter pipeline.

`complete` requires every planned time chunk to return a valid successful log
result, without warnings, result caps, or discarded entries, and without losing
sub-millisecond precision from the requested bounds. A reached cap or discarded
entries makes a verified response `partial`; its `covered_scope` is empty because
the available sample does not establish an exhaustive sub-window. Other uncertain
responses omit the descriptor. The search response currently lacks an established
completion contract and therefore omits the descriptor. An empty result alone
never establishes completeness. Coverage applies to this tool's resolved query,
not to all telemetry or the user's wider investigation. Existing JSON content and
dashboard reference metadata are preserved. Clients must treat absent descriptors
as unknown.

## Rules

- Output a JSON object of tool arguments, not a query pipeline.
- Prefer `start_time_iso` and `end_time_iso` over `lookback_minutes` when the user provides absolute times.
- Keep `severity_filters` and `body_filters` as arrays of strings.
- Do not invent `index` or `env`. Use user-supplied context or profile routing fields; never infer index environments from `deployment.envs`. Omit `index` for `default` or when unknown.
- **NEVER use `body_filters` for HTTP status codes or values stored as structured attributes.** Use `http_status_*` or `attribute_filters`.

## Examples

### ❌ WRONG — HTTP 401 via body_filters (misses structured attributes)

```json
{
  "service_name": "auth-sanic",
  "env": "production",
  "lookback_minutes": 60,
  "body_filters": ["401", "unauthorized", "authentication failed"]
}
```

### ✅ CORRECT — HTTP 401 via this tool

```json
{
  "service_name": "auth-sanic",
  "env": "production",
  "lookback_minutes": 60,
  "http_status_code": "401"
}
```

### ✅ CORRECT — HTTP 5xx class

```json
{
  "service_name": "checkout",
  "env": "production",
  "lookback_minutes": 15,
  "http_status_class": "5xx"
}
```

### ✅ CORRECT — Named attribute equality

```json
{
  "service_name": "checkout",
  "lookback_minutes": 15,
  "attribute_filters": [{"field": "attributes['user_id']", "value": "abc"}]
}
```

### ✅ CORRECT — Simple severity filter

```json
{
  "service_name": "my-service",
  "start_time_iso": "2026-03-31T07:16:38.000Z",
  "end_time_iso": "2026-04-01T07:16:38.907Z",
  "limit": 100,
  "severity_filters": ["error", "fatal", "critical"]
}
```

### ✅ CORRECT — Plain keyword search

```json
{
  "service_name": "db-proxy",
  "lookback_minutes": 10,
  "body_filters": ["connection reset by peer"]
}
```

## Emerging log patterns

`get_emerging_log_patterns` compares `current` and `baseline` windows. Each window reports its range, sampled-line count, sample-limit status, and any exact total or truncation status. Changed templates include current/baseline counts, timestamps, severities, one sample line, and `ratio` when both frequencies are non-zero; they are ordered new, increased, decreased, disappeared. The response also reports unchanged patterns, changed patterns below `min_count`, changed patterns beyond `top_n`, and a `note` when the baseline sample is empty.

Use it instead of paging raw lines during novelty triage. Counts are within each window's `sample_size`; templates and samples are cut at 500 characters. `logs_truncated` means the search stopped early. Failed search chunks return a tool error. A truncated or capped search still returns a comparison with `sample_limit_reached`. Do not invent patterns, counts, or causes.

Interpret `comparison_basis` exactly: `rate_per_minute` means both samples are complete; `estimated_rate_per_minute` scales a capped sample using its exact total; `share_of_sample` means at least one capped window has unknown volume. Under `share_of_sample`, increased/decreased describe sample share, not event rate. When the relevant window is capped, new means absent from the baseline sample and disappeared means absent from the current sample, not absent from all logs.

An empty `patterns` list means no template crossed both `change_factor` and `min_count`, not that the windows are unchanged. `below_min_count_patterns`: templates that changed but did not meet the count threshold. Check it and `sample_limit_reached` before calling the windows unchanged. Do not lower thresholds merely to manufacture a finding. Quote the comparison basis and disclose sampling or truncation.

## Name resolution

After an empty exact query, eligible service names may resolve against a successful listing for this telemetry and scope. A safe match adds a separate closest match note; ambiguous names return bounded candidates without measurements, and discovery failures remain errors. Query time bounds and filters stay fixed. Regexes, negative filters and derived service fields are not rewritten. See `last9://reference/investigation` for eligibility and limitations.
