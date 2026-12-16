Compare operations for one service (`service_name` required) across HTTP endpoints, database queries, messaging producers and HTTP client calls.

Call `get_service_profile` first. Follow signal_shape and telemetry (`last9://reference/investigation`). Rediscover on conflict (15 min TTL).

Verify names with `did_you_mean` or `get_service_environments`. Use `get_service_summary` for regex. One RFC3339 bound anchors lookback_minutes, both define an exact interval.

Limit selects the busiest operations by requests per minute. total_operations counts all matches.

For slowest operations omit limit and sort_by. Sort results locally by measured p95 descending (prefer `response_time["0.95"]`), then take the requested count.

Latency is in milliseconds. error_percent and error_rate are the same percentage. env_requested appears when it differs from the matched env.
