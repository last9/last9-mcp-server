Fetch log entries immediately before and after one anchor timestamp. Use this after `get_logs` or `get_service_logs` finds a line that needs surrounding context. Results are chronological within `before` and `after` and include completeness metadata; never describe a partial result as complete.

Provide exactly one anchor: `timestamp_ns` is a string containing Unix nanoseconds, while `timestamp_iso` is RFC3339Nano and is converted to Unix nanoseconds. Prefer `timestamp_ns` when copying a log result because it preserves the exact instant.

Scope mode requires at least one of `service`, `resource_filters`, or `attribute_filters`. Filters are optional exact-match maps: resource keys include `host.name` and `k8s.pod.name`; attribute keys include `component` and `request_id`. `service` is optional in trace mode and otherwise contributes to scope.

Set `trace_id` to use trace correlation. `fallback_to_service` defaults to `false`; when true, an empty trace lookup may retry with `service` and the response reports `fell_back_to_service`.

`before` and `after` are entry counts, each defaulting to 20 with range 0..1000; they cannot both be 0. `after` includes the matching anchor log when present. `max_window_seconds` limits the search on each side, defaults to 3600 seconds, and has range 60..3600. `index` is optional and must be `physical_index:<name>` or `rehydration_index:<name>`; omit it for the default log index.

Output contains chronological `before` and `after` entries plus `partial`, `before_window_exhausted`, `after_window_exhausted`, `before_failed_chunks`, `after_failed_chunks`, `fell_back_to_service`, and `errors`. Results over 32000 bytes retain entries closest to the anchor and add `l9_raw_limit` plus `hint`. Window exhaustion means the configured search distance was reached, not that no older or newer logs exist.
