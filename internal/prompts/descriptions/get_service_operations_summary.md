Compare operations for one service (`service_name` required) across HTTP endpoints, database queries, messaging producers and HTTP client calls.

Call `get_service_profile` first. Route by `signal_shape` and `telemetry` per `last9://reference/investigation`. If results contradict the profile, use discovery tools (15-minute TTL).

- env: Exact name or anchored literal like `^production$`. Omit or use empty string or `.*` for all. List with `get_service_environments`. Use `get_service_summary` for regex. Check uncertain names with `did_you_mean`.
- lookback_minutes: Defaults to the last 60 minutes (minimum 1). A single RFC3339 start_time_iso or end_time_iso anchors that duration. Supply both for an exact interval.
- limit: Positive integer for the busiest operations by requests per minute across all types. Omit for all. With a limit, total_operations counts all matches.

For the slowest operations by p95, omit limit, sort by measured p95 descending (prefer `response_time["0.95"]`), then take the requested count.

Latency is in milliseconds. error_percent and error_rate are the same percentage. env_requested appears when it differs from the matched env.
