Pass JSON stages in `logjson_query`, never `pipeline`.

**Profile:** service→`get_service_profile`; `signal_shape`/`telemetry`. 400→`get_log_attributes_for_pipeline`, retry.

**Order:** filter (`ServiceName` if a service is named, env/tenant)→parse→filter→aggregate. Stage types: only filter/parse/aggregate/window_aggregate; parsed labels: attributes['key'].

**Filter:** `[{"type":"filter","query":{"$and":[{"$eq":["SeverityText","ERROR"]}]}}]`. Predicates: one standalone, many in `$and`. Ops: `$and`/`$or`/`$not`, `$eq`/`$neq` (is not X; never `$not`+`$eq`)/`$gt/$gte/$lt/$lte`, `$regex` (RE2: no lookaround). Body words: `$containsWords` args `[field,word]` (e.g. `["Body","timeout"]`); ALL→`$and`; ANY→`$or`: `{"$or":[{"$containsWords":["Body","a"]},{"$containsWords":["Body","b"]}]}`; never `$icontainsWords`.

**Parse:** required when the request puts a field in Body, even after discovery. JSON `{"type":"parse","parser":"json","field":"Body","labels":{"key":"key"}}`; also logfmt/regexp. Parse Body-derived fields before filtering, grouping, or aggregation, then reference labels as `attributes['key']`.

**Aggregate:** how many/max/avg questions must end with it: `{"type":"aggregate","aggregates":[{"function":{"$count":[]},"as":"count"}]}`, optional `groupby`. Function args are arrays: `{"$max":["attributes['ms']"]}`. `$quantile` is the general/default percentile operator.

**window_aggregate:** per N minutes, instead of `aggregate`: type+function+as+window. Count: `{"type":"window_aggregate","function":{"$count":[]},"as":"count","window":["5","minutes"]}`. P99: `{"type":"window_aggregate","function":{"$quantile":[0.99,"attributes['latency_ms']"]},"as":"p99","window":["24","hours"],"groupby":{"attributes['route']":"route"}}`.

**Percentiles:** Day-wise: ONE get_logs call over the full half-open range with one window_aggregate, NEVER one call per day; honor requested timezone. Filter `ServiceName`, parse, then use the canonical anchored numeric `$regex` shown: `^[0-9]+(?:\\.[0-9]+)?$`. It excludes non-matching values; disclose that. Only report returned P99 values; empty result→say unavailable and stop. Bucketed JSON Body ALWAYS: filter→parse→filter→window_aggregate (not aggregate). Never template/merge/recombine aggregated percentile rows. Use a discovered normalized route. If `l9_result.partial=true`, preserve rows and disclose partial coverage. Units: report source; never convert.

**Attrs:** exists→neq(field,"") (not `$exists`). Any named field (`community_member_id`→`attributes['key']`, `resource_attributes['key']`→`resources['key']`, response_time→`attributes['response_time']`): ALWAYS wrap, never bare or `Body`. Bare ONLY: ServiceName/Body/SeverityText/Timestamp/TraceId.

**Scope:** no `service_name` arg; filter ServiceName in query. tenant/env→`resources['last9.tenant']`/`resources['deployment.environment']`; k8s.*→`resources['k8s.…']`.

**Free-text:** word/ID (even service-like)→`Body` `$containsWords`; `$contains` only for substrings. Service known/findable→scope `ServiceName` + narrow window first.

**HTTP counts:** `get_logs`; status from Body, not SeverityText.

**Time:** `lookback_minutes` default **5**, min 1; absolute→top-level `start_time_iso`+`end_time_iso` (NEVER filter `Timestamp` in `logjson_query`). Body searches require `lookback_minutes` or `start_time_iso`.

**Lines:** omit `response_mode`; >20→summary; `raw` only for exact text, max 32KB.

**l9_sanity:** high→add filter, recount.

Manual: `last9://reference/logjson`

## When to use
Log-heavy or severity-less exception investigations: `get_logs` aggregate (even known service), counts, percentiles, ad-hoc filters.

## When not to use
- Known-service raw lines: `get_service_logs`
- Ranked exceptions: `get_exceptions`
- Fleet APM errors: `get_service_summary`

## Output shape
Summary, raw or aggregate rows; `l9_result`/`l9_sanity` flag odd counts.
