JSON stage array, **NOT SQL**. Stages `"type"`: `filter`|`parse`|`transform`|`aggregate`|`window_aggregate`; no `"stage"`/`"conditions"`.

**Filter:** `[{"type":"filter","query":{"$and":[{"$eq":["StatusCode","STATUS_CODE_ERROR"]}]}}]`
`$and`/`$or` of `$eq`/`$neq`/`$contains`/`$regex`/`$gt` `[field,value]`; string values, `$and`-wrap. No tags.

**Pattern:** wildcards→`$regex` (RE2: no lookaround). Trace ID substring → `$contains` on `TraceId`.

**Existence:** scalar: `$neq` `""`; event: `$notnull` not `$neq`. No `$exists`.

**Scope:** `service.name`→`ServiceName`; tenant→`resources['last9.tenant']`; env→`resources['deployment.environment']`.

**Time:** `lookback_minutes` default **60**, ≥1 (explicit for TraceId). RFC3339: `start_time_iso`+`end_time_iso`, never Timestamp.

**Fields:** `SpanKind=SPAN_KIND_SERVER`, `STATUS_CODE_ERROR`, `StatusMessage`; HTTP status key varies: `get_trace_attributes_for_pipeline`; Duration ns; `attributes['key']`/`resources['key']`, not `SpanAttributes.foo`.

**Aggregate:** count `{"type":"aggregate","aggregates":[{"function":{"$count":[]},"as":"count"}]}` (optional `groupby`, omit for total). Average/mean→`{"function":{"$avg":["Duration"]}}`, not `$quantile`. `$quantile` is the general/default percentile operator. Compute from raw spans; never average percentile samples. `Duration` is numeric already; for `attributes[...]` percentiles, `$regex`-gate numeric values first.

**Transform (filter service first):** `[{"type":"filter","query":{"$and":[{"$eq":["ServiceName","cart"]}]}},{"type":"transform","transforms":[{"function":{"$replace_regex":["SpanName","^HTTP","RPC"]},"as":["endpoint"]}]}]` + `"groupby":{"attributes['endpoint']":"endpoint"}`

**Percentile over the whole lookback (p95 latency, last hour) → ONE `aggregate` stage:** `{"type":"aggregate","aggregates":[{"function":{"$quantile":[0.95,"Duration"]},"as":"p95"}]}` (+`groupby` per dimension).

`window_aggregate` only when asked per time bucket / over time: `{"type":"window_aggregate","function":{"$quantile":[0.99,"Duration"]},"as":"p99","window":["24","hours"],"groupby":{"SpanName":"endpoint"}}`.

For calendar buckets, use explicit ISO bounds and time zone. P99 `Duration` output remains nanoseconds.

**Order:** filter first (match-all TraceId before aggregate). Show/find → filter only. Any count (total spans or "count X by Y") → never filter only: end with `aggregate` (+`groupby` if grouped).

**Envelope:** `truncated`, `trimmed_items`, `partial`: disclose; follow `hints`.

**Guardrail (server-configured):** `off` (default) skips checks; `shadow` adds hints without blocking; `enforce` rejects over-limit queries before execution. Follow reason-coded `hints`: narrow the window or add a service filter; do not retry unchanged. `estimate_unavailable` alone never rejects; only the unscoped range cap still applies.

Manual: `last9://reference/tracejson`

## When to use
Span filters, counts, averages or percentiles with tracejson.

## When not to use
- Exact trace ID: `get_service_traces`
- One trace's span tree: `get_trace_waterfall`
- Ranked exceptions: `get_exceptions`
- Change against a baseline: `get_apm_service_deviations`

## Pairs well with
- `get_trace_attributes` and `get_trace_attribute_values` (field names and values)
- `get_current_time` (absolute bounds)

## Output shape
Span or aggregate rows.

## Known traps
Note: filter-only results contain one row per span: deduplicate by `TraceId`; fetch the complete trace with `get_service_traces`.
