Rows aggregate server-side exception heat by type, service, span and environment. Counts are summed from trace-derived exception counters. These are not verified samples. Never present contextual traces as matches. For known services call `get_service_profile` first. Verify spelling with `did_you_mean`.

- Deduplicate by fingerprint hashing `exception_type:service_name:span_name`, identical to the fingerprint Discover Exceptions shows. It stays stable across deploys.
- exception_id is `<fingerprint>-<service_name>-<span_name>` plus `-<env>` only when `env` is not given. Use url for the row link.
- Optional first_seen/last_seen mark the first and last query step inside the window with occurrences (up to 60 steps). Base steps round up to whole minutes. A shorter tail bucket is evaluated at the window end.

## When to use
Rank exception hotspots and start exception investigations (even for a named service/type) before `get_service_traces`.

## When not to use
- Stacks: `get_logs`
- HTTP ranking: `get_service_summary`
- Traces: `get_service_traces`

## Pairs well with
- `get_service_profile`
- `get_service_traces`

## Output shape
Ranked aggregates.

## Known traps
Read `last9://reference/tool_recipes` before drill-down. For `http_status` use `get_service_logs`. Do not write a `get_logs` pipeline.
