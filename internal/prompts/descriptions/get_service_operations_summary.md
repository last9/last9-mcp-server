Compare one service's HTTP endpoints, database queries, producers and HTTP client calls. For slowest by p95 fetch ALL operations, e.g. `{"service_name":"<service>"}`. Keep requested scope and time filters. Never pass limit or sort_by for latency ranking. Sort measured `response_time["0.95"]` descending locally, then take the requested count.

Call `get_service_profile` first. Follow signal_shape and telemetry (`last9://reference/investigation`). Rediscover on conflict (15 min TTL).

Verify names with `did_you_mean` or `get_service_environments`. Use `get_service_summary` for regex. One RFC3339 bound anchors lookback_minutes, both define an exact interval.

Required: service_name. Optional limit ranks by requests per minute. total_operations counts all matches.

Latency is in milliseconds. error_percent and error_rate are the same percentage. env_requested appears when it differs from the matched env.
