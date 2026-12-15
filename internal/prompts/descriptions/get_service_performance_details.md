Summarize performance and bottlenecks for one service (`service_name` required). Use `get_service_operations_summary` for individual operations.

Call `get_service_profile` first. Route by `signal_shape` and `telemetry` per `last9://reference/investigation`. If results contradict the profile, use discovery tools (15-minute TTL).

- env: Exact name or anchored literal like `^production$`. Omit or use empty string or `.*` for all. List with `get_service_environments`. Use `get_service_summary` for regex. Check uncertain names with `did_you_mean`.
- lookback_minutes: Defaults to the last 60 minutes (minimum 1). A single RFC3339 start_time_iso or end_time_iso anchors that duration. Supply both for an exact interval.
- include_series: Default false. Set true for raw points (Unix seconds, hundreds of KB to MBs).
- top_n: Entries per top_operations list (response time, error rate) and top_errors (count). Omitted or nonpositive defaults to 5, or 10 with include_series=true. Maximum 100.

Returns throughput and 4xx/5xx errors per minute, error percentage, latency in seconds (p50, p90, p95, p99, average, max), apdex and availability (%). Idle intervals have zero counts and no latency samples. env_requested records the original env if normalized.

Default summaries cover the top four series per metric by mean and all latency quantiles. series_omitted counts the rest. Each includes valid points, excluded missing_points (no traffic), min, nearest-rank p50/p90/p99, max, mean, last and up to three change_points with before/after means. With 6+ valid points, baseline_mean covers the first half and delta_pct compares the second half to a nonzero baseline.

Maximum 366 days, merged in 35-day chunks with about 200 points per series per chunk. Check partial_errors for failed queries. Read or parse errors fail the call for windows up to 35 days.
